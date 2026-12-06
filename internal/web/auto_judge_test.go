package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scott/castbot/internal/castcfg"
	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/runtime"
	"github.com/scott/castbot/internal/store"
)

const (
	judgeOwnerKey = "judge-owner-key"
	judgeOtherKey = "judge-other-key"
	judgeModel    = "openrouter/minimax/minimax-m2.5"
)

func TestAutoJudgeApprovesAmbiguousBash(t *testing.T) {
	h, ask, user, agent, ip := newAsk(t, map[string]any{"command": "python workspace-marker.py"}, nil)
	other, _ := h.account("judge-other-bash@example.com", "Bea", "correct-horse-2")
	addProviderKey(t, h, other.ID, "JUDGE_OTHER_KEY", judgeOtherKey)
	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.Shell, map[string]string{"bash": "auto"}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetAgentModel(context.Background(), user.ID, agent.ID, judgeModel); err != nil {
		t.Fatal(err)
	}
	addProviderKey(t, h, user.ID, "JUDGE_OWNER_KEY", judgeOwnerKey)
	hits := startJudge(t, h, judgeReply("low", "local script"))
	sendPrompt(t, h, agent, ip, "Run the helper")
	row := waitAutoDecision(t, h, user.ID, agent.ID)
	if row.Status != "approved" || row.Via != store.AutoVia {
		t.Fatalf("decision %#v", row)
	}
	if hits.Load() != 1 || len(ask.Calls()) != 1 || !ask.Calls()[0] {
		t.Fatalf("hits %d calls %#v", hits.Load(), ask.Calls())
	}
	page := h.poll(ip, "/agents/"+agent.ID, runtime.AskFinished)
	if strings.Contains(page, ">Approve<") || strings.Contains(page, "workspace-marker") || strings.Contains(page, judgeOwnerKey) {
		t.Fatal("card stayed visible")
	}
	assertJudgeAudit(t, h, user.ID, "approval.approved", "model low", "workspace-marker")
}

func TestAutoJudgeHighLeavesTheCard(t *testing.T) {
	h, ask, user, agent, ip := newAsk(t, map[string]any{"command": "python workspace-marker.py"}, nil)
	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.Shell, map[string]string{"bash": "auto"}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetAgentModel(context.Background(), user.ID, agent.ID, judgeModel); err != nil {
		t.Fatal(err)
	}
	addProviderKey(t, h, user.ID, "JUDGE_OWNER_KEY", judgeOwnerKey)
	hits := startJudge(t, h, judgeReply("high", "changes production"))
	before := h.srv.autoFinished.Load()
	sendPrompt(t, h, agent, ip, "Run the helper")
	waitAutoSettled(t, h, before)
	row := onePending(t, h, user.ID)
	if row.Status != "pending" || row.Via != "" || len(ask.Calls()) != 0 || hits.Load() != 1 {
		t.Fatalf("card %#v hits %d calls %#v", row, hits.Load(), ask.Calls())
	}
	assertJudgeAudit(t, h, user.ID, "approval.auto", "model high", "workspace-marker")
}

func TestAutoDoesNotJudgeAHighRiskCommand(t *testing.T) {
	h, ask, user, agent, ip := newAsk(t, map[string]any{"command": "rm -rf /tmp/demo"}, nil)
	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.Shell, map[string]string{"bash": "auto"}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetAgentModel(context.Background(), user.ID, agent.ID, judgeModel); err != nil {
		t.Fatal(err)
	}
	addProviderKey(t, h, user.ID, "JUDGE_OWNER_KEY", judgeOwnerKey)
	hits := startJudge(t, h, judgeReply("low", "local script"))
	before := h.srv.autoFinished.Load()
	sendPrompt(t, h, agent, ip, "Remove the demo folder")
	waitAutoSettled(t, h, before)
	row := onePending(t, h, user.ID)
	if row.Status != "pending" || len(ask.Calls()) != 0 || hits.Load() != 0 {
		t.Fatalf("card %#v hits %d", row, hits.Load())
	}
}

func TestAutoJudgeIgnoresAnotherUsersKey(t *testing.T) {
	h, ask, user, agent, ip := newAsk(t, map[string]any{"command": "python workspace-marker.py"}, nil)
	t.Setenv(castcfg.ProviderKeyEnv("openrouter"), "")
	other, _ := h.account("judge-only-other@example.com", "Bea", "correct-horse-2")
	addProviderKey(t, h, other.ID, "JUDGE_OTHER_KEY", judgeOtherKey)
	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.Shell, map[string]string{"bash": "auto"}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetAgentModel(context.Background(), user.ID, agent.ID, judgeModel); err != nil {
		t.Fatal(err)
	}
	hits := startJudge(t, h, judgeReply("low", "local script"))
	before := h.srv.autoFinished.Load()
	sendPrompt(t, h, agent, ip, "Run the helper")
	waitAutoSettled(t, h, before)
	row := onePending(t, h, user.ID)
	if row.Status != "pending" || row.Via != "" || len(ask.Calls()) != 0 || hits.Load() != 0 {
		t.Fatalf("card %#v hits %d", row, hits.Load())
	}
}

