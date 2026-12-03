package web

import (
	"strings"
	"testing"

	"github.com/scott/castbot/internal/store"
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

func TestWeaveDropsGrantCards(t *testing.T) {
	user := func(id, at string) msgView {
		return msgView{ID: id, Author: "user", Body: "hi", At: at}
	}
	card := func(id, at string, grant bool) cardView {
		line := "Approved by you"
		if grant {
			line = "Approved for this prompt"
		}
		return cardView{ID: id, Fold: "Approved", Approved: true, Tool: id, At: at, Grant: grant, Line: line}
	}
	msgs := []msgView{
		user("m1", "2026-11-10T18:00:00Z"),
		user("m2", "2026-11-10T18:00:05Z"),
	}
	cards := []cardView{
		card("real-a", "2026-11-10T18:00:01Z", false),
		card("grant-a", "2026-11-10T18:00:02Z", true),
		card("real-b", "2026-11-10T18:00:03Z", false),
		card("grant-b", "2026-11-10T18:00:06Z", true),
		card("real-c", "2026-11-10T18:00:07Z", false),
	}
	out := groupFoldedApprovals(weaveCards(msgs, cards, nil))
	if len(out) != 4 || !out[1].HasCardGroup || len(out[1].CardGroup) != 2 || !out[3].HasCard || out[3].Card.ID != "real-c" {
		t.Fatalf("views %+v", out)
	}
	body, err := execTemplate("messages", page{Messages: out})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "grant-a") || strings.Contains(body, "grant-b") || strings.Contains(body, "Approved for this prompt") {
		t.Fatalf("grant card leaked %s", body)
	}
	if !strings.Contains(body, ">2 approvals<") || strings.Contains(body, ">3 approvals<") {
		t.Fatalf("stack count %s", body)
	}
	if !strings.Contains(body, "real-a") || !strings.Contains(body, "real-c") {
		t.Fatalf("real cards missing %s", body)
	}
}

func TestGrantCardStaysInHistory(t *testing.T) {
	hidden, err := execTemplate("approvalCard", cardView{
		ID: "g1", Tool: "bash", Grant: true, Line: store.GrantLine, Fold: "Approved", Approved: true,
	})
	if err != nil || strings.TrimSpace(hidden) != "" {
		t.Fatalf("chat grant rendered %v", err)
	}
	hist, err := execTemplate("approvalCard", cardView{
		ID: "g1", Tool: "bash", Grant: true, Hist: true, Line: store.GrantLine, Fold: "Approved", Approved: true,
	})
	if err != nil || !strings.Contains(hist, store.GrantLine) || !strings.Contains(hist, `id="hist-appr-g1"`) {
		t.Fatal("history dropped the grant card")
	}
	plain, err := execTemplate("approvalCard", cardView{
		ID: "a1", Tool: "bash", Fold: "Approved", Approved: true, Line: "Approved by you",
	})
	if err != nil || !strings.Contains(plain, `id="appr-a1"`) || !strings.Contains(plain, "Approved by you") {
		t.Fatal("real card hidden")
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
