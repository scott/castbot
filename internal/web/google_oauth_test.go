package web

import (
	"bytes"
	"context"
	"log"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
)

func TestGoogleOAuthSettingsHidesThePasteFields(t *testing.T) {
	ip := "203.0.113.93:9"
	var logs bytes.Buffer
	h := newHarness(t)
	h.srv.SetLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	h.srv.SetHost(nil, "", "https://castbot.example")
	t.Setenv("CASTBOT_OAUTH_GOOGLE_CLIENT_ID", "client-test-id")
	t.Setenv("CASTBOT_OAUTH_GOOGLE_CLIENT_SECRET", "client-test-secret")
	user, secret := h.account("ada-google@example.com", "Ada", "correct-horse-1")
	h.login("ada-google@example.com", "correct-horse-1", secret, ip, false)

	code, page, _ := h.do(http.MethodGet, "/settings/connections/google", "", ip, nil)
	if code != 200 || !strings.Contains(page, `id="conn-oauth"`) || strings.Contains(page, `id="conn-token"`) || strings.Contains(page, `name="token"`) || strings.Contains(page, `name="extra"`) || strings.Contains(page, "App password") || strings.Contains(page, "Gmail address") || !strings.Contains(page, "Not connected</span>") {
		t.Fatalf("hidden %d", code)
	}

	const pasted = "pastedapppassword1"
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, connect.Google, pasted+"\tada@gmail.com"); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetConnectionSwitch(context.Background(), user.ID, connect.Google, true); err != nil {
		t.Fatal(err)
	}
	code, page, _ = h.do(http.MethodGet, "/settings/connections/google", "", ip, nil)
	if code != 200 || !strings.Contains(page, "Connected</span>") || strings.Contains(page, `id="conn-token"`) || strings.Contains(page, `name="token"`) || strings.Contains(page, `name="extra"`) || strings.Contains(page, "App password") || strings.Contains(page, "Gmail address") {
		t.Fatalf("saved %d", code)
	}
	for _, secret := range []string{pasted, "ada@gmail.com", "client-test-secret", "oauth.v1"} {
		if strings.Contains(page, secret) || strings.Contains(logs.String(), secret) {
			t.Fatal("leaked")
		}
	}
}

func TestGoogleOAuthMCPUsesTheAPI(t *testing.T) {
	ip := "203.0.113.94:9"
	const mine = "ya29.mine-token-0011"
	const other = "ya29.other-token-0012"
	const refresh = "1//refresh-0013"
	const pasted = "pastedapppassword2"
	var logs bytes.Buffer
	dials := connect.ServeGoogleAPIForTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+mine || strings.Contains(r.Header.Get("Authorization"), other) || strings.Contains(r.Header.Get("Authorization"), refresh) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/gmail/v1/users/me/messages" && r.URL.RawQuery != "" && !strings.Contains(r.URL.RawQuery, "format="):
			_, _ = w.Write([]byte(`{"messages":[{"id":"msg1"}]}`))
		case r.URL.Path == "/gmail/v1/users/me/messages/msg1":
			_, _ = w.Write([]byte(`{"payload":{"headers":[{"name":"From","value":"a@b.com"},{"name":"Subject","value":"` + mine + `"},{"name":"Date","value":"Mon, 1 Jan 2026 00:00:00 +0000"}]}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	h := newHarness(t)
	h.srv.SetLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	h.srv.SetHost(nil, "", "https://castbot.example")
	t.Setenv("CASTBOT_OAUTH_GOOGLE_CLIENT_ID", "client-test-id")
	t.Setenv("CASTBOT_OAUTH_GOOGLE_CLIENT_SECRET", "client-test-secret")
	user, secret := h.account("ada-gapi@example.com", "Ada", "correct-horse-1")
	h.login("ada-gapi@example.com", "correct-horse-1", secret, ip, false)
	otherUser, _ := h.account("bea-gapi@example.com", "Bea", "correct-horse-1")
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	packed, ok := connect.JoinOAuth(mine, refresh, time.Now().Add(time.Hour), "")
	if !ok {
		t.Fatal("pack")
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, connect.Google, packed); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.ConnectionValue(context.Background(), otherUser.ID, connect.Google); err == nil {
		t.Fatal("other user read the vault")
	}
	if err := h.st.EnableConnection(context.Background(), user.ID, agent.ID, connect.Google); err != nil {
		t.Fatal(err)
	}
	machine := guestToken(t, h, agent)
	beforeWrite := len(dials())
	code, body := machinePost(t, h, ip, machine, agent.ID, "/egress/mcp", `{"server":"google","message":{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"google_send","arguments":{"to":"bob@example.com","subject":"Hello","body":"See you"}}}}`)
	if code != http.StatusOK || !strings.Contains(body, "This action needs approval.") || len(dials()) != beforeWrite {
		t.Fatalf("write %d dials %d", code, len(dials()))
	}
	code, listBody := machinePost(t, h, ip, machine, agent.ID, "/egress/mcp", `{"server":"google","message":{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"google_list_messages","arguments":{"limit":"5"}}}}`)
	if code != http.StatusOK || !strings.Contains(listBody, "[redacted]") || !strings.Contains(listBody, "msg1") {
		t.Fatalf("list %d", code)
	}
	for _, secret := range []string{mine, other, refresh, "client-test-secret", "oauth.v1"} {
		if strings.Contains(listBody, secret) || strings.Contains(body, secret) {
			t.Fatal("leaked")
		}
	}
	hosts := dials()
	if len(hosts) == 0 {
		t.Fatal("no dial")
	}
	for _, host := range hosts {
		if host != "gmail.googleapis.com:443" {
			t.Fatal("dial")
		}
	}
	beforePaste := len(dials())
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, connect.Google, pasted+"\tada@gmail.com"); err != nil {
		t.Fatal(err)
	}
	code, body = machinePost(t, h, ip, machine, agent.ID, "/egress/mcp", `{"server":"google","message":{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"google_list_messages","arguments":{"limit":"5"}}}}`)
	if code != http.StatusOK {
		t.Fatalf("paste %d", code)
	}
	pastedHosts := dials()[beforePaste:]
	if len(pastedHosts) == 0 || pastedHosts[0] != "imap.gmail.com:993" {
		t.Fatal("paste dial")
	}
	for _, host := range pastedHosts {
		if strings.HasPrefix(host, "gmail.googleapis.com") || strings.HasPrefix(host, "smtp.gmail.com") {
			t.Fatal("paste api")
		}
	}
	for _, secret := range []string{mine, other, refresh, pasted, "client-test-secret", "oauth.v1", "ada@gmail.com"} {
		if strings.Contains(body, secret) || strings.Contains(logs.String(), secret) {
			t.Fatal("leaked")
		}
	}
}
