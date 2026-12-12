package castlet

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/desksock"
	"github.com/scott/castbot/internal/desktop"
)

func TestDesktopSpliceAndHold(t *testing.T) {
	sess := desktop.NewSession()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = desktop.Serve(ctx, ln, sess) }()
	t.Setenv("CASTBOT_DESKTOP_ADDR", ln.Addr().String())

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(up.Close)
	sup, err := New(Config{Token: "agent-token", RuntimeURL: up.URL, AgentDir: t.TempDir(), AllowHTTP: true})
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

func TestDesktopEnvScrubsBootstrapAndSecrets(t *testing.T) {
	t.Setenv("CASTBOT_BOOTSTRAP_TOKEN", "demo-bootstrap-value")
	t.Setenv("OPENAI_API_KEY", "demo-openai-value")
	t.Setenv("CASTBOT_DESKTOP_ADDR", "127.0.0.1:8091")

	env := desktopEnv(true)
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
}
