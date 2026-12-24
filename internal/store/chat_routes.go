package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	ThreadKindExternal = "external"

	ChatProviderSlack    = "slack"
	ChatProviderTelegram = "telegram"

	ChatReplyModeThread  = "thread"
	ChatReplyModeChannel = "channel"

	ChatTransportWebhook = "webhook"
	ChatTransportPolling = "polling"
	ChatTransportSocket  = "socket"

	maxChatRouteKeyLen   = 128
	maxChatScopeLen      = 128
	maxChatSenderLen     = 128
	maxChatAllowedCount  = 200
	maxChatThreadKeyLen  = 256
	maxChatEventIDLen    = 256
	maxChatReplyErrorLen = 400
)

// ChatRoute configures inbound chat routing from an external provider (Slack or Telegram)
// to one of the owner's agents. Signing secrets and webhook secret hashes are never
// exposed on this metadata struct.
type ChatRoute struct {
	ID               string
	WorkspaceID      string
	UserID           string
	Provider         string
	RouteKey         string
	AgentID          string
	ExternalScopeID  string
	AllowedSenders   []string
	ReplyMode        string
	ApprovalPolicy   string
	Transport        string
	Enabled          bool
	AllowApprovals   bool
	HasSigningSecret bool
	HasWebhookSecret bool
	PollOffset       int64
	CreatedAt        string
	UpdatedAt        string
	DeletedAt        string
}

// ChatRouteInput carries writable fields for creating or updating a chat route.
type ChatRouteInput struct {
	Provider           string
	RouteKey           string
	AgentID            string
	ExternalScopeID    string
	AllowedSenders     []string
	ReplyMode          string
	ApprovalPolicy     string
	Transport          string
	Enabled            bool
	AllowApprovals     *bool
	SigningSecret      string
	ClearSigningSecret bool
	WebhookSecret      string
	ClearWebhookSecret bool
	PollOffset         int64
}

// ChatInboundRun links an agent run back to the external chat route, channel,
// thread, and reply target so post-run hooks and approval notices deliver replies
// back to the originating conversation.
type ChatInboundRun struct {
	RunID             string
	WorkspaceID       string
	UserID            string
	RouteID           string
	Provider          string
	ExternalChannelID string
	ExternalThreadKey string
	ReplyToMessageID  string
	ApprovalPolicy    string
	ReplySentAt       string
	ReplyError        string
	CreatedAt         string
}

