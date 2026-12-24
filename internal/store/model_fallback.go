package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// MaxFallbackModels is the maximum number of fallback models stored for one
// agent or one account default chain.
const MaxFallbackModels = 5

func (s *Store) migrateV53() error {
	if err := s.ensureColumn("agents", "fallback_models", `ALTER TABLE agents ADD COLUMN fallback_models TEXT NOT NULL DEFAULT '[]'`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS model_fallback_defaults (
  user_id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  fallback_models TEXT NOT NULL DEFAULT '[]',
  updated_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_model_fallback_defaults_ws ON model_fallback_defaults(workspace_id, user_id)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (53) ON CONFLICT(version) DO NOTHING`)
	return err
}

// NormalizeFallbackModels trims, validates, and deduplicates a fallback chain.
func NormalizeFallbackModels(models []string) ([]string, error) {
	seen := make(map[string]bool, len(models))
	out := make([]string, 0, len(models))
	for _, raw := range models {
		m := strings.TrimSpace(raw)
		if m == "" {
			continue
		}
		if len(m) > 200 || strings.ContainsAny(m, "\r\n\x00") {
			return nil, ErrInvalid
		}
		if seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
		if len(out) > MaxFallbackModels {
			return nil, ErrInvalid
		}
	}
	return out, nil
}

func encodeFallbackModels(models []string) (string, error) {
	clean, err := NormalizeFallbackModels(models)
	if err != nil {
		return "", err
	}
	if len(clean) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func decodeFallbackModels(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return nil
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	clean, err := NormalizeFallbackModels(list)
	if err != nil || len(clean) == 0 {
		return nil
	}
	return clean
}

// SetAgentFallbackModels updates the ordered fallback chain for one of the
// caller's agents.
func (s *Store) SetAgentFallbackModels(ctx context.Context, userID, agentID string, models []string) error {
	if _, err := s.GetAgent(ctx, userID, agentID); err != nil {
		return err
	}
	encoded, err := encodeFallbackModels(models)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE agents SET fallback_models = ? WHERE id = ? AND user_id = ? AND deleted_at IS NULL`, encoded, agentID, userID)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}

// GetDefaultFallbackModels returns the caller's account-level default fallback
// model chain.
func (s *Store) GetDefaultFallbackModels(ctx context.Context, userID string) ([]string, error) {
	var raw string
	err := s.readDB().QueryRowContext(ctx, `SELECT fallback_models FROM model_fallback_defaults WHERE user_id = ?`, userID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeFallbackModels(raw), nil
}

// SetDefaultFallbackModels saves the caller's account-level default fallback
// model chain, scoped by user_id and workspace_id.
func (s *Store) SetDefaultFallbackModels(ctx context.Context, userID string, models []string) error {
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	encoded, err := encodeFallbackModels(models)
	if err != nil {
		return err
	}
	now := s.stamp(s.Now())
	_, err = s.db.ExecContext(ctx, `INSERT INTO model_fallback_defaults(user_id, workspace_id, fallback_models, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(user_id) DO UPDATE SET workspace_id = excluded.workspace_id, fallback_models = excluded.fallback_models, updated_at = excluded.updated_at`,
		user.ID, user.WorkspaceID, encoded, now)
	return err
}

// EffectiveModelChain returns the ordered, deduplicated candidate chain
// [primary, agent fallbacks..., account default fallbacks...] for agent.
func (s *Store) EffectiveModelChain(ctx context.Context, userID string, agent Agent) []string {
	defaults, _ := s.GetDefaultFallbackModels(ctx, userID)
	seen := map[string]bool{}
	var chain []string
	add := func(m string) {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			return
		}
		seen[m] = true
		chain = append(chain, m)
	}
	add(agent.Model)
	for _, m := range agent.FallbackModels {
		add(m)
	}
	for _, m := range defaults {
		add(m)
	}
	return chain
}
