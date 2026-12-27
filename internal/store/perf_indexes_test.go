package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scott/castbot/internal/auth"
)

func TestMigrateV51IndexesAndQueryPlans(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 51`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("schema_migrations v51: n=%d err=%v", n, err)
	}

	// Verify redundant prefix indexes were dropped.
	for _, dropped := range []string{"idx_conn_settings_user", "idx_conn_policy_user", "idx_file_cache_user"} {
		cols, err := s.indexColumns(dropped)
		if err != nil {
			t.Fatal(err)
		}
		if len(cols) != 0 {
			t.Fatalf("expected redundant index %s to be dropped, got %v", dropped, cols)
		}
	}

	// Verify critical hot-path queries avoid full table scans.
	checks := []struct {
		name  string
		query string
		args  []any
	}{
		{
			name:  "ListUnconfirmed",
			query: approvalSelect + ` WHERE a.origin = 'web' AND a.status IN ('approved', 'denied') AND a.decided_at != '' AND a.decided_at <= ? AND (a.sent = 0 OR a.audited = 0) ORDER BY a.decided_at, a.id`,
			args:  []any{"2026-01-01T00:00:00Z"},
		},
		{
			name:  "ExpireDueCheck",
			query: `SELECT EXISTS(SELECT 1 FROM approvals WHERE status = 'pending' AND origin = 'web' AND expires_at <= ?)`,
			args:  []any{"2026-01-01T00:00:00Z"},
		},
		{
			name:  "ClaimDueCheck",
			query: `SELECT EXISTS(SELECT 1 FROM routines WHERE enabled = 1 AND deleted_at IS NULL AND trigger_kind IN ('schedule', 'both') AND next_run_at IS NOT NULL AND next_run_at != '' AND next_run_at <= ?)`,
			args:  []any{"2026-01-01T00:00:00Z"},
		},
		{
			name:  "UnstartedRoutineRuns",
			query: routineRunSelect + ` WHERE status IN ('running', 'late') AND (run_id IS NULL OR run_id = '') AND finished_at IS NULL ORDER BY scheduled_for, id`,
		},
		{
			name:  "UserMessageForRun",
			query: `SELECT id FROM messages WHERE user_id = ? AND run_id = ? AND author_kind = 'user' ORDER BY created_at, rowid LIMIT 1`,
			args:  []any{"u1", "r1"},
		},
		{
			name:  "OpenRun",
			query: `SELECT id, thread_id FROM runs WHERE user_id = ? AND agent_id = ? AND status IN ('queued', 'streaming', 'waiting_approval') ORDER BY started_at DESC LIMIT 1`,
			args:  []any{"u1", "a1"},
		},
		{
			name:  "ConsumeToolApproval",
			query: `SELECT a.id, a.workspace_id FROM approvals a JOIN runs r ON r.id = a.run_id AND r.user_id = a.user_id WHERE a.user_id = ? AND r.agent_id = ? AND a.tool = ? AND a.status = 'approved' AND a.origin = 'web' AND a.decided_at >= ? AND NOT EXISTS (SELECT 1 FROM approval_uses u WHERE u.approval_id = a.id AND u.user_id = ?) ORDER BY a.decided_at DESC LIMIT 1`,
			args:  []any{"u1", "a1", "bash", "2026-01-01T00:00:00Z", "u1"},
		},
		{
			name:  "ModelSpendIn",
			query: `SELECT COALESCE(SUM(cost_micro), 0) FROM model_usage WHERE user_id = ? AND workspace_id = ? AND created_at >= ? AND created_at < ?`,
			args:  []any{"u1", "w1", "2026-01-01T00:00:00Z", "2026-02-01T00:00:00Z"},
		},
		{
			name:  "RoutineRunByThread",
			query: routineRunSelect + ` WHERE user_id = ? AND thread_id = ? AND thread_id IS NOT NULL AND thread_id != ''`,
			args:  []any{"u1", "t1"},
		},
		{
			name:  "RoutineRunByRun",
			query: routineRunSelect + ` WHERE user_id = ? AND run_id = ? AND run_id IS NOT NULL AND run_id != ''`,
			args:  []any{"u1", "r1"},
		},
		{
			name:  "LookupEmailTriggerByToken",
			query: `SELECT t.id FROM routine_email_triggers t JOIN routines r ON r.id = t.routine_id AND r.user_id = t.user_id WHERE t.token_hash = ? AND t.token_hash != '' AND t.mode = 'webhook' AND t.revoked_at = '' AND r.deleted_at IS NULL AND r.enabled = 1 AND r.trigger_kind = 'email' LIMIT 1`,
			args:  []any{"tokhash"},
		},
		{
			name:  "ClaimWebhookDedupe",
			query: routineRunSelect + ` WHERE user_id = ? AND routine_id = ? AND delivery_key = ? AND delivery_key != '' LIMIT 1`,
			args:  []any{"u1", "rt1", "dk1"},
		},
		{
			name:  "NextQueuedRun",
			query: `SELECT id FROM runs WHERE user_id = ? AND agent_id = ? AND status IN ('queued', 'streaming', 'waiting_approval') AND status = 'queued' ORDER BY started_at, id LIMIT 1`,
			args:  []any{"u1", "a1"},
		},
		{
			name:  "AgentBySlug",
			query: `SELECT user_id, id FROM agents WHERE cli_slug = ? AND cli_slug != '' AND deleted_at IS NULL`,
			args:  []any{"bot-slug"},
		},
		{
			name:  "BatchByDelivery",
			query: `SELECT id FROM agent_batches WHERE user_id = ? AND delivery_message_id = ? AND delivery_message_id != ''`,
			args:  []any{"u1", "m1"},
		},
		{
			name:  "CLIThreadLookup",
			query: `SELECT id FROM threads WHERE user_id = ? AND agent_id = ? AND kind = 'cli' AND cast_session_id = ? AND cast_session_id != ''`,
			args:  []any{"u1", "a1", "sess1"},
		},
		{
			name:  "JournalDecision",
			query: `SELECT decision FROM journal_entries WHERE agent_vm_id = ? AND user_id = ? AND agent_id = ? AND request_id = ? AND request_id != '' AND kind = 'decision' AND decision != '' ORDER BY seq DESC LIMIT 1`,
			args:  []any{"vm1", "u1", "a1", "req1"},
		},
		{
			name:  "FinishRunJournalStream",
			query: `SELECT j.seq, j.agent_vm_id FROM journal_entries j WHERE j.user_id = ? AND j.agent_id = ? AND j.agent_vm_id = ? AND j.kind = 'reply' AND j.stream_id = ? AND j.stream_id != '' ORDER BY j.seq LIMIT 1`,
			args:  []any{"u1", "a1", "vm1", "run1"},
		},
		{
			name:  "ClaimDueNotificationDeliveries",
			query: `SELECT id FROM notification_deliveries WHERE status = 'pending' AND next_attempt_at <= ? ORDER BY next_attempt_at, created_at, id LIMIT 10`,
			args:  []any{"2026-01-01T00:00:00Z"},
		},
	}

	// Verify partial indexes are explicitly chosen for the fixed queries above.
	mustUseIndex := map[string]string{
		"RoutineRunByThread":             "idx_routine_runs_thread",
		"RoutineRunByRun":                "idx_routine_runs_run",
		"LookupEmailTriggerByToken":      "idx_routine_email_token",
		"ClaimWebhookDedupe":             "idx_routine_runs_delivery",
		"NextQueuedRun":                  "idx_runs_open_user",
		"AgentBySlug":                    "idx_agents_slug",
		"BatchByDelivery":                "idx_agent_batches_delivery",
		"CLIThreadLookup":                "idx_threads_cli_session",
		"JournalDecision":                "idx_journal_vm_request",
		"FinishRunJournalStream":         "idx_journal_vm_stream",
		"ClaimDueNotificationDeliveries": "idx_notification_deliveries_pending",
	}

	for _, tc := range checks {
		rows, err := s.readDB().QueryContext(ctx, "EXPLAIN QUERY PLAN "+tc.query, tc.args...)
		if err != nil {
			t.Fatalf("%s explain failed: %v", tc.name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		joined := strings.Join(plan, " | ")
		for _, line := range plan {
			if strings.HasPrefix(line, "SCAN ") && line != "SCAN CONSTANT ROW" && !strings.Contains(line, "USING INDEX") && !strings.Contains(line, "USING COVERING INDEX") {
				t.Errorf("%s did full table scan: %s", tc.name, joined)
			}
		}
		if wantIdx, ok := mustUseIndex[tc.name]; ok && !strings.Contains(joined, wantIdx) {
			t.Errorf("%s did not use expected partial index %s: %s", tc.name, wantIdx, joined)
		}
	}
}

func TestApprovalsAuditedFlagAndListUnconfirmed(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s.SetNow(func() time.Time { return now })

	u := makeUser(t, s, "audit-flag@example.com", "Audit User")
	sec, err := s.CreateSection(ctx, u.ID, "Agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, thread, err := s.CreateAgent(ctx, u.ID, AgentInput{SectionID: sec.ID, Name: "Bot", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	runRow, err := s.CreateRun(ctx, u.ID, thread.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	ap, err := s.RecordPermission(ctx, u.ID, runRow.ID, json.RawMessage(`{"id":"req-1","tool":"bash","arguments":{"cmd":"ls"}}`), now.Add(5*time.Minute), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ClaimDecision(ctx, u.ID, ap.ID, runRow.ID, "approved", u.ID); err != nil || !ok {
		t.Fatalf("claim: ok=%v err=%v", ok, err)
	}
	// Before sent+audited, ListUnconfirmed must include it.
	unconf, err := s.ListUnconfirmed(ctx, now.Add(time.Minute))
	if err != nil || len(unconf) != 1 || unconf[0].ID != ap.ID {
		t.Fatalf("expected 1 unconfirmed, got %v err=%v", unconf, err)
	}
	if err := s.MarkSent(ctx, u.ID, ap.ID); err != nil {
		t.Fatal(err)
	}
	// Sent without audit is still unconfirmed.
	unconf, err = s.ListUnconfirmed(ctx, now.Add(time.Minute))
	if err != nil || len(unconf) != 1 {
		t.Fatalf("expected 1 unconfirmed before audit, got %v err=%v", unconf, err)
	}
	if err := s.WriteDecisionAudit(ctx, u.ID, ap.ID, "approval.approved", "user", u.ID); err != nil {
		t.Fatal(err)
	}
	// Once both sent=1 and audited=1, ListUnconfirmed returns 0 rows.
	unconf, err = s.ListUnconfirmed(ctx, now.Add(time.Minute))
	if err != nil || len(unconf) != 0 {
		t.Fatalf("expected 0 unconfirmed after audit, got %v err=%v", unconf, err)
	}
}

func TestPerfBatchedQueriesUserScoping(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	a := makeUser(t, s, "scope-a@example.com", "User A")
	b := makeUser(t, s, "scope-b@example.com", "User B")
	secA, err := s.CreateSection(ctx, a.ID, "Agents")
	if err != nil {
		t.Fatal(err)
	}
	agentA, threadA, err := s.CreateAgent(ctx, a.ID, AgentInput{SectionID: secA.ID, Name: "BotA", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateMessage(ctx, a.ID, threadA.ID, "user", a.ID, "hello from A"); err != nil {
		t.Fatal(err)
	}

	// ListLiveVMs must not leak User A's VMs to User B.
	if vmsB, err := s.ListLiveVMs(ctx, b.ID); err != nil || len(vmsB) != 0 {
		t.Fatalf("user B saw user A vms: %v err=%v", vmsB, err)
	}
	_ = agentA

	// ThreadHasOrigin must not leak User A's thread messages to User B.
	if has, err := s.ThreadHasOrigin(ctx, b.ID, threadA.ID, "web"); err != nil || has {
		t.Fatalf("user B saw user A thread origin: has=%v err=%v", has, err)
	}
	if has, err := s.ThreadHasOrigin(ctx, a.ID, threadA.ID, "web"); err != nil || !has {
		t.Fatalf("user A missed own thread origin: has=%v err=%v", has, err)
	}

	// DistinctThreadUserAuthors must not leak User A's authors to User B.
	if authorsB, err := s.DistinctThreadUserAuthors(ctx, b.ID, threadA.ID); err != nil || len(authorsB) != 0 {
		t.Fatalf("user B saw user A authors: %v err=%v", authorsB, err)
	}
	if authorsA, err := s.DistinctThreadUserAuthors(ctx, a.ID, threadA.ID); err != nil || len(authorsA) != 1 || authorsA[0] != a.ID {
		t.Fatalf("user A authors mismatch: %v err=%v", authorsA, err)
	}

	// GetSessionWithUser must return both session and user cleanly.
	sess, err := s.CreateSession(ctx, a.ID, "ua-test", false)
	if err != nil {
		t.Fatal(err)
	}
	gotSess, gotUser, err := s.GetSessionWithUser(ctx, sess.ID)
	if err != nil || gotSess.ID != sess.ID || gotUser.ID != a.ID {
		t.Fatalf("GetSessionWithUser: sess=%v user=%v err=%v", gotSess, gotUser, err)
	}

	// ListMessagesPage must paginate chronologically and isolate users.
	for i := 0; i < 4; i++ {
		if _, err := s.CreateMessage(ctx, a.ID, threadA.ID, "user", a.ID, "msg-"+string(rune('0'+i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.ListMessagesPage(ctx, b.ID, threadA.ID, "", 2); err != ErrNotFound {
		t.Fatalf("user B read user A messages page: err=%v, want ErrNotFound", err)
	}
	page1, more1, err := s.ListMessagesPage(ctx, a.ID, threadA.ID, "", 2)
	if err != nil || len(page1) != 2 || !more1 {
		t.Fatalf("page1: len=%d more=%v err=%v", len(page1), more1, err)
	}
	if page1[0].Body != "msg-2" || page1[1].Body != "msg-3" {
		t.Fatalf("page1 order: %q, %q", page1[0].Body, page1[1].Body)
	}
	page2, more2, err := s.ListMessagesPage(ctx, a.ID, threadA.ID, page1[0].ID, 2)
	if err != nil || len(page2) != 2 || !more2 {
		t.Fatalf("page2: len=%d more=%v err=%v", len(page2), more2, err)
	}
	if page2[0].Body != "msg-0" || page2[1].Body != "msg-1" {
		t.Fatalf("page2 order: %q, %q", page2[0].Body, page2[1].Body)
	}
	page3, more3, err := s.ListMessagesPage(ctx, a.ID, threadA.ID, page2[0].ID, 2)
	if err != nil || len(page3) != 1 || more3 {
		t.Fatalf("page3: len=%d more=%v err=%v", len(page3), more3, err)
	}
	if page3[0].Body != "hello from A" {
		t.Fatalf("page3 body: %q", page3[0].Body)
	}
}

func TestListSharedOpenRunsScoping(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	owner := makeUser(t, s, "share-open-owner@example.com", "Owner")
	grantee := acceptMember(t, s, owner, "share-open-grantee@example.com", "Grantee")
	other := acceptMember(t, s, owner, "share-open-other@example.com", "Other")

	sec, err := s.CreateSection(ctx, owner.ID, "Agents")
	if err != nil {
		t.Fatal(err)
	}
	agent, dm, err := s.CreateAgent(ctx, owner.ID, AgentInput{SectionID: sec.ID, Name: "SharedBot", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ShareAgent(ctx, owner.ID, agent.ID, grantee.ID); err != nil {
		t.Fatal(err)
	}
	// Create an open run on the primary DM thread and another open run on a routine thread.
	dmRun, err := s.CreateRun(ctx, owner.ID, dm.ID, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherThread, err := s.CreateThread(ctx, owner.ID, "routine", agent.ID, "Nightly")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRun(ctx, owner.ID, otherThread.ID, agent.ID); err != nil {
		t.Fatal(err)
	}

	// Grantee sees only the DM open run on the shared bot.
	got, err := s.ListSharedOpenRuns(ctx, grantee.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[agent.ID].ID != dmRun.ID {
		t.Fatalf("grantee shared open runs = %#v, want dmRun %s", got, dmRun.ID)
	}

	// Non-grantee in the same workspace sees nothing.
	otherGot, err := s.ListSharedOpenRuns(ctx, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(otherGot) != 0 {
		t.Fatalf("non-grantee saw shared open runs: %#v", otherGot)
	}
}

func TestMigrateV58IndexesNoResurrectionAndPlans(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v58.db")
	opt := Options{Argon: auth.Params{Time: 1, Memory: 8 * 1024, Threads: 1, KeyLen: 32}}
	s1, err := Open(path, opt)
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}
	// Re-open the same database file to verify dropped redundant indexes are NOT resurrected.
	s, err := Open(path, opt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 58`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("schema_migrations v58: n=%d err=%v", n, err)
	}
	dropped := []string{
		"idx_conn_settings_user",
		"idx_conn_policy_user",
		"idx_file_cache_user",
		"idx_sessions_user",
		"idx_routines_user",
		"idx_agent_dispatches_batch",
		"idx_cli_tokens_user",
		"idx_chat_routes_user",
		"idx_files_user",
		"idx_bundles_user",
		"idx_notification_deliveries_due",
	}
	for _, idx := range dropped {
		cols, err := s.indexColumns(idx)
		if err != nil {
			t.Fatal(err)
		}
		if len(cols) != 0 {
			t.Fatalf("redundant index %s was resurrected on reopen: %v", idx, cols)
		}
	}

	ctx := context.Background()
	v58Plans := []struct {
		name    string
		query   string
		args    []any
		wantIdx string
	}{
		{
			name:    "BackfillDecisionToolMessages",
			query:   `SELECT m.id FROM messages m WHERE m.user_id = ? AND m.journal_seq = ? AND m.journal_seq IS NOT NULL`,
			args:    []any{"u1", 5},
			wantIdx: "idx_messages_user_journal_seq",
		},
		{
			name:    "ConsumeToolApprovalV58",
			query:   `SELECT a.id FROM approvals a WHERE a.user_id = ? AND a.tool = ? AND a.status = 'approved' AND a.origin = 'web' AND a.decided_at >= ? ORDER BY a.decided_at DESC LIMIT 1`,
			args:    []any{"u1", "bash", "2026-01-01T00:00:00Z"},
			wantIdx: "idx_approvals_user_tool_decided",
		},
		{
			name:    "ReplaceBlockApprovals",
			query:   `SELECT EXISTS(SELECT 1 FROM approvals a WHERE a.user_id = ? AND (a.status = 'pending' OR (a.sent = 0 AND a.status IN ('approved', 'denied'))) AND a.run_id IN (SELECT id FROM runs WHERE user_id = ? AND agent_id = ?))`,
			args:    []any{"u1", "u1", "a1"},
			wantIdx: "idx_approvals_user_open_web",
		},
		{
			name:    "ListPendingApprovalsV58",
			query:   `SELECT a.id FROM approvals a WHERE a.user_id = ? AND a.status = 'pending' AND a.origin = 'web' ORDER BY a.created_at, a.id`,
			args:    []any{"u1"},
			wantIdx: "idx_approvals_user_pending_created",
		},
		{
			name:    "SecretAuditV58",
			query:   `SELECT id FROM audit_log WHERE user_id = ? AND target = ? ORDER BY id DESC`,
			args:    []any{"u1", "secret:1"},
			wantIdx: "idx_audit_user_target_id",
		},
		{
			name:    "ListOpenRunsV58",
			query:   `SELECT r.id FROM runs r WHERE r.user_id = ? AND r.status IN ('queued', 'streaming', 'waiting_approval') ORDER BY r.started_at, r.rowid`,
			args:    []any{"u1"},
			wantIdx: "idx_runs_open_user_started",
		},
		{
			name:    "ListThreadsByAgentV58",
			query:   `SELECT id FROM threads WHERE user_id = ? AND agent_id = ? ORDER BY created_at`,
			args:    []any{"u1", "a1"},
			wantIdx: "idx_threads_user_agent_created",
		},
		{
			name:    "PageCardsByUserPageV58",
			query:   `SELECT id FROM page_cards WHERE user_id = ? AND page_id = ?`,
			args:    []any{"u1", "p1"},
			wantIdx: "idx_page_cards_user_page",
		},
		{
			name:    "ResolvePendingSecretRequestsV58",
			query:   `SELECT id FROM secret_requests WHERE user_id = ? AND connection = ? AND status = 'pending' ORDER BY created_at, id`,
			args:    []any{"u1", "github"},
			wantIdx: "idx_secret_req_pending_conn",
		},
		{
			name:    "UploadUsageV58",
			query:   `SELECT COALESCE(SUM(size), 0) FROM files WHERE user_id = ? AND workspace_id = ? AND source = 'upload' AND status IN ('stored', 'held', 'copied')`,
			args:    []any{"u1", "w1"},
			wantIdx: "idx_files_user_ws_upload_size",
		},
		{
			name:    "ListNotificationDeliveriesV58",
			query:   `SELECT id FROM notification_deliveries WHERE user_id = ? ORDER BY created_at DESC, id DESC LIMIT 20`,
			args:    []any{"u1"},
			wantIdx: "idx_notification_deliveries_user_v58",
		},
	}
	for _, tc := range v58Plans {
		rows, err := s.readDB().QueryContext(ctx, "EXPLAIN QUERY PLAN "+tc.query, tc.args...)
		if err != nil {
			t.Fatalf("%s explain failed: %v", tc.name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		joined := strings.Join(plan, " | ")
		if !strings.Contains(joined, tc.wantIdx) {
			t.Errorf("%s did not use %s: %s", tc.name, tc.wantIdx, joined)
		}
	}
}

func TestV58BatchMethodsScoping(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	uA := makeUser(t, s, "v58-a@example.com", "User A")
	uB := makeUser(t, s, "v58-b@example.com", "User B")
	secA, err := s.CreateSection(ctx, uA.ID, "Agents")
	if err != nil {
		t.Fatal(err)
	}
	agentA, _, err := s.CreateAgent(ctx, uA.ID, AgentInput{SectionID: secA.ID, Name: "BotA", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}

	// CountWorkspaceKnowledge isolates workspaces.
	if _, err := s.SaveWorkspaceKnowledge(ctx, uA.ID, "", "note-a", "Note A", "body", "tag"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CountWorkspaceKnowledge(ctx, uA.ID); err != nil || n != 1 {
		t.Fatalf("uA knowledge count = %d, err = %v", n, err)
	}
	if n, err := s.CountWorkspaceKnowledge(ctx, uB.ID); err != nil || n != 0 {
		t.Fatalf("uB knowledge count = %d, err = %v", n, err)
	}

	// ListAllSecretGrants isolates users.
	testKey := make([]byte, 32)
	for i := range testKey {
		testKey[i] = byte(i + 1)
	}
	if err := s.SetSecretsKey(testKey); err != nil {
		t.Fatal(err)
	}
	sec, err := s.CreateSecret(ctx, uA.ID, SecretInput{Name: "MY_API_KEY", Value: "demo-value"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.GrantSecret(ctx, uA.ID, agentA.ID, sec.ID); err != nil {
		t.Fatal(err)
	}
	if gA, err := s.ListAllSecretGrants(ctx, uA.ID); err != nil || len(gA[sec.ID]) != 1 || gA[sec.ID][0] != agentA.ID {
		t.Fatalf("uA grants = %v err = %v", gA, err)
	}
	if gB, err := s.ListAllSecretGrants(ctx, uB.ID); err != nil || len(gB) != 0 {
		t.Fatalf("uB saw uA grants = %v err = %v", gB, err)
	}

	// ConnectionSwitches isolates users.
	if err := s.SetConnectionSwitch(ctx, uA.ID, "github", true); err != nil {
		t.Fatal(err)
	}
	swA, err := s.ConnectionSwitches(ctx, uA.ID)
	if err != nil || !swA["github"] {
		t.Fatalf("uA switches = %v err = %v", swA, err)
	}
	swB, err := s.ConnectionSwitches(ctx, uB.ID)
	if err != nil || swB["github"] {
		t.Fatalf("uB saw uA github switch = %v err = %v", swB, err)
	}

	// StewardOwnerForAgent isolates workspaces and identifies member bots.
	memberA := acceptMember(t, s, uA, "v58-member@example.com", "Member A")
	secM, err := s.SystemSection(ctx, memberA.ID, "agents")
	if err != nil {
		t.Fatal(err)
	}
	memberBot, _, err := s.CreateAgent(ctx, memberA.ID, AgentInput{SectionID: secM.ID, Name: "MemberBot", Status: "ready"})
	if err != nil {
		t.Fatal(err)
	}
	if acct, ok := s.StewardOwnerForAgent(ctx, uA, agentA.ID); ok || acct.ID != uA.ID {
		t.Fatalf("own bot steward = (%s, %v), want false", acct.ID, ok)
	}
	if acct, ok := s.StewardOwnerForAgent(ctx, uA, memberBot.ID); !ok || acct.ID != memberA.ID {
		t.Fatalf("member bot steward = (%s, %v), want (%s, true)", acct.ID, ok, memberA.ID)
	}
	if acct, ok := s.StewardOwnerForAgent(ctx, uB, memberBot.ID); ok {
		t.Fatalf("cross-workspace owner got steward access to %s", acct.ID)
	}
}

func TestDropExpiredAuthAndTokensAndSoftDeleteFTS(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s.SetNow(func() time.Time { return now })

	u := makeUser(t, s, "ret-user@example.com", "Retention User")
	// Mint an expired session and an active session.
	oldSess, err := s.CreateSession(ctx, u.ID, "ua-old", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET expires_at = ? WHERE id = ?`, s.stamp(now.Add(-time.Hour)), oldSess.ID); err != nil {
		t.Fatal(err)
	}
	liveSess, err := s.CreateSession(ctx, u.ID, "ua-live", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DropExpiredAuthAndTokens(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.GetSessionWithUser(ctx, oldSess.ID); err != ErrNotFound {
		t.Fatalf("expired session not pruned: err=%v", err)
	}
	if _, _, err := s.GetSessionWithUser(ctx, liveSess.ID); err != nil {
		t.Fatalf("live session wrongly pruned: err=%v", err)
	}

	// Verify DeleteWorkspaceKnowledge removes the soft-deleted row from FTS5.
	note, err := s.SaveWorkspaceKnowledge(ctx, u.ID, "", "runbook", "Runbook", "uniqueftskeyword123", "ops")
	if err != nil {
		t.Fatal(err)
	}
	if hits, err := s.SearchWorkspaceKnowledge(ctx, u.ID, "uniqueftskeyword123", 10); err != nil || len(hits) != 1 {
		t.Fatalf("before delete hits=%d err=%v", len(hits), err)
	}
	if err := s.DeleteWorkspaceKnowledge(ctx, u.ID, note.ID); err != nil {
		t.Fatal(err)
	}
	var ftsRows int
	if err := s.readDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_knowledge_fts WHERE workspace_knowledge_fts MATCH 'uniqueftskeyword123'`).Scan(&ftsRows); err != nil {
		t.Fatal(err)
	}
	if ftsRows != 0 {
		t.Fatalf("soft-deleted knowledge note still present in FTS5 index: %d rows", ftsRows)
	}
}
