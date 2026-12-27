package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/scott/castbot/internal/connect"
)

const (
	MaxCustomMCPServers   = 20
	MaxCustomMCPTools     = 100
	MaxCustomMCPToolsJSON = 64 << 10
)

// CustomMCPTool is one discovered tool on a user-configured remote MCP server.
type CustomMCPTool struct {
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
}

// CustomMCPServer is one user-scoped remote MCP server configuration.
// Credentials live in the encrypted vault and are never stored on this row.
type CustomMCPServer struct {
	ID            string
	WorkspaceID   string
	UserID        string
	Slug          string
	Title         string
	EndpointURL   string
	AuthMode      string
	HeaderName    string
	Connected     bool
	DefaultLevel  string
	Tools         []CustomMCPTool
	LastCheckedAt string
	CreatedAt     string
	UpdatedAt     string
}

// CustomMCPInput creates or updates a custom remote MCP server.
type CustomMCPInput struct {
	Slug         string
	Title        string
	EndpointURL  string
	AuthMode     string
	HeaderName   string
	DefaultLevel string
}

// migrateV49 creates custom_mcp_servers and custom_mcp_policies.
// It is safe to run more than once.
func (s *Store) migrateV49() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS custom_mcp_servers (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  slug TEXT NOT NULL,
  title TEXT NOT NULL,
  endpoint_url TEXT NOT NULL,
  auth_mode TEXT NOT NULL CHECK (auth_mode IN ('none', 'bearer', 'header', 'basic')),
  header_name TEXT NOT NULL DEFAULT '',
  connected INTEGER NOT NULL DEFAULT 0,
  default_level TEXT NOT NULL DEFAULT 'ask' CHECK (default_level IN ('ask', 'auto', 'always-allow', 'deny')),
  tools_json TEXT NOT NULL DEFAULT '[]',
  last_checked_at TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_custom_mcp_user_slug ON custom_mcp_servers(user_id, slug)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_custom_mcp_user_ws ON custom_mcp_servers(user_id, workspace_id)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS custom_mcp_policies (
  user_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  server_slug TEXT NOT NULL,
  tool TEXT NOT NULL,
  level TEXT NOT NULL CHECK (level IN ('ask', 'auto', 'always-allow', 'deny')),
  updated_at TEXT NOT NULL,
  PRIMARY KEY (user_id, server_slug, tool)
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_custom_mcp_policies_user ON custom_mcp_policies(user_id, workspace_id, server_slug)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (49) ON CONFLICT(version) DO NOTHING`)
	return err
}

func validateCustomMCPInput(in CustomMCPInput) (CustomMCPInput, error) {
	in.Slug = strings.ToLower(strings.TrimSpace(in.Slug))
	in.Title = strings.TrimSpace(in.Title)
	in.EndpointURL = strings.TrimSpace(in.EndpointURL)
	in.AuthMode = strings.ToLower(strings.TrimSpace(in.AuthMode))
	in.HeaderName = strings.TrimSpace(in.HeaderName)
	in.DefaultLevel = strings.ToLower(strings.TrimSpace(in.DefaultLevel))
	if in.AuthMode == "" {
		in.AuthMode = connect.AuthNone
	}
	if in.DefaultLevel == "" {
		in.DefaultLevel = "ask"
	}
	if !connect.CustomSlugOK(in.Slug) {
		return CustomMCPInput{}, ErrInvalid
	}
	if in.Title == "" || len(in.Title) > 80 || strings.ContainsAny(in.Title, "\r\n\x00") {
		return CustomMCPInput{}, ErrInvalid
	}
	if !policyLevelOK(in.DefaultLevel) {
		return CustomMCPInput{}, ErrInvalid
	}
	if in.AuthMode != connect.AuthHeader {
		in.HeaderName = ""
	}
	u, err := connect.ValidateRemoteTarget(connect.RemoteTarget{
		ID:         in.Slug,
		Endpoint:   in.EndpointURL,
		Auth:       in.AuthMode,
		HeaderName: in.HeaderName,
	})
	if err != nil {
		return CustomMCPInput{}, ErrInvalid
	}
	in.EndpointURL = u.String()
	return in, nil
}

// CreateCustomMCPServer saves one new custom remote MCP server for userID.
func (s *Store) CreateCustomMCPServer(ctx context.Context, userID string, in CustomMCPInput) (CustomMCPServer, error) {
	in, err := validateCustomMCPInput(in)
	if err != nil {
		return CustomMCPServer{}, err
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return CustomMCPServer{}, err
	}
	var count int
	if err := s.readDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM custom_mcp_servers WHERE user_id = ? AND workspace_id = ?`, userID, user.WorkspaceID).Scan(&count); err != nil {
		return CustomMCPServer{}, err
	}
	if count >= MaxCustomMCPServers {
		return CustomMCPServer{}, ErrQuota
	}
	id, err := newID()
	if err != nil {
		return CustomMCPServer{}, err
	}
	stamp := s.stamp(s.Now())
	_, err = s.db.ExecContext(ctx, `INSERT INTO custom_mcp_servers(
  id, workspace_id, user_id, slug, title, endpoint_url, auth_mode, header_name,
  connected, default_level, tools_json, last_checked_at, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, '[]', '', ?, ?)`,
		id, user.WorkspaceID, userID, in.Slug, in.Title, in.EndpointURL, in.AuthMode, in.HeaderName, in.DefaultLevel, stamp, stamp)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return CustomMCPServer{}, ErrConflict
		}
		return CustomMCPServer{}, err
	}
	return s.GetCustomMCPServer(ctx, userID, in.Slug)
}

