package store

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"time"
)

const (
	DefaultWebhookRateLimit = 10
	MaxWebhookRateLimit     = 600
	MaxWebhookSecretLen     = 4096
)

// RoutineWebhook is metadata for a routine's inbound webhook endpoint.
// Token hashes and signing secrets are never returned in this struct.
type RoutineWebhook struct {
	ID              string
	WorkspaceID     string
	UserID          string
	RoutineID       string
	SigHeader       string
	SigFormat       string
	HasSecret       bool
	RateLimitPerMin int
	CreatedAt       string
	RotatedAt       string
	LastTriggeredAt string
	TriggerCount    int
	RevokedAt       string
}

// WebhookConfigInput carries signature and rate limit updates for a routine webhook.
type WebhookConfigInput struct {
	SigHeader       string
	SigFormat       string
	SigningSecret   string
	ClearSecret     bool
	RateLimitPerMin int
}

func (s *Store) migrateV45() error {
	if err := s.rebuildRoutinesV45(); err != nil {
		return err
	}
	if err := s.rebuildRoutineRunsV45(); err != nil {
		return err
	}
	if err := s.ensureColumn("routine_runs", "trigger_meta_json", `ALTER TABLE routine_runs ADD COLUMN trigger_meta_json TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.ensureColumn("routine_runs", "delivery_key", `ALTER TABLE routine_runs ADD COLUMN delivery_key TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_routine_runs_delivery ON routine_runs(routine_id, delivery_key) WHERE delivery_key != ''`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS routine_webhooks (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  routine_id TEXT NOT NULL,
  token_hash TEXT NOT NULL UNIQUE,
  signing_secret_ct BLOB,
  signing_secret_nonce BLOB,
  sig_header TEXT NOT NULL DEFAULT '',
  sig_format TEXT NOT NULL DEFAULT 'none' CHECK (sig_format IN ('none', 'hmac-sha256', 'sha256-prefix', 'timestamp-v1')),
  rate_limit_per_min INTEGER NOT NULL DEFAULT 10,
  created_at TEXT NOT NULL,
  rotated_at TEXT NOT NULL DEFAULT '',
  last_triggered_at TEXT NOT NULL DEFAULT '',
  trigger_count INTEGER NOT NULL DEFAULT 0,
  revoked_at TEXT NOT NULL DEFAULT ''
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_routine_webhooks_user ON routine_webhooks(user_id, routine_id)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_routine_webhooks_routine ON routine_webhooks(routine_id, revoked_at)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (45) ON CONFLICT(version) DO NOTHING`)
	return err
}

