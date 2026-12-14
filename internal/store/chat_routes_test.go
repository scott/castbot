package store

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/scott/castbot/internal/auth"
)

func testChatRouteStore(t *testing.T) *Store {
	t.Helper()
	s := testStore(t)
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 11)
	}
	if err := s.SetSecretsKey(key); err != nil {
		t.Fatal(err)
	}
	return s
}

func makeChatAgent(t *testing.T, s *Store, email, userName, agentName string) (User, Agent, Thread) {
	t.Helper()
	ctx := context.Background()
	u := makeUser(t, s, email, userName)
	sec, err := s.SystemSection(ctx, u.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, th, err := s.CreateAgent(ctx, u.ID, AgentInput{SectionID: sec.ID, Name: agentName, Title: "Helper", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	return u, agent, th
}

func TestMigrateV46FromV45PreservesThreadsAndAllowsExternal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade46.db")
	opt := Options{Argon: auth.Params{Time: 1, Memory: 8 * 1024, Threads: 1, KeyLen: 32}}
	s, err := Open(path, opt)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	u, agent, dm := makeChatAgent(t, s, "mig46@example.com", "Alex", "Atlas")
	if _, err := s.CreateMessage(ctx, u.ID, dm.ID, "user", u.ID, "keep this thread"); err != nil {
		t.Fatal(err)
	}

	// Simulate a v45 database before v46 ran.
	if _, err := s.db.Exec(`
DROP TABLE chat_inbound_runs;
DROP TABLE chat_inbound_dedupe;
DROP TABLE chat_thread_links;
DROP TABLE chat_routes;
CREATE TABLE threads_v45 (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('dm', 'group', 'routine', 'cli', 'agent_dm', 'agent_chat')),
  agent_id TEXT,
  title TEXT NOT NULL DEFAULT '',
  cast_session_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  job_id TEXT NOT NULL DEFAULT ''
);
INSERT INTO threads_v45(id, workspace_id, user_id, kind, agent_id, title, cast_session_id, created_at, job_id)
SELECT id, workspace_id, user_id, kind, agent_id, title, cast_session_id, created_at, job_id FROM threads;
DROP TABLE threads;
ALTER TABLE threads_v45 RENAME TO threads;
CREATE INDEX idx_threads_user ON threads(user_id, agent_id);
CREATE UNIQUE INDEX idx_threads_cli_session ON threads(user_id, agent_id, cast_session_id) WHERE kind = 'cli' AND cast_session_id != '';
CREATE INDEX idx_threads_job ON threads(user_id, job_id);
DELETE FROM schema_migrations WHERE version = 46;
`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s2, err := Open(path, opt)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	has, err := s2.SchemaHas(ctx, 46)
	if err != nil || !has {
		t.Fatalf("schema 46 missing: %v %v", has, err)
	}
	preserved, err := s2.GetThread(ctx, u.ID, dm.ID)
	if err != nil || preserved.Kind != "dm" || preserved.AgentID != agent.ID {
		t.Fatalf("preserved thread = %+v, err = %v", preserved, err)
	}
	ext, err := s2.CreateThread(ctx, u.ID, ThreadKindExternal, agent.ID, "External Slack")
	if err != nil {
		t.Fatalf("create external thread after migration: %v", err)
	}
	if ext.Kind != ThreadKindExternal {
		t.Fatalf("ext.Kind = %q, want %q", ext.Kind, ThreadKindExternal)
	}
}

func TestChatRouteCRUDAndEncryptionAtRest(t *testing.T) {
	s := testChatRouteStore(t)
	ctx := context.Background()
	u, agent, _ := makeChatAgent(t, s, "route-crud@example.com", "Alex", "Atlas")

	signingPlain := "demo-slack-signing-value-for-test"
	webhookPlain := "demo-telegram-header-value-for-test"

	created, err := s.CreateChatRoute(ctx, u.ID, ChatRouteInput{
		Provider:        ChatProviderSlack,
		RouteKey:        "route-demo-1",
		AgentID:         agent.ID,
		ExternalScopeID: "T100:C200",
		AllowedSenders:  []string{"U111", " U222 ", "U111", ""},
		ReplyMode:       ChatReplyModeThread,
		ApprovalPolicy:  ApprovalDeny,
		Transport:       ChatTransportWebhook,
		Enabled:         true,
		SigningSecret:   signingPlain,
		WebhookSecret:   webhookPlain,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.WorkspaceID != u.WorkspaceID || created.UserID != u.ID {
		t.Fatalf("owner cols = %+v", created)
	}
	if !created.HasSigningSecret || !created.HasWebhookSecret || !created.Enabled {
		t.Fatalf("flags = %+v", created)
	}
	if len(created.AllowedSenders) != 2 || created.AllowedSenders[0] != "U111" || created.AllowedSenders[1] != "U222" {
		t.Fatalf("allowed senders = %#v", created.AllowedSenders)
	}

	// Verify signing secret is encrypted at rest and webhook secret is stored as SHA-256 hash only.
	var ct, nonce []byte
	var storedHash string
	if err := s.db.QueryRow(`SELECT signing_secret_ct, signing_secret_nonce, webhook_secret_hash FROM chat_routes WHERE id = ?`, created.ID).Scan(&ct, &nonce, &storedHash); err != nil {
		t.Fatal(err)
	}
	if len(ct) == 0 || len(nonce) == 0 || bytes.Contains(ct, []byte(signingPlain)) {
		t.Fatalf("signing secret not sealed at rest")
	}
	if storedHash != tokenHash(webhookPlain) || storedHash == webhookPlain {
		t.Fatalf("webhook hash mismatch")
	}

	// Duplicate route_key fails with ErrConflict.
	if _, err := s.CreateChatRoute(ctx, u.ID, ChatRouteInput{
		Provider: ChatProviderSlack,
		RouteKey: "route-demo-1",
		AgentID:  agent.ID,
		Enabled:  true,
	}); err != ErrConflict {
		t.Fatalf("duplicate route key err = %v, want ErrConflict", err)
	}

	// LookupChatRouteByKey returns decrypted signing secret and webhook secret hash.
	got, gotSigning, gotWebhookHash, err := s.LookupChatRouteByKey(ctx, "route-demo-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != created.ID || gotSigning != signingPlain || gotWebhookHash != tokenHash(webhookPlain) {
		t.Fatalf("lookup mismatch: id=%q signingOk=%v hashOk=%v", got.ID, gotSigning == signingPlain, gotWebhookHash == tokenHash(webhookPlain))
	}

	// Update preserves secrets when omitted and updates mutable fields.
	updated, err := s.UpdateChatRoute(ctx, u.ID, created.ID, ChatRouteInput{
		Provider:        ChatProviderSlack,
		AgentID:         agent.ID,
		ExternalScopeID: "T100:C300",
		AllowedSenders:  []string{"U333"},
		ReplyMode:       ChatReplyModeChannel,
		ApprovalPolicy:  ApprovalWait,
		Transport:       ChatTransportSocket,
		Enabled:         false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Enabled || updated.ReplyMode != ChatReplyModeChannel || updated.ApprovalPolicy != ApprovalWait || updated.Transport != ChatTransportSocket {
		t.Fatalf("updated = %+v", updated)
	}
	if !updated.HasSigningSecret || !updated.HasWebhookSecret {
		t.Fatalf("secrets unexpectedly cleared on update")
	}

	// Clear secrets explicitly.
	cleared, err := s.UpdateChatRoute(ctx, u.ID, created.ID, ChatRouteInput{
		AgentID:            agent.ID,
		AllowedSenders:     []string{"U333"},
		ClearSigningSecret: true,
		ClearWebhookSecret: true,
		Enabled:            true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.HasSigningSecret || cleared.HasWebhookSecret {
		t.Fatalf("expected secrets cleared: %+v", cleared)
	}

	// ListChatRoutes returns the live route.
	list, err := s.ListChatRoutes(ctx, u.ID)
	if err != nil || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list = %+v, err = %v", list, err)
	}

	// Soft-delete hides route from Get, List, and Lookup.
	if err := s.DeleteChatRoute(ctx, u.ID, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetChatRoute(ctx, u.ID, created.ID); err != ErrNotFound {
		t.Fatalf("get deleted = %v, want ErrNotFound", err)
	}
	if _, _, _, err := s.LookupChatRouteByKey(ctx, "route-demo-1"); err != ErrNotFound {
		t.Fatalf("lookup deleted = %v, want ErrNotFound", err)
	}
	list, err = s.ListChatRoutes(ctx, u.ID)
	if err != nil || len(list) != 0 {
		t.Fatalf("list after delete = %d, err = %v", len(list), err)
	}
}

func TestClaimChatEventDedupeAndPruning(t *testing.T) {
	s := testChatRouteStore(t)
	ctx := context.Background()
	cur := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	s.SetNow(func() time.Time { return cur })

	ok, err := s.ClaimChatEvent(ctx, "r1", "ev-1", cur.Add(-24*time.Hour))
	if err != nil || !ok {
		t.Fatalf("first claim = %v, %v", ok, err)
	}
	ok, err = s.ClaimChatEvent(ctx, "r1", "ev-1", cur.Add(-24*time.Hour))
	if err != nil || ok {
		t.Fatalf("duplicate claim = %v, %v", ok, err)
	}
	// Same event ID on a different route is distinct.
	ok, err = s.ClaimChatEvent(ctx, "r2", "ev-1", cur.Add(-24*time.Hour))
	if err != nil || !ok {
		t.Fatalf("other route claim = %v, %v", ok, err)
	}

	// Advance clock by 25 hours so pruning removes the old rows.
	cur = cur.Add(25 * time.Hour)
	ok, err = s.ClaimChatEvent(ctx, "r1", "ev-2", cur.Add(-24*time.Hour))
	if err != nil || !ok {
		t.Fatalf("new claim = %v, %v", ok, err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM chat_inbound_dedupe`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("dedupe count after prune = %d, want 1", count)
	}
}

func TestResolveOrCreateExternalThreadAndAgentSwitch(t *testing.T) {
	s := testChatRouteStore(t)
	ctx := context.Background()
	u, atlas, _ := makeChatAgent(t, s, "ext-th@example.com", "Alex", "Atlas")
	sec, err := s.SystemSection(ctx, u.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	scout, _, err := s.CreateAgent(ctx, u.ID, AgentInput{SectionID: sec.ID, Name: "Scout", Title: "Research", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	route, err := s.CreateChatRoute(ctx, u.ID, ChatRouteInput{
		Provider:       ChatProviderSlack,
		AgentID:        atlas.ID,
		AllowedSenders: []string{"U1"},
		Enabled:        true,
	})
	if err != nil {
		t.Fatal(err)
	}

	th1, err := s.ResolveOrCreateExternalThread(ctx, u.ID, route.ID, atlas.ID, "C123:1700.001", "Slack thread")
	if err != nil {
		t.Fatal(err)
	}
	if th1.Kind != ThreadKindExternal || th1.AgentID != atlas.ID {
		t.Fatalf("th1 = %+v", th1)
	}
	th2, err := s.ResolveOrCreateExternalThread(ctx, u.ID, route.ID, atlas.ID, "C123:1700.001", "Slack thread")
	if err != nil {
		t.Fatal(err)
	}
	if th2.ID != th1.ID {
		t.Fatalf("expected idempotent thread resolution: got %q want %q", th2.ID, th1.ID)
	}

	// Switching target agent on the same external thread creates a thread owned by Scout.
	scoutTh, err := s.ResolveOrCreateExternalThread(ctx, u.ID, route.ID, scout.ID, "C123:1700.001", "Slack thread")
	if err != nil {
		t.Fatal(err)
	}
	if scoutTh.ID == th1.ID || scoutTh.AgentID != scout.ID || scoutTh.Kind != ThreadKindExternal {
		t.Fatalf("scoutTh = %+v (atlas thread %q)", scoutTh, th1.ID)
	}
	scoutTh2, err := s.ResolveOrCreateExternalThread(ctx, u.ID, route.ID, scout.ID, "C123:1700.001", "Slack thread")
	if err != nil || scoutTh2.ID != scoutTh.ID {
		t.Fatalf("scout idempotent = %+v, err = %v", scoutTh2, err)
	}

	// Deleting a thread cleans up its link so a subsequent resolve creates a fresh thread.
	if err := s.DeleteThread(ctx, u.ID, th1.ID); err != nil {
		t.Fatal(err)
	}
	th3, err := s.ResolveOrCreateExternalThread(ctx, u.ID, route.ID, atlas.ID, "C123:1700.001", "Slack thread")
	if err != nil || th3.ID == th1.ID || th3.AgentID != atlas.ID {
		t.Fatalf("recreated thread = %+v, err = %v", th3, err)
	}
}

func TestChatInboundRunLifecycle(t *testing.T) {
	s := testChatRouteStore(t)
	ctx := context.Background()
	u, agent, _ := makeChatAgent(t, s, "inbound-run@example.com", "Alex", "Atlas")
	route, err := s.CreateChatRoute(ctx, u.ID, ChatRouteInput{
		Provider:       ChatProviderTelegram,
		AgentID:        agent.ID,
		AllowedSenders: []string{"42"},
		ApprovalPolicy: ApprovalWait,
		Enabled:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	th, err := s.ResolveOrCreateExternalThread(ctx, u.ID, route.ID, agent.ID, "chat:42", "Telegram")
	if err != nil {
		t.Fatal(err)
	}
	runRow, err := s.CreateRun(ctx, u.ID, th.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.CreateChatInboundRun(ctx, u.ID, ChatInboundRun{
		RunID:             runRow.ID,
		RouteID:           route.ID,
		Provider:          ChatProviderTelegram,
		ExternalChannelID: "42",
		ExternalThreadKey: "chat:42",
		ReplyToMessageID:  "99",
		ApprovalPolicy:    ApprovalWait,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.RunID != runRow.ID || rec.ReplySentAt != "" || rec.ReplyError != "" {
		t.Fatalf("rec = %+v", rec)
	}
	if err := s.MarkChatInboundReplyError(ctx, u.ID, runRow.ID, "temporary send failure"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetChatInboundRun(ctx, u.ID, runRow.ID)
	if err != nil || got.ReplyError != "temporary send failure" || got.ReplySentAt != "" {
		t.Fatalf("after error = %+v, err = %v", got, err)
	}
	if err := s.MarkChatInboundReplySent(ctx, u.ID, runRow.ID); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetChatInboundRun(ctx, u.ID, runRow.ID)
	if err != nil || got.ReplySentAt == "" || got.ReplyError != "" {
		t.Fatalf("after sent = %+v, err = %v", got, err)
	}
}

func TestChatRoutesStrictCrossUserIsolation(t *testing.T) {
	s := testChatRouteStore(t)
	ctx := context.Background()
	userA, agentA, _ := makeChatAgent(t, s, "iso-a@example.com", "User A", "Atlas")
	userB, agentB, _ := makeChatAgent(t, s, "iso-b@example.com", "User B", "Beta")

	routeA, err := s.CreateChatRoute(ctx, userA.ID, ChatRouteInput{
		Provider:       ChatProviderSlack,
		AgentID:        agentA.ID,
		AllowedSenders: []string{"U-A"},
		Enabled:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	thA, err := s.ResolveOrCreateExternalThread(ctx, userA.ID, routeA.ID, agentA.ID, "C1:ts1", "Slack A")
	if err != nil {
		t.Fatal(err)
	}
	runA, err := s.CreateRun(ctx, userA.ID, thA.ID, agentA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateChatInboundRun(ctx, userA.ID, ChatInboundRun{
		RunID:             runA.ID,
		RouteID:           routeA.ID,
		Provider:          ChatProviderSlack,
		ExternalChannelID: "C1",
		ExternalThreadKey: "C1:ts1",
		ApprovalPolicy:    ApprovalWait,
	}); err != nil {
		t.Fatal(err)
	}

	// User B cannot read, list, update, delete, or create against User A's rows.
	if _, err := s.GetChatRoute(ctx, userB.ID, routeA.ID); err != ErrNotFound {
		t.Fatalf("userB GetChatRoute = %v, want ErrNotFound", err)
	}
	if listB, err := s.ListChatRoutes(ctx, userB.ID); err != nil || len(listB) != 0 {
		t.Fatalf("userB ListChatRoutes = %d, err = %v", len(listB), err)
	}
	if _, err := s.UpdateChatRoute(ctx, userB.ID, routeA.ID, ChatRouteInput{AgentID: agentB.ID, Enabled: false}); err != ErrNotFound {
		t.Fatalf("userB UpdateChatRoute = %v, want ErrNotFound", err)
	}
	if err := s.DeleteChatRoute(ctx, userB.ID, routeA.ID); err != ErrNotFound {
		t.Fatalf("userB DeleteChatRoute = %v, want ErrNotFound", err)
	}
	if _, err := s.CreateChatRoute(ctx, userB.ID, ChatRouteInput{Provider: ChatProviderSlack, AgentID: agentA.ID, Enabled: true}); err != ErrNotFound {
		t.Fatalf("userB CreateChatRoute on userA agent = %v, want ErrNotFound", err)
	}
	if _, err := s.ResolveOrCreateExternalThread(ctx, userB.ID, routeA.ID, agentB.ID, "C1:ts1", "Steal"); err != ErrNotFound {
		t.Fatalf("userB ResolveOrCreateExternalThread = %v, want ErrNotFound", err)
	}
	if _, err := s.GetChatInboundRun(ctx, userB.ID, runA.ID); err != ErrNotFound {
		t.Fatalf("userB GetChatInboundRun = %v, want ErrNotFound", err)
	}
	if err := s.MarkChatInboundReplySent(ctx, userB.ID, runA.ID); err != ErrNotFound {
		t.Fatalf("userB MarkChatInboundReplySent = %v, want ErrNotFound", err)
	}
	if err := s.MarkChatInboundReplyError(ctx, userB.ID, runA.ID, "nope"); err != ErrNotFound {
		t.Fatalf("userB MarkChatInboundReplyError = %v, want ErrNotFound", err)
	}
}
