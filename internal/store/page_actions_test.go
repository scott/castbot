package store

import (
	"context"
	"testing"
)

func TestPageMemberActionsOptInAndOwnerOnly(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	owner, agent := makeWebhookAgent(t, s, "pa-owner@example.com", "Ada", "Scout")
	other := makeUser(t, s, "pa-other@example.com", "Bea")

	doc := `{"v":1,"blocks":[{"type":"markdown","text":"Report"},{"type":"action","id":"run_note","title":"Follow up","submit":"Send","target":"agent","prompt":"Follow up on {{topic}}","fields":[{"id":"topic","label":"Topic","kind":"text","required":true}]}]}`
	pg, err := s.CreatePage(ctx, owner.ID, agent.ID, "Ops Report", doc)
	if err != nil {
		t.Fatal(err)
	}
	if pg.AllowMemberActions {
		t.Fatal("AllowMemberActions should default to false")
	}
	// Other user cannot mutate allow_member_actions.
	if _, err := s.SetPageMemberActions(ctx, other.ID, pg.ID, true); err != ErrNotFound {
		t.Fatalf("other user SetPageMemberActions = %v, want ErrNotFound", err)
	}
	// Owner can toggle allow_member_actions on and off.
	updated, err := s.SetPageMemberActions(ctx, owner.ID, pg.ID, true)
	if err != nil || !updated.AllowMemberActions {
		t.Fatalf("owner enable AllowMemberActions: %+v err=%v", updated, err)
	}
	updated, err = s.SetPageMemberActions(ctx, owner.ID, pg.ID, false)
	if err != nil || updated.AllowMemberActions {
		t.Fatalf("owner disable AllowMemberActions: %+v err=%v", updated, err)
	}
}
