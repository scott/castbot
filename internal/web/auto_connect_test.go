package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func TestAutoForwardsLowRiskConnectionWrite(t *testing.T) {
	ip := "203.0.113.93:9"
	h := newHarness(t)
	user, secret := h.account("auto-egress@example.com", "Ada", "correct-horse-1")
	h.login("auto-egress@example.com", "correct-horse-1", secret, ip, false)
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	other, _ := h.account("auto-egress-other@example.com", "Bea", "correct-horse-2")
	if err := h.st.SaveConnectionLevels(context.Background(), other.ID, connect.GitHub, map[string]string{"create_issue": "deny"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, connect.GitHub, connectCanary); err != nil {
		t.Fatal(err)
	}
	if err := h.st.EnableConnection(context.Background(), user.ID, agent.ID, connect.GitHub); err != nil {
		t.Fatal(err)
	}
	view := h.srv.presentConnect(user, store.ConnectApproval{
		ID: "card", AgentID: agent.ID, Status: "approved", Via: store.AutoVia,
		Connection: connect.GitHub, Method: "POST", Path: "/mcp", Action: "create_issue",
	}, "csrf")
	if !view.Grant || view.Line != store.AutoLine || !view.Approved {
		t.Fatalf("hidden card %#v", view)
	}
	var mu sync.Mutex
	var dials int
	ts, dial := connectUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		dials++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	defer ts.Close()
	h.srv.SetConnectDial(dial)
	token := guestToken(t, h, agent)
	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.GitHub, map[string]string{"create_issue": "auto"}); err != nil {
		t.Fatal(err)
	}
	marker := "quiet-issue-marker"
	code, body := machinePost(t, h, ip, token, agent.ID, "/egress/mcp", githubIssue(marker))
	mu.Lock()
	got := dials
	mu.Unlock()
	if code != http.StatusOK || got != 1 || strings.Contains(body, connectCanary) || strings.Contains(body, marker) {
		t.Fatalf("auto %d dials %d %s", code, got, body)
	}
	row := connectByAction(t, h, user.ID, agent.ID, marker)
	if row.Status != "consumed" || row.Via != store.AutoVia {
		t.Fatalf("card %#v", row)
	}
	pageCode, page, _ := h.do(http.MethodGet, "/agents/"+agent.ID, "", ip, nil)
	if pageCode != http.StatusOK || strings.Contains(page, ">Approve<") || strings.Contains(page, marker) {
		t.Fatal("card stayed visible")
	}
	assertAutoConnectAudit(t, h, user.ID, marker)
	otherAudits, err := h.st.ListAudit(context.Background(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, audit := range otherAudits {
		if strings.Contains(audit.Detail, store.AutoVia) || strings.Contains(audit.Detail, marker) {
			t.Fatalf("other audit %#v", audit)
		}
	}

	raw := `{"provider":"github","method":"POST","path":"/repos/octo/demo/issues","body_b64":"` + base64.StdEncoding.EncodeToString([]byte(`{"title":"raw-http-marker"}`)) + `"}`
	code, body = machinePost(t, h, ip, token, agent.ID, "/egress/http", raw)
	mu.Lock()
	got = dials
	mu.Unlock()
	if code != http.StatusForbidden || !strings.Contains(body, `"error":"approval_required"`) || got != 1 || strings.Contains(body, connectCanary) {
		t.Fatalf("raw http %d dials %d %s", code, got, body)
	}
	rawCard := connectByAction(t, h, user.ID, agent.ID, "raw-http-marker")
	if rawCard.Status != "pending" || rawCard.Via != "" {
		t.Fatalf("raw card %#v", rawCard)
	}

	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.GitHub, map[string]string{"create_issue": "always-allow"}); err != nil {
		t.Fatal(err)
	}
	code, body = machinePost(t, h, ip, token, agent.ID, "/egress/mcp", githubIssue("allow-issue-marker"))
	mu.Lock()
	got = dials
	mu.Unlock()
	if code != http.StatusOK || got != 2 || strings.Contains(body, connectCanary) {
		t.Fatalf("always allow %d dials %d %s", code, got, body)
	}
	for _, item := range connectRows(t, h, user.ID, agent.ID) {
		if strings.Contains(item.Action, "allow-issue-marker") {
			t.Fatalf("always allow opened a card %#v", item)
		}
	}

	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.GitHub, map[string]string{"create_issue": "deny"}); err != nil {
		t.Fatal(err)
	}
	code, body = machinePost(t, h, ip, token, agent.ID, "/egress/mcp", githubIssue("deny-issue-marker"))
	mu.Lock()
	got = dials
	mu.Unlock()
	if code != http.StatusOK || !mcpSentence(body, "The connection request was rejected.") || got != 2 || strings.Contains(body, connectCanary) {
		t.Fatalf("deny %d dials %d %s", code, got, body)
	}

	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.GitHub, map[string]string{"create_issue": "ask"}); err != nil {
		t.Fatal(err)
	}
	code, body = machinePost(t, h, ip, token, agent.ID, "/egress/mcp", githubIssue("ask-issue-marker"))
	mu.Lock()
	got = dials
	mu.Unlock()
	if code != http.StatusOK || !mcpSentence(body, "This action needs approval.") || got != 2 {
		t.Fatalf("ask %d dials %d %s", code, got, body)
	}
	askCard := connectByAction(t, h, user.ID, agent.ID, "ask-issue-marker")
	if askCard.Status != "pending" || askCard.Via != "" {
		t.Fatalf("ask card %#v", askCard)
	}
}

