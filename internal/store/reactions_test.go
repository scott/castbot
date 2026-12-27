package store

import (
	"context"
	"errors"
	"testing"
)

func TestReactionsScopedAndIdempotent(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	owner := makeUser(t, st, "owner@example.com", "Owner")
	other := makeUser(t, st, "other@example.com", "Other")
	sec, err := st.SystemSection(ctx, owner.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := st.CreateAgent(ctx, owner.ID, AgentInput{
		SectionID: sec.ID, Name: "Atlas", Title: "Helper", Status: "ready",
	})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := st.CreateMessage(ctx, owner.ID, thread.ID, "user", owner.ID, "Sounds good.")
	if err != nil {
		t.Fatal(err)
	}

	// Other user cannot add or list reactions on owner's message or thread.
	if _, err := st.AddReaction(ctx, other.ID, thread.ID, msg.ID, "agent", agent.ID, "👍"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user AddReaction: %v", err)
	}
	if _, err := st.ListMessageReactions(ctx, other.ID, msg.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user ListMessageReactions: %v", err)
	}
	if _, err := st.ListThreadReactions(ctx, other.ID, thread.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user ListThreadReactions: %v", err)
	}

	// Owner's agent reacts; duplicate insert is idempotent.
	r1, err := st.AddReaction(ctx, owner.ID, thread.ID, msg.ID, "agent", agent.ID, "👍")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := st.AddReaction(ctx, owner.ID, thread.ID, msg.ID, "agent", agent.ID, "👍")
	if err != nil {
		t.Fatal(err)
	}
	if r1.ID != r2.ID || r1.WorkspaceID != owner.WorkspaceID || r1.Emoji != "👍" {
		t.Fatalf("reaction mismatch %+v vs %+v", r1, r2)
	}

	list, err := st.ListThreadReactions(ctx, owner.ID, thread.ID)
	if err != nil || len(list) != 1 || list[0].MessageID != msg.ID {
		t.Fatalf("ListThreadReactions: %v %+v", err, list)
	}
	perMsg, err := st.ListMessageReactions(ctx, owner.ID, msg.ID)
	if err != nil || len(perMsg) != 1 || perMsg[0].Emoji != "👍" {
		t.Fatalf("ListMessageReactions: %v %+v", err, perMsg)
	}

	// DeleteMessage removes attached reactions too.
	if err := st.DeleteMessage(ctx, owner.ID, msg.ID); err != nil {
		t.Fatal(err)
	}
	after, err := st.ListThreadReactions(ctx, owner.ID, thread.ID)
	if err != nil || len(after) != 0 {
		t.Fatalf("reactions left after delete: %v %+v", err, after)
	}
}
