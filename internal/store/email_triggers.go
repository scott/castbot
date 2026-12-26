package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// RoutineEmailTrigger holds metadata and filter rules for a routine's inbound
// email trigger. Token hashes and signing secrets are never returned here.
type RoutineEmailTrigger struct {
	ID              string
	WorkspaceID     string
	UserID          string
	RoutineID       string
	Mode            string
	SigHeader       string
	SigFormat       string
	HasSecret       bool
	SenderAllowlist []string
	SubjectPrefix   string
	GmailLabel      string
	LastSeenID      string
	RateLimitPerMin int
	CreatedAt       string
	RotatedAt       string
	LastTriggeredAt string
	TriggerCount    int
	RevokedAt       string
}

// EmailTriggerInput carries configuration updates for a routine email trigger.
type EmailTriggerInput struct {
	Mode            string
	SigHeader       string
	SigFormat       string
	SigningSecret   string
	ClearSecret     bool
	SenderAllowlist []string
	SubjectPrefix   string
	GmailLabel      string
	RateLimitPerMin int
}

func (s *Store) migrateV55() error {
	if err := s.rebuildRoutinesV55(); err != nil {
		return err
	}
	if err := s.rebuildRoutineRunsV55(); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS routine_email_triggers (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  routine_id TEXT NOT NULL,
  mode TEXT NOT NULL DEFAULT 'webhook' CHECK (mode IN ('webhook', 'google')),
  token_hash TEXT NOT NULL DEFAULT '',
  signing_secret_ct BLOB,
  signing_secret_nonce BLOB,
  sig_header TEXT NOT NULL DEFAULT '',
  sig_format TEXT NOT NULL DEFAULT 'none' CHECK (sig_format IN ('none', 'hmac-sha256', 'sha256-prefix', 'timestamp-v1')),
  sender_allowlist TEXT NOT NULL DEFAULT '[]',
  subject_prefix TEXT NOT NULL DEFAULT '',
  gmail_label TEXT NOT NULL DEFAULT '',
  last_seen_id TEXT NOT NULL DEFAULT '',
  rate_limit_per_min INTEGER NOT NULL DEFAULT 10,
  created_at TEXT NOT NULL,
  rotated_at TEXT NOT NULL DEFAULT '',
  last_triggered_at TEXT NOT NULL DEFAULT '',
  trigger_count INTEGER NOT NULL DEFAULT 0,
  revoked_at TEXT NOT NULL DEFAULT ''
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_routine_email_token ON routine_email_triggers(token_hash) WHERE token_hash != ''`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_routine_email_user ON routine_email_triggers(user_id, routine_id)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_routine_email_mode ON routine_email_triggers(mode, revoked_at)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (55) ON CONFLICT(version) DO NOTHING`)
	return err
}

