package web

import (
	"bytes"
	"context"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
)

func TestDigitalOceanFailedRefreshDoesNotReachMCP(t *testing.T) {
	ip := "203.0.113.92:9"
	var mcpHits atomic.Int32
	var logs, std bytes.Buffer
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"doo_v1_access_0001"}`))
	}))
	defer tokenSrv.Close()
	_, dial := connectUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		mcpHits.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	entry, ok := connect.Lookup(connect.DigitalOcean)
	if !ok || entry.OAuth == nil {
		t.Fatal("spec")
	}
	savedURL := entry.OAuth.TokenURL
	entry.OAuth.TokenURL = tokenSrv.URL + "/token"
	t.Cleanup(func() { entry.OAuth.TokenURL = savedURL })

	h := newHarness(t)
	h.srv.SetLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	log.SetOutput(&std)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	h.srv.SetHost(nil, "", "https://castbot.example")
	h.srv.SetConnectDial(dial)
	t.Setenv("CASTBOT_OAUTH_DIGITALOCEAN_CLIENT_ID", "client-test-id")
	t.Setenv("CASTBOT_OAUTH_DIGITALOCEAN_CLIENT_SECRET", "client-test-secret")
	user, secret := h.account("ada-do@example.com", "Ada", "correct-horse-1")
	h.login("ada-do@example.com", "correct-horse-1", secret, ip, false)
	other, _ := h.account("bea-do@example.com", "Bea", "correct-horse-1")
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	packed, ok := connect.JoinOAuth("doo_v1_access_0001", "dor_v1_refresh_0002", time.Now().Add(20*time.Second), "")
	if !ok {
		t.Fatal("pack")
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, connect.DigitalOcean, packed); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.ConnectionValue(context.Background(), other.ID, connect.DigitalOcean); err == nil {
		t.Fatal("other user read the vault")
	}
	if err := h.st.EnableConnection(context.Background(), user.ID, agent.ID, connect.DigitalOcean); err != nil {
		t.Fatal(err)
	}
	machine := guestToken(t, h, agent)
	code, body := machinePost(t, h, ip, machine, agent.ID, "/egress/mcp", `{"server":"digitalocean","message":{"jsonrpc":"2.0","id":1,"method":"tools/list"}}`)
	if code != http.StatusOK || !strings.Contains(body, "This connection needs to be connected again.") || mcpHits.Load() != 0 {
		t.Fatalf("mcp %d hits %d", code, mcpHits.Load())
	}
	for _, secret := range []string{"doo_v1_access_0001", "dor_v1_refresh_0002", "client-test-secret", "oauth.v1"} {
		if strings.Contains(body, secret) || strings.Contains(logs.String(), secret) || strings.Contains(std.String(), secret) {
			t.Fatal("leaked")
		}
	}
}
