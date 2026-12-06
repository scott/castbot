package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/connect"
	"github.com/scott/castbot/internal/runtime"
	"github.com/scott/castbot/internal/store"
)

func TestAutoApprovesReadOnlyBash(t *testing.T) {
	h, ask, user, agent, ip := newAsk(t, map[string]any{"command": "ls workspace-marker"}, nil)
	other, _ := h.account("auto-other@example.com", "Bea", "correct-horse-2")
	if err := h.st.SaveConnectionLevels(context.Background(), other.ID, connect.Shell, map[string]string{"bash": "deny"}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.Shell, map[string]string{"bash": "auto"}); err != nil {
		t.Fatal(err)
	}
	sendPrompt(t, h, agent, ip, "List the workspace")
	row := waitAutoDecision(t, h, user.ID, agent.ID)
	if row.Status != "approved" || row.Via != store.AutoVia {
		t.Fatalf("decision %#v", row)
	}
	calls := ask.Calls()
	if len(calls) != 1 || !calls[0] {
		t.Fatalf("calls %#v", calls)
	}
	pending, err := h.st.ListPendingApprovals(context.Background(), user.ID)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending %#v %v", pending, err)
	}
	page := h.poll(ip, "/agents/"+agent.ID, runtime.AskFinished)
	if strings.Contains(page, ">Approve<") || strings.Contains(page, "workspace-marker") {
		t.Fatalf("card stayed visible")
	}
	audits, err := h.st.ListAudit(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, audit := range audits {
		if audit.Action != "approval.approved" {
			continue
		}
		found = true
		if !strings.Contains(audit.Detail, `"via":"auto"`) || strings.Contains(audit.Detail, "workspace-marker") || audit.ActorID != "auto" {
			t.Fatalf("audit %#v", audit)
		}
	}
	if !found {
		t.Fatal("missing auto audit")
	}
}

func TestAutoLeavesDestructiveBash(t *testing.T) {
	h, ask, user, _, ip := newAsk(t, map[string]any{"command": "rm -rf /tmp/demo"}, nil)
	if err := h.st.SaveConnectionLevels(context.Background(), user.ID, connect.Shell, map[string]string{"bash": "auto"}); err != nil {
		t.Fatal(err)
	}
	sendPrompt(t, h, h.newAgent(ip, "Birch"), ip, "Remove the demo folder")
	ap := waitPending(t, h, user.ID)
	if ap.Status != "pending" || ap.Via != "" || ap.Tool != "bash" {
		t.Fatalf("card %#v", ap)
	}
	if len(ask.Calls()) != 0 {
		t.Fatalf("calls %#v", ask.Calls())
	}
}

func waitAutoDecision(t *testing.T, h *harness, userID, agentID string) store.Approval {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		rows, err := h.st.ListAgentApprovals(context.Background(), userID, agentID)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Status == "approved" && row.Via == store.AutoVia {
				return row
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no auto decision %#v", rows)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