func (s *Store) rebuildRoutinesV55() error {
	var ddl string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'routines'`).Scan(&ddl); err != nil {
		return err
	}
	if strings.Contains(ddl, "'email'") {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE routines_v55 (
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
  trigger_kind TEXT NOT NULL DEFAULT 'schedule' CHECK (trigger_kind IN ('schedule', 'webhook', 'both', 'email')),
  next_run_at TEXT,
  last_run_at TEXT,
  created_at TEXT NOT NULL,
  deleted_at TEXT
)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO routines_v55(id, workspace_id, user_id, agent_id, name, cron, timezone, prompt, enabled, approval_policy, missed_policy, trigger_kind, next_run_at, last_run_at, created_at, deleted_at)
SELECT id, workspace_id, user_id, agent_id, name, cron, timezone, prompt, enabled, approval_policy, missed_policy, trigger_kind, next_run_at, last_run_at, created_at, deleted_at FROM routines`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE routines`); err != nil {
		return err
	}
	if _, err := tx.Exec(`ALTER TABLE routines_v55 RENAME TO routines`); err != nil {
		return err
	}
	for _, stmt := range []string{
		`CREATE INDEX IF NOT EXISTS idx_routines_user ON routines(user_id, agent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_routines_due ON routines(next_run_at, id) WHERE enabled = 1 AND deleted_at IS NULL AND trigger_kind IN ('schedule', 'both') AND next_run_at IS NOT NULL AND next_run_at != ''`,
		`CREATE INDEX IF NOT EXISTS idx_routines_user_created ON routines(user_id, agent_id, created_at, id)`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) rebuildRoutineRunsV55() error {
	var ddl string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'routine_runs'`).Scan(&ddl); err != nil {
		return err
	}
	if strings.Contains(ddl, "'email'") {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE routine_runs_v55 (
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
  source TEXT NOT NULL DEFAULT 'schedule' CHECK (source IN ('schedule', 'manual', 'webhook', 'email')),
  catchup INTEGER NOT NULL DEFAULT 0,
  paused_ms INTEGER NOT NULL DEFAULT -1,
  wake_ms INTEGER NOT NULL DEFAULT -1,
  outage_from TEXT NOT NULL DEFAULT '',
  outage_to TEXT NOT NULL DEFAULT '',
  trigger_meta_json TEXT NOT NULL DEFAULT '',
  delivery_key TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO routine_runs_v55(id, workspace_id, user_id, routine_id, agent_id, run_id, thread_id, scheduled_for, started_at, finished_at, status, detail, source, catchup, paused_ms, wake_ms, outage_from, outage_to, trigger_meta_json, delivery_key, created_at)
SELECT id, workspace_id, user_id, routine_id, agent_id, run_id, thread_id, scheduled_for, started_at, finished_at, status, detail, source, catchup, paused_ms, wake_ms, outage_from, outage_to, trigger_meta_json, delivery_key, created_at FROM routine_runs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE routine_runs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`ALTER TABLE routine_runs_v55 RENAME TO routine_runs`); err != nil {
		return err
	}
	for _, stmt := range []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_routine_runs_slot ON routine_runs(routine_id, scheduled_for)`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_user ON routine_runs(user_id, routine_id, scheduled_for)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_routine_runs_delivery ON routine_runs(routine_id, delivery_key) WHERE delivery_key != ''`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_unstarted ON routine_runs(scheduled_for, id) WHERE finished_at IS NULL AND status IN ('running', 'late') AND (run_id IS NULL OR run_id = '')`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_agent_open ON routine_runs(user_id, agent_id, status, scheduled_for, id) WHERE finished_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_agent_thread ON routine_runs(user_id, agent_id, started_at, scheduled_for) WHERE thread_id IS NOT NULL AND thread_id != ''`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_run ON routine_runs(user_id, run_id) WHERE run_id IS NOT NULL AND run_id != ''`,
		`CREATE INDEX IF NOT EXISTS idx_routine_runs_thread ON routine_runs(user_id, thread_id) WHERE thread_id IS NOT NULL AND thread_id != ''`,
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const routineEmailSelect = `SELECT id, workspace_id, user_id, routine_id, mode, sig_header, sig_format, signing_secret_ct, signing_secret_nonce, sender_allowlist, subject_prefix, gmail_label, last_seen_id, rate_limit_per_min, created_at, rotated_at, last_triggered_at, trigger_count, revoked_at FROM routine_email_triggers`

func scanRoutineEmailTrigger(row interface{ Scan(...any) error }) (RoutineEmailTrigger, []byte, []byte, error) {
	var tr RoutineEmailTrigger
	var ct, nonce []byte
	var allowJSON string
	err := row.Scan(
		&tr.ID, &tr.WorkspaceID, &tr.UserID, &tr.RoutineID, &tr.Mode,
		&tr.SigHeader, &tr.SigFormat, &ct, &nonce,
		&allowJSON, &tr.SubjectPrefix, &tr.GmailLabel, &tr.LastSeenID,
		&tr.RateLimitPerMin, &tr.CreatedAt, &tr.RotatedAt,
		&tr.LastTriggeredAt, &tr.TriggerCount, &tr.RevokedAt,
	)
	if err != nil {
		return RoutineEmailTrigger{}, nil, nil, scanErr(err)
	}
	tr.HasSecret = len(ct) > 0 && len(nonce) > 0
	if strings.TrimSpace(allowJSON) != "" {
		_ = json.Unmarshal([]byte(allowJSON), &tr.SenderAllowlist)
	}
	return tr, ct, nonce, nil
}

// NormalizeEmailAllowlist cleans and validates a list of exact email addresses
// or @domain.tld patterns. Returns ErrInvalid if any entry is malformed.
func NormalizeEmailAllowlist(raw []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, entry := range raw {
		v := strings.ToLower(strings.TrimSpace(entry))
		if v == "" {
			continue
		}
		if len(v) > 254 || strings.ContainsAny(v, " \t\r\n<>\"'\\;,") {
			return nil, ErrInvalid
		}
		if strings.HasPrefix(v, "@") {
			dom := v[1:]
			if len(dom) < 3 || strings.HasPrefix(dom, ".") || strings.HasSuffix(dom, ".") || !strings.Contains(dom, ".") || strings.Contains(dom, "@") {
				return nil, ErrInvalid
			}
		} else {
			at := strings.LastIndex(v, "@")
			if at < 1 || at >= len(v)-3 || strings.Count(v, "@") != 1 {
				return nil, ErrInvalid
			}
			dom := v[at+1:]
			if strings.HasPrefix(dom, ".") || strings.HasSuffix(dom, ".") || !strings.Contains(dom, ".") {
				return nil, ErrInvalid
			}
		}
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
		if len(out) > 50 {
			return nil, ErrInvalid
		}
	}
	return out, nil
}

func cleanEmailPrefix(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if len(v) > 120 {
		return "", false
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return v, true
}

func cleanGmailLabel(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if len(v) > 80 {
		return "", false
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return v, true
}

func (s *Store) CreateRoutineEmailTrigger(ctx context.Context, userID, routineID string) (RoutineEmailTrigger, string, error) {
	routine, err := s.GetLiveRoutine(ctx, userID, routineID)
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	if routine.TriggerKind != TriggerEmail {
		return RoutineEmailTrigger{}, "", ErrInvalid
	}
	rawToken, err := newWebhookToken()
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	id, err := newID()
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	now := s.stamp(s.Now())
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE routine_email_triggers SET revoked_at = ? WHERE user_id = ? AND routine_id = ? AND revoked_at = ''`, now, userID, routineID); err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO routine_email_triggers(id, workspace_id, user_id, routine_id, mode, token_hash, sig_header, sig_format, sender_allowlist, subject_prefix, gmail_label, last_seen_id, rate_limit_per_min, created_at, rotated_at, last_triggered_at, trigger_count, revoked_at)
VALUES (?, ?, ?, ?, ?, ?, '', ?, '[]', '', '', '', ?, ?, '', '', 0, '')`,
		id, routine.WorkspaceID, routine.UserID, routine.ID, EmailModeWebhook, tokenHash(rawToken), WebhookSigNone, DefaultWebhookRateLimit, now); err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	tr, err := s.GetRoutineEmailTrigger(ctx, userID, routineID)
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	return tr, rawToken, nil
}

func (s *Store) GetRoutineEmailTrigger(ctx context.Context, userID, routineID string) (RoutineEmailTrigger, error) {
	tr, _, _, err := scanRoutineEmailTrigger(s.db.QueryRowContext(ctx, routineEmailSelect+` WHERE user_id = ? AND routine_id = ? AND revoked_at = '' ORDER BY created_at DESC LIMIT 1`, userID, routineID))
	return tr, err
}

func (s *Store) UpdateRoutineEmailTrigger(ctx context.Context, userID, routineID string, in EmailTriggerInput) (RoutineEmailTrigger, error) {
	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		mode = EmailModeWebhook
	}
	if mode != EmailModeWebhook && mode != EmailModeGoogle {
		return RoutineEmailTrigger{}, ErrInvalid
	}
	sigFormat := strings.TrimSpace(in.SigFormat)
	if sigFormat == "" {
		sigFormat = WebhookSigNone
	}
	if !webhookSigFormatOK(sigFormat) {
		return RoutineEmailTrigger{}, ErrInvalid
	}
	sigHeader, ok := cleanWebhookHeader(in.SigHeader)
	if !ok {
		return RoutineEmailTrigger{}, ErrInvalid
	}
	allowlist, err := NormalizeEmailAllowlist(in.SenderAllowlist)
	if err != nil {
		return RoutineEmailTrigger{}, ErrInvalid
	}
	prefix, ok := cleanEmailPrefix(in.SubjectPrefix)
	if !ok {
		return RoutineEmailTrigger{}, ErrInvalid
	}
	label, ok := cleanGmailLabel(in.GmailLabel)
	if !ok {
		return RoutineEmailTrigger{}, ErrInvalid
	}
	// Fail closed: require at least one explicit filter rule.
	if len(allowlist) == 0 && prefix == "" && (mode != EmailModeGoogle || label == "") {
		return RoutineEmailTrigger{}, ErrInvalid
	}
	rate := in.RateLimitPerMin
	if rate == 0 {
		rate = DefaultWebhookRateLimit
	}
	if rate < 1 || rate > MaxWebhookRateLimit {
		return RoutineEmailTrigger{}, ErrInvalid
	}

	cur, curCT, curNonce, err := scanRoutineEmailTrigger(s.db.QueryRowContext(ctx, routineEmailSelect+` WHERE user_id = ? AND routine_id = ? AND revoked_at = '' ORDER BY created_at DESC LIMIT 1`, userID, routineID))
	if err != nil {
		return RoutineEmailTrigger{}, err
	}
	ct, nonce := curCT, curNonce
	if in.ClearSecret {
		ct, nonce = nil, nil
	} else if secret := strings.TrimSpace(in.SigningSecret); secret != "" {
		if len(secret) > MaxWebhookSecretLen || strings.ContainsAny(secret, "\x00\r\n") {
			return RoutineEmailTrigger{}, ErrInvalid
		}
		ct, nonce, err = s.seal([]byte(secret))
		if err != nil {
			return RoutineEmailTrigger{}, err
		}
	}
	if mode == EmailModeWebhook && sigFormat != WebhookSigNone && len(ct) == 0 {
		return RoutineEmailTrigger{}, ErrInvalid
	}
	allowRaw, _ := json.Marshal(allowlist)
	res, err := s.db.ExecContext(ctx, `UPDATE routine_email_triggers SET mode = ?, sig_header = ?, sig_format = ?, signing_secret_ct = ?, signing_secret_nonce = ?, sender_allowlist = ?, subject_prefix = ?, gmail_label = ?, rate_limit_per_min = ? WHERE id = ? AND user_id = ? AND revoked_at = ''`,
		mode, sigHeader, sigFormat, ct, nonce, string(allowRaw), prefix, label, rate, cur.ID, userID)
	if err != nil {
		return RoutineEmailTrigger{}, err
	}
	if err := rowsAffected(res); err != nil {
		return RoutineEmailTrigger{}, err
	}
	return s.GetRoutineEmailTrigger(ctx, userID, routineID)
}

func (s *Store) RotateRoutineEmailTrigger(ctx context.Context, userID, routineID string) (RoutineEmailTrigger, string, error) {
	routine, err := s.GetLiveRoutine(ctx, userID, routineID)
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	if routine.TriggerKind != TriggerEmail {
		return RoutineEmailTrigger{}, "", ErrInvalid
	}
	rawToken, err := newWebhookToken()
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	now := s.stamp(s.Now())
	cur, curCT, curNonce, err := scanRoutineEmailTrigger(s.db.QueryRowContext(ctx, routineEmailSelect+` WHERE user_id = ? AND routine_id = ? AND revoked_at = '' ORDER BY created_at DESC LIMIT 1`, userID, routineID))
	if err == ErrNotFound {
		return s.CreateRoutineEmailTrigger(ctx, userID, routineID)
	}
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE routine_email_triggers SET token_hash = ?, rotated_at = ?, signing_secret_ct = ?, signing_secret_nonce = ? WHERE id = ? AND user_id = ? AND revoked_at = ''`,
		tokenHash(rawToken), now, curCT, curNonce, cur.ID, userID)
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	if err := rowsAffected(res); err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	tr, err := s.GetRoutineEmailTrigger(ctx, userID, routineID)
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	return tr, rawToken, nil
}

