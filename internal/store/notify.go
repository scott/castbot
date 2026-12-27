package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	NotifyKindSlack    = "slack"
	NotifyKindTelegram = "telegram"
	NotifyKindEmail    = "email"

	DeliveryPending   = "pending"
	DeliverySent      = "sent"
	DeliveryFailed    = "failed"
	DeliveryCancelled = "cancelled"

	// notifyTimeLayout is fixed-width UTC RFC3339 with microseconds so SQLite
	// string comparisons on next_attempt_at sort strictly chronologically.
	notifyTimeLayout = "2006-01-02T15:04:05.000000Z"
)

// NotificationPrefs stores one user's notification event toggles.
type NotificationPrefs struct {
	UserID           string
	WorkspaceID      string
	OnApproval       bool
	OnSecretRequest  bool
	OnRoutineFailure bool
	OnRoutineSuccess bool
	UpdatedAt        string
}

// NotificationChannel is one configured external notification channel.
// Secret values are never returned in this struct.
type NotificationChannel struct {
	ID          string
	WorkspaceID string
	UserID      string
	Kind        string
	Enabled     bool
	ConfigJSON  string
	HasSecret   bool
	CreatedAt   string
	UpdatedAt   string
}

// NotificationChannelInput carries fields to create or update a channel.
type NotificationChannelInput struct {
	Kind       string
	Enabled    bool
	ConfigJSON string
	Secret     string
}

// PushSubscription is one browser Web Push registration for a user.
// Endpoint and encryption keys are stored sealed and omitted here.
type PushSubscription struct {
	ID           string
	WorkspaceID  string
	UserID       string
	EndpointHash string
	Label        string
	UserAgent    string
	CreatedAt    string
	LastOKAt     string
	FailCount    int
	DisabledAt   string
}

// PushSubscriptionInput carries fields to save or refresh a push subscription.
type PushSubscriptionInput struct {
	Endpoint  string
	KeysJSON  string
	Label     string
	UserAgent string
}

// PushSubscriptionSecrets holds the decrypted endpoint and keys JSON for delivery.
type PushSubscriptionSecrets struct {
	Endpoint string
	KeysJSON string
}

// NotificationDelivery is one durable delivery job in the queue.
type NotificationDelivery struct {
	ID            string
	WorkspaceID   string
	UserID        string
	EventKind     string
	EventID       string
	ChannelRef    string
	PayloadJSON   string
	Status        string
	Attempts      int
	NextAttemptAt string
	LastError     string
	CreatedAt     string
	SentAt        string
}

// EnqueueDeliveryInput identifies one idempotent delivery to enqueue.
type EnqueueDeliveryInput struct {
	UserID      string
	EventKind   string
	EventID     string
	ChannelRef  string
	PayloadJSON string
}

