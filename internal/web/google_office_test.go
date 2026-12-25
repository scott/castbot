package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/store"
)

func TestGoogleOfficeCrossUserIsolationAndHashBoundApproval(t *testing.T) {
	const userAToken = "ya29.user-a-google-office-secret"
	const userBToken = "ya29.user-b-google-office-secret"

	var lastAuth string
	connect.ServeGoogleAPIForTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/drive/v3/files":
			if lastAuth == "Bearer "+userAToken {
				_, _ = w.Write([]byte(`{"files":[{"id":"file-a","name":"User A Budget","mimeType":"application/vnd.google-apps.document"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"files":[{"id":"file-b","name":"User B Notes","mimeType":"application/vnd.google-apps.document"}]}`))
		case r.URL.Path == "/v1/documents" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"documentId":"doc-a-new","title":"Approved Doc"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	h := newHarness(t)
	userA, _ := h.account("goffice-a@example.com", "Ada", "correct-horse-1")
	userB, _ := h.account("goffice-b@example.com", "Bea", "correct-horse-1")
	agentA := seedCaller(t, h, userA, "Atlas")
	agentB := seedCaller(t, h, userB, "Beacon")

	packedA, ok := connect.JoinOAuth(userAToken, "1//refresh-a", h.st.Now().Add(time.Hour), "ada@example.com")
	if !ok {
		t.Fatal("JoinOAuth A")
	}
	packedB, ok := connect.JoinOAuth(userBToken, "1//refresh-b", h.st.Now().Add(time.Hour), "bea@example.com")
	if !ok {
		t.Fatal("JoinOAuth B")
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), userA.ID, connect.Google, packedA); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.SaveConnectionSecret(context.Background(), userB.ID, connect.Google, packedB); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetConnectionSwitch(context.Background(), userA.ID, connect.Google, true); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetConnectionSwitch(context.Background(), userB.ID, connect.Google, true); err != nil {
		t.Fatal(err)
	}
	if err := h.st.EnableConnection(context.Background(), userA.ID, agentA.ID, connect.Google); err != nil {
		t.Fatal(err)
	}
	if err := h.st.EnableConnection(context.Background(), userB.ID, agentB.ID, connect.Google); err != nil {
		t.Fatal(err)
	}

	tokA := guestToken(t, h, agentA)
	tokB := guestToken(t, h, agentB)
	ip := "203.0.113.230:1"

	// User A sees only User A's Drive files; User B sees only User B's Drive files; tokens never leak.
	listReq := `{"server":"google","message":{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"google_drive_list","arguments":{}}}}`
	code, bodyA := machinePost(t, h, ip, tokA, agentA.ID, "/egress/mcp", listReq)
	if code != http.StatusOK || !strings.Contains(bodyA, "User A Budget") || strings.Contains(bodyA, "User B Notes") || strings.Contains(bodyA, userAToken) {
		t.Fatalf("user A drive list: %d %s", code, bodyA)
	}
	code, bodyB := machinePost(t, h, ip, tokB, agentB.ID, "/egress/mcp", listReq)
	if code != http.StatusOK || !strings.Contains(bodyB, "User B Notes") || strings.Contains(bodyB, "User A Budget") || strings.Contains(bodyB, userBToken) {
		t.Fatalf("user B drive list: %d %s", code, bodyB)
	}

	// User B cannot call User A's agent egress endpoint.
	code, crossBody := machinePost(t, h, ip, tokB, agentA.ID, "/egress/mcp", listReq)
	if code != http.StatusNotFound || strings.Contains(crossBody, "User A Budget") {
		t.Fatalf("cross-user agent egress = %d %s", code, crossBody)
	}

	// Hash-bound write approval: google_drive_create_doc requires approval card,
	// cannot be approved by User B, and approving for "Approved Doc" does not
	// authorize a tampered title.
	createCall := func(title string) string {
		raw, _ := json.Marshal(map[string]any{
			"server": connect.Google,
			"message": map[string]any{
				"jsonrpc": "2.0",
				"id":      2,
				"method":  "tools/call",
				"params": map[string]any{
					"name":      "google_drive_create_doc",
					"arguments": map[string]any{"title": title},
				},
			},
		})
		return string(raw)
	}
	code, cardResp := machinePost(t, h, ip, tokA, agentA.ID, "/egress/mcp", createCall("Approved Doc"))
	if code != http.StatusOK || !strings.Contains(cardResp, "approval") {
		t.Fatalf("expected approval required, got %d %s", code, cardResp)
	}
	apprID := waitConnectCardText(t, h, userA.ID, agentA.ID, "google_drive_create_doc")

	// User B gets 404 trying to approve User A's card.
	useSession(t, h, userB.ID, "203.0.113.231:1")
	code, _, _ = h.do(http.MethodPost, "/agents/"+agentA.ID+"/connect-approvals/"+apprID+"/approve", h.form(url.Values{}), "203.0.113.231:1", map[string]string{"HX-Request": "true"})
	if code != http.StatusNotFound {
		t.Fatalf("user B approve user A card = %d, want 404", code)
	}

	// User A approves the card.
	useSession(t, h, userA.ID, ip)
	code, _, _ = h.do(http.MethodPost, "/agents/"+agentA.ID+"/connect-approvals/"+apprID+"/approve", h.form(url.Values{}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK {
		t.Fatalf("user A approve = %d", code)
	}

	// Calling with a different title still requires a new approval (hash-bound).
	code, tamperedResp := machinePost(t, h, ip, tokA, agentA.ID, "/egress/mcp", createCall("Tampered Doc"))
	if code != http.StatusOK || !strings.Contains(tamperedResp, "approval") {
		t.Fatalf("tampered title bypassed hash-bound approval: %d %s", code, tamperedResp)
	}

	// Calling with the exact approved title succeeds.
	code, okResp := machinePost(t, h, ip, tokA, agentA.ID, "/egress/mcp", createCall("Approved Doc"))
	if code != http.StatusOK || !strings.Contains(okResp, "doc-a-new") || strings.Contains(okResp, userAToken) {
		t.Fatalf("approved create doc failed: %d %s", code, okResp)
	}
	_ = store.ErrNotFound
}
