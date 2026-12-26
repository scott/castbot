package store

import (
	"context"
	"strings"
)

const (
	CapScopeAccount = "account"
	CapScopeAgent   = "agent"

	CapWindowDaily   = "daily"
	CapWindowMonthly = "monthly"

	// MaxSpendCapMicro is $1,000,000 in microdollars.
	MaxSpendCapMicro int64 = 1_000_000 * 1_000_000
)

// SpendCap is a hard model spend limit in microdollars ($1 = 1,000,000)
// enforced on the host model proxy before dialing upstream.
type SpendCap struct {
	UserID      string
	WorkspaceID string
	Scope       string
	AgentID     string
	Window      string
	CapMicro    int64
	UpdatedAt   string
}

// migrateV48 creates spend_caps for daily and monthly hard spend limits.
// It is safe to run more than once.
func (s *Store) migrateV48() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS spend_caps (
  user_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  scope TEXT NOT NULL CHECK (scope IN ('account', 'agent')),
  agent_id TEXT NOT NULL DEFAULT '',
  window TEXT NOT NULL CHECK (window IN ('daily', 'monthly')),
  cap_micro INTEGER NOT NULL CHECK (cap_micro > 0),
  updated_at TEXT NOT NULL,
  PRIMARY KEY (user_id, scope, agent_id, window)
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_spend_caps_user ON spend_caps(user_id, workspace_id)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (48) ON CONFLICT(version) DO NOTHING`)
	return err
}

// SetSpendCap sets or removes (when capMicro == 0) one hard spend cap.
// For scope "agent", ownership of agentID is verified via GetAgent.
func (s *Store) SetSpendCap(ctx context.Context, userID, scope, agentID, window string, capMicro int64) error {
	scope = strings.ToLower(strings.TrimSpace(scope))
	window = strings.ToLower(strings.TrimSpace(window))
	agentID = strings.TrimSpace(agentID)
	if (scope != CapScopeAccount && scope != CapScopeAgent) || (window != CapWindowDaily && window != CapWindowMonthly) {
		return ErrInvalid
	}
	if capMicro < 0 || capMicro > MaxSpendCapMicro {
		return ErrInvalid
	}
	var workspaceID string
	if scope == CapScopeAccount {
		if agentID != "" {
			return ErrInvalid
		}
		user, err := s.GetUser(ctx, userID)
		if err != nil {
			return err
		}
		workspaceID = user.WorkspaceID
	} else {
		if agentID == "" {
			return ErrInvalid
		}
		agent, err := s.GetAgent(ctx, userID, agentID)
		if err != nil {
			return err
		}
		workspaceID = agent.WorkspaceID
	}
	if capMicro == 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM spend_caps
WHERE user_id = ? AND workspace_id = ? AND scope = ? AND agent_id = ? AND window = ?`,
			userID, workspaceID, scope, agentID, window)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO spend_caps(user_id, workspace_id, scope, agent_id, window, cap_micro, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(user_id, scope, agent_id, window) DO UPDATE SET
  workspace_id = excluded.workspace_id,
  cap_micro = excluded.cap_micro,
  updated_at = excluded.updated_at`,
		userID, workspaceID, scope, agentID, window, capMicro, s.stamp(s.Now()))
	return err
}

// ListSpendCaps returns all spend caps configured by userID.
func (s *Store) ListSpendCaps(ctx context.Context, userID string) ([]SpendCap, error) {
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT user_id, workspace_id, scope, agent_id, window, cap_micro, updated_at
FROM spend_caps
WHERE user_id = ? AND workspace_id = ?
ORDER BY scope, agent_id, window`, userID, user.WorkspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSpendCaps(rows)
}

// AgentSpendCaps returns every cap that governs calls for agentID: both
// account-level caps and agent-specific caps for agentID.
func (s *Store) AgentSpendCaps(ctx context.Context, userID, agentID string) ([]SpendCap, error) {
	agent, err := s.GetAgent(ctx, userID, agentID)
	if err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT user_id, workspace_id, scope, agent_id, window, cap_micro, updated_at
FROM spend_caps
WHERE user_id = ? AND workspace_id = ?
  AND ((scope = 'account' AND agent_id = '') OR (scope = 'agent' AND agent_id = ?))
ORDER BY scope, window`, userID, agent.WorkspaceID, agent.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSpendCaps(rows)
}

type capScanner interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}

func scanSpendCaps(rows capScanner) ([]SpendCap, error) {
	var out []SpendCap
	for rows.Next() {
		var row SpendCap
		if err := rows.Scan(&row.UserID, &row.WorkspaceID, &row.Scope, &row.AgentID, &row.Window, &row.CapMicro, &row.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
