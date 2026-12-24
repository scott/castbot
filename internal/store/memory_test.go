package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSearchAgentMessagesFTS5AndIsolation(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	alice := makeUser(t, st, "alice-mem@example.test", "Alice")
	bob := makeUser(t, st, "bob-mem@example.test", "Bob")

	agentA := makeReadyAgent(t, st, alice, "OpsBot")
	agentB := makeReadyAgent(t, st, bob, "OtherBot")
	dmA, err := st.DMThread(ctx, alice.ID, agentA.ID)
	if err != nil {
		t.Fatalf("dmA: %v", err)
	}
	dmB, err := st.DMThread(ctx, bob.ID, agentB.ID)
	if err != nil {
		t.Fatalf("dmB: %v", err)
	}

	routineThread, err := st.CreateThread(ctx, alice.ID, "routine", agentA.ID, "Nightly check")
	if err != nil {
		t.Fatalf("create routine thread: %v", err)
	}
	msg1, err := st.CreateMessage(ctx, alice.ID, dmA.ID, "user", alice.ID, "Remember our quarterly deployment freeze starts every Friday.")
	if err != nil {
		t.Fatalf("create msg1: %v", err)
	}
	if _, err := st.CreateMessage(ctx, alice.ID, routineThread.ID, "agent", agentA.ID, "Verified quarterly deployment pipeline status."); err != nil {
		t.Fatalf("create msg2: %v", err)
	}
	if _, err := st.CreateMessage(ctx, bob.ID, dmB.ID, "user", bob.ID, "Bob's private quarterly deployment secret."); err != nil {
		t.Fatalf("create bob msg: %v", err)
	}

	// Cross-thread search for Alice finds both DM and routine messages, never Bob's.
	hits, err := st.SearchAgentMessages(ctx, alice.ID, agentA.ID, "quarterly deployment", 10)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("got %d hits, want 2: %+v", len(hits), hits)
	}
	for _, h := range hits {
		if strings.Contains(h.Snippet, "Bob") {
			t.Fatalf("cross-user leak: %+v", h)
		}
	}

	// Punctuation and FTS operators do not error.
	if _, err := st.SearchAgentMessages(ctx, alice.ID, agentA.ID, `quarterly-deployment "OR" NOT: *`, 10); err != nil {
		t.Fatalf("special char search failed: %v", err)
	}

	// Update trigger keeps FTS index in sync.
	if err := st.UpdateMessage(ctx, alice.ID, msg1.ID, "Updated message about backup rotation."); err != nil {
		t.Fatalf("update msg: %v", err)
	}
	hits, err = st.SearchAgentMessages(ctx, alice.ID, agentA.ID, "backup rotation", 10)
	if err != nil {
		t.Fatalf("search after update: %v", err)
	}
	if len(hits) != 1 || hits[0].MessageID != msg1.ID {
		t.Fatalf("expected updated message hit, got %+v", hits)
	}

	// Bob cannot search Alice's agent.
	bobHits, err := st.SearchAgentMessages(ctx, bob.ID, agentA.ID, "quarterly", 10)
	if err != nil {
		t.Fatalf("bob search: %v", err)
	}
	if len(bobHits) != 0 {
		t.Fatalf("bob saw %d hits from alice's agent", len(bobHits))
	}
}

func TestWorkspaceKnowledgeCRUDFTSAndAuthz(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	owner := makeUser(t, st, "owner-mem@ws1.test", "Owner")
	member := inviteMember(t, st, owner, "member-mem@ws1.test", "Member")
	outsider := makeUser(t, st, "outsider-mem@ws2.test", "Outsider")

	note, err := st.SaveWorkspaceKnowledge(ctx, owner.ID, "", "oncall-runbook", "On-Call Runbook", "Check Grafana latency and failover checklist.", "ops, runbook")
	if err != nil {
		t.Fatalf("save note: %v", err)
	}
	if note.Slug != "oncall-runbook" || note.Revision != 1 {
		t.Fatalf("unexpected note: %+v", note)
	}

	// Same-workspace member can list, read, and search.
	list, err := st.ListWorkspaceKnowledge(ctx, member.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("member list: %v (%d)", err, len(list))
	}
	hits, err := st.SearchWorkspaceKnowledge(ctx, member.ID, "failover checklist", 5)
	if err != nil || len(hits) != 1 || hits[0].Note.ID != note.ID {
		t.Fatalf("member search: %v %+v", err, hits)
	}

	// Member cannot edit or delete owner's note.
	if _, err := st.SaveWorkspaceKnowledge(ctx, member.ID, note.ID, note.Slug, "Hijacked", "bad", ""); !errors.Is(err, ErrKnowledgeForbidden) {
		t.Fatalf("expected ErrKnowledgeForbidden on member edit, got %v", err)
	}
	if err := st.DeleteWorkspaceKnowledge(ctx, member.ID, note.ID); !errors.Is(err, ErrKnowledgeForbidden) {
		t.Fatalf("expected ErrKnowledgeForbidden on member delete, got %v", err)
	}

	// Member can create and edit their own note; owner can edit/delete member's note too.
	mNote, err := st.SaveWorkspaceKnowledge(ctx, member.ID, "", "", "Staging URLs", "https://staging.example.test", "dev")
	if err != nil {
		t.Fatalf("member create: %v", err)
	}
	if mNote.Slug != "staging-urls" {
		t.Fatalf("slug = %q", mNote.Slug)
	}
	if _, err := st.SaveWorkspaceKnowledge(ctx, owner.ID, mNote.ID, mNote.Slug, "Staging URLs", "Updated by owner", "dev"); err != nil {
		t.Fatalf("owner edit member note: %v", err)
	}

	// Outsider in another workspace sees nothing and cannot modify.
	outList, err := st.ListWorkspaceKnowledge(ctx, outsider.ID)
	if err != nil || len(outList) != 0 {
		t.Fatalf("outsider list leaked: %v %+v", err, outList)
	}
	if _, err := st.GetWorkspaceKnowledge(ctx, outsider.ID, note.Slug); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsider get expected ErrNotFound, got %v", err)
	}
	if _, err := st.SaveWorkspaceKnowledge(ctx, outsider.ID, note.ID, note.Slug, "Steal", "bad", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("outsider edit expected ErrNotFound, got %v", err)
	}

	// Delete soft-deletes and allows recreating the same slug.
	if err := st.DeleteWorkspaceKnowledge(ctx, owner.ID, note.ID); err != nil {
		t.Fatalf("owner delete: %v", err)
	}
	if _, err := st.GetWorkspaceKnowledge(ctx, owner.ID, note.Slug); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted note still readable: %v", err)
	}
	if _, err := st.SaveWorkspaceKnowledge(ctx, owner.ID, "", "oncall-runbook", "On-Call Runbook v2", "Fresh version", "ops"); err != nil {
		t.Fatalf("recreate slug after delete: %v", err)
	}
}