func TestAutoLeavesHighRiskInvokeTool(t *testing.T) {
	ip := "203.0.113.94:9"
	h := newHarness(t)
	user, secret := h.account("auto-do@example.com", "Ada", "correct-horse-1")
	h.login("auto-do@example.com", "correct-horse-1", secret, ip, false)
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	other, _ := h.account("auto-do-other@example.com", "Bea", "correct-horse-2")
	if err := h.st.SaveConnectionLevels(context.Background(), other.ID, connect.DigitalOcean, map[string]string{"invoke_tool": "always-allow"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, connect.DigitalOcean, connectCanary); err != nil {
		t.Fatal(err)
	}
	if err := h.st.EnableConnection(context.Background(), user.ID, agent.ID, connect.DigitalOcean); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.DigitalOcean, map[string]string{"invoke_tool": "auto"}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var dials int
	ts, dial := connectUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		dials++
		mu.Unlock()
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &msg)
		if msg.Method == "initialize" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "sess-auto")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
			return
		}
		if msg.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"` + connectCanary + `"}]}}`))
	})
	defer ts.Close()
	h.srv.SetConnectDial(dial)
	token := guestToken(t, h, agent)

	for _, name := range []string{"droplets/droplet-delete", "droplets/create"} {
		code, body := machinePost(t, h, ip, token, agent.ID, "/egress/mcp", doInvoke(name))
		mu.Lock()
		got := dials
		mu.Unlock()
		if code != http.StatusOK || !mcpSentence(body, "This action needs approval.") || got != 0 || strings.Contains(body, connectCanary) {
			t.Fatalf("%s %d dials %d %s", name, code, got, body)
		}
		row := connectByAction(t, h, user.ID, agent.ID, name)
		if row.Status != "pending" || row.Via != "" {
			t.Fatalf("%s card %#v", name, row)
		}
	}

	code, body := machinePost(t, h, ip, token, agent.ID, "/egress/mcp", doInvoke("droplets/droplet-list"))
	mu.Lock()
	got := dials
	mu.Unlock()
	if code != http.StatusOK || got < 3 || strings.Contains(body, connectCanary) || !strings.Contains(body, "[redacted]") {
		t.Fatalf("list %d dials %d %s", code, got, body)
	}
	row := connectByAction(t, h, user.ID, agent.ID, "droplet-list")
	if row.Status != "consumed" || row.Via != store.AutoVia {
		t.Fatalf("list card %#v", row)
	}
	assertAutoConnectAudit(t, h, user.ID, "droplet-list")
}

func TestAutoIgnoresAnotherUsersLevel(t *testing.T) {
	ip := "203.0.113.95:9"
	h := newHarness(t)
	user, secret := h.account("auto-authz@example.com", "Ada", "correct-horse-1")
	h.login("auto-authz@example.com", "correct-horse-1", secret, ip, false)
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	other, _ := h.account("auto-authz-other@example.com", "Bea", "correct-horse-2")
	if err := h.st.SaveConnectionLevels(context.Background(), other.ID, connect.DigitalOcean, map[string]string{"invoke_tool": "auto"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, connect.DigitalOcean, connectCanary); err != nil {
		t.Fatal(err)
	}
	if err := h.st.EnableConnection(context.Background(), user.ID, agent.ID, connect.DigitalOcean); err != nil {
		t.Fatal(err)
	}
	var dials int
	var mu sync.Mutex
	ts, dial := connectUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		dials++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	defer ts.Close()
	h.srv.SetConnectDial(dial)
	token := guestToken(t, h, agent)
	code, body := machinePost(t, h, ip, token, agent.ID, "/egress/mcp", doInvoke("droplets/droplet-list"))
	mu.Lock()
	got := dials
	mu.Unlock()
	if code != http.StatusOK || !mcpSentence(body, "This action needs approval.") || got != 0 || strings.Contains(body, connectCanary) {
		t.Fatalf("other auto %d dials %d %s", code, got, body)
	}
	row := connectByAction(t, h, user.ID, agent.ID, "droplet-list")
	if row.Status != "pending" || row.Via != "" {
		t.Fatalf("card %#v", row)
	}
}

func githubIssue(title string) string {
	return `{"server":"github","message":{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"create_issue","arguments":{"owner":"octo","repo":"demo","title":"` + title + `"}}}}`
}

func doInvoke(name string) string {
	return `{"server":"digitalocean","message":{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"invoke_tool","arguments":{"qualified_name":"` + name + `"}}}}`
}

func connectRows(t *testing.T, h *harness, userID, agentID string) []store.ConnectApproval {
	t.Helper()
	rows, err := h.st.ListConnectApprovals(context.Background(), userID, agentID, h.st.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func connectByAction(t *testing.T, h *harness, userID, agentID, text string) store.ConnectApproval {
	t.Helper()
	for _, row := range connectRows(t, h, userID, agentID) {
		if strings.Contains(row.Action, text) {
			return row
		}
	}
	t.Fatalf("missing card %s", text)
	return store.ConnectApproval{}
}

func assertAutoConnectAudit(t *testing.T, h *harness, userID, marker string) {
	t.Helper()
	audits, err := h.st.ListAudit(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, audit := range audits {
		if audit.Action != "connection.approved" || !strings.Contains(audit.Detail, `"via":"auto"`) {
			continue
		}
		found = true
		if strings.Contains(audit.Detail, marker) || strings.Contains(audit.Detail, connectCanary) || audit.ActorID != "connect" {
			t.Fatalf("audit %#v", audit)
		}
	}
	if !found {
		t.Fatal("missing auto audit")
	}
}