func (s *Store) RevokeRoutineEmailTrigger(ctx context.Context, userID, routineID string) error {
	now := s.stamp(s.Now())
	_, err := s.db.ExecContext(ctx, `UPDATE routine_email_triggers SET revoked_at = ?, token_hash = '' WHERE user_id = ? AND routine_id = ? AND revoked_at = ''`, now, userID, routineID)
	return err
}

func (s *Store) LookupEmailTriggerByToken(ctx context.Context, rawToken string) (RoutineEmailTrigger, string, error) {
	rawToken = strings.TrimSpace(rawToken)
	if len(rawToken) < 16 || len(rawToken) > 128 {
		return RoutineEmailTrigger{}, "", ErrNotFound
	}
	tr, ct, nonce, err := scanRoutineEmailTrigger(s.db.QueryRowContext(ctx, `SELECT t.id, t.workspace_id, t.user_id, t.routine_id, t.mode, t.sig_header, t.sig_format, t.signing_secret_ct, t.signing_secret_nonce, t.sender_allowlist, t.subject_prefix, t.gmail_label, t.last_seen_id, t.rate_limit_per_min, t.created_at, t.rotated_at, t.last_triggered_at, t.trigger_count, t.revoked_at
FROM routine_email_triggers t
JOIN routines r ON r.id = t.routine_id AND r.user_id = t.user_id
WHERE t.token_hash = ? AND t.token_hash != '' AND t.mode = 'webhook' AND t.revoked_at = '' AND r.deleted_at IS NULL AND r.enabled = 1 AND r.trigger_kind = 'email'
LIMIT 1`, tokenHash(rawToken)))
	if err != nil {
		return RoutineEmailTrigger{}, "", err
	}
	secret := ""
	if len(ct) > 0 && len(nonce) > 0 {
		plain, err := s.openBox(ct, nonce)
		if err != nil {
			return RoutineEmailTrigger{}, "", err
		}
		secret = plain
	}
	return tr, secret, nil
}

