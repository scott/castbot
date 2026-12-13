package notify

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scott/castbot/internal/auth"
	"github.com/scott/castbot/internal/store"
)

func openTestStore(t *testing.T) (*store.Store, store.User) {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 7)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "notify.db"), store.Options{
		Argon:      auth.Params{Time: 1, Memory: 8 * 1024, Threads: 1, KeyLen: 32},
		SecretsKey: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hash, err := auth.Hash("demo-password-1234", st.Argon())
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.CreateUser(context.Background(), store.NewUser{
		Email:        "owner@example.com",
		DisplayName:  "Owner",
		Workspace:    "Personal",
		PasswordHash: hash,
		Theme:        "dark",
	})
	if err != nil {
		t.Fatal(err)
	}
	return st, user
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

func TestDispatcherPrefsFilteringAndIdempotentDedupe(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()

	ch, err := st.CreateNotificationChannel(ctx, user.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindSlack,
		Enabled:    true,
		ConfigJSON: `{"channel":"#ops"}`,
		Secret:     "demo-hook-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := st.UpsertPushSubscription(ctx, user.ID, store.PushSubscriptionInput{
		Endpoint: "https://push.example.invalid/sub/1",
		KeysJSON: `{"p256dh":"demo-k","auth":"demo-a"}`,
		Label:    "Browser",
	})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var got []string
	var payloads []Payload

	d := New(st, Options{
		PublicURL:    func() string { return "https://castbot.example" },
		PollInterval: 20 * time.Millisecond,
		BaseBackoff:  20 * time.Millisecond,
	})
	d.RegisterSender(ChannelSlack, SenderFunc(func(_ context.Context, userID, targetID string, p Payload) error {
		mu.Lock()
		got = append(got, "slack:"+targetID+":"+string(p.Kind)+":"+p.EventID)
		payloads = append(payloads, p)
		mu.Unlock()
		return nil
	}))
	d.RegisterSender(ChannelWebPush, SenderFunc(func(_ context.Context, userID, targetID string, p Payload) error {
		mu.Lock()
		got = append(got, "webpush:"+targetID+":"+string(p.Kind)+":"+p.EventID)
		mu.Unlock()
		return nil
	}))

	d.Start(ctx)
	defer d.Stop()

	// Routine success defaults to false -> emits nothing.
	if err := d.Emit(ctx, Event{
		UserID:    user.ID,
		Kind:      KindRoutineDone,
		EventID:   "rr-done-1",
		AgentName: "Scout",
		Title:     "Routine done",
		Body:      "Completed",
		DeepLink:  "/agents/a1?thread=t1",
	}); err != nil {
		t.Fatal(err)
	}
	deliveries, err := st.ListNotificationDeliveries(ctx, user.ID, 20)
	if err != nil || len(deliveries) != 0 {
		t.Fatalf("routine_done should be suppressed by default prefs, got %d (%v)", len(deliveries), err)
	}

	// Approval defaults to true -> emits once per target even if Emit is called twice.
	ev := Event{
		UserID:    user.ID,
		Kind:      KindApproval,
		EventID:   "appr-1",
		AgentName: "Scout",
		Title:     "Scout needs approval",
		Body:      "Run bash with Bearer supersecrettoken1234567890",
		DeepLink:  "/approvals/appr-1",
	}
	if err := d.Emit(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := d.Emit(ctx, ev); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(got) == 2
	})

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("expected 2 deliveries (1 slack + 1 webpush), got %v", got)
	}
	if len(payloads) != 1 {
		t.Fatalf("expected 1 slack payload, got %d", len(payloads))
	}
	if payloads[0].URL != "https://castbot.example/approvals/appr-1" {
		t.Fatalf("unexpected url: %s", payloads[0].URL)
	}
	if strings.Contains(payloads[0].Body, "supersecrettoken1234567890") {
		t.Fatalf("secret was not scrubbed from payload body: %s", payloads[0].Body)
	}
	_ = ch
	_ = sub
}

