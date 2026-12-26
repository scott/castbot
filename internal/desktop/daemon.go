package desktop

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Daemon serves the tool call and the owner's live socket on loopback.
type Daemon struct {
	session     *Session
	token       string
	launchToken string
	hub         liveHub
}

type liveHub struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	ws     *wsConn
}

func (h *liveHub) claim(parent context.Context) context.Context {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cancel != nil {
		h.cancel()
	}
	ctx, cancel := context.WithCancel(parent)
	h.cancel = cancel
	return ctx
}

// Serve listens until ctx is cancelled. It does not log frames or tool text.
func Serve(ctx context.Context, ln net.Listener, s *Session) error {
	return ServeWithToken(ctx, ln, s, "")
}

// ServeWithToken listens until ctx is cancelled and enforces mutual HMAC
// authentication with token on every endpoint when token is non-empty.
func ServeWithToken(ctx context.Context, ln net.Listener, s *Session, token string) error {
	launchToken := ""
	if token != "" {
		if tok, err := NewToken(); err == nil {
			launchToken = tok
			s.SetLaunchToken(tok)
		}
	}
	d := &Daemon{session: s, token: token, launchToken: launchToken}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", d.requireAuth(d.health))
	mux.HandleFunc("POST /call", d.requireAuth(d.call))
	mux.HandleFunc("POST /held", d.requireAuth(d.held))
	mux.HandleFunc("POST /launch", d.launch)
	mux.HandleFunc("GET /live", d.requireAuth(d.live))
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (d *Daemon) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.token != "" {
			nonce, ok := VerifyClientAuth(r, d.token)
			if !ok {
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set(HeaderServerAuth, SignAuth(d.token, "server", r.Method, r.URL.Path, nonce))
		}
		next(w, r)
	}
}

func (d *Daemon) health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "ok\n")
}

func (d *Daemon) call(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	var body struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"text": CouldNot, "error": true})
		return
	}
	if body.Name == ToolVisionSnapshot {
		_ = json.NewEncoder(w).Encode(d.session.CallVision(r.Context()))
		return
	}
	text, isErr := d.session.Call(r.Context(), body.Name, body.Arguments)
	_ = json.NewEncoder(w).Encode(map[string]any{"text": text, "error": isErr})
}