func (s *Store) rebuildRoutinesV45() error {
	var ddl string
	err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'routines'`).Scan(&ddl)
	if err != nil {
		return err
	}
	if strings.Contains(ddl, "trigger_kind") {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE routines_v45 (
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
  trigger_kind TEXT NOT NULL DEFAULT 'schedule' CHECK (trigger_kind IN ('schedule', 'webhook', 'both')),
  next_run_at TEXT,
  last_run_at TEXT,
  created_at TEXT NOT NULL,
  deleted_at TEXT
)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO routines_v45(id, workspace_id, user_id, agent_id, name, cron, timezone, prompt, enabled, approval_policy, missed_policy, trigger_kind, next_run_at, last_run_at, created_at, deleted_at)
SELECT id, workspace_id, user_id, agent_id, name, cron, timezone, prompt, enabled, approval_policy, missed_policy, 'schedule', next_run_at, last_run_at, created_at, deleted_at FROM routines`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE routines`); err != nil {
		return err
	}
	if _, err := tx.Exec(`ALTER TABLE routines_v45 RENAME TO routines`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_routines_user ON routines(user_id, agent_id)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) rebuildRoutineRunsV45() error {
	var ddl string
	err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'routine_runs'`).Scan(&ddl)
	if err != nil {
		return err
	}
	if strings.Contains(ddl, "'webhook'") {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE routine_runs_v45 (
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
  source TEXT NOT NULL DEFAULT 'schedule' CHECK (source IN ('schedule', 'manual', 'webhook')),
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
	if _, err := tx.Exec(`INSERT INTO routine_runs_v45(id, workspace_id, user_id, routine_id, agent_id, run_id, thread_id, scheduled_for, started_at, finished_at, status, detail, source, catchup, paused_ms, wake_ms, outage_from, outage_to, trigger_meta_json, delivery_key, created_at)
SELECT id, workspace_id, user_id, routine_id, agent_id, run_id, thread_id, scheduled_for, started_at, finished_at, status, detail, source, catchup, paused_ms, wake_ms, outage_from, outage_to, '', '', created_at FROM routine_runs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE routine_runs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`ALTER TABLE routine_runs_v45 RENAME TO routine_runs`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_routine_runs_slot ON routine_runs(routine_id, scheduled_for)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_routine_runs_user ON routine_runs(user_id, routine_id, scheduled_for)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_routine_runs_delivery ON routine_runs(routine_id, delivery_key) WHERE delivery_key != ''`); err != nil {
		return err
	}
	return tx.Commit()
}

func newWebhookToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func webhookSigFormatOK(v string) bool {
	switch v {
	case WebhookSigNone, WebhookSigHMACSHA256, WebhookSigSHA256Pref, WebhookSigTimestampV1:
		return true
	default:
		return false
	}
}

func cleanWebhookHeader(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if len(v) > 100 {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c <= 0x20 || c >= 0x7f || c == ':' {
			return "", false
		}
	}
	return v, true
}

const routineWebhookSelect = `SELECT id, workspace_id, user_id, routine_id, sig_header, sig_format, signing_secret_ct, signing_secret_nonce, rate_limit_per_min, created_at, rotated_at, last_triggered_at, trigger_count, revoked_at FROM routine_webhooks`

func scanRoutineWebhook(row interface{ Scan(...any) error }) (RoutineWebhook, []byte, []byte, error) {
	var wh RoutineWebhook
	var ct, nonce []byte
	err := row.Scan(
		&wh.ID, &wh.WorkspaceID, &wh.UserID, &wh.RoutineID,
		&wh.SigHeader, &wh.SigFormat, &ct, &nonce,
		&wh.RateLimitPerMin, &wh.CreatedAt, &wh.RotatedAt,
		&wh.LastTriggeredAt, &wh.TriggerCount, &wh.RevokedAt,
	)
	if err != nil {
		return RoutineWebhook{}, nil, nil, scanErr(err)
	}
	wh.HasSecret = len(ct) > 0 && len(nonce) > 0
	return wh, ct, nonce, nil
}

// CreateRoutineWebhook creates a new active webhook for one of the caller's live routines.
// Any previously active webhook on the same routine is revoked. The raw token is returned once.
func (s *Store) CreateRoutineWebhook(ctx context.Context, userID, routineID string) (RoutineWebhook, string, error) {
	routine, err := s.GetLiveRoutine(ctx, userID, routineID)
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	rawToken, err := newWebhookToken()
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	id, err := newID()
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	now := s.stamp(s.Now())
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE routine_webhooks SET revoked_at = ? WHERE user_id = ? AND routine_id = ? AND revoked_at = ''`, now, userID, routineID); err != nil {
		return RoutineWebhook{}, "", err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO routine_webhooks(id, workspace_id, user_id, routine_id, token_hash, sig_header, sig_format, rate_limit_per_min, created_at)
VALUES (?, ?, ?, ?, ?, '', ?, ?, ?)`,
		id, routine.WorkspaceID, userID, routine.ID, tokenHash(rawToken), WebhookSigNone, DefaultWebhookRateLimit, now); err != nil {
		return RoutineWebhook{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return RoutineWebhook{}, "", err
	}
	wh, err := s.GetRoutineWebhook(ctx, userID, routineID)
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	return wh, rawToken, nil
}

// RotateRoutineWebhook replaces the token hash on an active webhook (preserving its signature
// configuration and counters) or creates a new active webhook if none exists.
// The raw token is returned once and never stored in plaintext.
func (s *Store) RotateRoutineWebhook(ctx context.Context, userID, routineID string) (RoutineWebhook, string, error) {
	routine, err := s.GetLiveRoutine(ctx, userID, routineID)
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	rawToken, err := newWebhookToken()
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	now := s.stamp(s.Now())
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE routine_webhooks SET token_hash = ?, rotated_at = ? WHERE user_id = ? AND routine_id = ? AND revoked_at = ''`,
		tokenHash(rawToken), now, userID, routineID)
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	if n == 0 {
		id, err := newID()
		if err != nil {
			return RoutineWebhook{}, "", err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO routine_webhooks(id, workspace_id, user_id, routine_id, token_hash, sig_header, sig_format, rate_limit_per_min, created_at)
VALUES (?, ?, ?, ?, ?, '', ?, ?, ?)`,
			id, routine.WorkspaceID, userID, routine.ID, tokenHash(rawToken), WebhookSigNone, DefaultWebhookRateLimit, now); err != nil {
			return RoutineWebhook{}, "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return RoutineWebhook{}, "", err
	}
	wh, err := s.GetRoutineWebhook(ctx, userID, routineID)
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	return wh, rawToken, nil
}

