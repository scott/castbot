package castlet

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scott/castbot/internal/desksock"
	"github.com/scott/castbot/internal/desktop"
)

func TestDesktopSpliceAndHold(t *testing.T) {
	deskToken, err := desktop.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	sess := desktop.NewSession()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = desktop.ServeWithToken(ctx, ln, sess, deskToken) }()
	t.Setenv("CASTBOT_DESKTOP_ADDR", ln.Addr().String())

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(up.Close)
	sup, err := New(Config{Token: "agent-token", DesktopToken: deskToken, RuntimeURL: up.URL, AgentDir: t.TempDir(), AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(sup)
	t.Cleanup(srv.Close)

	plain, err := http.Get(srv.URL + "/castlet/desktop")
	if err != nil {
		t.Fatal(err)
	}
	plain.Body.Close()
	if plain.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing token %d", plain.StatusCode)
	}

	header := http.Header{}
	header.Set("X-Cast-Authorization", "Bearer agent-token")
	conn, err := desksock.Dial(context.Background(), srv.URL+"/castlet/desktop", header)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, int(hdr[1]&0x7f))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf, []byte(`"t":"status"`)) {
		t.Fatalf("frame %q", buf)
	}

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/castlet/desktop/held", strings.NewReader(`{"held":true,"url":"https://secret.example/hide"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Cast-Authorization", "Bearer agent-token")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !sess.Held() {
		t.Fatalf("hold %d %s held %v", res.StatusCode, body, sess.Held())
	}
	if strings.Contains(string(body), "secret.example") {
		t.Fatal("held response kept the address")
	}
}

func TestDesktopRejectsSpoofedLoopbackPeer(t *testing.T) {
	// Simulate an unprivileged process squatting on the desktop loopback port
	// without knowing castlet's per-boot desktopToken.
	var sawLive atomic.Bool
	rogue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			// Rogue answers 200 OK without a valid X-Castbot-Desktop-Server-Auth.
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok\n")
		case "/held":
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		case "/live":
			sawLive.Store(true)
			conn, err := desksock.Hijack(w, r)
			if err == nil {
				_ = conn.Close()
			}
		}
	}))
	t.Cleanup(rogue.Close)

	addr := strings.TrimPrefix(rogue.URL, "http://")
	t.Setenv("CASTBOT_DESKTOP_ADDR", addr)

	sup, err := New(Config{Token: "agent-token", RuntimeURL: "http://127.0.0.1:1", AgentDir: t.TempDir(), AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	if sup.desktopUp(context.Background(), addr) {
		t.Fatal("desktopUp accepted spoofed peer without valid server HMAC")
	}

	srv := httptest.NewServer(sup)
	t.Cleanup(srv.Close)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/castlet/desktop/held", strings.NewReader(`{"held":true}`))
	req.Header.Set("X-Cast-Authorization", "Bearer agent-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("desktopHeld accepted spoofed peer: %d", res.StatusCode)
	}

	// Even if a rogue server upgrades /live directly, DialCheck rejects missing server HMAC.
	hdr := http.Header{}
	nonce, err := desktop.ApplyClientAuth(hdr, sup.desktopToken, http.MethodGet, "/live")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := desksock.DialCheck(context.Background(), rogue.URL+"/live", hdr, func(resp http.Header) error {
		if !desktop.VerifyServerAuth(resp, sup.desktopToken, http.MethodGet, "/live", nonce) {
			return io.EOF
		}
		return nil
	})
	if err == nil {
		_ = conn.Close()
		t.Fatal("DialCheck accepted spoofed /live upgrade")
	}
	if !sawLive.Load() {
		t.Fatal("expected rogue /live to be hit during verification test")
	}
}

func TestDesktopEnvScrubsBootstrapAndSecrets(t *testing.T) {
	t.Setenv("CASTBOT_BOOTSTRAP_TOKEN", "demo-bootstrap-value")
	t.Setenv("OPENAI_API_KEY", "demo-openai-value")

	env := desktopEnv(true, "127.0.0.1:8091", "demo-desktop-token")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "CASTBOT_BOOTSTRAP_TOKEN") || strings.Contains(joined, "demo-bootstrap-value") {
		t.Fatal("desktopEnv leaked CASTBOT_BOOTSTRAP_TOKEN")
	}
	if strings.Contains(joined, "OPENAI_API_KEY") || strings.Contains(joined, "demo-openai-value") {
		t.Fatal("desktopEnv leaked secret env var")
	}
	if !strings.Contains(joined, "CASTBOT_DESKTOP_ON_VIEW=1") {
		t.Fatal("desktopEnv missing CASTBOT_DESKTOP_ON_VIEW=1")
	}
	if !strings.Contains(joined, "CASTBOT_DESKTOP_ADDR=127.0.0.1:8091") {
		t.Fatal("desktopEnv missing CASTBOT_DESKTOP_ADDR")
	}
	if !strings.Contains(joined, "CASTBOT_DESKTOP_TOKEN=demo-desktop-token") {
		t.Fatal("desktopEnv missing CASTBOT_DESKTOP_TOKEN")
	}
}
