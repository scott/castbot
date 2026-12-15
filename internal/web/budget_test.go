package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scott/castbot/internal/store"
)

func TestModelProxyHardSpendCapsEnforced(t *testing.T) {
	const key = "fixture-budget-key"
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		// gpt-4o: 100k input ($0.25) + 50k output ($0.50) = $0.75 (750,000 micro) per call.
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","usage":{"prompt_tokens":100000,"completion_tokens":50000}}`))
	}))
	t.Cleanup(up.Close)

	h := newHarness(t)
	now := time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time { return now })
	h.srv.setModelUpstream(up.URL + "/v1")
	t.Setenv("CASTBOT_PROVIDER_KEY_OPENAI_API", key)

	ctx := context.Background()
	owner, _ := h.account("ada-budget@example.com", "Ada", "correct-horse-1")
	sec, err := h.st.CreateSection(ctx, owner.ID, "Work")
	if err != nil {
		t.Fatal(err)
	}
	agentA, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready",
		Model: "openai-api/gpt-4o",
	})
	if err != nil {
		t.Fatal(err)
	}
	agentB, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "Nova", Title: "Helper", Status: "ready",
		Model: "openai-api/gpt-4o",
	})
	if err != nil {
		t.Fatal(err)
	}
	tokA := proxyGuestToken(t, h, owner.ID, agentA.ID)
	tokB := proxyGuestToken(t, h, owner.ID, agentB.ID)
	ip := "203.0.113.101:9"
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`

	// Set a $0.50 daily cap on agentA and a $1.25 monthly cap on the account.
	if err := h.st.SetSpendCap(ctx, owner.ID, store.CapScopeAgent, agentA.ID, store.CapWindowDaily, 500_000); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetSpendCap(ctx, owner.ID, store.CapScopeAccount, "", store.CapWindowMonthly, 1_250_000); err != nil {
		t.Fatal(err)
	}

	// First call on agentA succeeds ($0.75 spent -> exceeds $0.50 daily agent cap).
	code, _, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agentA.ID+"/model/v1/chat/completions", body, ip, map[string]string{
		"Authorization": "Bearer " + tokA, "Content-Type": "application/json",
	})
	if code != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("first agentA call got %d hits=%d", code, hits.Load())
	}

	// Second call on agentA is blocked BEFORE dialing upstream with 429 budget_exceeded.
	code, respBody, _ := h.do(http.MethodPost, "/api/castlet/agents/"+agentA.ID+"/model/v1/chat/completions", body, ip, map[string]string{
		"Authorization": "Bearer " + tokA, "Content-Type": "application/json",
	})
	if code != http.StatusTooManyRequests || hits.Load() != 1 {
		t.Fatalf("second agentA call got %d hits=%d body=%s", code, hits.Load(), respBody)
	}
	var errDoc struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(respBody), &errDoc); err != nil || errDoc.Error.Type != "budget_exceeded" || !strings.Contains(errDoc.Error.Message, "Daily spend cap reached for this agent") {
		t.Fatalf("unexpected budget error payload: %s", respBody)
	}

	// Verify model.budget_exceeded audit row was recorded without leaking secrets.
	auditRows, err := h.st.ListAudit(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, row := range auditRows {
		if row.Action == "model.budget_exceeded" && !strings.Contains(row.Detail, key) {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatalf("missing model.budget_exceeded audit row: %+v", auditRows)
	}

	// Sibling agentB is still under the $1.25 account cap ($0.75 < $1.25), so its first call succeeds.
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agentB.ID+"/model/v1/chat/completions", body, ip, map[string]string{
		"Authorization": "Bearer " + tokB, "Content-Type": "application/json",
	})
	if code != http.StatusOK || hits.Load() != 2 {
		t.Fatalf("first agentB call got %d hits=%d", code, hits.Load())
	}

	// Now account spend is $1.50 >= $1.25 monthly cap, so agentB is blocked too.
	code, respBody, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agentB.ID+"/model/v1/chat/completions", body, ip, map[string]string{
		"Authorization": "Bearer " + tokB, "Content-Type": "application/json",
	})
	if code != http.StatusTooManyRequests || hits.Load() != 2 || !strings.Contains(respBody, "Monthly spend cap reached for this account") {
		t.Fatalf("second agentB call got %d hits=%d body=%s", code, hits.Load(), respBody)
	}

	// Clearing the account cap unblocks agentB immediately.
	if err := h.st.SetSpendCap(ctx, owner.ID, store.CapScopeAccount, "", store.CapWindowMonthly, 0); err != nil {
		t.Fatal(err)
	}
	code, _, _ = h.do(http.MethodPost, "/api/castlet/agents/"+agentB.ID+"/model/v1/chat/completions", body, ip, map[string]string{
		"Authorization": "Bearer " + tokB, "Content-Type": "application/json",
	})
	if code != http.StatusOK || hits.Load() != 3 {
		t.Fatalf("unblocked agentB call got %d hits=%d", code, hits.Load())
	}
}

func TestBudgetHTTPHandlersAndAuthorization(t *testing.T) {
	h := newHarness(t)
	now := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
	h.st.SetNow(func() time.Time { return now })
	ctx := context.Background()
	ip := "203.0.113.102:9"

	owner, ownerSecret := h.account("ada-budget-ui@example.com", "Ada", "correct-horse-1")
	_, otherSecret := h.account("bea-budget-ui@example.com", "Bea", "correct-horse-1")
	sec, err := h.st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := h.st.CreateAgent(ctx, owner.ID, store.AgentInput{
		SectionID: sec.ID, Name: "BudgetBot", Title: "Helper", Status: "ready",
		Model: "openai-api/gpt-4o",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.RecordModelUsage(ctx, owner.ID, store.ModelUsageInput{
		AgentID: agent.ID, Provider: "openai-api", Model: "openai-api/gpt-4o",
		InputTokens: 400_000, OutputTokens: 100_000, CostMicro: 2_000_000, Status: 200,
	}); err != nil {
		t.Fatal(err)
	}

	// Owner sets account and agent caps via HTTP.
	h.login("ada-budget-ui@example.com", "correct-horse-1", ownerSecret, ip, false)
	code, body, _ := h.do(http.MethodPost, "/settings/budget", h.form(url.Values{
		"daily_cap":   {"5.00"},
		"monthly_cap": {"25"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(body, "Account spend caps saved.") || !strings.Contains(body, `value="5.00"`) || !strings.Contains(body, `value="25.00"`) {
		t.Fatalf("save account caps: %d %s", code, body)
	}

	code, body, _ = h.do(http.MethodPost, "/settings/budget/agent", h.form(url.Values{
		"agent_id":    {agent.ID},
		"daily_cap":   {"1.50"},
		"monthly_cap": {"10.00"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusOK || !strings.Contains(body, "Agent spend caps saved.") || !strings.Contains(body, "Daily cap $1.50") || !strings.Contains(body, "Cap reached") {
		t.Fatalf("save agent caps: %d %s", code, body)
	}

	// Agent panel shows token usage and cap reached state.
	code, panelBody, _ := h.do(http.MethodGet, "/agents/"+agent.ID+"?panel=agent", "", ip, nil)
	if code != http.StatusOK || !strings.Contains(panelBody, "500,000 tokens") || !strings.Contains(panelBody, "$2.00 est. this month") || !strings.Contains(panelBody, "Cap reached") {
		t.Fatalf("agent panel missing budget summary: %d %s", code, panelBody)
	}

	// Invalid dollar input returns 400 and does not clear saved caps.
	code, badBody, _ := h.do(http.MethodPost, "/settings/budget", h.form(url.Values{
		"daily_cap": {"-3.00"},
	}), ip, map[string]string{"HX-Request": "true"})
	if code != http.StatusBadRequest || !strings.Contains(badBody, "Enter a dollar amount") {
		t.Fatalf("invalid cap got %d %s", code, badBody)
	}

	// Other user cannot view owner's usage/caps or modify/clear owner's agent cap.
	h.jar = map[string]*http.Cookie{}
	h.login("bea-budget-ui@example.com", "correct-horse-1", otherSecret, ip, false)
	code, otherSettings, _ := h.do(http.MethodGet, "/settings", "", ip, nil)
	if code != http.StatusOK || strings.Contains(otherSettings, "BudgetBot") || strings.Contains(otherSettings, "500,000 tokens") {
		t.Fatalf("other user saw owner usage: %d", code)
	}
	code, _, _ = h.send(http.MethodPost, "/settings/budget/agent", ip, map[string][]string{
		"agent_id":  {agent.ID},
		"daily_cap": {"99.00"},
	}, nil)
	if code != http.StatusNotFound {
		t.Fatalf("other user set cap on owner agent got %d, want 404", code)
	}
	code, _, _ = h.send(http.MethodPost, "/settings/budget/agent", ip, map[string][]string{
		"agent_id": {agent.ID},
		"clear":    {"1"},
	}, nil)
	if code != http.StatusNotFound {
		t.Fatalf("other user cleared cap on owner agent got %d, want 404", code)
	}

	// Owner's caps remain intact.
	caps, err := h.st.AgentSpendCaps(ctx, owner.ID, agent.ID)
	if err != nil || len(caps) != 4 {
		t.Fatalf("owner caps altered by other user: %+v err=%v", caps, err)
	}
}

func TestParseUSDOptional(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"", 0, true},
		{"   ", 0, true},
		{"5", 5_000_000, true},
		{"$5.5", 5_500_000, true},
		{"12.34", 12_340_000, true},
		{"0.01", 10_000, true},
		{"0", 0, false},
		{"0.00", 0, false},
		{"-1", 0, false},
		{"1.234", 0, false},
		{"abc", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseUSDOptional(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("parseUSDOptional(%q) = (%d, %v), want (%d, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