// GetRoutineWebhook returns metadata for the active webhook of one of the caller's routines.
// Signing secrets and token hashes are never returned.
func (s *Store) GetRoutineWebhook(ctx context.Context, userID, routineID string) (RoutineWebhook, error) {
	if _, err := s.GetRoutine(ctx, userID, routineID); err != nil {
		return RoutineWebhook{}, err
	}
	row := s.db.QueryRowContext(ctx, routineWebhookSelect+` WHERE user_id = ? AND routine_id = ? AND revoked_at = '' LIMIT 1`, userID, routineID)
	wh, _, _, err := scanRoutineWebhook(row)
	return wh, err
}

// UpdateRoutineWebhook updates signature verification and rate limit settings for an active webhook.
func (s *Store) UpdateRoutineWebhook(ctx context.Context, userID, routineID string, in WebhookConfigInput) (RoutineWebhook, error) {
	if _, err := s.GetLiveRoutine(ctx, userID, routineID); err != nil {
		return RoutineWebhook{}, err
	}
	format := strings.TrimSpace(in.SigFormat)
	if format == "" {
		format = WebhookSigNone
	}
	if !webhookSigFormatOK(format) {
		return RoutineWebhook{}, ErrInvalid
	}
	header, ok := cleanWebhookHeader(in.SigHeader)
	if !ok {
		return RoutineWebhook{}, ErrInvalid
	}
	rate := in.RateLimitPerMin
	if rate == 0 {
		rate = DefaultWebhookRateLimit
	}
	if rate < 1 || rate > MaxWebhookRateLimit {
		return RoutineWebhook{}, ErrInvalid
	}
	cur, curCT, curNonce, err := scanRoutineWebhook(
		s.db.QueryRowContext(ctx, routineWebhookSelect+` WHERE user_id = ? AND routine_id = ? AND revoked_at = '' LIMIT 1`, userID, routineID),
	)
	if err != nil {
		return RoutineWebhook{}, err
	}
	var nextCT, nextNonce any
	if format == WebhookSigNone || in.ClearSecret {
		nextCT = nil
		nextNonce = nil
		if format != WebhookSigNone {
			return RoutineWebhook{}, ErrInvalid
		}
	} else if secret := strings.TrimSpace(in.SigningSecret); secret != "" {
		if len(secret) > MaxWebhookSecretLen || strings.ContainsAny(secret, "\x00\r\n") {
			return RoutineWebhook{}, ErrInvalid
		}
		ct, nonce, serr := s.seal([]byte(secret))
		if serr != nil {
			return RoutineWebhook{}, serr
		}
		nextCT = ct
		nextNonce = nonce
	} else if len(curCT) > 0 && len(curNonce) > 0 {
		nextCT = curCT
		nextNonce = curNonce
	} else {
		return RoutineWebhook{}, ErrInvalid
	}
	res, err := s.db.ExecContext(ctx, `UPDATE routine_webhooks SET sig_header = ?, sig_format = ?, signing_secret_ct = ?, signing_secret_nonce = ?, rate_limit_per_min = ?
WHERE id = ? AND user_id = ? AND revoked_at = ''`,
		header, format, nextCT, nextNonce, rate, cur.ID, userID)
	if err != nil {
		return RoutineWebhook{}, err
	}
	if err := rowsAffected(res); err != nil {
		return RoutineWebhook{}, err
	}
	return s.GetRoutineWebhook(ctx, userID, routineID)
}

