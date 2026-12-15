package castlet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/scott/castbot/internal/desksock"
	"github.com/scott/castbot/internal/desktop"
	"github.com/scott/castbot/internal/desktoptool"
)

// desktopClient stays off HTTP_PROXY so the lock cannot leave the machine.
var desktopClient = &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 30 * time.Second}

// desktopAddr is the loopback session. Any other address is ignored.
func desktopAddr() string {
	raw := strings.TrimSpace(os.Getenv("CASTBOT_DESKTOP_ADDR"))
	host, port, err := net.SplitHostPort(raw)
	if err != nil || host != "127.0.0.1" {
		return "127.0.0.1:8091"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "127.0.0.1:8091"
	}
	return "127.0.0.1:" + strconv.Itoa(n)
}

func (s *Supervisor) currentDesktopAddr() string {
	s.mu.Lock()
	addr := s.desktopAddr
	s.mu.Unlock()
	if addr != "" {
		return addr
	}
	return desktopAddr()
}

func (s *Supervisor) desktopLive(w http.ResponseWriter, r *http.Request) {
	if !desksock.UpgradeRequested(r) {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if _, ok := w.(http.Hijacker); !ok {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	addr, err := s.ensureDesktop(r.Context(), true)
	if err != nil {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	hdr := http.Header{}
	nonce, err := desktop.ApplyClientAuth(hdr, s.desktopToken, http.MethodGet, "/live")
	if err != nil {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	guest, err := desksock.DialCheck(r.Context(), "http://"+addr+"/live", hdr, func(resp http.Header) error {
		if !desktop.VerifyServerAuth(resp, s.desktopToken, http.MethodGet, "/live", nonce) {
			return errors.New("unauthenticated desktop peer")
		}
		return nil
	})
	if err != nil {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	browser, err := desksock.Hijack(w, r)
	if err != nil {
		guest.Close()
		return
	}
	desksock.Splice(browser, guest)
}

func (s *Supervisor) desktopHeld(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Held bool `json:"held"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256)).Decode(&body); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	raw := []byte(`{"held":false}`)
	if body.Held {
		raw = []byte(`{"held":true}`)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	addr := s.currentDesktopAddr()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/held", bytes.NewReader(raw))
	if err != nil {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	nonce, err := desktop.ApplyClientAuth(req.Header, s.desktopToken, http.MethodPost, "/held")
	if err != nil {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	res, err := desktopClient.Do(req)
	if err != nil {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1024))
	if res.StatusCode != http.StatusOK || !desktop.VerifyServerAuth(res.Header, s.desktopToken, http.MethodPost, "/held", nonce) {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

// egressDesktopCall proxies desktop MCP tool calls from castbot-mcp through
// castlet using mutual HMAC authentication, so agent processes never need
// direct access to castbot-desktop.
func (s *Supervisor) egressDesktopCall(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	var body struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil || !desktoptool.Known(body.Name) {
		_ = json.NewEncoder(w).Encode(map[string]any{"text": desktop.CouldNot, "error": true})
		return
	}
	var addr string
	var err error
	if body.Name == desktoptool.ToolOpen {
		if desktop.MemoryMiB() < desktop.MinBrowserMemoryMiB {
			_ = json.NewEncoder(w).Encode(map[string]any{"text": desktop.TooSmall, "error": true})
			return
		}
		addr, err = s.ensureDesktop(r.Context(), false)
		if err != nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"text": desktop.NotInstalled, "error": true})
			return
		}
	} else {
		addr = s.currentDesktopAddr()
		if !s.desktopUp(r.Context(), addr) {
			_ = json.NewEncoder(w).Encode(map[string]any{"text": desktop.NotOpen, "error": true})
			return
		}
	}
	if body.Arguments == nil {
		body.Arguments = map[string]any{}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"text": desktop.CouldNot, "error": true})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/call", bytes.NewReader(payload))
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"text": desktop.NotOpen, "error": true})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	nonce, err := desktop.ApplyClientAuth(req.Header, s.desktopToken, http.MethodPost, "/call")
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"text": desktop.NotOpen, "error": true})
		return
	}
	res, err := desktopClient.Do(req)
	if err != nil {
		_ = json.NewEncoder(w).Encode(map[string]any{"text": desktop.NotOpen, "error": true})
		return
	}
	defer res.Body.Close()
	limit := int64(64 << 10)
	if body.Name == desktoptool.ToolVisionSnapshot {
		limit = desktop.VisionResponseCap
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil || res.StatusCode != http.StatusOK || !desktop.VerifyServerAuth(res.Header, s.desktopToken, http.MethodPost, "/call", nonce) {
		_ = json.NewEncoder(w).Encode(map[string]any{"text": desktop.NotOpen, "error": true})
		return
	}
	_, _ = w.Write(raw)
}

// desktopEnv builds a scrubbed environment for castbot-desktop.
// It never forwards castlet's full process environment or bootstrap token.
func desktopEnv(onView bool, addr, token string) []string {
	allow := []string{
		"PATH",
		"LANG",
		"LC_ALL",
		"TZ",
		"CASTBOT_CHROME",
		"CASTBOT_DESKTOP_PROFILE",
		"CASTLET_EGRESS_URL",
	}
	out := make([]string, 0, len(allow)+6)
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	if info, err := os.Stat("/app/.desktop"); err == nil && info.IsDir() {
		out = append(out,
			"HOME=/app/.desktop",
			"XDG_CACHE_HOME=/app/.desktop/.cache",
			"XDG_CONFIG_HOME=/app/.desktop/.config",
		)
	}
	if addr != "" {
		out = append(out, "CASTBOT_DESKTOP_ADDR="+addr)
	}
	if token != "" {
		out = append(out, "CASTBOT_DESKTOP_TOKEN="+token)
	}
	if onView {
		out = append(out, "CASTBOT_DESKTOP_ON_VIEW=1")
	}
	return out
}

// pickDesktopAddr returns preferred when it is free on loopback, or an unused
// ephemeral loopback port if an untrusted process is already bound there.
func pickDesktopAddr(preferred string) (string, error) {
	if ln, err := net.Listen("tcp", preferred); err == nil {
		_ = ln.Close()
		return preferred, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr, nil
}

// ensureDesktop starts the loopback session when the owner opens the screen
// or when the agent invokes desktop_open. When the privileged supervisor is
// present, castbot-desktop is launched under the isolated desktop account.
func (s *Supervisor) ensureDesktop(ctx context.Context, onView bool) (string, error) {
	s.desktopMu.Lock()
	defer s.desktopMu.Unlock()

	addr := s.currentDesktopAddr()
	if s.desktopUp(ctx, addr) {
		return addr, nil
	}
	addr, err := pickDesktopAddr(addr)
	if err != nil {
		return "", err
	}
	env := desktopEnv(onView, addr, s.desktopToken)
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil {
		if err := host.StartDesktop(env); err != nil {
			return "", err
		}
	} else {
		cmd := exec.Command("/usr/local/bin/castbot-desktop")
		cmd.Env = env
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return "", err
		}
		_ = cmd.Process.Release()
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if s.desktopUp(ctx, addr) {
			s.mu.Lock()
			s.desktopAddr = addr
			s.mu.Unlock()
			return addr, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return "", errors.New("down")
}

func (s *Supervisor) desktopUp(ctx context.Context, addr string) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/health", nil)
	if err != nil {
		return false
	}
	nonce, err := desktop.ApplyClientAuth(req.Header, s.desktopToken, http.MethodGet, "/health")
	if err != nil {
		return false
	}
	res, err := desktopClient.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64))
	res.Body.Close()
	return res.StatusCode == http.StatusOK && desktop.VerifyServerAuth(res.Header, s.desktopToken, http.MethodGet, "/health", nonce)
}
