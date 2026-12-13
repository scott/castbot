package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/auth"
)

func testWebhookStore(t *testing.T) *Store {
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

func makeWebhookAgent(t *testing.T, s *Store, email, userName, agentName string) (User, Agent) {
	t.Helper()
	ctx := context.Background()
	u := makeUser(t, s, email, userName)
	sec, err := s.SystemSection(ctx, u.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := s.CreateAgent(ctx, u.ID, AgentInput{SectionID: sec.ID, Name: agentName, Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	return u, agent
}

func TestMigrateV45FromV44Tables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	s, err := Open(path, Options{Argon: auth.Params{Time: 1, Memory: 8 * 1024, Threads: 1, KeyLen: 32}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	u, agent := makeWebhookAgent(t, s, "mig45@example.com", "Alex", "Atlas")
	r, err := s.CreateRoutine(ctx, u.ID, agent.ID, RoutineInput{
		Name: "Daily check", Cron: "0 8 * * *", Timezone: "UTC", Prompt: "Check status.", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a pre-v45 schema for routines and routine_runs by rebuilding them
	// back to v44 shape and deleting schema_migrations version 45.
	if _, err := s.db.Exec(`
DROP TABLE routine_webhooks;
CREATE TABLE routines_old (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  name TEXT NOT NULL,
  cron TEXT NOT NULL,
  timezone TEXT NOT NULL,
  prompt TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
  approval_policy TEXT NOT NULL DEFAULT 'wait' CHECK (approval_policy IN ('wait', 'deny')),
  missed_policy TEXT NOT NULL DEFAULT 'once' CHECK (missed_policy IN ('once', 'skip')),
  next_run_at TEXT,
  last_run_at TEXT,
  created_at TEXT NOT NULL,
  deleted_at TEXT
);
INSERT INTO routines_old SELECT id, workspace_id, user_id, agent_id, name, cron, timezone, prompt, enabled, approval_policy, missed_policy, next_run_at, last_run_at, created_at, deleted_at FROM routines;
DROP TABLE routines;
ALTER TABLE routines_old RENAME TO routines;
CREATE TABLE routine_runs_old (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  routine_id TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  run_id TEXT,
  thread_id TEXT,
  scheduled_for TEXT NOT NULL,
  started_at TEXT,
  finished_at TEXT,
  status TEXT NOT NULL CHECK (status IN ('scheduled', 'queued', 'held', 'running', 'done', 'failed', 'late', 'missed', 'skipped', 'expired')),
  detail TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT 'schedule' CHECK (source IN ('schedule', 'manual')),
  catchup INTEGER NOT NULL DEFAULT 0,
  paused_ms INTEGER NOT NULL DEFAULT -1,
  wake_ms INTEGER NOT NULL DEFAULT -1,
  outage_from TEXT NOT NULL DEFAULT '',
  outage_to TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
DROP TABLE routine_runs;
ALTER TABLE routine_runs_old RENAME TO routine_runs;
DELETE FROM schema_migrations WHERE version = 45;
`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s2, err := Open(path, Options{Argon: auth.Params{Time: 1, Memory: 8 * 1024, Threads: 1, KeyLen: 32}})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	has, err := s2.SchemaHas(ctx, 45)
	if err != nil || !has {
		t.Fatalf("schema 45 missing: %v %v", has, err)
	}
	got, err := s2.GetRoutine(ctx, u.ID, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.TriggerKind != TriggerSchedule {
		t.Fatalf("migrated trigger_kind = %q, want %q", got.TriggerKind, TriggerSchedule)
	}
}

func TestWebhookRoutineValidationAndClaimDueSkipsWebhookOnly(t *testing.T) {
	s := testWebhookStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 12, 7, 55, 0, 0, time.UTC)
	cur := now
	s.SetNow(func() time.Time { return cur })

	u, agent := makeWebhookAgent(t, s, "wh-sched@example.com", "Alex", "Atlas")

	// Schedule routine still rejects empty cron.
	if _, err := s.CreateRoutine(ctx, u.ID, agent.ID, RoutineInput{
		Name: "Missing cron", Cron: "", Timezone: "UTC", Prompt: "Check.", TriggerKind: TriggerSchedule, Enabled: true,
	}); err != ErrInvalid {
		t.Fatalf("schedule empty cron = %v, want ErrInvalid", err)
	}

	// Webhook-only routine allows empty cron and leaves next_run_at empty.
	whOnly, err := s.CreateRoutine(ctx, u.ID, agent.ID, RoutineInput{
		Name: "Deploy alert", Cron: "", Timezone: "", Prompt: "Triage deploy.", TriggerKind: TriggerWebhook, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if whOnly.TriggerKind != TriggerWebhook || whOnly.Cron != "" || whOnly.NextRunAt != "" {
		t.Fatalf("whOnly = %+v", whOnly)
	}

	// Toggling webhook-only routine off and on succeeds without cron.
	if _, err := s.SetRoutineEnabled(ctx, u.ID, whOnly.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRoutineEnabled(ctx, u.ID, whOnly.ID, true); err != nil {
		t.Fatal(err)
	}

	// Both routine requires cron and gets scheduled.
	both, err := s.CreateRoutine(ctx, u.ID, agent.ID, RoutineInput{
		Name: "Hybrid check", Cron: "0 8 * * *", Timezone: "UTC", Prompt: "Check hybrid.", TriggerKind: TriggerBoth, Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if both.TriggerKind != TriggerBoth || both.NextRunAt == "" {
		t.Fatalf("both = %+v", both)
	}

	cur = time.Date(2026, 11, 12, 8, 1, 0, 0, time.UTC)
	claimed, err := s.ClaimDue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 1 || claimed[0].RoutineID != both.ID {
		t.Fatalf("ClaimDue got %+v, want only %s", claimed, both.ID)
	}
}

func TestRoutineWebhookCRUDRotateSecretEncryptAndIsolation(t *testing.T) {
	s := testWebhookStore(t)
	ctx := context.Background()
	userA, agentA := makeWebhookAgent(t, s, "wh-a@example.com", "User A", "BotA")
	userB, _ := makeWebhookAgent(t, s, "wh-b@example.com", "User B", "BotB")

	r, err := s.CreateRoutine(ctx, userA.ID, agentA.ID, RoutineInput{
		Name: "Build hook", TriggerKind: TriggerWebhook, Prompt: "Inspect build failure.", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	wh, rawTok, err := s.CreateRoutineWebhook(ctx, userA.ID, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rawTok == "" || wh.SigFormat != WebhookSigNone || wh.HasSecret || wh.RateLimitPerMin != DefaultWebhookRateLimit {
		t.Fatalf("created webhook = %+v tokLen=%d", wh, len(rawTok))
	}

	// Raw token must never be stored in plaintext.
	var storedHash string
	if err := s.db.QueryRow(`SELECT token_hash FROM routine_webhooks WHERE id = ?`, wh.ID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if storedHash == rawTok || strings.Contains(storedHash, rawTok) || len(storedHash) != 64 {
		t.Fatalf("token_hash not a sha256 hex digest: %q", storedHash)
	}

	// Lookup resolves active token.
	gotWH, secret, err := s.LookupWebhookByToken(ctx, rawTok)
	if err != nil || gotWH.ID != wh.ID || secret != "" {
		t.Fatalf("lookup = %+v %q %v", gotWH, secret, err)
	}

	// Enabling HMAC without a secret must fail.
	if _, err := s.UpdateRoutineWebhook(ctx, userA.ID, r.ID, WebhookConfigInput{
		SigFormat: WebhookSigHMACSHA256, RateLimitPerMin: 15,
	}); err != ErrInvalid {
		t.Fatalf("missing secret = %v, want ErrInvalid", err)
	}

	// Save encrypted signing secret.
	const signingSecret = "demo-signing-secret-value-42"
	updated, err := s.UpdateRoutineWebhook(ctx, userA.ID, r.ID, WebhookConfigInput{
		SigFormat:       WebhookSigSHA256Pref,
		SigHeader:       "X-Custom-Sig",
		SigningSecret:   signingSecret,
		RateLimitPerMin: 25,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.HasSecret || updated.SigFormat != WebhookSigSHA256Pref || updated.SigHeader != "X-Custom-Sig" || updated.RateLimitPerMin != 25 {
		t.Fatalf("updated = %+v", updated)
	}

	// Ciphertext on disk must not contain plaintext secret.
	var ct []byte
	if err := s.db.QueryRow(`SELECT signing_secret_ct FROM routine_webhooks WHERE id = ?`, wh.ID).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	if len(ct) == 0 || strings.Contains(string(ct), signingSecret) {
		t.Fatalf("signing secret not sealed at rest")
	}

	// GetRoutineWebhook returns metadata only; LookupWebhookByToken decrypts secret.
	meta, err := s.GetRoutineWebhook(ctx, userA.ID, r.ID)
	if err != nil || !meta.HasSecret {
		t.Fatalf("GetRoutineWebhook = %+v %v", meta, err)
	}
	_, decrypted, err := s.LookupWebhookByToken(ctx, rawTok)
	if err != nil || decrypted != signingSecret {
		t.Fatalf("LookupWebhookByToken secret = %q %v", decrypted, err)
	}

	// Rotate invalidates old token and preserves signature settings and secret.
	rotWH, newTok, err := s.RotateRoutineWebhook(ctx, userA.ID, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if newTok == rawTok || rotWH.RotatedAt == "" || !rotWH.HasSecret || rotWH.SigFormat != WebhookSigSHA256Pref {
		t.Fatalf("rotated = %+v", rotWH)
	}
	if _, _, err := s.LookupWebhookByToken(ctx, rawTok); err != ErrNotFound {
		t.Fatalf("old token lookup = %v, want ErrNotFound", err)
	}
	_, decrypted2, err := s.LookupWebhookByToken(ctx, newTok)
	if err != nil || decrypted2 != signingSecret {
		t.Fatalf("new token lookup = %q %v", decrypted2, err)
	}

	// Cross-user isolation: User B cannot read or mutate User A's webhook.
	if _, err := s.GetRoutineWebhook(ctx, userB.ID, r.ID); err != ErrNotFound {
		t.Fatalf("userB get = %v, want ErrNotFound", err)
	}
	if _, err := s.UpdateRoutineWebhook(ctx, userB.ID, r.ID, WebhookConfigInput{SigFormat: WebhookSigNone, RateLimitPerMin: 10}); err != ErrNotFound {
		t.Fatalf("userB update = %v, want ErrNotFound", err)
	}
	if _, _, err := s.RotateRoutineWebhook(ctx, userB.ID, r.ID); err != ErrNotFound {
		t.Fatalf("userB rotate = %v, want ErrNotFound", err)
	}
	if err := s.RevokeRoutineWebhook(ctx, userB.ID, r.ID); err != ErrNotFound {
		t.Fatalf("userB revoke = %v, want ErrNotFound", err)
	}
	if _, _, err := s.ClaimWebhook(ctx, userB.ID, r.ID, "k1", "{}"); err != ErrNotFound {
		t.Fatalf("userB claim = %v, want ErrNotFound", err)
	}

	// Disabled routine returns ErrNotFound on lookup.
	if _, err := s.SetRoutineEnabled(ctx, userA.ID, r.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.LookupWebhookByToken(ctx, newTok); err != ErrNotFound {
		t.Fatalf("disabled routine lookup = %v, want ErrNotFound", err)
	}
	if _, err := s.SetRoutineEnabled(ctx, userA.ID, r.ID, true); err != nil {
		t.Fatal(err)
	}

	// Revoke invalidates token.
	if err := s.RevokeRoutineWebhook(ctx, userA.ID, r.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.LookupWebhookByToken(ctx, newTok); err != ErrNotFound {
		t.Fatalf("revoked token lookup = %v, want ErrNotFound", err)
	}
}

func TestClaimWebhookDedupeAndBusyQueue(t *testing.T) {
	s := testWebhookStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	s.SetNow(func() time.Time { return now })

	u, agent := makeWebhookAgent(t, s, "wh-claim@example.com", "Alex", "Atlas")
	r, err := s.CreateRoutine(ctx, u.ID, agent.ID, RoutineInput{
		Name: "Incident hook", TriggerKind: TriggerWebhook, Prompt: "Investigate alert.", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateRoutineWebhook(ctx, u.ID, r.ID); err != nil {
		t.Fatal(err)
	}

	rr1, deduped, err := s.ClaimWebhook(ctx, u.ID, r.ID, "delivery-1", `{"event":"alert","payload":"cpu high"}`)
	if err != nil {
		t.Fatal(err)
	}
	if deduped || !rr1.Launch || rr1.Source != RoutineSourceWebhook || rr1.Status != RoutineRunning || rr1.DeliveryKey != "delivery-1" {
		t.Fatalf("rr1 = %+v deduped=%v", rr1, deduped)
	}

	// Duplicate delivery key returns existing row without incrementing trigger_count.
	rrDup, deduped, err := s.ClaimWebhook(ctx, u.ID, r.ID, "delivery-1", `{"event":"alert","payload":"cpu high"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !deduped || rrDup.ID != rr1.ID {
		t.Fatalf("rrDup = %+v deduped=%v", rrDup, deduped)
	}
	wh, err := s.GetRoutineWebhook(ctx, u.ID, r.ID)
	if err != nil || wh.TriggerCount != 1 || wh.LastTriggeredAt == "" {
		t.Fatalf("webhook stats after dedupe = %+v %v", wh, err)
	}

	// Second distinct delivery while agent is busy queues cleanly.
	rr2, deduped, err := s.ClaimWebhook(ctx, u.ID, r.ID, "delivery-2", `{"event":"alert","payload":"disk full"}`)
	if err != nil {
		t.Fatal(err)
	}
	if deduped || rr2.Launch || rr2.Status != RoutineQueued || rr2.ID == rr1.ID {
		t.Fatalf("rr2 = %+v deduped=%v", rr2, deduped)
	}
	wh, err = s.GetRoutineWebhook(ctx, u.ID, r.ID)
	if err != nil || wh.TriggerCount != 2 {
		t.Fatalf("webhook stats after second claim = %+v %v", wh, err)
	}
}