func (d *Daemon) launch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if d.token != "" {
		if nonce, ok := VerifyClientAuth(r, d.token); ok {
			w.Header().Set(HeaderServerAuth, SignAuth(d.token, "server", r.Method, r.URL.Path, nonce))
		} else {
			got := strings.TrimSpace(r.Header.Get(HeaderLaunchToken))
			if d.launchToken == "" || got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(d.launchToken)) != 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
	}
	if r.URL.Query().Get("name") != "browser" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	d.session.ShowBrowser()
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func (d *Daemon) held(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Held bool `json:"held"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256)).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	d.session.SetHeld(body.Held)
	d.hub.mu.Lock()
	ws := d.hub.ws
	d.hub.mu.Unlock()
	if ws != nil {
		d.writeStatus(ws)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func (d *Daemon) live(w http.ResponseWriter, r *http.Request) {
	ws, err := acceptWS(w, r)
	if err != nil {
		return
	}
	parentCtx := d.hub.claim(r.Context())
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()
	d.hub.mu.Lock()
	d.hub.ws = ws
	d.hub.mu.Unlock()
	defer func() {
		d.hub.mu.Lock()
		if d.hub.ws == ws {
			d.hub.ws = nil
		}
		d.hub.mu.Unlock()
		ws.Close()
	}()
	go func() {
		<-ctx.Done()
		_ = ws.Close()
	}()
	d.writeStatus(ws)
	if os.Getenv("CASTBOT_DESKTOP_ON_VIEW") == "1" {
		go d.openForView(ctx, ws)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(400 * time.Millisecond)
		defer tick.Stop()
		misses := 0
		var lastSum [32]byte
		haveLast := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				buf, ok := d.session.Frame(ctx)
				if !ok {
					haveLast = false
					misses++
					if misses >= 8 {
						misses = 0
						d.session.Close()
						d.writeStatus(ws)
						go d.openForView(ctx, ws)
					}
					continue
				}
				misses = 0
				sum := sha256.Sum256(buf)
				if haveLast && sum == lastSum {
					continue
				}
				if err := ws.WriteBinary(buf); err != nil {
					return
				}
				lastSum = sum
				haveLast = true
			}
		}
	}()
	for {
		op, payload, err := ws.Read()
		if err != nil {
			break
		}
		if op != 1 {
			continue
		}
		var msg struct {
			T    string `json:"t"`
			X    int    `json:"x"`
			Y    int    `json:"y"`
			Key  string `json:"key"`
			Down bool   `json:"down"`
		}
		if json.Unmarshal(payload, &msg) != nil {
			continue
		}
		switch msg.T {
		case "take":
			d.session.SetHeld(true)
			d.writeStatus(ws)
		case "release":
			d.session.SetHeld(false)
			d.writeStatus(ws)
		case "move", "down", "up":
			d.session.Pointer(ctx, msg.T, msg.X, msg.Y)
		case "key":
			d.session.Press(ctx, msg.Key, msg.Down)
		}
	}
	cancel()
	<-done
}

func (d *Daemon) openForView(parent context.Context, ws *wsConn) {
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	_, _ = d.session.Call(ctx, ToolOpen, nil)
	if parent.Err() == nil {
		d.writeStatus(ws)
	}
}

func (d *Daemon) writeStatus(ws *wsConn) {
	open, held := d.session.Status()
	msg := map[string]any{"t": "status", "open": open, "held": held}
	if !open {
		note := d.session.Why()
		if note == "" {
			note = d.session.OpeningNote()
		}
		msg["note"] = note
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	_ = ws.WriteText(raw)
}

// Ping reports whether a session is already listening.
func Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+Addr()+"/health", nil)
	if err != nil {
		return err
	}
	res, err := loopClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64))
	if res.StatusCode != http.StatusOK {
		return errors.New("down")
	}
	return nil
}

// Ensure starts the session process when this binary is the guest.
// desktop_open runs inside castbot-mcp, which is the same binary, so that
// name may launch it. The child is always castbot-guest desktop, because
// castbot-mcp desktop is the tool server and would not open the browser.
// A test binary does not spawn a browser.
func Ensure(ctx context.Context) error {
	if Ping(ctx) == nil {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return errNotInstalled
	}
	path, argv, err := desktopCommand(os.Args[0], exe)
	if err != nil {
		return errNotInstalled
	}
	cmd := exec.Command(path, argv[1:]...)
	cmd.Args = argv
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return errNotInstalled
	}
	_ = cmd.Process.Release()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if Ping(ctx) == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errNotInstalled
}

// desktopCommand is the process that owns the browser. castbot-mcp is
// accepted because the tool server is a link to the guest binary.
func desktopCommand(argv0, exe string) (string, []string, error) {
	switch filepath.Base(argv0) {
	case "castbot-guest", "castbot-desktop", "castbot-mcp":
	default:
		return "", nil, errNotInstalled
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	if exe == "" {
		return "", nil, errNotInstalled
	}
	return exe, []string{"castbot-guest", "desktop"}, nil
}

// Main is the detached session. A second start exits when one is already up.
func Main() error {
	token := strings.TrimSpace(os.Getenv("CASTBOT_DESKTOP_TOKEN"))
	// Remove the desktop IPC token immediately so Chromium, Xfce, and terminal
	// children never inherit it.
	_ = os.Unsetenv("CASTBOT_DESKTOP_TOKEN")
	if token == "" && Ping(context.Background()) == nil {
		return nil
	}
	ln, err := net.Listen("tcp", Addr())
	if err != nil {
		if token == "" && Ping(context.Background()) == nil {
			return nil
		}
		return err
	}
	return ServeWithToken(context.Background(), ln, NewSession(), token)
}