func (s *Store) migrateV44() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS notification_prefs (
  user_id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  on_approval INTEGER NOT NULL DEFAULT 1,
  on_secret_request INTEGER NOT NULL DEFAULT 1,
  on_routine_failure INTEGER NOT NULL DEFAULT 1,
  on_routine_success INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS idx_notification_prefs_ws ON notification_prefs(workspace_id, user_id)`,
		`CREATE TABLE IF NOT EXISTS notification_channels (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('slack', 'telegram', 'email')),
  enabled INTEGER NOT NULL DEFAULT 1,
  config_json TEXT NOT NULL DEFAULT '{}',
  secret_ct BLOB,
  secret_nonce BLOB,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`,
		`CREATE INDEX IF NOT EXISTS idx_notification_channels_user ON notification_channels(user_id, kind)`,
		`CREATE TABLE IF NOT EXISTS push_subscriptions (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  endpoint_hash TEXT NOT NULL,
  endpoint_ct BLOB NOT NULL,
  endpoint_nonce BLOB NOT NULL,
  keys_ct BLOB NOT NULL,
  keys_nonce BLOB NOT NULL,
  label TEXT NOT NULL DEFAULT '',
  user_agent TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  last_ok_at TEXT NOT NULL DEFAULT '',
  fail_count INTEGER NOT NULL DEFAULT 0,
  disabled_at TEXT NOT NULL DEFAULT '',
  UNIQUE (user_id, endpoint_hash)
)`,
		`CREATE INDEX IF NOT EXISTS idx_push_subscriptions_user ON push_subscriptions(user_id, disabled_at)`,
		`CREATE TABLE IF NOT EXISTS notification_deliveries (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  event_kind TEXT NOT NULL,
  event_id TEXT NOT NULL,
  channel_ref TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('pending', 'sent', 'failed', 'cancelled')),
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_at TEXT NOT NULL,
  last_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  sent_at TEXT NOT NULL DEFAULT '',
  UNIQUE (user_id, event_kind, event_id, channel_ref)
)`,
		`DROP INDEX IF EXISTS idx_notification_deliveries_due`,
		`CREATE INDEX IF NOT EXISTS idx_notification_deliveries_user ON notification_deliveries(user_id, created_at)`,
		`CREATE TABLE IF NOT EXISTS instance_secrets (
  key TEXT PRIMARY KEY,
  ciphertext BLOB NOT NULL,
  nonce BLOB NOT NULL,
  updated_at TEXT NOT NULL
)`,
		`INSERT INTO schema_migrations(version) VALUES (44) ON CONFLICT(version) DO NOTHING`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func notifyStamp(t time.Time) string {
	return t.UTC().Format(notifyTimeLayout)
}

func validNotifyKind(kind string) bool {
	switch kind {
	case NotifyKindSlack, NotifyKindTelegram, NotifyKindEmail:
		return true
	default:
		return false
	}
}

func normalizeConfigJSON(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "{}", nil
	}
	if len(raw) > 16384 || !json.Valid([]byte(raw)) {
		return "", ErrInvalid
	}
	return raw, nil
}

func hashEndpoint(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:])
}

func clipNotifyError(msg string) string {
	msg = strings.ReplaceAll(msg, "\r", " ")
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.TrimSpace(msg)
	if len(msg) > 240 {
		msg = msg[:240]
	}
	return msg
}

// GetNotificationPrefs returns the user's notification preferences, defaulting to
// approvals=true, secret_requests=true, routine_failure=true, routine_success=false
// when no row has been saved yet.
func (s *Store) GetNotificationPrefs(ctx context.Context, userID string) (NotificationPrefs, error) {
	var p NotificationPrefs
	var onAppr, onSec, onFail, onSucc int
	err := s.readDB().QueryRowContext(ctx, `SELECT user_id, workspace_id, on_approval, on_secret_request, on_routine_failure, on_routine_success, updated_at
FROM notification_prefs WHERE user_id = ?`, userID).
		Scan(&p.UserID, &p.WorkspaceID, &onAppr, &onSec, &onFail, &onSucc, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		user, uerr := s.GetUser(ctx, userID)
		if uerr != nil {
			return NotificationPrefs{}, uerr
		}
		return NotificationPrefs{
			UserID:           user.ID,
			WorkspaceID:      user.WorkspaceID,
			OnApproval:       true,
			OnSecretRequest:  true,
			OnRoutineFailure: true,
			OnRoutineSuccess: false,
		}, nil
	}
	if err != nil {
		return NotificationPrefs{}, err
	}
	p.OnApproval = onAppr != 0
	p.OnSecretRequest = onSec != 0
	p.OnRoutineFailure = onFail != 0
	p.OnRoutineSuccess = onSucc != 0
	return p, nil
}

// UpsertNotificationPrefs saves one user's notification toggles.
func (s *Store) UpsertNotificationPrefs(ctx context.Context, userID string, in NotificationPrefs) (NotificationPrefs, error) {
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return NotificationPrefs{}, err
	}
	stamp := s.stamp(s.Now())
	_, err = s.db.ExecContext(ctx, `INSERT INTO notification_prefs(user_id, workspace_id, on_approval, on_secret_request, on_routine_failure, on_routine_success, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(user_id) DO UPDATE SET
  on_approval = excluded.on_approval,
  on_secret_request = excluded.on_secret_request,
  on_routine_failure = excluded.on_routine_failure,
  on_routine_success = excluded.on_routine_success,
  updated_at = excluded.updated_at`,
		user.ID, user.WorkspaceID,
		boolInt(in.OnApproval), boolInt(in.OnSecretRequest),
		boolInt(in.OnRoutineFailure), boolInt(in.OnRoutineSuccess),
		stamp,
	)
	if err != nil {
		return NotificationPrefs{}, err
	}
	return NotificationPrefs{
		UserID:           user.ID,
		WorkspaceID:      user.WorkspaceID,
		OnApproval:       in.OnApproval,
		OnSecretRequest:  in.OnSecretRequest,
		OnRoutineFailure: in.OnRoutineFailure,
		OnRoutineSuccess: in.OnRoutineSuccess,
		UpdatedAt:        stamp,
	}, nil
}

// CreateNotificationChannel creates an external notification channel, sealing
// any provided secret at rest with secretbox.
func (s *Store) CreateNotificationChannel(ctx context.Context, userID string, in NotificationChannelInput) (NotificationChannel, error) {
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if !validNotifyKind(kind) {
		return NotificationChannel{}, ErrInvalid
	}
	cfg, err := normalizeConfigJSON(in.ConfigJSON)
	if err != nil {
		return NotificationChannel{}, err
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return NotificationChannel{}, err
	}
	var ct, nonce []byte
	if in.Secret != "" {
		ct, nonce, err = s.seal([]byte(in.Secret))
		if err != nil {
			return NotificationChannel{}, err
		}
	}
	id, err := newID()
	if err != nil {
		return NotificationChannel{}, err
	}
	stamp := s.stamp(s.Now())
	_, err = s.db.ExecContext(ctx, `INSERT INTO notification_channels(id, workspace_id, user_id, kind, enabled, config_json, secret_ct, secret_nonce, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, user.WorkspaceID, user.ID, kind, boolInt(in.Enabled), cfg, ct, nonce, stamp, stamp)
	if err != nil {
		return NotificationChannel{}, err
	}
	return NotificationChannel{
		ID:          id,
		WorkspaceID: user.WorkspaceID,
		UserID:      user.ID,
		Kind:        kind,
		Enabled:     in.Enabled,
		ConfigJSON:  cfg,
		HasSecret:   len(ct) > 0,
		CreatedAt:   stamp,
		UpdatedAt:   stamp,
	}, nil
}

