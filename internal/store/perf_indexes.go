package store

import (
	"sync"
	"time"
)

var storeLocCache sync.Map

// cachedLocation memoizes time.LoadLocation to avoid repeated tzdata parsing.
func cachedLocation(name string) (*time.Location, error) {
	if v, ok := storeLocCache.Load(name); ok {
		return v.(*time.Location), nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, err
	}
	actual, _ := storeLocCache.LoadOrStore(name, loc)
	return actual.(*time.Location), nil
}

// migrateV51 adds composite and partial indexes identified by EXPLAIN QUERY PLAN
// profiling, adds approvals.audited so ListUnconfirmed avoids scanning historical
// approvals and audit_log, and drops redundant leftmost-prefix indexes.
func (s *Store) migrateV51() error {
	var done int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 51`).Scan(&done); err != nil {
		return err
	}
	missingAudited, err := s.columnMissing("approvals", "audited")
	if err != nil {
		return err
	}
	if err := s.ensureColumn("approvals", "audited", `ALTER TABLE approvals ADD COLUMN audited INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	if done > 0 && !missingAudited {
		return nil
	}
	if missingAudited {
		if _, err := s.db.Exec(`UPDATE approvals SET audited = 1
WHERE origin = 'web' AND status IN ('approved', 'denied') AND EXISTS (
  SELECT 1 FROM audit_log g
  WHERE g.user_id = approvals.user_id
    AND g.target = 'approval:' || approvals.id
    AND g.action = CASE approvals.status WHEN 'approved' THEN 'approval.approved' ELSE 'approval.denied' END
)`); err != nil {
			return err
		}
	}
	stmts := []string{
		// Messages & Run lookup (SQLite appends rowid implicitly to every index)
		`CREATE INDEX IF NOT EXISTS idx_messages_run ON messages(user_id, run_id, author_kind, created_at) WHERE run_id IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_messages_thread_rowid ON messages(user_id, thread_id)`,

		// Approvals & Audit Log
		`CREATE INDEX IF NOT EXISTS idx_audit_user_target ON audit_log(user_id, target, action, id)`,
		`CREATE INDEX IF NOT EXISTS idx_approvals_pending_web ON approvals(expires_at) WHERE status = 'pending' AND origin = 'web'`,
		`CREATE INDEX IF NOT EXISTS idx_approvals_unsent_web ON approvals(status, decided_at, id) WHERE sent = 0 AND origin = 'web'`,
		`CREATE INDEX IF NOT EXISTS idx_approvals_unconfirmed_web ON approvals(decided_at, id) WHERE origin = 'web' AND status IN ('approved', 'denied') AND (sent = 0 OR audited = 0)`,
		`CREATE INDEX IF NOT EXISTS idx_approvals_user_run ON approvals(user_id, run_id, created_at, id)`,

		// Runs & Run Events
		`CREATE INDEX IF NOT EXISTS idx_runs_open_user ON runs(user_id, agent_id, started_at) WHERE status IN ('queued', 'streaming', 'waiting_approval')`,
		`CREATE INDEX IF NOT EXISTS idx_runs_open_thread ON runs(user_id, thread_id) WHERE status IN ('queued', 'streaming', 'waiting_approval')`,
		`CREATE INDEX IF NOT EXISTS idx_runs_open_global ON runs(status) WHERE status IN ('queued', 'streaming', 'waiting_approval')`,
		`CREATE INDEX IF NOT EXISTS idx_runs_user_agent ON runs(user_id, agent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_run_events_run_kind_seq ON run_events(run_id, kind, seq)`,

		// Routines & Routine Runs
		`CREATE INDEX IF NOT EXISTS idx_routines_due ON routines(next_run_at, id) WHERE enabled = 1 AND deleted_at IS NULL AND trigger_kind IN ('schedule', 'both') AND next_run_at IS NOT NULL AND next_run_at != ''`,
		`CREATE INDEX IF NOT EXISTS idx_routines_user_created ON routines(user_id, agent_id, created_at, id)`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_unstarted ON routine_runs(scheduled_for, id) WHERE finished_at IS NULL AND status IN ('running', 'late') AND (run_id IS NULL OR run_id = '')`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_agent_open ON routine_runs(user_id, agent_id, status, scheduled_for, id) WHERE finished_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_agent_thread ON routine_runs(user_id, agent_id, started_at, scheduled_for) WHERE thread_id IS NOT NULL AND thread_id != ''`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_run ON routine_runs(user_id, run_id) WHERE run_id IS NOT NULL AND run_id != ''`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_thread ON routine_runs(user_id, thread_id) WHERE thread_id IS NOT NULL AND thread_id != ''`,

		// Journal Entries
		`CREATE INDEX IF NOT EXISTS idx_journal_vm_stream ON journal_entries(agent_vm_id, stream_id, seq) WHERE kind = 'reply' AND stream_id != ''`,
		`CREATE INDEX IF NOT EXISTS idx_journal_vm_request ON journal_entries(agent_vm_id, request_id, kind, seq) WHERE request_id != ''`,
		`CREATE INDEX IF NOT EXISTS idx_journal_unplaced_decisions ON journal_entries(at, user_id, agent_id, seq) WHERE kind = 'decision' AND placed = 0`,
		`CREATE INDEX IF NOT EXISTS idx_journal_vm_unplaced ON journal_entries(agent_vm_id, caller, seq) WHERE kind = 'decision' AND placed = 0`,

		// Usage & Spend Caps (covering indexes for per-LLM-call spend checks)
		`CREATE INDEX IF NOT EXISTS idx_model_usage_user_cover ON model_usage(user_id, workspace_id, created_at, cost_micro)`,
		`CREATE INDEX IF NOT EXISTS idx_model_usage_agent_cover ON model_usage(user_id, workspace_id, agent_id, created_at, cost_micro)`,
		`CREATE INDEX IF NOT EXISTS idx_vm_usage_user_ended ON vm_usage(user_id, workspace_id, ended_at, started_at)`,
		`CREATE INDEX IF NOT EXISTS idx_vm_usage_open_agent ON vm_usage(user_id, workspace_id, agent_id) WHERE ended_at = ''`,

		// Machines, Replacements, & Notifications
		`CREATE INDEX IF NOT EXISTS idx_agent_vms_live_state ON agent_vms(state, created_at) WHERE deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_agent_vms_agent ON agent_vms(agent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_vm_repl_delete_pending ON vm_replacements(created_at) WHERE state = 'succeeded' AND delete_pending = 1`,
		`CREATE INDEX IF NOT EXISTS idx_vm_repl_cleanup_due ON vm_replacements(cleanup_after, cleanup_since) WHERE cleanup_pending = 1 AND cleanup_alerted = 0`,
		`CREATE INDEX IF NOT EXISTS idx_notification_deliveries_pending ON notification_deliveries(next_attempt_at, created_at, id) WHERE status = 'pending'`,

		// Auth, Workspace, Agents, Threads, Pages, Files, Dispatches, Drafts
		`CREATE INDEX IF NOT EXISTS idx_trusted_devices_user ON trusted_devices(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_login_challenges_user ON login_challenges(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_user_created ON sessions(user_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_login_limits_cli_mint ON login_limits(window_start) WHERE scope = 'cli_mint'`,
		`CREATE INDEX IF NOT EXISTS idx_oauth_states_exp ON oauth_states(user_id, expires_at)`,
		`CREATE INDEX IF NOT EXISTS idx_users_workspace ON users(workspace_id, created_at) WHERE disabled_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_agents_workspace ON agents(workspace_id) WHERE deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_agents_slug ON agents(cli_slug) WHERE cli_slug != '' AND deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_agents_user_recent ON agents(user_id, last_used_at DESC, created_at DESC, id DESC) WHERE deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_threads_dm ON threads(user_id, agent_id, created_at) WHERE kind = 'dm'`,
		`CREATE INDEX IF NOT EXISTS idx_agent_dispatches_job ON agent_dispatches(user_id, job_id, agent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_agent_dispatches_thread ON agent_dispatches(user_id, thread_id)`,
		`CREATE INDEX IF NOT EXISTS idx_agent_dispatches_batch_created ON agent_dispatches(user_id, batch_id, created_at, id)`,
		`CREATE INDEX IF NOT EXISTS idx_agent_batches_delivery ON agent_batches(user_id, delivery_message_id) WHERE delivery_message_id != ''`,
		`CREATE INDEX IF NOT EXISTS idx_grants_secret ON agent_secret_grants(user_id, secret_id, agent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_connect_appr_agent_created ON connect_approvals(user_id, agent_id, created_at, id)`,
		`CREATE INDEX IF NOT EXISTS idx_import_drafts_exp ON import_drafts(expires_at)`,
		`CREATE INDEX IF NOT EXISTS idx_create_drafts_updated ON create_drafts(updated_at)`,
		`CREATE INDEX IF NOT EXISTS idx_group_confirms_ws_thread ON group_confirms(workspace_id, thread_id)`,
		`CREATE INDEX IF NOT EXISTS idx_pages_user_updated ON pages(user_id, updated_at DESC, id) WHERE deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_pages_agent_updated ON pages(user_id, agent_id, updated_at DESC, id) WHERE deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_files_user_created ON files(user_id, agent_id, source, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_bundles_user_ver ON agent_bundles(user_id, agent_id, created_at DESC, version DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_cli_tokens_user_created ON cli_tokens(user_id, agent_id, created_at, id)`,
		`CREATE INDEX IF NOT EXISTS idx_chat_routes_user_created ON chat_routes(user_id, deleted_at, created_at, id)`,

		// Drop redundant leftmost-prefix indexes
		`DROP INDEX IF EXISTS idx_conn_settings_user`,
		`DROP INDEX IF EXISTS idx_conn_policy_user`,
		`DROP INDEX IF EXISTS idx_file_cache_user`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	_, err = s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (51) ON CONFLICT(version) DO NOTHING`)
	return err
}

// migrateV58 drops redundant leftmost-prefix indexes (including the 3 v51
// indexes previously resurrected on reopen) and adds missing composite and
// partial indexes identified by EXPLAIN QUERY PLAN profiling.
func (s *Store) migrateV58() error {
	var done int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 58`).Scan(&done); err != nil {
		return err
	}
	if done > 0 {
		return nil
	}
	stmts := []string{
		// Drop redundant leftmost-prefix and competing indexes
		`DROP INDEX IF EXISTS idx_conn_settings_user`,
		`DROP INDEX IF EXISTS idx_conn_policy_user`,
		`DROP INDEX IF EXISTS idx_file_cache_user`,
		`DROP INDEX IF EXISTS idx_sessions_user`,
		`DROP INDEX IF EXISTS idx_routines_user`,
		`DROP INDEX IF EXISTS idx_agent_dispatches_batch`,
		`DROP INDEX IF EXISTS idx_cli_tokens_user`,
		`DROP INDEX IF EXISTS idx_chat_routes_user`,
		`DROP INDEX IF EXISTS idx_files_user`,
		`DROP INDEX IF EXISTS idx_bundles_user`,
		`DROP INDEX IF EXISTS idx_notification_deliveries_due`,

		// Missing composite and partial indexes verified via EXPLAIN QUERY PLAN
		`CREATE INDEX IF NOT EXISTS idx_messages_user_journal_seq ON messages(user_id, journal_seq) WHERE journal_seq IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_approvals_user_tool_decided ON approvals(user_id, tool, decided_at DESC) WHERE status = 'approved' AND origin = 'web'`,
		`CREATE INDEX IF NOT EXISTS idx_approvals_user_open_web ON approvals(user_id, run_id) WHERE status = 'pending' OR (sent = 0 AND status IN ('approved', 'denied'))`,
		`CREATE INDEX IF NOT EXISTS idx_approvals_user_pending_created ON approvals(user_id, created_at, id) WHERE status = 'pending' AND origin = 'web'`,
		`CREATE INDEX IF NOT EXISTS idx_audit_user_target_id ON audit_log(user_id, target, id)`,
		`CREATE INDEX IF NOT EXISTS idx_runs_open_user_started ON runs(user_id, started_at) WHERE status IN ('queued', 'streaming', 'waiting_approval')`,
		`CREATE INDEX IF NOT EXISTS idx_runs_user_thread_id ON runs(user_id, thread_id, id)`,
		`CREATE INDEX IF NOT EXISTS idx_runs_user_agent_id ON runs(user_id, agent_id, id)`,
		`CREATE INDEX IF NOT EXISTS idx_threads_user_agent_created ON threads(user_id, agent_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_threads_user_created ON threads(user_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_page_cards_user_page ON page_cards(user_id, page_id)`,
		`CREATE INDEX IF NOT EXISTS idx_secret_req_pending_conn ON secret_requests(user_id, connection, created_at, id) WHERE status = 'pending'`,
		`CREATE INDEX IF NOT EXISTS idx_files_user_ws_upload_size ON files(user_id, workspace_id, status, size) WHERE source = 'upload'`,
		`CREATE INDEX IF NOT EXISTS idx_notification_deliveries_user_v58 ON notification_deliveries(user_id, created_at DESC, id DESC)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (58) ON CONFLICT(version) DO NOTHING`)
	return err
}
