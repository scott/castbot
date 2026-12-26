package store

import (
	"context"
	"strings"
	"time"
)

// ModelUsageInput records one proxied model call. Token buckets are
// non-overlapping: InputTokens is non-cached input tokens, CacheReadTokens is
// cached input tokens read, CacheWriteTokens is cache creation tokens, and
// OutputTokens is completion tokens. CostMicro is microdollars ($1 = 1,000,000).
type ModelUsageInput struct {
	AgentID          string
	RunID            string
	Provider         string
	Model            string
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostMicro        int64
	Status           int
}

// ModelUsageSummary is aggregated model token usage and spend for one agent
// across a time window.
type ModelUsageSummary struct {
	AgentID          string
	Calls            int64
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostMicro        int64
}

// migrateV47 creates model_usage for host model-proxy token and spend metering.
// It is safe to run more than once.
func (s *Store) migrateV47() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS model_usage (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  provider TEXT NOT NULL,
  model TEXT NOT NULL,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  cache_read_tokens INTEGER NOT NULL DEFAULT 0,
  cache_write_tokens INTEGER NOT NULL DEFAULT 0,
  cost_micro INTEGER NOT NULL DEFAULT 0,
  status INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_model_usage_user_at ON model_usage(user_id, created_at)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_model_usage_agent_at ON model_usage(user_id, agent_id, created_at)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (47) ON CONFLICT(version) DO NOTHING`)
	return err
}

// RecordModelUsage inserts one metered model call for an agent owned by userID.
// Workspace ownership is verified via GetAgent, so one user cannot record usage
// against another user's agent.
func (s *Store) RecordModelUsage(ctx context.Context, userID string, in ModelUsageInput) error {
	agent, err := s.GetAgent(ctx, userID, in.AgentID)
	if err != nil {
		return err
	}
	provider := strings.TrimSpace(in.Provider)
	model := strings.TrimSpace(in.Model)
	if provider == "" || model == "" {
		return ErrInvalid
	}
	runID := strings.TrimSpace(in.RunID)
	_, err = s.db.ExecContext(ctx, `INSERT INTO model_usage(
  workspace_id, user_id, agent_id, run_id, provider, model,
  input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
  cost_micro, status, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		agent.WorkspaceID, userID, agent.ID, runID, provider, model,
		clampNonNeg(in.InputTokens), clampNonNeg(in.OutputTokens),
		clampNonNeg(in.CacheReadTokens), clampNonNeg(in.CacheWriteTokens),
		clampNonNeg(in.CostMicro), in.Status, s.stamp(s.Now()),
	)
	return err
}

// ModelUsageIn returns per-agent aggregated model usage in [from, to).
// A non-empty agentID is verified with GetAgent, so another user receives
// ErrNotFound. An empty agentID aggregates all agents owned by userID.
func (s *Store) ModelUsageIn(ctx context.Context, userID, agentID string, from, to time.Time) ([]ModelUsageSummary, error) {
	if !to.After(from) {
		return nil, nil
	}
	workspace, err := s.usageScopeWorkspace(ctx, userID, agentID)
	if err != nil {
		return nil, err
	}
	q := `SELECT agent_id, COUNT(*),
  COALESCE(SUM(input_tokens), 0),
  COALESCE(SUM(output_tokens), 0),
  COALESCE(SUM(cache_read_tokens), 0),
  COALESCE(SUM(cache_write_tokens), 0),
  COALESCE(SUM(cost_micro), 0)
FROM model_usage
WHERE user_id = ? AND workspace_id = ? AND created_at >= ? AND created_at < ?`
	args := []any{userID, workspace, s.stamp(from), s.stamp(to)}
	if agentID != "" {
		q += ` AND agent_id = ?`
		args = append(args, agentID)
	}
	q += ` GROUP BY agent_id ORDER BY agent_id`
	rows, err := s.readDB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ModelUsageSummary
	for rows.Next() {
		var row ModelUsageSummary
		if err := rows.Scan(
			&row.AgentID, &row.Calls,
			&row.InputTokens, &row.OutputTokens,
			&row.CacheReadTokens, &row.CacheWriteTokens,
			&row.CostMicro,
		); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ModelSpendIn returns total estimated spend in microdollars in [from, to)
// for userID, optionally narrowed to a single agentID.
func (s *Store) ModelSpendIn(ctx context.Context, userID, agentID string, from, to time.Time) (int64, error) {
	if !to.After(from) {
		return 0, nil
	}
	workspace, err := s.usageScopeWorkspace(ctx, userID, agentID)
	if err != nil {
		return 0, err
	}
	q := `SELECT COALESCE(SUM(cost_micro), 0) FROM model_usage
WHERE user_id = ? AND workspace_id = ? AND created_at >= ? AND created_at < ?`
	args := []any{userID, workspace, s.stamp(from), s.stamp(to)}
	if agentID != "" {
		q += ` AND agent_id = ?`
		args = append(args, agentID)
	}
	var total int64
	if err := s.readDB().QueryRowContext(ctx, q, args...).Scan(&total); err != nil {
		return 0, err
	}
	return total, nil
}

// ModelSpendCapsSnapshot holds account and agent daily/monthly spend totals
// computed in a single query for per-call budget enforcement.
type ModelSpendCapsSnapshot struct {
	AccountDaily   int64
	AccountMonthly int64
	AgentDaily     int64
	AgentMonthly   int64
}

// ModelSpendCapsBatch computes account and agent daily/monthly spend in microdollars
// in a single conditional-SUM query against idx_model_usage_user_cover.
func (s *Store) ModelSpendCapsBatch(ctx context.Context, userID, workspaceID, agentID string, dayFrom, monthFrom, to time.Time) (ModelSpendCapsSnapshot, error) {
	if !to.After(monthFrom) && !to.After(dayFrom) {
		return ModelSpendCapsSnapshot{}, nil
	}
	earliest := monthFrom
	if dayFrom.Before(earliest) {
		earliest = dayFrom
	}
	dayStamp := s.stamp(dayFrom)
	monthStamp := s.stamp(monthFrom)
	var snap ModelSpendCapsSnapshot
	err := s.readDB().QueryRowContext(ctx, `SELECT
  COALESCE(SUM(CASE WHEN created_at >= ? THEN cost_micro ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN created_at >= ? THEN cost_micro ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN agent_id = ? AND created_at >= ? THEN cost_micro ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN agent_id = ? AND created_at >= ? THEN cost_micro ELSE 0 END), 0)
FROM model_usage
WHERE user_id = ? AND workspace_id = ? AND created_at >= ? AND created_at < ?`,
		dayStamp, monthStamp,
		agentID, dayStamp,
		agentID, monthStamp,
		userID, workspaceID, s.stamp(earliest), s.stamp(to),
	).Scan(&snap.AccountDaily, &snap.AccountMonthly, &snap.AgentDaily, &snap.AgentMonthly)
	if err != nil {
		return ModelSpendCapsSnapshot{}, err
	}
	return snap, nil
}

func (s *Store) usageScopeWorkspace(ctx context.Context, userID, agentID string) (string, error) {
	if agentID != "" {
		agent, err := s.GetAgent(ctx, userID, agentID)
		if err != nil {
			return "", err
		}
		return agent.WorkspaceID, nil
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return "", err
	}
	return user.WorkspaceID, nil
}

func clampNonNeg(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}