// UpdateCustomMCPServer updates title, endpoint, auth mode, header name, and default level.
func (s *Store) UpdateCustomMCPServer(ctx context.Context, userID, slug string, in CustomMCPInput) (CustomMCPServer, error) {
	in.Slug = strings.ToLower(strings.TrimSpace(slug))
	in, err := validateCustomMCPInput(in)
	if err != nil {
		return CustomMCPServer{}, err
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return CustomMCPServer{}, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE custom_mcp_servers
SET title = ?, endpoint_url = ?, auth_mode = ?, header_name = ?, default_level = ?, updated_at = ?
WHERE user_id = ? AND workspace_id = ? AND slug = ?`,
		in.Title, in.EndpointURL, in.AuthMode, in.HeaderName, in.DefaultLevel, s.stamp(s.Now()), userID, user.WorkspaceID, in.Slug)
	if err != nil {
		return CustomMCPServer{}, err
	}
	if err := rowsAffected(res); err != nil {
		return CustomMCPServer{}, err
	}
	return s.GetCustomMCPServer(ctx, userID, in.Slug)
}

// GetCustomMCPServer loads one custom MCP server owned by userID.
func (s *Store) GetCustomMCPServer(ctx context.Context, userID, slug string) (CustomMCPServer, error) {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if !connect.CustomSlugOK(slug) {
		return CustomMCPServer{}, ErrNotFound
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return CustomMCPServer{}, err
	}
	var row CustomMCPServer
	var connected int
	var toolsJSON string
	err = s.readDB().QueryRowContext(ctx, `SELECT id, workspace_id, user_id, slug, title, endpoint_url, auth_mode, header_name,
  connected, default_level, tools_json, last_checked_at, created_at, updated_at
FROM custom_mcp_servers
WHERE user_id = ? AND workspace_id = ? AND slug = ?`, userID, user.WorkspaceID, slug).Scan(
		&row.ID, &row.WorkspaceID, &row.UserID, &row.Slug, &row.Title, &row.EndpointURL,
		&row.AuthMode, &row.HeaderName, &connected, &row.DefaultLevel, &toolsJSON,
		&row.LastCheckedAt, &row.CreatedAt, &row.UpdatedAt,
	)
	if err != nil {
		return CustomMCPServer{}, scanErr(err)
	}
	row.Connected = connected == 1
	_ = json.Unmarshal([]byte(toolsJSON), &row.Tools)
	return row, nil
}

// ListCustomMCPServers returns all custom MCP servers owned by userID.
func (s *Store) ListCustomMCPServers(ctx context.Context, userID string) ([]CustomMCPServer, error) {
	return s.listCustomMCP(ctx, userID, false)
}

// ConnectedCustomMCPServers returns only connected custom MCP servers owned by userID.
func (s *Store) ConnectedCustomMCPServers(ctx context.Context, userID string) ([]CustomMCPServer, error) {
	return s.listCustomMCP(ctx, userID, true)
}

func (s *Store) listCustomMCP(ctx context.Context, userID string, onlyConnected bool) ([]CustomMCPServer, error) {
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	q := `SELECT id, workspace_id, user_id, slug, title, endpoint_url, auth_mode, header_name,
  connected, default_level, tools_json, last_checked_at, created_at, updated_at
FROM custom_mcp_servers
WHERE user_id = ? AND workspace_id = ?`
	if onlyConnected {
		q += ` AND connected = 1`
	}
	q += ` ORDER BY title, slug`
	rows, err := s.readDB().QueryContext(ctx, q, userID, user.WorkspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CustomMCPServer
	for rows.Next() {
		var row CustomMCPServer
		var connected int
		var toolsJSON string
		if err := rows.Scan(
			&row.ID, &row.WorkspaceID, &row.UserID, &row.Slug, &row.Title, &row.EndpointURL,
			&row.AuthMode, &row.HeaderName, &connected, &row.DefaultLevel, &toolsJSON,
			&row.LastCheckedAt, &row.CreatedAt, &row.UpdatedAt,
		); err != nil {
			return nil, err
		}
		row.Connected = connected == 1
		_ = json.Unmarshal([]byte(toolsJSON), &row.Tools)
		out = append(out, row)
	}
	return out, rows.Err()
}

// SetCustomMCPConnected toggles whether a custom MCP server is enabled on the user's agents.
func (s *Store) SetCustomMCPConnected(ctx context.Context, userID, slug string, on bool) error {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if !connect.CustomSlugOK(slug) {
		return ErrNotFound
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	flag := 0
	if on {
		flag = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE custom_mcp_servers SET connected = ?, updated_at = ?
WHERE user_id = ? AND workspace_id = ? AND slug = ?`, flag, s.stamp(s.Now()), userID, user.WorkspaceID, slug)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}