func (s *Store) ListActiveGoogleEmailTriggers(ctx context.Context) ([]RoutineEmailTrigger, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.workspace_id, t.user_id, t.routine_id, t.mode, t.sig_header, t.sig_format, t.signing_secret_ct, t.signing_secret_nonce, t.sender_allowlist, t.subject_prefix, t.gmail_label, t.last_seen_id, t.rate_limit_per_min, t.created_at, t.rotated_at, t.last_triggered_at, t.trigger_count, t.revoked_at
FROM routine_email_triggers t
JOIN routines r ON r.id = t.routine_id AND r.user_id = t.user_id
WHERE t.mode = 'google' AND t.revoked_at = '' AND r.deleted_at IS NULL AND r.enabled = 1 AND r.trigger_kind = 'email'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoutineEmailTrigger
	for rows.Next() {
		tr, _, _, err := scanRoutineEmailTrigger(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	return out, rows.Err()
}

func (s *Store) SetEmailTriggerLastSeen(ctx context.Context, userID, routineID, lastSeenID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE routine_email_triggers SET last_seen_id = ? WHERE user_id = ? AND routine_id = ? AND revoked_at = ''`, strings.TrimSpace(lastSeenID), userID, routineID)
	return err
}

func (s *Store) ClaimEmailTrigger(ctx context.Context, userID, routineID, deliveryKey, metaJSON string) (RoutineRun, bool, error) {
	deliveryKey = strings.TrimSpace(deliveryKey)
	conn, err := s.beginImmediate(ctx)
	if err != nil {
		return RoutineRun{}, false, err
	}
	commit := false
	defer func() { _ = s.endImmediate(ctx, conn, commit) }()

	routine, err := scanRoutine(conn.QueryRowContext(ctx, routineSelect+` WHERE id = ? AND user_id = ? AND deleted_at IS NULL`, routineID, userID))
	if err != nil {
		return RoutineRun{}, false, err
	}
	if !routine.Enabled || routine.TriggerKind != TriggerEmail {
		return RoutineRun{}, false, ErrNotFound
	}
	if deliveryKey != "" {
		existing, err := scanRoutineRun(conn.QueryRowContext(ctx, routineRunSelect+` WHERE user_id = ? AND routine_id = ? AND delivery_key = ? AND delivery_key != '' LIMIT 1`, userID, routineID, deliveryKey))
		if err == nil {
			return existing, true, nil
		}
		if err != ErrNotFound {
			return RoutineRun{}, false, err
		}
	}

	when := s.Now()
	status := RoutineRunning
	detail := "Triggered by email"
	launch := true
	if s.replacingConn(ctx, conn, userID, routine.AgentID) {
		status = RoutineHeld
		detail = "Email trigger · waits for machine replacement"
		launch = false
	} else {
		occupied, err := s.busyConn(ctx, conn, userID, routine.AgentID)
		if err != nil {
			return RoutineRun{}, false, err
		}
		if occupied {
			status = RoutineQueued
			detail = "Email trigger · waits for reply in progress"
			launch = false
		}
	}

	var row RoutineRun
	var inserted bool
	for i := 0; i < 5 && !inserted; i++ {
		id, err := newID()
		if err != nil {
			return RoutineRun{}, false, err
		}
		stamp := when.UTC().Format(time.RFC3339Nano)
		res, err := conn.ExecContext(ctx, `INSERT INTO routine_runs(id, workspace_id, user_id, routine_id, agent_id, scheduled_for, status, detail, source, catchup, paused_ms, wake_ms, outage_from, outage_to, trigger_meta_json, delivery_key, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, -1, -1, '', '', ?, ?, ?)
ON CONFLICT(routine_id, scheduled_for) DO NOTHING`,
			id, routine.WorkspaceID, routine.UserID, routine.ID, routine.AgentID, stamp, status, detail, RoutineSourceEmail, metaJSON, deliveryKey, s.stamp(s.Now()))
		if err != nil {
			if deliveryKey != "" && strings.Contains(strings.ToLower(err.Error()), "unique") {
				existing, gerr := scanRoutineRun(conn.QueryRowContext(ctx, routineRunSelect+` WHERE user_id = ? AND routine_id = ? AND delivery_key = ? AND delivery_key != '' LIMIT 1`, userID, routineID, deliveryKey))
				if gerr == nil {
					return existing, true, nil
				}
			}
			return RoutineRun{}, false, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			inserted = true
			row = RoutineRun{
				ID: id, WorkspaceID: routine.WorkspaceID, UserID: routine.UserID,
				RoutineID: routine.ID, AgentID: routine.AgentID, ScheduledFor: stamp,
				Status: status, Detail: detail, Source: RoutineSourceEmail,
				PausedMS: -1, WakeMS: -1, TriggerMetaJSON: metaJSON, DeliveryKey: deliveryKey,
				Launch: launch,
			}
		} else {
			when = when.Add(time.Microsecond)
		}
	}
	if !inserted {
		return RoutineRun{}, false, ErrConflict
	}
	nowStamp := s.stamp(s.Now())
	_, _ = conn.ExecContext(ctx, `UPDATE routine_email_triggers SET trigger_count = trigger_count + 1, last_triggered_at = ? WHERE user_id = ? AND routine_id = ? AND revoked_at = ''`, nowStamp, userID, routineID)
	commit = true
	return row, false, nil
}