func TestAutoJudgeFailClosed(t *testing.T) {
	h, ask, user, agent, ip := newAsk(t, map[string]any{"command": "python workspace-marker.py"}, nil)
	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.Shell, map[string]string{"bash": "auto"}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetAgentModel(context.Background(), user.ID, agent.ID, judgeModel); err != nil {
		t.Fatal(err)
	}
	addProviderKey(t, h, user.ID, "JUDGE_OWNER_KEY", judgeOwnerKey)
	hits := startJudge(t, h, `{"choices":[{"message":{"content":"not json"}}]}`)
	before := h.srv.autoFinished.Load()
	sendPrompt(t, h, agent, ip, "Run the helper")
	waitAutoSettled(t, h, before)
	row := onePending(t, h, user.ID)
	if row.Status != "pending" || len(ask.Calls()) != 0 || hits.Load() != 1 {
		t.Fatalf("card %#v hits %d", row, hits.Load())
	}
}

func TestAutoJudgeForwardsAmbiguousInvoke(t *testing.T) {
	ip := "203.0.113.96:9"
	h := newHarness(t)
	user, secret := h.account("judge-do@example.com", "Ada", "correct-horse-1")
	h.login("judge-do@example.com", "correct-horse-1", secret, ip, false)
	agent := vaultAgent(t, h.st, user.ID, "Atlas")
	other, _ := h.account("judge-do-other@example.com", "Bea", "correct-horse-2")
	addProviderKey(t, h, other.ID, "JUDGE_OTHER_KEY", judgeOtherKey)
	if err := h.st.SetAgentModel(context.Background(), user.ID, agent.ID, judgeModel); err != nil {
		t.Fatal(err)
	}
	addProviderKey(t, h, user.ID, "JUDGE_OWNER_KEY", judgeOwnerKey)
	if _, err := h.st.SaveConnectionSecret(context.Background(), user.ID, connect.DigitalOcean, connectCanary); err != nil {
		t.Fatal(err)
	}
	if err := h.st.EnableConnection(context.Background(), user.ID, agent.ID, connect.DigitalOcean); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.DigitalOcean, map[string]string{"invoke_tool": "auto"}); err != nil {
		t.Fatal(err)
	}
	hits := startJudge(t, h, judgeReply("low", "safe change"))
	var dials int
	ts, dial := connectUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		dials++
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &msg)
		if msg.Method == "initialize" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "sess-judge")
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
	code, body := machinePost(t, h, ip, token, agent.ID, "/egress/mcp", doInvoke("apps/resize-marker"))
	if code != http.StatusOK || dials < 3 || hits.Load() != 1 || strings.Contains(body, connectCanary) || strings.Contains(body, judgeOwnerKey) {
		t.Fatalf("forward %d dials %d hits %d %s", code, dials, hits.Load(), body)
	}
	row := connectByAction(t, h, user.ID, agent.ID, "resize-marker")
	if row.Status != "consumed" || row.Via != store.AutoVia {
		t.Fatalf("card %#v", row)
	}
	assertJudgeAudit(t, h, user.ID, "connection.approved", "model low", "resize-marker")
}

type judgeHits struct {
	n atomic.Int32
}

func (h *judgeHits) Load() int { return int(h.n.Load()) }

func waitAutoSettled(t *testing.T, h *harness, before uint32) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for h.srv.autoFinished.Load() == before {
		if time.Now().After(deadline) {
			t.Fatal("auto hook did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func onePending(t *testing.T, h *harness, userID string) store.Approval {
	t.Helper()
	rows, err := h.st.ListPendingApprovals(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("%d pending", len(rows))
	}
	return rows[0]
}

func startJudge(t *testing.T, h *harness, reply string) *judgeHits {
	t.Helper()
	hits := &judgeHits{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.n.Add(1)
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+judgeOwnerKey {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if strings.Contains(string(body), judgeOwnerKey) || strings.Contains(string(body), judgeOtherKey) || strings.Contains(string(body), `"tools"`) {
			t.Errorf("request %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(ts.Close)
	h.srv.setModelUpstream(ts.URL + "/v1")
	return hits
}

func judgeReply(risk, reason string) string {
	inner, err := json.Marshal(map[string]string{"risk": risk, "reason": reason})
	if err != nil {
		return ""
	}
	raw, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": string(inner)}}},
	})
	if err != nil {
		return ""
	}
	return string(raw)
}

func assertJudgeAudit(t *testing.T, h *harness, userID, action, phrase, marker string) {
	t.Helper()
	audits, err := h.st.ListAudit(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, audit := range audits {
		if audit.Action != action || !strings.Contains(audit.Detail, `"via":"auto"`) {
			continue
		}
		if !strings.Contains(audit.Detail, phrase) {
			continue
		}
		found = true
		if strings.Contains(audit.Detail, marker) || strings.Contains(audit.Detail, judgeOwnerKey) || strings.Contains(audit.Detail, judgeOtherKey) {
			t.Fatalf("audit %#v", audit)
		}
	}
	if !found {
		t.Fatalf("missing %s", action)
	}
}