// GetNotificationChannel returns one channel's metadata scoped by user_id.
func (s *Store) GetNotificationChannel(ctx context.Context, userID, id string) (NotificationChannel, error) {
	var ch NotificationChannel
	var enabled, hasSecret int
	err := s.readDB().QueryRowContext(ctx, `SELECT id, workspace_id, user_id, kind, enabled, config_json, (secret_ct IS NOT NULL AND length(secret_ct) > 0), created_at, updated_at
FROM notification_channels WHERE user_id = ? AND id = ?`, userID, id).
		Scan(&ch.ID, &ch.WorkspaceID, &ch.UserID, &ch.Kind, &enabled, &ch.ConfigJSON, &hasSecret, &ch.CreatedAt, &ch.UpdatedAt)
	if err != nil {
		return NotificationChannel{}, scanErr(err)
	}
	ch.Enabled = enabled != 0
	ch.HasSecret = hasSecret != 0
	return ch, nil
}

// GetNotificationChannelSecret decrypts and returns a channel's secret scoped by user_id.
func (s *Store) GetNotificationChannelSecret(ctx context.Context, userID, id string) (string, error) {
	var ct, nonce []byte
	err := s.readDB().QueryRowContext(ctx, `SELECT secret_ct, secret_nonce FROM notification_channels WHERE user_id = ? AND id = ?`, userID, id).
		Scan(&ct, &nonce)
	if err != nil {
		return "", scanErr(err)
	}
	if len(ct) == 0 {
		return "", nil
	}
	return s.openBox(ct, nonce)
}

// ListNotificationChannels lists all notification channels for one user.
func (s *Store) ListNotificationChannels(ctx context.Context, userID string) ([]NotificationChannel, error) {
	return s.listNotificationChannels(ctx, userID, false)
}

// ListEnabledNotificationChannels lists enabled notification channels for one user.
func (s *Store) ListEnabledNotificationChannels(ctx context.Context, userID string) ([]NotificationChannel, error) {
	return s.listNotificationChannels(ctx, userID, true)
}

