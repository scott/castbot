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
)

// desktopClient stays off HTTP_PROXY so the lock cannot leave the machine.
var desktopClient = &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 5 * time.Second}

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

func (s *Supervisor) desktopLive(w http.ResponseWriter, r *http.Request) {
	if !desksock.UpgradeRequested(r) {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if _, ok := w.(http.Hijacker); !ok {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	if err := s.ensureDesktop(r.Context()); err != nil {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	guest, err := desksock.Dial(r.Context(), "http://"+desktopAddr()+"/live", nil)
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+desktopAddr()+"/held", bytes.NewReader(raw))
	if err != nil {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := desktopClient.Do(req)
	if err != nil {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1024))
	if res.StatusCode != http.StatusOK {
		http.Error(w, "The computer is not open.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

// desktopEnv builds a scrubbed environment for castbot-desktop.
// It never forwards castlet's full process environment or bootstrap token.
func desktopEnv(onView bool) []string {
	allow := []string{
		"PATH",
		"LANG",
		"LC_ALL",
		"TZ",
		"CASTBOT_DESKTOP_ADDR",
		"CASTBOT_CHROME",
		"CASTBOT_DESKTOP_PROFILE",
		"CASTLET_EGRESS_URL",
	}
	out := make([]string, 0, len(allow)+2)
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	if onView {
		out = append(out, "CASTBOT_DESKTOP_ON_VIEW=1")
	}
	return out
}

// ensureDesktop starts the loopback session when the owner opens the screen.
// When the privileged runtime supervisor is present, castbot-desktop is
// launched under the isolated desktop account rather than castlet's account.
func (s *Supervisor) ensureDesktop(ctx context.Context) error {
	if desktopUp(ctx) {
		return nil
	}
	env := desktopEnv(true)
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil {
		if err := host.StartDesktop(env); err != nil {
			return err
		}
	} else {
		cmd := exec.Command("/usr/local/bin/castbot-desktop")
		cmd.Env = env
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if desktopUp(ctx) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.New("down")
}

func desktopUp(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+desktopAddr()+"/health", nil)
	if err != nil {
		return false
	}
	res, err := desktopClient.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64))
	return res.StatusCode == http.StatusOK
}