// SaveCustomMCPTools stores discovered tool metadata, bounded by MaxCustomMCPTools
// and MaxCustomMCPToolsJSON.
func (s *Store) SaveCustomMCPTools(ctx context.Context, userID, slug string, tools []CustomMCPTool) error {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if !connect.CustomSlugOK(slug) {
		return ErrNotFound
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	clean := make([]CustomMCPTool, 0, len(tools))
	for _, t := range tools {
		name := strings.TrimSpace(t.Name)
		if name == "" || len(name) > 80 || strings.ContainsAny(name, " \t\r\n\x00") || seen[name] {
			continue
		}
		seen[name] = true
		title := clipText(strings.TrimSpace(t.Title), 120)
		if title == "" {
			title = name
		}
		desc := clipText(strings.TrimSpace(t.Description), 300)
		clean = append(clean, CustomMCPTool{Name: name, Title: title, Description: desc})
		if len(clean) >= MaxCustomMCPTools {
			break
		}
	}
	raw, err := json.Marshal(clean)
	if err != nil || len(raw) > MaxCustomMCPToolsJSON {
		return ErrInvalid
	}
	stamp := s.stamp(s.Now())
	res, err := s.db.ExecContext(ctx, `UPDATE custom_mcp_servers SET tools_json = ?, last_checked_at = ?, updated_at = ?
WHERE user_id = ? AND workspace_id = ? AND slug = ?`, string(raw), stamp, stamp, userID, user.WorkspaceID, slug)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}

// CustomMCPLevels returns per-tool policy overrides for one custom MCP server.
func (s *Store) CustomMCPLevels(ctx context.Context, userID, slug string) (map[string]string, error) {
	srv, err := s.GetCustomMCPServer(ctx, userID, slug)
	if err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT tool, level FROM custom_mcp_policies
WHERE user_id = ? AND workspace_id = ? AND server_slug = ? ORDER BY tool`, userID, srv.WorkspaceID, srv.Slug)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var tool, level string
		if err := rows.Scan(&tool, &level); err != nil {
			return nil, err
		}
		out[tool] = level
	}
	return out, rows.Err()
}

// SaveCustomMCPLevels replaces per-tool policy levels for one custom MCP server.
func (s *Store) SaveCustomMCPLevels(ctx context.Context, userID, slug string, levels map[string]string) error {
	srv, err := s.GetCustomMCPServer(ctx, userID, slug)
	if err != nil {
		return err
	}
	if len(levels) > MaxCustomMCPTools {
		return ErrInvalid
	}
	for tool, level := range levels {
		tool = strings.TrimSpace(tool)
		if tool == "" || len(tool) > 80 || strings.ContainsAny(tool, " \t\r\n\x00") || !policyLevelOK(level) {
			return ErrInvalid
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM custom_mcp_policies WHERE user_id = ? AND workspace_id = ? AND server_slug = ?`,
		userID, srv.WorkspaceID, srv.Slug); err != nil {
		return err
	}
	stamp := s.stamp(s.Now())
	for tool, level := range levels {
		tool = strings.TrimSpace(tool)
		if _, err := tx.ExecContext(ctx, `INSERT INTO custom_mcp_policies(user_id, workspace_id, server_slug, tool, level, updated_at)
VALUES (?, ?, ?, ?, ?, ?)`, userID, srv.WorkspaceID, srv.Slug, tool, level, stamp); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SaveCustomMCPSecret encrypts and stores a custom MCP credential in the NaCl
// vault under its blocked CUSTOM_MCP_* name so it never enters guest env vars.
func (s *Store) SaveCustomMCPSecret(ctx context.Context, userID, slug, value string) error {
	srv, err := s.GetCustomMCPServer(ctx, userID, slug)
	if err != nil {
		return err
	}
	name := connect.CustomVaultName(srv.Slug)
	if name == "" || !secretValueOK(value) {
		return ErrInvalid
	}
	cur, err := s.SecretByName(ctx, userID, name)
	if err == nil {
		var kind string
		if err := s.readDB().QueryRowContext(ctx, `SELECT kind FROM secrets WHERE id = ? AND user_id = ?`, cur.ID, userID).Scan(&kind); err != nil {
			return err
		}
		if kind != connectKind {
			return ErrConflict
		}
		_, err = s.ReplaceSecret(ctx, userID, cur.ID, value)
		return err
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	ct, nonce, err := s.seal([]byte(value))
	if err != nil {
		return err
	}
	id, err := newID()
	if err != nil {
		return err
	}
	stamp := s.stamp(s.Now())
	_, err = s.db.ExecContext(ctx, `INSERT INTO secrets(id, workspace_id, user_id, name, label, provider, ciphertext, nonce, created_at, kind)
VALUES (?, ?, ?, ?, ?, '', ?, ?, ?, ?)`,
		id, srv.WorkspaceID, userID, name, srv.Title+" MCP", ct, nonce, stamp, connectKind)
	return err
}

// HasCustomMCPSecret reports whether a credential is saved in the vault for slug.
func (s *Store) HasCustomMCPSecret(ctx context.Context, userID, slug string) (bool, error) {
	srv, err := s.GetCustomMCPServer(ctx, userID, slug)
	if err != nil {
		return false, err
	}
	name := connect.CustomVaultName(srv.Slug)
	var kind string
	err = s.readDB().QueryRowContext(ctx, `SELECT kind FROM secrets WHERE user_id = ? AND workspace_id = ? AND name = ?`,
		userID, srv.WorkspaceID, name).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return kind == connectKind, nil
}

// CustomMCPSecretValue decrypts the saved custom MCP credential for host proxy use.
// Callers must never log or return the value to a guest.
func (s *Store) CustomMCPSecretValue(ctx context.Context, userID, slug string) (string, error) {
	srv, err := s.GetCustomMCPServer(ctx, userID, slug)
	if err != nil {
		return "", err
	}
	name := connect.CustomVaultName(srv.Slug)
	sec, err := s.SecretByName(ctx, userID, name)
	if err != nil {
		return "", err
	}
	var kind string
	if err := s.readDB().QueryRowContext(ctx, `SELECT kind FROM secrets WHERE id = ? AND user_id = ?`, sec.ID, userID).Scan(&kind); err != nil {
		return "", err
	}
	if kind != connectKind {
		return "", ErrNotFound
	}
	return s.DecryptSecret(ctx, userID, sec.ID)
}

// DeleteCustomMCPSecret removes any stored vault credential for slug.
func (s *Store) DeleteCustomMCPSecret(ctx context.Context, userID, slug string) error {
	srv, err := s.GetCustomMCPServer(ctx, userID, slug)
	if err != nil {
		return err
	}
	name := connect.CustomVaultName(srv.Slug)
	_, err = s.db.ExecContext(ctx, `DELETE FROM secrets WHERE user_id = ? AND workspace_id = ? AND name = ? AND kind = ?`,
		userID, srv.WorkspaceID, name, connectKind)
	return err
}

// DeleteCustomMCPServer removes the server, its tool policies, and its vault credential.
func (s *Store) DeleteCustomMCPServer(ctx context.Context, userID, slug string) error {
	srv, err := s.GetCustomMCPServer(ctx, userID, slug)
	if err != nil {
		return err
	}
	name := connect.CustomVaultName(srv.Slug)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM custom_mcp_policies WHERE user_id = ? AND workspace_id = ? AND server_slug = ?`,
		userID, srv.WorkspaceID, srv.Slug); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM secrets WHERE user_id = ? AND workspace_id = ? AND name = ? AND kind = ?`,
		userID, srv.WorkspaceID, name, connectKind); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM custom_mcp_servers WHERE user_id = ? AND workspace_id = ? AND slug = ?`,
		userID, srv.WorkspaceID, srv.Slug)
	if err != nil {
		return err
	}
	if err := rowsAffected(res); err != nil {
		return err
	}
	return tx.Commit()
}

func clipText(s string, max int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= max {
		return s
	}
	return s[:max]
}
