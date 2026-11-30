package web

import (
	"strings"
	"testing"
)

func TestGroupFoldedApprovalsMergesRuns(t *testing.T) {
	card := func(id, fold string) msgView {
		return msgView{
			HasCard: true,
			Card:    cardView{ID: id, Fold: fold, Tool: "bash", Approved: fold == "Approved"},
		}
	}
	plain := msgView{ID: "m1", Author: "user", Body: "hi"}
	in := []msgView{
		card("a1", "Approved"),
		card("a2", "Approved"),
		plain,
		card("a3", "Denied"),
		card("a4", "Approved"),
		card("a5", "Approved"),
		card("a6", "Approved"),
		card("a7", "Approved"),
	}
	out := groupFoldedApprovals(in)
	if len(out) != 3 {
		t.Fatalf("got %d views, want 3", len(out))
	}
	if !out[0].HasCardGroup || len(out[0].CardGroup) != 2 {
		t.Fatalf("first group %+v", out[0])
	}
	if !out[1].HasCard && out[1].Body != "hi" {
		t.Fatalf("plain message %+v", out[1])
	}
	if !out[2].HasCardGroup || len(out[2].CardGroup) != 5 {
		t.Fatalf("second group %+v", out[2])
	}
}

func TestGroupFoldedApprovalsSpansAgentGaps(t *testing.T) {
	card := func(id string) msgView {
		return msgView{HasCard: true, Card: cardView{ID: id, Fold: "Approved", Tool: "bash", Approved: true}}
	}
	in := []msgView{
		card("a1"),
		{Author: "agent", Body: "PASS"},
		card("a2"),
		{Author: "agent", Body: "PASS"},
		card("a3"),
	}
	out := groupFoldedApprovals(in)
	if len(out) != 1 || !out[0].HasCardGroup || len(out[0].CardGroup) != 3 {
		t.Fatalf("group %+v", out)
	}
}

func TestGroupFoldedApprovalsKeepsTrailingAgentLine(t *testing.T) {
	card := msgView{HasCard: true, Card: cardView{ID: "a1", Fold: "Expired", Tool: "bash"}}
	denial := msgView{Author: "agent", Body: "Error: Permission denied for bash."}
	out := groupFoldedApprovals([]msgView{card, denial})
	if len(out) != 2 || !out[0].HasCard || out[0].Card.ID != "a1" || out[1].Body != denial.Body {
		t.Fatalf("out %+v", out)
	}
}

func TestGroupFoldedApprovalsSkipsPendingAndSecrets(t *testing.T) {
	pending := msgView{HasCard: true, Card: cardView{ID: "p1", Tool: "bash", Pending: true}}
	secret := msgView{HasCard: true, Card: cardView{ID: "s1", Tool: "secret", Secret: true, Fold: "Closed"}}
	settled := msgView{HasCard: true, Card: cardView{ID: "a1", Fold: "Approved"}}
	out := groupFoldedApprovals([]msgView{pending, secret, settled})
	if len(out) != 3 {
		t.Fatalf("got %d views, want 3", len(out))
	}
	if out[2].HasCardGroup {
		t.Fatal("single settled card should not group")
	}
	pair := groupFoldedApprovals([]msgView{settled, settled})
	if len(pair) != 1 || !pair[0].HasCardGroup || len(pair[0].CardGroup) != 2 {
		t.Fatalf("pair should group: %+v", pair)
	}
}

func TestApprovalStackTemplate(t *testing.T) {
	msg := msgView{
		HasCardGroup: true,
		CardGroup: []cardView{
			{ID: "a1", Tool: "bash", Fold: "Approved", Approved: true, When: "3:42 PM", Line: "Approved by you"},
			{ID: "a2", Tool: "list_repos", Fold: "Approved", Approved: true, When: "3:43 PM", Line: "Approved by you"},
		},
	}
	body, err := execTemplate("messages", page{Messages: []msgView{msg}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `class="appr appr-stack settled"`) || !strings.Contains(body, ">2 approvals<") {
		t.Fatalf("stack summary missing: %s", body)
	}
	if !strings.Contains(body, `id="appr-stack-a1"`) {
		t.Fatalf("stack id missing: %s", body)
	}
	if strings.Count(body, "appr-fold") != 2 {
		t.Fatalf("expected two folded cards, got %s", body)
	}
}
