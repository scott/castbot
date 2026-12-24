package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"time"
)

// ApprovalActionToken binds a compact opaque Slack/Telegram callback token
// (26 bytes, well within Telegram's 64-byte callback_data limit) to one
// exact approval decision scoped to one user and workspace.
type ApprovalActionToken struct {
	Token       string
	WorkspaceID string
	UserID      string
	Kind        string
	ApprovalID  string
	Decision    string
	CallHash    string
	ExpiresAt   string
	UsedAt      string
	CreatedAt   string
}

// ApprovalAlertMessage records an outbound Slack or Telegram alert message
// sent for an approval so interactive callbacks or settlement can reference it.
type ApprovalAlertMessage struct {
	ID                string
	WorkspaceID       string
	UserID            string
	Provider          string
	Kind              string
	ApprovalID        string
	ExternalChannelID string
	ExternalMessageID string
	CreatedAt         string
}

func (s *Store) migrateV54() error {
	if err := s.ensureColumn("chat_routes", "allow_approvals", `ALTER TABLE chat_routes ADD COLUMN allow_approvals INTEGER NOT NULL DEFAULT 1`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS approval_action_tokens (
  token TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('approval', 'connect_approval')),
  approval_id TEXT NOT NULL,
  decision TEXT NOT NULL CHECK (decision IN ('approved', 'denied')),
  call_hash TEXT NOT NULL DEFAULT '',
  expires_at TEXT NOT NULL,
  used_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_approval_action_tokens_user ON approval_action_tokens(user_id, kind, approval_id)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS approval_alert_messages (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  provider TEXT NOT NULL CHECK (provider IN ('slack', 'telegram')),
  kind TEXT NOT NULL CHECK (kind IN ('approval', 'connect_approval')),
  approval_id TEXT NOT NULL,
  external_channel_id TEXT NOT NULL,
  external_message_id TEXT NOT NULL,
  created_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_approval_alert_messages_user ON approval_alert_messages(user_id, kind, approval_id)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (54) ON CONFLICT(version) DO NOTHING`)
	return err
}

// RuntimeApprovalCallHash returns a deterministic SHA-256 hex digest binding a
// runtime approval token to the exact tool name and arguments.
func RuntimeApprovalCallHash(tool, arguments string) string {
	sum := sha256.Sum256([]byte(tool + "\x00" + arguments))
	return hex.EncodeToString(sum[:])
}

func newCompactActionToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	// 4-byte prefix + 22-byte base64url = 26 bytes (<= 64-byte Telegram limit).
	return "cb1:" + base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// MintApprovalActionTokens creates one opaque Approve token and one opaque Deny
// token for a pending runtime or connection approval, strictly scoped to userID.
func (s *Store) MintApprovalActionTokens(ctx context.Context, userID, kind, approvalID, callHash string, expiresAt time.Time) (approveToken, denyToken string, err error) {
	kind = strings.TrimSpace(kind)
	if kind != "approval" && kind != "connect_approval" {
		return "", "", ErrInvalid
	}
	approvalID = strings.TrimSpace(approvalID)
	if approvalID == "" {
		return "", "", ErrInvalid
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return "", "", err
	}
	approveToken, err = newCompactActionToken()
	if err != nil {
		return "", "", err
	}
	denyToken, err = newCompactActionToken()
	if err != nil {
		return "", "", err
	}
	now := s.Now()
	if expiresAt.IsZero() {
		expiresAt = now.Add(10 * time.Minute)
	}
	stamp := s.stamp(now)
	exp := s.stamp(expiresAt.UTC())
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	stmt := `INSERT INTO approval_action_tokens(token, workspace_id, user_id, kind, approval_id, decision, call_hash, expires_at, used_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?)`
	if _, err := tx.ExecContext(ctx, stmt, approveToken, user.WorkspaceID, user.ID, kind, approvalID, "approved", callHash, exp, stamp); err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, stmt, denyToken, user.WorkspaceID, user.ID, kind, approvalID, "denied", callHash, exp, stamp); err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return approveToken, denyToken, nil
}

// LookupApprovalActionToken fetches an action token owned by userID.
// A token owned by a different user returns ErrNotFound.
func (s *Store) LookupApprovalActionToken(ctx context.Context, userID, token string) (ApprovalActionToken, error) {
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 64 {
		return ApprovalActionToken{}, ErrNotFound
	}
	var row ApprovalActionToken
	err := s.readDB().QueryRowContext(ctx, `SELECT token, workspace_id, user_id, kind, approval_id, decision, call_hash, expires_at, used_at, created_at
FROM approval_action_tokens WHERE token = ? AND user_id = ?`, token, userID).Scan(
		&row.Token, &row.WorkspaceID, &row.UserID, &row.Kind, &row.ApprovalID,
		&row.Decision, &row.CallHash, &row.ExpiresAt, &row.UsedAt, &row.CreatedAt,
	)
	if err != nil {
		return ApprovalActionToken{}, scanErr(err)
	}
	return row, nil
}

// MarkApprovalActionTokenUsed marks a token (and sibling tokens for the same
// approval) as used.
func (s *Store) MarkApprovalActionTokenUsed(ctx context.Context, userID, kind, approvalID string) error {
	now := s.stamp(s.Now())
	_, err := s.db.ExecContext(ctx, `UPDATE approval_action_tokens SET used_at = ? WHERE user_id = ? AND kind = ? AND approval_id = ? AND used_at = ''`, now, userID, kind, approvalID)
	return err
}

// RecordApprovalAlertMessage stores the external Slack/Telegram channel and
// message id of an outbound approval alert.
func (s *Store) RecordApprovalAlertMessage(ctx context.Context, userID, provider, kind, approvalID, channelID, messageID string) error {
	provider = strings.ToLower(strings.TrimSpace(provider))
	kind = strings.TrimSpace(kind)
	approvalID = strings.TrimSpace(approvalID)
	channelID = strings.TrimSpace(channelID)
	messageID = strings.TrimSpace(messageID)
	if (provider != ChatProviderSlack && provider != ChatProviderTelegram) ||
		(kind != "approval" && kind != "connect_approval") ||
		approvalID == "" || channelID == "" || messageID == "" {
		return ErrInvalid
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	id, err := newID()
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO approval_alert_messages(id, workspace_id, user_id, provider, kind, approval_id, external_channel_id, external_message_id, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, user.WorkspaceID, user.ID, provider, kind, approvalID, channelID, messageID, s.stamp(s.Now()))
	return err
}

// ListApprovalAlertMessages returns recorded outbound alert messages for one
// approval owned by userID.
func (s *Store) ListApprovalAlertMessages(ctx context.Context, userID, kind, approvalID string) ([]ApprovalAlertMessage, error) {
	rows, err := s.readDB().QueryContext(ctx, `SELECT id, workspace_id, user_id, provider, kind, approval_id, external_channel_id, external_message_id, created_at
FROM approval_alert_messages WHERE user_id = ? AND kind = ? AND approval_id = ? ORDER BY created_at, id`, userID, kind, approvalID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ApprovalAlertMessage
	for rows.Next() {
		var m ApprovalAlertMessage
		if err := rows.Scan(&m.ID, &m.WorkspaceID, &m.UserID, &m.Provider, &m.Kind, &m.ApprovalID, &m.ExternalChannelID, &m.ExternalMessageID, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