func (s *Store) listNotificationChannels(ctx context.Context, userID string, enabledOnly bool) ([]NotificationChannel, error) {
	q := `SELECT id, workspace_id, user_id, kind, enabled, config_json, (secret_ct IS NOT NULL AND length(secret_ct) > 0), created_at, updated_at
FROM notification_channels WHERE user_id = ?`
	if enabledOnly {
		q += ` AND enabled = 1`
	}
	q += ` ORDER BY created_at, id`
	rows, err := s.readDB().QueryContext(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NotificationChannel
	for rows.Next() {
		var ch NotificationChannel
		var enabled, hasSecret int
		if err := rows.Scan(&ch.ID, &ch.WorkspaceID, &ch.UserID, &ch.Kind, &enabled, &ch.ConfigJSON, &hasSecret, &ch.CreatedAt, &ch.UpdatedAt); err != nil {
			return nil, err
		}
		ch.Enabled = enabled != 0
		ch.HasSecret = hasSecret != 0
		out = append(out, ch)
	}
	return out, rows.Err()
}

// UpdateNotificationChannel updates a user's notification channel. When updateSecret
// is true, the stored ciphertext is replaced (or cleared if in.Secret is empty).
func (s *Store) UpdateNotificationChannel(ctx context.Context, userID, id string, in NotificationChannelInput, updateSecret bool) (NotificationChannel, error) {
	cfg, err := normalizeConfigJSON(in.ConfigJSON)
	if err != nil {
		return NotificationChannel{}, err
	}
	stamp := s.stamp(s.Now())
	var res sql.Result
	if updateSecret {
		var ct, nonce []byte
		if in.Secret != "" {
			ct, nonce, err = s.seal([]byte(in.Secret))
			if err != nil {
				return NotificationChannel{}, err
			}
		}
		res, err = s.db.ExecContext(ctx, `UPDATE notification_channels
SET enabled = ?, config_json = ?, secret_ct = ?, secret_nonce = ?, updated_at = ?
WHERE user_id = ? AND id = ?`,
			boolInt(in.Enabled), cfg, ct, nonce, stamp, userID, id)
	} else {
		res, err = s.db.ExecContext(ctx, `UPDATE notification_channels
SET enabled = ?, config_json = ?, updated_at = ?
WHERE user_id = ? AND id = ?`,
			boolInt(in.Enabled), cfg, stamp, userID, id)
	}
	if err != nil {
		return NotificationChannel{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return NotificationChannel{}, err
	}
	if n == 0 {
		return NotificationChannel{}, ErrNotFound
	}
	return s.GetNotificationChannel(ctx, userID, id)
}

// DeleteNotificationChannel removes one channel scoped by user_id.
func (s *Store) DeleteNotificationChannel(ctx context.Context, userID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notification_channels WHERE user_id = ? AND id = ?`, userID, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpsertPushSubscription stores or refreshes one browser push subscription for userID.
// Endpoint and keys JSON are encrypted at rest with secretbox and deduplicated per
// user via SHA-256 of the endpoint URL.
func (s *Store) UpsertPushSubscription(ctx context.Context, userID string, in PushSubscriptionInput) (PushSubscription, error) {
	endpoint := strings.TrimSpace(in.Endpoint)
	keysJSON := strings.TrimSpace(in.KeysJSON)
	if endpoint == "" || len(endpoint) > 2048 || keysJSON == "" || len(keysJSON) > 4096 || !json.Valid([]byte(keysJSON)) {
		return PushSubscription{}, ErrInvalid
	}
	label := strings.TrimSpace(in.Label)
	if len(label) > 120 {
		label = label[:120]
	}
	ua := strings.TrimSpace(in.UserAgent)
	if len(ua) > 300 {
		ua = ua[:300]
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return PushSubscription{}, err
	}
	epCT, epNonce, err := s.seal([]byte(endpoint))
	if err != nil {
		return PushSubscription{}, err
	}
	keysCT, keysNonce, err := s.seal([]byte(keysJSON))
	if err != nil {
		return PushSubscription{}, err
	}
	id, err := newID()
	if err != nil {
		return PushSubscription{}, err
	}
	epHash := hashEndpoint(endpoint)
	stamp := s.stamp(s.Now())
	_, err = s.db.ExecContext(ctx, `INSERT INTO push_subscriptions(id, workspace_id, user_id, endpoint_hash, endpoint_ct, endpoint_nonce, keys_ct, keys_nonce, label, user_agent, created_at, last_ok_at, fail_count, disabled_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, '')
ON CONFLICT(user_id, endpoint_hash) DO UPDATE SET
  endpoint_ct = excluded.endpoint_ct,
  endpoint_nonce = excluded.endpoint_nonce,
  keys_ct = excluded.keys_ct,
  keys_nonce = excluded.keys_nonce,
  label = excluded.label,
  user_agent = excluded.user_agent,
  fail_count = 0,
  disabled_at = ''`,
		id, user.WorkspaceID, user.ID, epHash, epCT, epNonce, keysCT, keysNonce, label, ua, stamp)
	if err != nil {
		return PushSubscription{}, err
	}
	return s.getPushSubscriptionByHash(ctx, user.ID, epHash)
}

func (s *Store) getPushSubscriptionByHash(ctx context.Context, userID, epHash string) (PushSubscription, error) {
	var sub PushSubscription
	err := s.readDB().QueryRowContext(ctx, `SELECT id, workspace_id, user_id, endpoint_hash, label, user_agent, created_at, last_ok_at, fail_count, disabled_at
FROM push_subscriptions WHERE user_id = ? AND endpoint_hash = ?`, userID, epHash).
		Scan(&sub.ID, &sub.WorkspaceID, &sub.UserID, &sub.EndpointHash, &sub.Label, &sub.UserAgent, &sub.CreatedAt, &sub.LastOKAt, &sub.FailCount, &sub.DisabledAt)
	if err != nil {
		return PushSubscription{}, scanErr(err)
	}
	return sub, nil
}

// GetPushSubscription returns one push subscription's metadata scoped by user_id.
func (s *Store) GetPushSubscription(ctx context.Context, userID, id string) (PushSubscription, error) {
	var sub PushSubscription
	err := s.readDB().QueryRowContext(ctx, `SELECT id, workspace_id, user_id, endpoint_hash, label, user_agent, created_at, last_ok_at, fail_count, disabled_at
FROM push_subscriptions WHERE user_id = ? AND id = ?`, userID, id).
		Scan(&sub.ID, &sub.WorkspaceID, &sub.UserID, &sub.EndpointHash, &sub.Label, &sub.UserAgent, &sub.CreatedAt, &sub.LastOKAt, &sub.FailCount, &sub.DisabledAt)
	if err != nil {
		return PushSubscription{}, scanErr(err)
	}
	return sub, nil
}

// GetPushSubscriptionSecrets decrypts endpoint and keys JSON for delivery, scoped by user_id.
func (s *Store) GetPushSubscriptionSecrets(ctx context.Context, userID, id string) (PushSubscriptionSecrets, error) {
	var epCT, epNonce, keysCT, keysNonce []byte
	err := s.readDB().QueryRowContext(ctx, `SELECT endpoint_ct, endpoint_nonce, keys_ct, keys_nonce
FROM push_subscriptions WHERE user_id = ? AND id = ?`, userID, id).
		Scan(&epCT, &epNonce, &keysCT, &keysNonce)
	if err != nil {
		return PushSubscriptionSecrets{}, scanErr(err)
	}
	endpoint, err := s.openBox(epCT, epNonce)
	if err != nil {
		return PushSubscriptionSecrets{}, err
	}
	keys, err := s.openBox(keysCT, keysNonce)
	if err != nil {
		return PushSubscriptionSecrets{}, err
	}
	return PushSubscriptionSecrets{Endpoint: endpoint, KeysJSON: keys}, nil
}

// ListPushSubscriptions returns all push subscriptions for one user.
func (s *Store) ListPushSubscriptions(ctx context.Context, userID string) ([]PushSubscription, error) {
	return s.listPushSubscriptions(ctx, userID, false)
}

// ListActivePushSubscriptions returns non-disabled push subscriptions for one user.
func (s *Store) ListActivePushSubscriptions(ctx context.Context, userID string) ([]PushSubscription, error) {
	return s.listPushSubscriptions(ctx, userID, true)
}

func (s *Store) listPushSubscriptions(ctx context.Context, userID string, activeOnly bool) ([]PushSubscription, error) {
	q := `SELECT id, workspace_id, user_id, endpoint_hash, label, user_agent, created_at, last_ok_at, fail_count, disabled_at
FROM push_subscriptions WHERE user_id = ?`
	if activeOnly {
		q += ` AND disabled_at = ''`
	}
	q += ` ORDER BY created_at, id`
	rows, err := s.readDB().QueryContext(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PushSubscription
	for rows.Next() {
		var sub PushSubscription
		if err := rows.Scan(&sub.ID, &sub.WorkspaceID, &sub.UserID, &sub.EndpointHash, &sub.Label, &sub.UserAgent, &sub.CreatedAt, &sub.LastOKAt, &sub.FailCount, &sub.DisabledAt); err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// MarkPushSubscriptionOK records a successful push delivery and clears fail_count.
func (s *Store) MarkPushSubscriptionOK(ctx context.Context, userID, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE push_subscriptions SET last_ok_at = ?, fail_count = 0 WHERE user_id = ? AND id = ?`,
		s.stamp(s.Now()), userID, id)
	return err
}

// RecordPushSubscriptionFailure increments fail_count and disables the subscription when requested.
func (s *Store) RecordPushSubscriptionFailure(ctx context.Context, userID, id string, disable bool) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if disable {
		if _, err := tx.ExecContext(ctx, `UPDATE push_subscriptions SET fail_count = fail_count + 1, disabled_at = CASE WHEN disabled_at = '' THEN ? ELSE disabled_at END WHERE user_id = ? AND id = ?`,
			s.stamp(s.Now()), userID, id); err != nil {
			return 0, err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE push_subscriptions SET fail_count = fail_count + 1 WHERE user_id = ? AND id = ?`,
			userID, id); err != nil {
			return 0, err
		}
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT fail_count FROM push_subscriptions WHERE user_id = ? AND id = ?`, userID, id).Scan(&count); err != nil {
		return 0, scanErr(err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

// DeletePushSubscription deletes one push subscription scoped by user_id.
func (s *Store) DeletePushSubscription(ctx context.Context, userID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE user_id = ? AND id = ?`, userID, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeletePushSubscriptionByEndpoint deletes one push subscription matching the
// endpoint SHA-256 hash, strictly scoped by user_id.
func (s *Store) DeletePushSubscriptionByEndpoint(ctx context.Context, userID, endpoint string) error {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return ErrInvalid
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint_hash = ?`, userID, hashEndpoint(endpoint))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// EnqueueNotificationDelivery inserts a pending delivery idempotently on
// (user_id, event_kind, event_id, channel_ref). inserted is false when an
// existing row already occupies that idempotency key.
func (s *Store) EnqueueNotificationDelivery(ctx context.Context, in EnqueueDeliveryInput) (NotificationDelivery, bool, error) {
	in.UserID = strings.TrimSpace(in.UserID)
	in.EventKind = strings.TrimSpace(in.EventKind)
	in.EventID = strings.TrimSpace(in.EventID)
	in.ChannelRef = strings.TrimSpace(in.ChannelRef)
	in.PayloadJSON = strings.TrimSpace(in.PayloadJSON)
	if in.UserID == "" || in.EventKind == "" || in.EventID == "" || in.ChannelRef == "" || in.PayloadJSON == "" || !json.Valid([]byte(in.PayloadJSON)) {
		return NotificationDelivery{}, false, ErrInvalid
	}
	user, err := s.GetUser(ctx, in.UserID)
	if err != nil {
		return NotificationDelivery{}, false, err
	}
	id, err := newID()
	if err != nil {
		return NotificationDelivery{}, false, err
	}
	now := s.Now()
	createdAt := s.stamp(now)
	nextAt := notifyStamp(now)
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO notification_deliveries(id, workspace_id, user_id, event_kind, event_id, channel_ref, payload_json, status, attempts, next_attempt_at, last_error, created_at, sent_at)
VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', 0, ?, '', ?, '')`,
		id, user.WorkspaceID, user.ID, in.EventKind, in.EventID, in.ChannelRef, in.PayloadJSON, nextAt, createdAt)
	if err != nil {
		return NotificationDelivery{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return NotificationDelivery{}, false, err
	}
	if n == 1 {
		return NotificationDelivery{
			ID:            id,
			WorkspaceID:   user.WorkspaceID,
			UserID:        user.ID,
			EventKind:     in.EventKind,
			EventID:       in.EventID,
			ChannelRef:    in.ChannelRef,
			PayloadJSON:   in.PayloadJSON,
			Status:        DeliveryPending,
			Attempts:      0,
			NextAttemptAt: nextAt,
			CreatedAt:     createdAt,
		}, true, nil
	}
	existing, err := s.getNotificationDeliveryByKey(ctx, user.ID, in.EventKind, in.EventID, in.ChannelRef)
	if err != nil {
		return NotificationDelivery{}, false, err
	}
	return existing, false, nil
}

func (s *Store) getNotificationDeliveryByKey(ctx context.Context, userID, eventKind, eventID, channelRef string) (NotificationDelivery, error) {
	var d NotificationDelivery
	err := s.readDB().QueryRowContext(ctx, `SELECT id, workspace_id, user_id, event_kind, event_id, channel_ref, payload_json, status, attempts, next_attempt_at, last_error, created_at, sent_at
FROM notification_deliveries WHERE user_id = ? AND event_kind = ? AND event_id = ? AND channel_ref = ?`,
		userID, eventKind, eventID, channelRef).
		Scan(&d.ID, &d.WorkspaceID, &d.UserID, &d.EventKind, &d.EventID, &d.ChannelRef, &d.PayloadJSON, &d.Status, &d.Attempts, &d.NextAttemptAt, &d.LastError, &d.CreatedAt, &d.SentAt)
	if err != nil {
		return NotificationDelivery{}, scanErr(err)
	}
	return d, nil
}

// GetNotificationDelivery returns one delivery row scoped by user_id.
func (s *Store) GetNotificationDelivery(ctx context.Context, userID, id string) (NotificationDelivery, error) {
	var d NotificationDelivery
	err := s.readDB().QueryRowContext(ctx, `SELECT id, workspace_id, user_id, event_kind, event_id, channel_ref, payload_json, status, attempts, next_attempt_at, last_error, created_at, sent_at
FROM notification_deliveries WHERE user_id = ? AND id = ?`, userID, id).
		Scan(&d.ID, &d.WorkspaceID, &d.UserID, &d.EventKind, &d.EventID, &d.ChannelRef, &d.PayloadJSON, &d.Status, &d.Attempts, &d.NextAttemptAt, &d.LastError, &d.CreatedAt, &d.SentAt)
	if err != nil {
		return NotificationDelivery{}, scanErr(err)
	}
	return d, nil
}

// ListNotificationDeliveries lists recent deliveries for one user.
func (s *Store) ListNotificationDeliveries(ctx context.Context, userID string, limit int) ([]NotificationDelivery, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT id, workspace_id, user_id, event_kind, event_id, channel_ref, payload_json, status, attempts, next_attempt_at, last_error, created_at, sent_at
FROM notification_deliveries WHERE user_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NotificationDelivery
	for rows.Next() {
		var d NotificationDelivery
		if err := rows.Scan(&d.ID, &d.WorkspaceID, &d.UserID, &d.EventKind, &d.EventID, &d.ChannelRef, &d.PayloadJSON, &d.Status, &d.Attempts, &d.NextAttemptAt, &d.LastError, &d.CreatedAt, &d.SentAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ClaimDueNotificationDeliveries atomically claims up to limit pending deliveries
// whose next_attempt_at is due. It increments attempts and pushes next_attempt_at
// forward by lease so concurrent workers do not pick up the same row twice.
func (s *Store) ClaimDueNotificationDeliveries(ctx context.Context, limit int, lease time.Duration) ([]NotificationDelivery, error) {
	if limit <= 0 {
		limit = 10
	}
	if lease <= 0 {
		lease = 30 * time.Second
	}
	now := s.Now()
	nowStr := notifyStamp(now)
	leaseStr := notifyStamp(now.Add(lease))

	// Fast read-only pre-check avoids acquiring SQLite's exclusive write lock on
	// every idle polling tick when no deliveries are due.
	var due int
	if err := s.readDB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM notification_deliveries WHERE status = 'pending' AND next_attempt_at <= ?)`, nowStr).Scan(&due); err != nil {
		return nil, err
	}
	if due == 0 {
		return nil, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT id, workspace_id, user_id, event_kind, event_id, channel_ref, payload_json, status, attempts, next_attempt_at, last_error, created_at, sent_at
FROM notification_deliveries
WHERE status = 'pending' AND next_attempt_at <= ?
ORDER BY next_attempt_at, created_at, id
LIMIT ?`, nowStr, limit)
	if err != nil {
		return nil, err
	}
	var out []NotificationDelivery
	for rows.Next() {
		var d NotificationDelivery
		if err := rows.Scan(&d.ID, &d.WorkspaceID, &d.UserID, &d.EventKind, &d.EventID, &d.ChannelRef, &d.PayloadJSON, &d.Status, &d.Attempts, &d.NextAttemptAt, &d.LastError, &d.CreatedAt, &d.SentAt); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	for i := range out {
		if _, err := tx.ExecContext(ctx, `UPDATE notification_deliveries
SET attempts = attempts + 1, next_attempt_at = ?
WHERE user_id = ? AND id = ? AND status = 'pending'`,
			leaseStr, out[i].UserID, out[i].ID); err != nil {
			return nil, err
		}
		out[i].Attempts++
		out[i].NextAttemptAt = leaseStr
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

// MarkNotificationDeliverySent transitions a pending delivery to sent.
func (s *Store) MarkNotificationDeliverySent(ctx context.Context, userID, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_deliveries
SET status = 'sent', sent_at = ?, last_error = ''
WHERE user_id = ? AND id = ? AND status = 'pending'`,
		s.stamp(s.Now()), userID, id)
	return err
}

// MarkNotificationDeliveryRetry schedules a pending delivery for another attempt.
func (s *Store) MarkNotificationDeliveryRetry(ctx context.Context, userID, id string, nextAttemptAt time.Time, lastErr string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_deliveries
SET status = 'pending', next_attempt_at = ?, last_error = ?
WHERE user_id = ? AND id = ? AND status = 'pending'`,
		notifyStamp(nextAttemptAt), clipNotifyError(lastErr), userID, id)
	return err
}

// MarkNotificationDeliveryFailed marks a pending delivery as permanently failed.
func (s *Store) MarkNotificationDeliveryFailed(ctx context.Context, userID, id, lastErr string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_deliveries
SET status = 'failed', last_error = ?
WHERE user_id = ? AND id = ? AND status = 'pending'`,
		clipNotifyError(lastErr), userID, id)
	return err
}

// MarkNotificationDeliveryCancelled marks a pending delivery as cancelled.
func (s *Store) MarkNotificationDeliveryCancelled(ctx context.Context, userID, id, reason string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_deliveries
SET status = 'cancelled', last_error = ?
WHERE user_id = ? AND id = ? AND status = 'pending'`,
		clipNotifyError(reason), userID, id)
	return err
}

// CancelPendingNotificationDeliveries cancels all pending deliveries for one event.
func (s *Store) CancelPendingNotificationDeliveries(ctx context.Context, userID, eventKind, eventID string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE notification_deliveries
SET status = 'cancelled'
WHERE user_id = ? AND event_kind = ? AND event_id = ? AND status = 'pending'`,
		userID, eventKind, eventID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// RecordNotifyAudit appends one safe notification audit row for userID.
// detail must contain only safe metadata (never secrets, tokens, or endpoints).
func (s *Store) RecordNotifyAudit(ctx context.Context, userID, action, target string, detail map[string]string) error {
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	if detail == nil {
		detail = map[string]string{}
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO audit_log(workspace_id, user_id, actor_kind, actor_id, action, target, detail_json, created_at)
VALUES (?, ?, 'system', 'system:notify', ?, ?, ?, ?)`,
		user.WorkspaceID, user.ID, action, target, string(raw), s.stamp(s.Now()))
	return err
}

func validInstanceSecretKey(key string) bool {
	if key == "" || len(key) > 120 {
		return false
	}
	for _, r := range key {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' || r == ':' {
			continue
		}
		return false
	}
	return true
}

// GetInstanceSecret reads and decrypts an instance-level secret (such as a VAPID private key).
func (s *Store) GetInstanceSecret(ctx context.Context, key string) (string, error) {
	key = strings.TrimSpace(key)
	if !validInstanceSecretKey(key) {
		return "", ErrInvalid
	}
	var ct, nonce []byte
	err := s.readDB().QueryRowContext(ctx, `SELECT ciphertext, nonce FROM instance_secrets WHERE key = ?`, key).
		Scan(&ct, &nonce)
	if err != nil {
		return "", scanErr(err)
	}
	return s.openBox(ct, nonce)
}

// SetInstanceSecret encrypts and stores an instance-level secret using secretbox.
func (s *Store) SetInstanceSecret(ctx context.Context, key, value string) error {
	key = strings.TrimSpace(key)
	if !validInstanceSecretKey(key) || value == "" {
		return ErrInvalid
	}
	ct, nonce, err := s.seal([]byte(value))
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO instance_secrets(key, ciphertext, nonce, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(key) DO UPDATE SET
  ciphertext = excluded.ciphertext,
  nonce = excluded.nonce,
  updated_at = excluded.updated_at`,
		key, ct, nonce, s.stamp(s.Now()))
	return err
}