// RevokeRoutineWebhook revokes the active webhook for one of the caller's routines.
func (s *Store) RevokeRoutineWebhook(ctx context.Context, userID, routineID string) error {
	if _, err := s.GetRoutine(ctx, userID, routineID); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE routine_webhooks SET revoked_at = ? WHERE user_id = ? AND routine_id = ? AND revoked_at = ''`,
		s.stamp(s.Now()), userID, routineID)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}

// LookupWebhookByToken resolves a raw inbound webhook token by SHA-256 hash.
// Returns ErrNotFound if the token is missing, revoked, or its routine is disabled,
// deleted, or not webhook-enabled.
func (s *Store) LookupWebhookByToken(ctx context.Context, rawToken string) (RoutineWebhook, string, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" || len(rawToken) > 256 {
		return RoutineWebhook{}, "", ErrNotFound
	}
	row := s.db.QueryRowContext(ctx, `SELECT w.id, w.workspace_id, w.user_id, w.routine_id, w.sig_header, w.sig_format, w.signing_secret_ct, w.signing_secret_nonce, w.rate_limit_per_min, w.created_at, w.rotated_at, w.last_triggered_at, w.trigger_count, w.revoked_at
FROM routine_webhooks w
JOIN routines r ON r.id = w.routine_id AND r.user_id = w.user_id
WHERE w.token_hash = ? AND w.revoked_at = '' AND r.deleted_at IS NULL AND r.enabled = 1 AND r.trigger_kind IN ('webhook', 'both')
LIMIT 1`, tokenHash(rawToken))
	wh, ct, nonce, err := scanRoutineWebhook(row)
	if err != nil {
		return RoutineWebhook{}, "", err
	}
	var secret string
	if len(ct) > 0 && len(nonce) > 0 {
		secret, err = s.openBox(ct, nonce)
		if err != nil {
			return RoutineWebhook{}, "", err
		}
	}
	return wh, secret, nil
}

// ClaimWebhook atomically claims a webhook-triggered routine run, deduplicating on deliveryKey
// when non-empty, updating webhook trigger stats, and queueing if the agent is busy or replacing.
func (s *Store) ClaimWebhook(ctx context.Context, userID, routineID, deliveryKey, metaJSON string) (RoutineRun, bool, error) {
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
	if !routine.Enabled || (routine.TriggerKind != TriggerWebhook && routine.TriggerKind != TriggerBoth) {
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
	detail := "Triggered by webhook"
	launch := true
	if s.replacingConn(ctx, conn, userID, routine.AgentID) {
		status = RoutineHeld
		detail = "Webhook trigger · waits for machine replacement"
		launch = false
	} else {
		occupied, err := s.busyConn(ctx, conn, userID, routine.AgentID)
		if err != nil {
			return RoutineRun{}, false, err
		}
		if occupied {
			status = RoutineQueued
			detail = "Webhook trigger · waits for reply in progress"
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
			id, routine.WorkspaceID, routine.UserID, routine.ID, routine.AgentID, stamp, status, detail, RoutineSourceWebhook, metaJSON, deliveryKey, s.stamp(s.Now()))
		if err != nil {
			return RoutineRun{}, false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return RoutineRun{}, false, err
		}
		if n > 0 {
			row, err = scanRoutineRun(conn.QueryRowContext(ctx, routineRunSelect+` WHERE id = ? AND user_id = ?`, id, routine.UserID))
			if err != nil {
				return RoutineRun{}, false, err
			}
			row.Launch = launch
			inserted = true
			break
		}
		when = when.Add(time.Millisecond)
	}
	if !inserted {
		return RoutineRun{}, false, ErrConflict
	}

	nowStamp := s.stamp(s.Now())
	if _, err := conn.ExecContext(ctx, `UPDATE routine_webhooks SET last_triggered_at = ?, trigger_count = trigger_count + 1 WHERE user_id = ? AND routine_id = ? AND revoked_at = ''`,
		nowStamp, userID, routineID); err != nil {
		return RoutineRun{}, false, err
	}
	if _, err := conn.ExecContext(ctx, `UPDATE routines SET last_run_at = ? WHERE id = ? AND user_id = ?`,
		nowStamp, routineID, userID); err != nil {
		return RoutineRun{}, false, err
	}

	commit = true
	return row, false, nil
}
