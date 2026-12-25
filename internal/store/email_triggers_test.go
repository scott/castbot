package store

import (
	"context"
	"testing"
)

func TestEmailTriggerCRUDIsolationAndDedup(t *testing.T) {
	st := testWebhookStore(t)
	ctx := context.Background()
	userA, agentA := makeWebhookAgent(t, st, "email-a@example.com", "Ada", "InboxBot")
	userB := makeUser(t, st, "email-b@example.com", "Bea")

	routine, err := st.CreateRoutine(ctx, userA.ID, agentA.ID, RoutineInput{
		Name:           "Inbound alerts",
		Prompt:         "Summarize incoming alert email.",
		TriggerKind:    TriggerEmail,
		MissedPolicy:   MissedOnce,
		ApprovalPolicy: ApprovalDeny,
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("CreateRoutine email: %v", err)
	}
	tr, rawToken, err := st.CreateRoutineEmailTrigger(ctx, userA.ID, routine.ID)
	if err != nil || rawToken == "" || tr.UserID != userA.ID || tr.WorkspaceID != userA.WorkspaceID {
		t.Fatalf("CreateRoutineEmailTrigger: %+v token=%q err=%v", tr, rawToken, err)
	}

	// Fail closed: updating without any filter rule is rejected.
	if _, err := st.UpdateRoutineEmailTrigger(ctx, userA.ID, routine.ID, EmailTriggerInput{
		Mode: EmailModeWebhook,
	}); err != ErrInvalid {
		t.Fatalf("expected ErrInvalid with empty filter, got %v", err)
	}

	// Malformed sender allowlist entry is rejected.
	if _, err := st.UpdateRoutineEmailTrigger(ctx, userA.ID, routine.ID, EmailTriggerInput{
		Mode:            EmailModeWebhook,
		SenderAllowlist: []string{"not-an-email"},
	}); err != ErrInvalid {
		t.Fatalf("expected ErrInvalid for bad allowlist, got %v", err)
	}

	// Valid config with HMAC secret and allowlist succeeds.
	updated, err := st.UpdateRoutineEmailTrigger(ctx, userA.ID, routine.ID, EmailTriggerInput{
		Mode:            EmailModeWebhook,
		SigFormat:       WebhookSigHMACSHA256,
		SigningSecret:   "email-signing-secret-demo",
		SenderAllowlist: []string{"Alerts@Example.com", "@ops.example.com"},
		SubjectPrefix:   "[Alert]",
		RateLimitPerMin: 20,
	})
	if err != nil || !updated.HasSecret || len(updated.SenderAllowlist) != 2 || updated.SenderAllowlist[0] != "alerts@example.com" {
		t.Fatalf("UpdateRoutineEmailTrigger: %+v err=%v", updated, err)
	}

	// Cross-user isolation: User B cannot read, update, rotate, or revoke User A's trigger.
	if _, err := st.GetRoutineEmailTrigger(ctx, userB.ID, routine.ID); err != ErrNotFound {
		t.Fatalf("User B get = %v, want ErrNotFound", err)
	}
	if _, err := st.UpdateRoutineEmailTrigger(ctx, userB.ID, routine.ID, EmailTriggerInput{
		Mode:            EmailModeWebhook,
		SenderAllowlist: []string{"attacker@evil.example"},
	}); err != ErrNotFound {
		t.Fatalf("User B update = %v, want ErrNotFound", err)
	}

	// Lookup by token returns decrypted secret.
	got, secret, err := st.LookupEmailTriggerByToken(ctx, rawToken)
	if err != nil || got.ID != tr.ID || secret != "email-signing-secret-demo" {
		t.Fatalf("LookupEmailTriggerByToken: %+v secret=%q err=%v", got, secret, err)
	}

	// ClaimEmailTrigger deduplicates by delivery_key.
	rr1, dedup1, err := st.ClaimEmailTrigger(ctx, userA.ID, routine.ID, "email:msg:abc-1", `{"from":"alerts@example.com"}`)
	if err != nil || dedup1 || rr1.Source != RoutineSourceEmail {
		t.Fatalf("ClaimEmailTrigger #1: %+v dedup=%v err=%v", rr1, dedup1, err)
	}
	rr2, dedup2, err := st.ClaimEmailTrigger(ctx, userA.ID, routine.ID, "email:msg:abc-1", `{"from":"alerts@example.com"}`)
	if err != nil || !dedup2 || rr2.ID != rr1.ID {
		t.Fatalf("ClaimEmailTrigger #2 dedup: %+v dedup=%v err=%v", rr2, dedup2, err)
	}

	// Switch to google watcher mode and track last_seen_id.
	if _, err := st.UpdateRoutineEmailTrigger(ctx, userA.ID, routine.ID, EmailTriggerInput{
		Mode:            EmailModeGoogle,
		SenderAllowlist: []string{"@ops.example.com"},
		GmailLabel:      "INBOX",
	}); err != nil {
		t.Fatalf("switch to google mode: %v", err)
	}
	active, err := st.ListActiveGoogleEmailTriggers(ctx)
	if err != nil || len(active) != 1 || active[0].RoutineID != routine.ID {
		t.Fatalf("ListActiveGoogleEmailTriggers: %+v err=%v", active, err)
	}
	if err := st.SetEmailTriggerLastSeen(ctx, userA.ID, routine.ID, "gmail-msg-99"); err != nil {
		t.Fatal(err)
	}
	after, err := st.GetRoutineEmailTrigger(ctx, userA.ID, routine.ID)
	if err != nil || after.LastSeenID != "gmail-msg-99" {
		t.Fatalf("last_seen_id mismatch: %+v err=%v", after, err)
	}

	// Revoke disables lookup.
	if err := st.RevokeRoutineEmailTrigger(ctx, userA.ID, routine.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.LookupEmailTriggerByToken(ctx, rawToken); err != ErrNotFound {
		t.Fatalf("revoked token still found: %v", err)
	}
}
