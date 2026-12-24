package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestApprovalActionTokensAndAlertMessagesScopedByUser(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	ada := testUser(t, st)
	bea := testUser(t, st)

	exp := st.Now().Add(10 * time.Minute)
	callHash := RuntimeApprovalCallHash("bash", `{"command":"go test"}`)
	approveTok, denyTok, err := st.MintApprovalActionTokens(ctx, ada.ID, "approval", "appr-1", callHash, exp)
	if err != nil {
		t.Fatal(err)
	}
	if len(approveTok) == 0 || len(approveTok) > 64 || len(denyTok) == 0 || len(denyTok) > 64 || approveTok == denyTok {
		t.Fatalf("bad tokens: approve=%q (%d) deny=%q (%d)", approveTok, len(approveTok), denyTok, len(denyTok))
	}

	got, err := st.LookupApprovalActionToken(ctx, ada.ID, approveTok)
	if err != nil {
		t.Fatal(err)
	}
	if got.UserID != ada.ID || got.WorkspaceID != ada.WorkspaceID || got.Decision != "approved" || got.CallHash != callHash || got.ApprovalID != "appr-1" {
		t.Fatalf("unexpected token row: %+v", got)
	}

	// Cross-user lookup must fail with ErrNotFound.
	if _, err := st.LookupApprovalActionToken(ctx, bea.ID, approveTok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user lookup got %v, want ErrNotFound", err)
	}

	if err := st.MarkApprovalActionTokenUsed(ctx, ada.ID, "approval", "appr-1"); err != nil {
		t.Fatal(err)
	}
	used, err := st.LookupApprovalActionToken(ctx, ada.ID, denyTok)
	if err != nil || used.UsedAt == "" {
		t.Fatalf("expected sibling token marked used: %+v err=%v", used, err)
	}

	if err := st.RecordApprovalAlertMessage(ctx, ada.ID, ChatProviderSlack, "approval", "appr-1", "C0123", "1700000.001"); err != nil {
		t.Fatal(err)
	}
	msgs, err := st.ListApprovalAlertMessages(ctx, ada.ID, "approval", "appr-1")
	if err != nil || len(msgs) != 1 || msgs[0].ExternalChannelID != "C0123" || msgs[0].ExternalMessageID != "1700000.001" {
		t.Fatalf("ada alert messages: %+v err=%v", msgs, err)
	}
	otherMsgs, err := st.ListApprovalAlertMessages(ctx, bea.ID, "approval", "appr-1")
	if err != nil || len(otherMsgs) != 0 {
		t.Fatalf("cross-user alert messages leaked: %+v err=%v", otherMsgs, err)
	}

	// Route allow_approvals flag defaults true and can be disabled.
	sec, _ := st.SystemSection(ctx, ada.ID, "agents")
	agent, _, err := st.CreateAgent(ctx, ada.ID, AgentInput{SectionID: sec.ID, Name: "Atlas"})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := st.CreateChatRoute(ctx, ada.ID, ChatRouteInput{
		Provider: ChatProviderSlack, AgentID: agent.ID, Enabled: true, AllowedSenders: []string{"U1"},
	})
	if err != nil || !rt.AllowApprovals {
		t.Fatalf("default allow_approvals: %+v err=%v", rt, err)
	}
	off := false
	rt2, err := st.UpdateChatRoute(ctx, ada.ID, rt.ID, ChatRouteInput{
		AgentID: agent.ID, Enabled: true, AllowedSenders: []string{"U1"}, AllowApprovals: &off,
	})
	if err != nil || rt2.AllowApprovals {
		t.Fatalf("disable allow_approvals: %+v err=%v", rt2, err)
	}
}
