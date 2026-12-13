package store

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"
)

func testNotifyStore(t *testing.T) *Store {
	t.Helper()
	s := testStore(t)
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	if err := s.SetSecretsKey(key); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestNotificationPrefsDefaultsAndIsolation(t *testing.T) {
	s := testNotifyStore(t)
	ctx := context.Background()
	a := makeUser(t, s, "notify-a@example.com", "User A")
	b := makeUser(t, s, "notify-b@example.com", "User B")

	prefs, err := s.GetNotificationPrefs(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !prefs.OnApproval || !prefs.OnSecretRequest || !prefs.OnRoutineFailure || prefs.OnRoutineSuccess {
		t.Fatalf("unexpected defaults: %+v", prefs)
	}
	if prefs.WorkspaceID != a.WorkspaceID || prefs.UserID != a.ID {
		t.Fatalf("unexpected owner fields: %+v", prefs)
	}

	updated, err := s.UpsertNotificationPrefs(ctx, a.ID, NotificationPrefs{
		OnApproval:       false,
		OnSecretRequest:  true,
		OnRoutineFailure: false,
		OnRoutineSuccess: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.OnApproval || !updated.OnSecretRequest || updated.OnRoutineFailure || !updated.OnRoutineSuccess {
		t.Fatalf("unexpected updated prefs: %+v", updated)
	}

	// User B still sees untouched defaults.
	bPrefs, err := s.GetNotificationPrefs(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !bPrefs.OnApproval || !bPrefs.OnSecretRequest || !bPrefs.OnRoutineFailure || bPrefs.OnRoutineSuccess {
		t.Fatalf("user B prefs leaked or altered: %+v", bPrefs)
	}
}

func TestNotificationChannelsEncryptionAndIsolation(t *testing.T) {
	s := testNotifyStore(t)
	ctx := context.Background()
	a := makeUser(t, s, "ch-a@example.com", "User A")
	b := makeUser(t, s, "ch-b@example.com", "User B")

	secretVal := "demo-webhook-secret-98765"
	ch, err := s.CreateNotificationChannel(ctx, a.ID, NotificationChannelInput{
		Kind:       NotifyKindSlack,
		Enabled:    true,
		ConfigJSON: `{"channel":"#ops"}`,
		Secret:     secretVal,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ch.HasSecret || !ch.Enabled || ch.Kind != NotifyKindSlack {
		t.Fatalf("unexpected channel: %+v", ch)
	}

	// Verify ciphertext at rest does not contain plaintext.
	var rawCT, rawNonce []byte
	if err := s.db.QueryRow(`SELECT secret_ct, secret_nonce FROM notification_channels WHERE id = ?`, ch.ID).Scan(&rawCT, &rawNonce); err != nil {
		t.Fatal(err)
	}
	if len(rawCT) == 0 || len(rawNonce) != 24 || bytes.Contains(rawCT, []byte(secretVal)) {
		t.Fatalf("channel secret was not sealed properly")
	}

	gotSecret, err := s.GetNotificationChannelSecret(ctx, a.ID, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotSecret != secretVal {
		t.Fatalf("round-trip secret mismatch")
	}

	// Cross-user isolation: User B cannot read, decrypt, update, or delete User A's channel.
	if _, err := s.GetNotificationChannel(ctx, b.ID, ch.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user B read channel: %v", err)
	}
	if _, err := s.GetNotificationChannelSecret(ctx, b.ID, ch.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user B read secret: %v", err)
	}
	if _, err := s.UpdateNotificationChannel(ctx, b.ID, ch.ID, NotificationChannelInput{Enabled: false, ConfigJSON: `{}`}, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user B updated channel: %v", err)
	}
	if err := s.DeleteNotificationChannel(ctx, b.ID, ch.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user B deleted channel: %v", err)
	}

	// Update channel without touching secret, then rotate secret.
	ch, err = s.UpdateNotificationChannel(ctx, a.ID, ch.ID, NotificationChannelInput{
		Enabled:    false,
		ConfigJSON: `{"channel":"#alerts"}`,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Enabled || !ch.HasSecret {
		t.Fatalf("unexpected channel after update: %+v", ch)
	}
	enabledList, err := s.ListEnabledNotificationChannels(ctx, a.ID)
	if err != nil || len(enabledList) != 0 {
		t.Fatalf("expected 0 enabled channels, got %d (%v)", len(enabledList), err)
	}
	nextSecret := "demo-webhook-secret-rotated"
	if _, err := s.UpdateNotificationChannel(ctx, a.ID, ch.ID, NotificationChannelInput{
		Enabled:    true,
		ConfigJSON: `{"channel":"#alerts"}`,
		Secret:     nextSecret,
	}, true); err != nil {
		t.Fatal(err)
	}
	gotSecret, err = s.GetNotificationChannelSecret(ctx, a.ID, ch.ID)
	if err != nil || gotSecret != nextSecret {
		t.Fatalf("rotated secret mismatch: %v", err)
	}

	if err := s.DeleteNotificationChannel(ctx, a.ID, ch.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetNotificationChannel(ctx, a.ID, ch.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted channel still present: %v", err)
	}
}

func TestPushSubscriptionsEncryptionDedupeAndIsolation(t *testing.T) {
	s := testNotifyStore(t)
	ctx := context.Background()
	a := makeUser(t, s, "push-a@example.com", "User A")
	b := makeUser(t, s, "push-b@example.com", "User B")

	endpoint := "https://push.example.invalid/sub/demo-endpoint-token-1"
	keysJSON := `{"p256dh":"demo-p256dh-key","auth":"demo-auth-secret"}`

	sub1, err := s.UpsertPushSubscription(ctx, a.ID, PushSubscriptionInput{
		Endpoint:  endpoint,
		KeysJSON:  keysJSON,
		Label:     "Laptop",
		UserAgent: "DemoBrowser/1.0",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify endpoint and keys are encrypted at rest.
	var epCT, keysCT []byte
	if err := s.db.QueryRow(`SELECT endpoint_ct, keys_ct FROM push_subscriptions WHERE id = ?`, sub1.ID).Scan(&epCT, &keysCT); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(epCT, []byte(endpoint)) || bytes.Contains(keysCT, []byte("demo-auth-secret")) {
		t.Fatalf("push subscription secrets were not sealed at rest")
	}

	// Record failure and disable, then re-subscribe with same endpoint -> deduplicates and re-enables.
	fc, err := s.RecordPushSubscriptionFailure(ctx, a.ID, sub1.ID, true)
	if err != nil || fc != 1 {
		t.Fatalf("fail count = %d, err = %v", fc, err)
	}
	active, err := s.ListActivePushSubscriptions(ctx, a.ID)
	if err != nil || len(active) != 0 {
		t.Fatalf("expected 0 active subs, got %d (%v)", len(active), err)
	}

	newKeys := `{"p256dh":"demo-p256dh-key-2","auth":"demo-auth-secret-2"}`
	sub2, err := s.UpsertPushSubscription(ctx, a.ID, PushSubscriptionInput{
		Endpoint:  endpoint,
		KeysJSON:  newKeys,
		Label:     "Laptop updated",
		UserAgent: "DemoBrowser/2.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if sub2.ID != sub1.ID {
		t.Fatalf("expected deduped subscription id %s, got %s", sub1.ID, sub2.ID)
	}
	if sub2.DisabledAt != "" || sub2.FailCount != 0 || sub2.Label != "Laptop updated" {
		t.Fatalf("re-subscribed push sub not reset: %+v", sub2)
	}
	sec, err := s.GetPushSubscriptionSecrets(ctx, a.ID, sub2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if sec.Endpoint != endpoint || sec.KeysJSON != newKeys {
		t.Fatalf("decrypted push subscription secrets mismatch")
	}

	// Cross-user isolation: User B can register the same endpoint under their own account,
	// and cannot read or delete User A's subscription.
	if _, err := s.GetPushSubscription(ctx, b.ID, sub1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user B read sub A: %v", err)
	}
	if _, err := s.GetPushSubscriptionSecrets(ctx, b.ID, sub1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user B decrypted sub A: %v", err)
	}
	if err := s.DeletePushSubscription(ctx, b.ID, sub1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user B deleted sub A: %v", err)
	}
	subB, err := s.UpsertPushSubscription(ctx, b.ID, PushSubscriptionInput{
		Endpoint: endpoint,
		KeysJSON: keysJSON,
		Label:    "B device",
	})
	if err != nil {
		t.Fatal(err)
	}
	if subB.ID == sub1.ID {
		t.Fatalf("user B shared subscription row with user A")
	}

	// Deleting by endpoint removes only the caller's row.
	if err := s.DeletePushSubscriptionByEndpoint(ctx, b.ID, endpoint); err != nil {
		t.Fatalf("user B delete by endpoint: %v", err)
	}
	if _, err := s.GetPushSubscription(ctx, b.ID, subB.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user B sub still exists after delete by endpoint: %v", err)
	}
	if _, err := s.GetPushSubscription(ctx, a.ID, sub1.ID); err != nil {
		t.Fatalf("user A sub affected by user B delete by endpoint: %v", err)
	}
	if err := s.DeletePushSubscriptionByEndpoint(ctx, b.ID, endpoint); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on second delete by endpoint, got %v", err)
	}
}

func TestNotificationDeliveriesIdempotencyAndQueue(t *testing.T) {
	s := testNotifyStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	s.SetNow(func() time.Time { return now })

	a := makeUser(t, s, "del-a@example.com", "User A")
	b := makeUser(t, s, "del-b@example.com", "User B")

	in := EnqueueDeliveryInput{
		UserID:      a.ID,
		EventKind:   "approval",
		EventID:     "appr-1",
		ChannelRef:  "slack:ch-1",
		PayloadJSON: `{"title":"Approve tool"}`,
	}
	d1, inserted, err := s.EnqueueNotificationDelivery(ctx, in)
	if err != nil || !inserted {
		t.Fatalf("first enqueue: inserted=%v err=%v", inserted, err)
	}
	d2, inserted, err := s.EnqueueNotificationDelivery(ctx, in)
	if err != nil || inserted || d2.ID != d1.ID {
		t.Fatalf("duplicate enqueue: inserted=%v id=%s want=%s err=%v", inserted, d2.ID, d1.ID, err)
	}

	// Cross-user isolation on GetNotificationDelivery.
	if _, err := s.GetNotificationDelivery(ctx, b.ID, d1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user B read delivery A: %v", err)
	}

	// Claim due delivery -> attempts=1 and leased forward so immediate second claim returns empty.
	claimed, err := s.ClaimDueNotificationDeliveries(ctx, 10, 30*time.Second)
	if err != nil || len(claimed) != 1 || claimed[0].ID != d1.ID || claimed[0].Attempts != 1 {
		t.Fatalf("claim 1: %+v err=%v", claimed, err)
	}
	again, err := s.ClaimDueNotificationDeliveries(ctx, 10, 30*time.Second)
	if err != nil || len(again) != 0 {
		t.Fatalf("claim while leased should be empty, got %d (%v)", len(again), err)
	}

	// Schedule retry at now+10s, advance clock, claim again, then mark sent.
	if err := s.MarkNotificationDeliveryRetry(ctx, a.ID, d1.ID, now.Add(10*time.Second), "temporary"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(11 * time.Second)
	claimed, err = s.ClaimDueNotificationDeliveries(ctx, 10, 30*time.Second)
	if err != nil || len(claimed) != 1 || claimed[0].Attempts != 2 {
		t.Fatalf("claim 2: %+v err=%v", claimed, err)
	}
	if err := s.MarkNotificationDeliverySent(ctx, a.ID, d1.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetNotificationDelivery(ctx, a.ID, d1.ID)
	if err != nil || got.Status != DeliverySent || got.SentAt == "" {
		t.Fatalf("after sent: %+v err=%v", got, err)
	}

	// Enqueue another event and cancel by event key; verify user B cannot cancel user A's row.
	d3, _, err := s.EnqueueNotificationDelivery(ctx, EnqueueDeliveryInput{
		UserID:      a.ID,
		EventKind:   "approval",
		EventID:     "appr-2",
		ChannelRef:  "webpush:sub-1",
		PayloadJSON: `{"title":"Approve tool 2"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	cancelledByB, err := s.CancelPendingNotificationDeliveries(ctx, b.ID, "approval", "appr-2")
	if err != nil || cancelledByB != 0 {
		t.Fatalf("user B cancelled A's delivery: %d %v", cancelledByB, err)
	}
	cancelledByA, err := s.CancelPendingNotificationDeliveries(ctx, a.ID, "approval", "appr-2")
	if err != nil || cancelledByA != 1 {
		t.Fatalf("user A cancel: %d %v", cancelledByA, err)
	}
	got3, err := s.GetNotificationDelivery(ctx, a.ID, d3.ID)
	if err != nil || got3.Status != DeliveryCancelled {
		t.Fatalf("expected cancelled, got %+v (%v)", got3, err)
	}
}

func TestInstanceSecretsEncryptionRoundTrip(t *testing.T) {
	s := testNotifyStore(t)
	ctx := context.Background()

	if _, err := s.GetInstanceSecret(ctx, "vapid_private_key"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	val := "demo-vapid-private-key-material"
	if err := s.SetInstanceSecret(ctx, "vapid_private_key", val); err != nil {
		t.Fatal(err)
	}
	var rawCT []byte
	if err := s.db.QueryRow(`SELECT ciphertext FROM instance_secrets WHERE key = ?`, "vapid_private_key").Scan(&rawCT); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawCT, []byte(val)) {
		t.Fatalf("instance secret stored in plaintext")
	}
	got, err := s.GetInstanceSecret(ctx, "vapid_private_key")
	if err != nil || got != val {
		t.Fatalf("instance secret round-trip mismatch: err=%v", err)
	}
	val2 := "demo-vapid-private-key-rotated"
	if err := s.SetInstanceSecret(ctx, "vapid_private_key", val2); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetInstanceSecret(ctx, "vapid_private_key")
	if err != nil || got != val2 {
		t.Fatalf("instance secret update mismatch: err=%v", err)
	}
}