func TestDispatcherBackoffRetriesAndPermanentFailureAudit(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()

	_, err := st.CreateNotificationChannel(ctx, user.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindSlack,
		Enabled:    true,
		ConfigJSON: `{}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	var attempts atomic.Int32
	d := New(st, Options{
		PollInterval: 15 * time.Millisecond,
		BaseBackoff:  15 * time.Millisecond,
		MaxAttempts:  3,
	})
	d.RegisterSender(ChannelSlack, SenderFunc(func(_ context.Context, _, _ string, _ Payload) error {
		n := attempts.Add(1)
		if n < 3 {
			return &DeliveryError{Code: "http_503", Err: errors.New("unavailable")}
		}
		return nil
	}))

	d.Start(ctx)
	defer d.Stop()

	if err := d.Emit(ctx, Event{
		UserID:   user.ID,
		Kind:     KindRoutineFailed,
		EventID:  "rr-fail-1",
		Title:    "Routine failed",
		Body:     "Machine did not wake",
		DeepLink: "/agents/a1?thread=t1",
	}); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		rows, err := st.ListNotificationDeliveries(ctx, user.ID, 10)
		return err == nil && len(rows) == 1 && rows[0].Status == store.DeliverySent
	})
	if got := attempts.Load(); got != 3 {
		t.Fatalf("expected 3 attempts, got %d", got)
	}

	// Now test exhausting all 3 retries marks failed and records an audit entry.
	var failAttempts atomic.Int32
	d.RegisterSender(ChannelSlack, SenderFunc(func(_ context.Context, _, _ string, _ Payload) error {
		failAttempts.Add(1)
		return &DeliveryError{Code: "http_502", Err: errors.New("bad gateway")}
	}))
	if err := d.Emit(ctx, Event{
		UserID:   user.ID,
		Kind:     KindRoutineFailed,
		EventID:  "rr-fail-2",
		Title:    "Routine failed again",
		Body:     "Failed",
		DeepLink: "/agents/a1?thread=t2",
	}); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		rows, err := st.ListNotificationDeliveries(ctx, user.ID, 10)
		if err != nil {
			return false
		}
		for _, r := range rows {
			if r.EventID == "rr-fail-2" && r.Status == store.DeliveryFailed {
				return true
			}
		}
		return false
	})
	if got := failAttempts.Load(); got != 3 {
		t.Fatalf("expected 3 attempts before failing, got %d", got)
	}
	audits, err := st.ListAudit(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, a := range audits {
		if a.Action == "notify.delivery_failed" && strings.Contains(a.Detail, "rr-fail-2") {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatalf("expected notify.delivery_failed audit entry, got %+v", audits)
	}
}

func TestDispatcherCancelsRetryWhenNotActionable(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()

	_, err := st.CreateNotificationChannel(ctx, user.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindTelegram,
		Enabled:    true,
		ConfigJSON: `{"chat_id":"123"}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	var actionable atomic.Bool
	actionable.Store(true)
	var sendCount atomic.Int32

	d := New(st, Options{
		PollInterval: 15 * time.Millisecond,
		BaseBackoff:  30 * time.Millisecond,
		MaxAttempts:  3,
		StillActionable: func(_ context.Context, _ string, _ EventKind, _ string) (bool, error) {
			return actionable.Load(), nil
		},
	})
	d.RegisterSender(ChannelTelegram, SenderFunc(func(_ context.Context, _, _ string, _ Payload) error {
		sendCount.Add(1)
		// Mark resolved right after first attempt fails so retry cancels instead of re-sending.
		actionable.Store(false)
		return &DeliveryError{Code: "http_500"}
	}))

	d.Start(ctx)
	defer d.Stop()

	if err := d.Emit(ctx, Event{
		UserID:   user.ID,
		Kind:     KindApproval,
		EventID:  "appr-cancel-retry",
		Title:    "Approval",
		Body:     "Approve action",
		DeepLink: "/approvals/appr-cancel-retry",
	}); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		rows, err := st.ListNotificationDeliveries(ctx, user.ID, 10)
		return err == nil && len(rows) == 1 && rows[0].Status == store.DeliveryCancelled
	})
	if got := sendCount.Load(); got != 1 {
		t.Fatalf("expected 1 send attempt before cancellation, got %d", got)
	}
}

func TestDispatcherPushSubscriptionDisabledOnGone(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()

	sub, err := st.UpsertPushSubscription(ctx, user.ID, store.PushSubscriptionInput{
		Endpoint: "https://push.example.invalid/sub/gone",
		KeysJSON: `{"p256dh":"demo-k","auth":"demo-a"}`,
		Label:    "Old phone",
	})
	if err != nil {
		t.Fatal(err)
	}

	d := New(st, Options{
		PollInterval: 15 * time.Millisecond,
		BaseBackoff:  15 * time.Millisecond,
	})
	d.RegisterSender(ChannelWebPush, SenderFunc(func(_ context.Context, _, _ string, _ Payload) error {
		return &DeliveryError{Code: "gone", Permanent: true, Disable: true}
	}))
	d.Start(ctx)
	defer d.Stop()

	if err := d.Emit(ctx, Event{
		UserID:   user.ID,
		Kind:     KindSecretRequest,
		EventID:  "sec-1",
		Title:    "Secret requested",
		Body:     "Provide key",
		DeepLink: "/secret-requests/sec-1",
	}); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, 2*time.Second, func() bool {
		got, err := st.GetPushSubscription(ctx, user.ID, sub.ID)
		if err != nil || got.DisabledAt == "" {
			return false
		}
		rows, err := st.ListNotificationDeliveries(ctx, user.ID, 10)
		return err == nil && len(rows) == 1 && rows[0].Status == store.DeliveryFailed
	})
	rows, err := st.ListNotificationDeliveries(ctx, user.ID, 10)
	if err != nil || len(rows) != 1 || rows[0].Status != store.DeliveryFailed || rows[0].Attempts != 1 {
		t.Fatalf("expected 1 permanent failed attempt, got %+v (%v)", rows, err)
	}
}

func TestDispatcherBoundedConcurrencyRace(t *testing.T) {
	st, user := openTestStore(t)
	ctx := context.Background()

	_, err := st.CreateNotificationChannel(ctx, user.ID, store.NotificationChannelInput{
		Kind:       store.NotifyKindEmail,
		Enabled:    true,
		ConfigJSON: `{"to":"owner@example.com"}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	var active, maxActive, sent atomic.Int32
	d := New(st, Options{
		Concurrency:  2,
		PollInterval: 10 * time.Millisecond,
		BaseBackoff:  10 * time.Millisecond,
	})
	d.RegisterSender(ChannelEmail, SenderFunc(func(_ context.Context, _, _ string, _ Payload) error {
		cur := active.Add(1)
		for {
			prev := maxActive.Load()
			if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		active.Add(-1)
		sent.Add(1)
		return nil
	}))
	d.Start(ctx)
	defer d.Stop()

	const total = 8
	var wg sync.WaitGroup
	for i := range total {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			_ = d.Emit(ctx, Event{
				UserID:   user.ID,
				Kind:     KindApproval,
				EventID:  "appr-conc-" + string(rune('a'+n)),
				Title:    "Approval",
				Body:     "Approve",
				DeepLink: "/approvals/x",
			})
		}(i)
	}
	wg.Wait()

	waitUntil(t, 3*time.Second, func() bool {
		return sent.Load() == total
	})
	if peak := maxActive.Load(); peak > 2 {
		t.Fatalf("concurrency exceeded bound 2: peak=%d", peak)
	}
}