func (s *Store) migrateV46() error {
	if err := s.allowExternalThread(); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS chat_routes (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  provider TEXT NOT NULL CHECK (provider IN ('slack', 'telegram')),
  route_key TEXT NOT NULL UNIQUE,
  agent_id TEXT NOT NULL,
  external_scope_id TEXT NOT NULL DEFAULT '',
  allowed_senders_json TEXT NOT NULL DEFAULT '[]',
  reply_mode TEXT NOT NULL DEFAULT 'thread' CHECK (reply_mode IN ('thread', 'channel')),
  approval_policy TEXT NOT NULL DEFAULT 'wait' CHECK (approval_policy IN ('wait', 'deny')),
  transport TEXT NOT NULL DEFAULT 'webhook' CHECK (transport IN ('webhook', 'polling', 'socket')),
  enabled INTEGER NOT NULL DEFAULT 1,
  signing_secret_ct BLOB,
  signing_secret_nonce BLOB,
  webhook_secret_hash TEXT NOT NULL DEFAULT '',
  poll_offset INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  deleted_at TEXT NOT NULL DEFAULT ''
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_chat_routes_user ON chat_routes(user_id, deleted_at)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_chat_routes_agent ON chat_routes(user_id, agent_id, deleted_at)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS chat_thread_links (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  route_id TEXT NOT NULL,
  external_thread_key TEXT NOT NULL,
  thread_id TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(route_id, external_thread_key)
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_chat_thread_links_user ON chat_thread_links(user_id, route_id)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_chat_thread_links_thread ON chat_thread_links(user_id, thread_id)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS chat_inbound_dedupe (
  route_id TEXT NOT NULL,
  external_event_id TEXT NOT NULL,
  seen_at TEXT NOT NULL,
  PRIMARY KEY (route_id, external_event_id)
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_chat_inbound_dedupe_seen ON chat_inbound_dedupe(seen_at)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS chat_inbound_runs (
  run_id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  route_id TEXT NOT NULL,
  provider TEXT NOT NULL CHECK (provider IN ('slack', 'telegram')),
  external_channel_id TEXT NOT NULL,
  external_thread_key TEXT NOT NULL,
  reply_to_message_id TEXT NOT NULL DEFAULT '',
  approval_policy TEXT NOT NULL DEFAULT 'wait' CHECK (approval_policy IN ('wait', 'deny')),
  reply_sent_at TEXT NOT NULL DEFAULT '',
  reply_error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_chat_inbound_runs_user ON chat_inbound_runs(user_id, route_id, created_at)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (46) ON CONFLICT(version) DO NOTHING`)
	return err
}

// allowExternalThread rebuilds threads when an older database still rejects
// kind external. SQLite cannot alter a CHECK constraint in place.
func (s *Store) allowExternalThread() error {
	var ddl string
	err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'threads'`).Scan(&ddl)
	if err != nil {
		return err
	}
	if strings.Contains(ddl, "'external'") {
		return nil
	}
	if err := s.ensureColumn("threads", "job_id", `ALTER TABLE threads ADD COLUMN job_id TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE threads_v46 (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('dm', 'group', 'routine', 'cli', 'agent_dm', 'agent_chat', 'external')),
  agent_id TEXT,
  title TEXT NOT NULL DEFAULT '',
  cast_session_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  job_id TEXT NOT NULL DEFAULT ''
)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO threads_v46(id, workspace_id, user_id, kind, agent_id, title, cast_session_id, created_at, job_id)
SELECT id, workspace_id, user_id, kind, agent_id, title, cast_session_id, created_at, job_id FROM threads`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DROP TABLE threads`); err != nil {
		return err
	}
	if _, err := tx.Exec(`ALTER TABLE threads_v46 RENAME TO threads`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX idx_threads_user ON threads(user_id, agent_id)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX idx_threads_cli_session ON threads(user_id, agent_id, cast_session_id) WHERE kind = 'cli' AND cast_session_id != ''`); err != nil {
		return err
	}
	if _, err := tx.Exec(`CREATE INDEX idx_threads_job ON threads(user_id, job_id)`); err != nil {
		return err
	}
	return tx.Commit()
}

func chatProviderOK(v string) bool {
	return v == ChatProviderSlack || v == ChatProviderTelegram
}

func chatReplyModeOK(v string) bool {
	return v == ChatReplyModeThread || v == ChatReplyModeChannel
}

func chatApprovalPolicyOK(v string) bool {
	return v == ApprovalWait || v == ApprovalDeny
}

func chatTransportOK(v string) bool {
	return v == ChatTransportWebhook || v == ChatTransportPolling || v == ChatTransportSocket
}

func cleanChatToken(v string, max int) (string, bool) {
	v = strings.TrimSpace(v)
	if len(v) > max {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] == 0x7f {
			return "", false
		}
	}
	return v, true
}

func cleanChatRouteKey(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > maxChatRouteKeyLen {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c <= 0x20 || c >= 0x7f || c == '/' || c == '?' || c == '#' {
			return "", false
		}
	}
	return v, true
}

func normalizeAllowedSenders(in []string) ([]string, string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s, ok := cleanChatToken(raw, maxChatSenderLen)
		if !ok {
			return nil, "", ErrInvalid
		}
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if len(out) > maxChatAllowedCount {
			return nil, "", ErrInvalid
		}
	}
	rawJSON, err := json.Marshal(out)
	if err != nil {
		return nil, "", err
	}
	return out, string(rawJSON), nil
}

func decodeAllowedSenders(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return nil
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		item = strings.TrimSpace(item)
		if item != "" {
			out = append(out, item)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

const chatRouteSelect = `SELECT id, workspace_id, user_id, provider, route_key, agent_id, external_scope_id, allowed_senders_json, reply_mode, approval_policy, transport, enabled, COALESCE(allow_approvals, 1), signing_secret_ct, signing_secret_nonce, webhook_secret_hash, poll_offset, created_at, updated_at, deleted_at FROM chat_routes`

func scanChatRoute(row interface{ Scan(...any) error }) (ChatRoute, []byte, []byte, string, error) {
	var r ChatRoute
	var allowedJSON string
	var enabled, allowApprovals int
	var ct, nonce []byte
	var webhookHash string
	err := row.Scan(
		&r.ID, &r.WorkspaceID, &r.UserID, &r.Provider, &r.RouteKey, &r.AgentID,
		&r.ExternalScopeID, &allowedJSON, &r.ReplyMode, &r.ApprovalPolicy, &r.Transport,
		&enabled, &allowApprovals, &ct, &nonce, &webhookHash, &r.PollOffset,
		&r.CreatedAt, &r.UpdatedAt, &r.DeletedAt,
	)
	if err != nil {
		return ChatRoute{}, nil, nil, "", scanErr(err)
	}
	r.AllowedSenders = decodeAllowedSenders(allowedJSON)
	r.Enabled = enabled != 0
	r.AllowApprovals = allowApprovals != 0
	r.HasSigningSecret = len(ct) > 0 && len(nonce) > 0
	r.HasWebhookSecret = webhookHash != ""
	return r, ct, nonce, webhookHash, nil
}

// CreateChatRoute creates a new inbound chat route scoped to the caller's user and workspace.
func (s *Store) CreateChatRoute(ctx context.Context, userID string, in ChatRouteInput) (ChatRoute, error) {
	provider := strings.ToLower(strings.TrimSpace(in.Provider))
	if !chatProviderOK(provider) {
		return ChatRoute{}, ErrInvalid
	}
	agent, err := s.GetAgent(ctx, userID, strings.TrimSpace(in.AgentID))
	if err != nil {
		return ChatRoute{}, err
	}
	scopeID, ok := cleanChatToken(in.ExternalScopeID, maxChatScopeLen)
	if !ok {
		return ChatRoute{}, ErrInvalid
	}
	_, allowedJSON, err := normalizeAllowedSenders(in.AllowedSenders)
	if err != nil {
		return ChatRoute{}, err
	}
	replyMode := strings.ToLower(strings.TrimSpace(in.ReplyMode))
	if replyMode == "" {
		replyMode = ChatReplyModeThread
	}
	if !chatReplyModeOK(replyMode) {
		return ChatRoute{}, ErrInvalid
	}
	approvalPolicy := strings.ToLower(strings.TrimSpace(in.ApprovalPolicy))
	if approvalPolicy == "" {
		approvalPolicy = ApprovalWait
	}
	if !chatApprovalPolicyOK(approvalPolicy) {
		return ChatRoute{}, ErrInvalid
	}
	transport := strings.ToLower(strings.TrimSpace(in.Transport))
	if transport == "" {
		transport = ChatTransportWebhook
	}
	if !chatTransportOK(transport) {
		return ChatRoute{}, ErrInvalid
	}
	routeKey := strings.TrimSpace(in.RouteKey)
	if routeKey == "" {
		routeKey, err = newWebhookToken()
		if err != nil {
			return ChatRoute{}, err
		}
	} else if cleaned, ok := cleanChatRouteKey(routeKey); ok {
		routeKey = cleaned
	} else {
		return ChatRoute{}, ErrInvalid
	}

	var ct, nonce any
	if secret := strings.TrimSpace(in.SigningSecret); secret != "" {
		if len(secret) > MaxWebhookSecretLen || strings.ContainsAny(secret, "\x00\r\n") {
			return ChatRoute{}, ErrInvalid
		}
		sealedCT, sealedNonce, serr := s.seal([]byte(secret))
		if serr != nil {
			return ChatRoute{}, serr
		}
		ct = sealedCT
		nonce = sealedNonce
	}
	webhookHash := ""
	if secret := strings.TrimSpace(in.WebhookSecret); secret != "" {
		if len(secret) > MaxWebhookSecretLen || strings.ContainsAny(secret, "\x00\r\n") {
			return ChatRoute{}, ErrInvalid
		}
		webhookHash = tokenHash(secret)
	}

	id, err := newID()
	if err != nil {
		return ChatRoute{}, err
	}
	enabled := 0
	if in.Enabled {
		enabled = 1
	}
	allowApprovals := 1
	if in.AllowApprovals != nil && !*in.AllowApprovals {
		allowApprovals = 0
	}
	now := s.stamp(s.Now())
	_, err = s.db.ExecContext(ctx, `INSERT INTO chat_routes(
  id, workspace_id, user_id, provider, route_key, agent_id, external_scope_id,
  allowed_senders_json, reply_mode, approval_policy, transport, enabled, allow_approvals,
  signing_secret_ct, signing_secret_nonce, webhook_secret_hash, poll_offset,
  created_at, updated_at, deleted_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')`,
		id, agent.WorkspaceID, userID, provider, routeKey, agent.ID, scopeID,
		allowedJSON, replyMode, approvalPolicy, transport, enabled, allowApprovals,
		ct, nonce, webhookHash, in.PollOffset, now, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return ChatRoute{}, ErrConflict
		}
		return ChatRoute{}, err
	}
	return s.GetChatRoute(ctx, userID, id)
}

// GetChatRoute returns one non-deleted chat route owned by userID.
func (s *Store) GetChatRoute(ctx context.Context, userID, id string) (ChatRoute, error) {
	row := s.db.QueryRowContext(ctx, chatRouteSelect+` WHERE id = ? AND user_id = ? AND deleted_at = ''`, id, userID)
	route, _, _, _, err := scanChatRoute(row)
	return route, err
}

// ListChatRoutes returns all non-deleted chat routes owned by userID.
func (s *Store) ListChatRoutes(ctx context.Context, userID string) ([]ChatRoute, error) {
	rows, err := s.db.QueryContext(ctx, chatRouteSelect+` WHERE user_id = ? AND deleted_at = '' ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatRoute
	for rows.Next() {
		route, _, _, _, err := scanChatRoute(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, route)
	}
	return out, rows.Err()
}

// UpdateChatRoute updates mutable configuration for one non-deleted chat route owned by userID.
func (s *Store) UpdateChatRoute(ctx context.Context, userID, id string, in ChatRouteInput) (ChatRoute, error) {
	cur, curCT, curNonce, curWebhookHash, err := scanChatRoute(
		s.db.QueryRowContext(ctx, chatRouteSelect+` WHERE id = ? AND user_id = ? AND deleted_at = ''`, id, userID),
	)
	if err != nil {
		return ChatRoute{}, err
	}
	provider := strings.ToLower(strings.TrimSpace(in.Provider))
	if provider == "" {
		provider = cur.Provider
	}
	if !chatProviderOK(provider) {
		return ChatRoute{}, ErrInvalid
	}
	agentID := strings.TrimSpace(in.AgentID)
	if agentID == "" {
		agentID = cur.AgentID
	}
	if _, err := s.GetAgent(ctx, userID, agentID); err != nil {
		return ChatRoute{}, err
	}
	scopeID, ok := cleanChatToken(in.ExternalScopeID, maxChatScopeLen)
	if !ok {
		return ChatRoute{}, ErrInvalid
	}
	_, allowedJSON, err := normalizeAllowedSenders(in.AllowedSenders)
	if err != nil {
		return ChatRoute{}, err
	}
	replyMode := strings.ToLower(strings.TrimSpace(in.ReplyMode))
	if replyMode == "" {
		replyMode = cur.ReplyMode
	}
	if !chatReplyModeOK(replyMode) {
		return ChatRoute{}, ErrInvalid
	}
	approvalPolicy := strings.ToLower(strings.TrimSpace(in.ApprovalPolicy))
	if approvalPolicy == "" {
		approvalPolicy = cur.ApprovalPolicy
	}
	if !chatApprovalPolicyOK(approvalPolicy) {
		return ChatRoute{}, ErrInvalid
	}
	transport := strings.ToLower(strings.TrimSpace(in.Transport))
	if transport == "" {
		transport = cur.Transport
	}
	if !chatTransportOK(transport) {
		return ChatRoute{}, ErrInvalid
	}

	var nextCT, nextNonce any
	if in.ClearSigningSecret {
		nextCT = nil
		nextNonce = nil
	} else if secret := strings.TrimSpace(in.SigningSecret); secret != "" {
		if len(secret) > MaxWebhookSecretLen || strings.ContainsAny(secret, "\x00\r\n") {
			return ChatRoute{}, ErrInvalid
		}
		ct, nonce, serr := s.seal([]byte(secret))
		if serr != nil {
			return ChatRoute{}, serr
		}
		nextCT = ct
		nextNonce = nonce
	} else if len(curCT) > 0 && len(curNonce) > 0 {
		nextCT = curCT
		nextNonce = curNonce
	}

	nextWebhookHash := curWebhookHash
	if in.ClearWebhookSecret {
		nextWebhookHash = ""
	} else if secret := strings.TrimSpace(in.WebhookSecret); secret != "" {
		if len(secret) > MaxWebhookSecretLen || strings.ContainsAny(secret, "\x00\r\n") {
			return ChatRoute{}, ErrInvalid
		}
		nextWebhookHash = tokenHash(secret)
	}

	enabled := 0
	if in.Enabled {
		enabled = 1
	}
	allowApprovals := 0
	if cur.AllowApprovals {
		allowApprovals = 1
	}
	if in.AllowApprovals != nil {
		if *in.AllowApprovals {
			allowApprovals = 1
		} else {
			allowApprovals = 0
		}
	}
	pollOffset := cur.PollOffset
	if in.PollOffset > 0 {
		pollOffset = in.PollOffset
	}
	now := s.stamp(s.Now())
	res, err := s.db.ExecContext(ctx, `UPDATE chat_routes
SET provider = ?, agent_id = ?, external_scope_id = ?, allowed_senders_json = ?,
    reply_mode = ?, approval_policy = ?, transport = ?, enabled = ?, allow_approvals = ?,
    signing_secret_ct = ?, signing_secret_nonce = ?, webhook_secret_hash = ?,
    poll_offset = ?, updated_at = ?
WHERE id = ? AND user_id = ? AND deleted_at = ''`,
		provider, agentID, scopeID, allowedJSON,
		replyMode, approvalPolicy, transport, enabled, allowApprovals,
		nextCT, nextNonce, nextWebhookHash,
		pollOffset, now, id, userID)
	if err != nil {
		return ChatRoute{}, err
	}
	if err := rowsAffected(res); err != nil {
		return ChatRoute{}, err
	}
	return s.GetChatRoute(ctx, userID, id)
}

// UpdateChatRoutePollOffset advances the polling offset for a user's chat route.
func (s *Store) UpdateChatRoutePollOffset(ctx context.Context, userID, id string, offset int64) error {
	if offset < 0 {
		return ErrInvalid
	}
	res, err := s.db.ExecContext(ctx, `UPDATE chat_routes SET poll_offset = ?, updated_at = ? WHERE id = ? AND user_id = ? AND deleted_at = ''`,
		offset, s.stamp(s.Now()), id, userID)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}

// DeleteChatRoute soft-deletes a chat route owned by userID.
func (s *Store) DeleteChatRoute(ctx context.Context, userID, id string) error {
	now := s.stamp(s.Now())
	res, err := s.db.ExecContext(ctx, `UPDATE chat_routes SET deleted_at = ?, updated_at = ?, enabled = 0 WHERE id = ? AND user_id = ? AND deleted_at = ''`,
		now, now, id, userID)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}

// LookupChatRouteByKey resolves a non-deleted chat route by its public route_key,
// returning the route metadata, decrypted signing secret (if configured), and
// SHA-256 webhook secret hash (if configured) for ingress verification.
func (s *Store) LookupChatRouteByKey(ctx context.Context, routeKey string) (ChatRoute, string, string, error) {
	routeKey = strings.TrimSpace(routeKey)
	if routeKey == "" || len(routeKey) > maxChatRouteKeyLen {
		return ChatRoute{}, "", "", ErrNotFound
	}
	row := s.db.QueryRowContext(ctx, chatRouteSelect+` WHERE route_key = ? AND deleted_at = '' LIMIT 1`, routeKey)
	return s.finishChatRouteLookup(row)
}

// LookupChatRouteByID resolves a non-deleted chat route by its route id,
// returning the route metadata, decrypted signing secret, and webhook secret hash.
func (s *Store) LookupChatRouteByID(ctx context.Context, routeID string) (ChatRoute, string, string, error) {
	routeID = strings.TrimSpace(routeID)
	if routeID == "" || len(routeID) > maxChatRouteKeyLen {
		return ChatRoute{}, "", "", ErrNotFound
	}
	row := s.db.QueryRowContext(ctx, chatRouteSelect+` WHERE id = ? AND deleted_at = '' LIMIT 1`, routeID)
	return s.finishChatRouteLookup(row)
}

func (s *Store) finishChatRouteLookup(row *sql.Row) (ChatRoute, string, string, error) {
	route, ct, nonce, webhookHash, err := scanChatRoute(row)
	if err != nil {
		return ChatRoute{}, "", "", err
	}
	var signingSecret string
	if len(ct) > 0 && len(nonce) > 0 {
		signingSecret, err = s.openBox(ct, nonce)
		if err != nil {
			return ChatRoute{}, "", "", err
		}
	}
	return route, signingSecret, webhookHash, nil
}

// ClaimChatEvent atomically claims an inbound (routeID, eventID) pair so duplicate
// webhook deliveries or retries never trigger a second agent run.
// When pruneBefore is non-zero, dedupe rows older than pruneBefore are pruned.
func (s *Store) ClaimChatEvent(ctx context.Context, routeID, eventID string, pruneBefore time.Time) (bool, error) {
	routeID = strings.TrimSpace(routeID)
	eventID = strings.TrimSpace(eventID)
	if routeID == "" || eventID == "" || len(eventID) > maxChatEventIDLen {
		return false, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if !pruneBefore.IsZero() {
		if _, err := tx.ExecContext(ctx, `DELETE FROM chat_inbound_dedupe WHERE seen_at < ?`, s.stamp(pruneBefore)); err != nil {
			return false, err
		}
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO chat_inbound_dedupe(route_id, external_event_id, seen_at) VALUES (?, ?, ?)`,
		routeID, eventID, s.stamp(s.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n == 1, nil
}

// ResolveOrCreateExternalThread idempotently resolves or creates an external thread
// for (routeID, externalThreadKey) targeting agentID inside userID's workspace.
// If an external thread targets a non-default agent (such as via @AgentName routing)
// or if an existing link points to a different agent, a distinct link key scoped to
// agentID is used so the resolved thread's agent_id always matches target agentID.
func (s *Store) ResolveOrCreateExternalThread(ctx context.Context, userID, routeID, agentID, externalThreadKey, title string) (Thread, error) {
	externalThreadKey = strings.TrimSpace(externalThreadKey)
	if externalThreadKey == "" || len(externalThreadKey) > maxChatThreadKeyLen {
		return Thread{}, ErrInvalid
	}
	route, err := s.GetChatRoute(ctx, userID, routeID)
	if err != nil {
		return Thread{}, err
	}
	agent, err := s.GetAgent(ctx, userID, agentID)
	if err != nil {
		return Thread{}, err
	}
	title = strings.TrimSpace(title)
	if len(title) > 120 {
		title = title[:120]
	}
	if title == "" {
		title = agent.Name
	}

	linkKey := externalThreadKey
	if agent.ID != route.AgentID {
		linkKey = externalThreadKey + "#agent:" + agent.ID
	}

	conn, err := s.beginImmediate(ctx)
	if err != nil {
		return Thread{}, err
	}
	commit := false
	defer func() { _ = s.endImmediate(ctx, conn, commit) }()

	now := s.stamp(s.Now())
	lookupThread := func(key string) (Thread, bool, error) {
		var linkID, threadID string
		err := conn.QueryRowContext(ctx, `SELECT id, thread_id FROM chat_thread_links WHERE user_id = ? AND route_id = ? AND external_thread_key = ? LIMIT 1`,
			userID, route.ID, key).Scan(&linkID, &threadID)
		if errors.Is(err, sql.ErrNoRows) {
			return Thread{}, false, nil
		}
		if err != nil {
			return Thread{}, false, err
		}
		var th Thread
		err = conn.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, kind, COALESCE(agent_id, ''), title, cast_session_id, created_at FROM threads WHERE id = ? AND user_id = ?`,
			threadID, userID).Scan(&th.ID, &th.WorkspaceID, &th.UserID, &th.Kind, &th.AgentID, &th.Title, &th.CastSessionID, &th.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			// Thread was deleted; remove stale link so a fresh one can be inserted.
			if _, derr := conn.ExecContext(ctx, `DELETE FROM chat_thread_links WHERE id = ? AND user_id = ?`, linkID, userID); derr != nil {
				return Thread{}, false, derr
			}
			return Thread{}, false, nil
		}
		if err != nil {
			return Thread{}, false, err
		}
		if th.AgentID != agent.ID {
			return th, true, nil
		}
		if _, err := conn.ExecContext(ctx, `UPDATE chat_thread_links SET updated_at = ? WHERE id = ? AND user_id = ?`, now, linkID, userID); err != nil {
			return Thread{}, false, err
		}
		return th, true, nil
	}

	th, found, err := lookupThread(linkKey)
	if err != nil {
		return Thread{}, err
	}
	if found && th.AgentID == agent.ID {
		commit = true
		return th, nil
	}
	if found && th.AgentID != agent.ID {
		// Route's default agent changed after an earlier link was created.
		// Fall back to an agent-qualified link key so the resolved thread matches agent.ID.
		linkKey = externalThreadKey + "#agent:" + agent.ID
		th, found, err = lookupThread(linkKey)
		if err != nil {
			return Thread{}, err
		}
		if found && th.AgentID == agent.ID {
			commit = true
			return th, nil
		}
	}

	threadID, err := newID()
	if err != nil {
		return Thread{}, err
	}
	linkID, err := newID()
	if err != nil {
		return Thread{}, err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO threads(id, workspace_id, user_id, kind, agent_id, title, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		threadID, agent.WorkspaceID, userID, ThreadKindExternal, agent.ID, title, now); err != nil {
		return Thread{}, err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO chat_thread_links(id, workspace_id, user_id, route_id, external_thread_key, thread_id, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		linkID, agent.WorkspaceID, userID, route.ID, linkKey, threadID, now); err != nil {
		return Thread{}, err
	}
	var created Thread
	if err := conn.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, kind, COALESCE(agent_id, ''), title, cast_session_id, created_at FROM threads WHERE id = ? AND user_id = ?`,
		threadID, userID).Scan(&created.ID, &created.WorkspaceID, &created.UserID, &created.Kind, &created.AgentID, &created.Title, &created.CastSessionID, &created.CreatedAt); err != nil {
		return Thread{}, scanErr(err)
	}
	commit = true
	return created, nil
}

// CreateChatInboundRun records the outbound delivery target and approval policy
// for an agent run triggered by an inbound external chat message.
func (s *Store) CreateChatInboundRun(ctx context.Context, userID string, in ChatInboundRun) (ChatInboundRun, error) {
	runRow, err := s.GetRun(ctx, userID, strings.TrimSpace(in.RunID))
	if err != nil {
		return ChatInboundRun{}, err
	}
	route, err := s.GetChatRoute(ctx, userID, strings.TrimSpace(in.RouteID))
	if err != nil {
		return ChatInboundRun{}, err
	}
	provider := strings.ToLower(strings.TrimSpace(in.Provider))
	if provider == "" {
		provider = route.Provider
	}
	if !chatProviderOK(provider) {
		return ChatInboundRun{}, ErrInvalid
	}
	channelID, ok := cleanChatToken(in.ExternalChannelID, maxChatScopeLen)
	if !ok || channelID == "" {
		return ChatInboundRun{}, ErrInvalid
	}
	threadKey, ok := cleanChatToken(in.ExternalThreadKey, maxChatThreadKeyLen)
	if !ok || threadKey == "" {
		return ChatInboundRun{}, ErrInvalid
	}
	replyToID, ok := cleanChatToken(in.ReplyToMessageID, maxChatEventIDLen)
	if !ok {
		return ChatInboundRun{}, ErrInvalid
	}
	approvalPolicy := strings.ToLower(strings.TrimSpace(in.ApprovalPolicy))
	if approvalPolicy == "" {
		approvalPolicy = route.ApprovalPolicy
	}
	if !chatApprovalPolicyOK(approvalPolicy) {
		return ChatInboundRun{}, ErrInvalid
	}
	now := s.stamp(s.Now())
	_, err = s.db.ExecContext(ctx, `INSERT INTO chat_inbound_runs(
  run_id, workspace_id, user_id, route_id, provider, external_channel_id,
  external_thread_key, reply_to_message_id, approval_policy, reply_sent_at, reply_error, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', ?)`,
		runRow.ID, runRow.WorkspaceID, userID, route.ID, provider, channelID,
		threadKey, replyToID, approvalPolicy, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return ChatInboundRun{}, ErrConflict
		}
		return ChatInboundRun{}, err
	}
	return s.GetChatInboundRun(ctx, userID, runRow.ID)
}

// GetChatInboundRun loads the inbound chat delivery record for a user's run.
func (s *Store) GetChatInboundRun(ctx context.Context, userID, runID string) (ChatInboundRun, error) {
	var r ChatInboundRun
	err := s.db.QueryRowContext(ctx, `SELECT run_id, workspace_id, user_id, route_id, provider, external_channel_id, external_thread_key, reply_to_message_id, approval_policy, reply_sent_at, reply_error, created_at
FROM chat_inbound_runs WHERE run_id = ? AND user_id = ?`, runID, userID).Scan(
		&r.RunID, &r.WorkspaceID, &r.UserID, &r.RouteID, &r.Provider,
		&r.ExternalChannelID, &r.ExternalThreadKey, &r.ReplyToMessageID,
		&r.ApprovalPolicy, &r.ReplySentAt, &r.ReplyError, &r.CreatedAt,
	)
	if err != nil {
		return ChatInboundRun{}, scanErr(err)
	}
	return r, nil
}

// MarkChatInboundReplySent records successful outbound reply delivery for a run.
func (s *Store) MarkChatInboundReplySent(ctx context.Context, userID, runID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE chat_inbound_runs SET reply_sent_at = ?, reply_error = '' WHERE run_id = ? AND user_id = ?`,
		s.stamp(s.Now()), runID, userID)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}

// MarkChatInboundReplyError records an outbound reply delivery error for a run.
func (s *Store) MarkChatInboundReplyError(ctx context.Context, userID, runID, errMsg string) error {
	errMsg = strings.TrimSpace(errMsg)
	if len(errMsg) > maxChatReplyErrorLen {
		errMsg = errMsg[:maxChatReplyErrorLen]
	}
	res, err := s.db.ExecContext(ctx, `UPDATE chat_inbound_runs SET reply_error = ? WHERE run_id = ? AND user_id = ?`,
		errMsg, runID, userID)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}
