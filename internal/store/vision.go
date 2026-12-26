package store

import (
	"context"
)

// migrateV50 adds the per-agent opt-in flag for redacted vision snapshots.
// Existing agents default to off (0).
func (s *Store) migrateV50() error {
	if err := s.ensureColumn("agents", "vision_snapshots", `ALTER TABLE agents ADD COLUMN vision_snapshots INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (50) ON CONFLICT(version) DO NOTHING`)
	return err
}

// AgentVisionSnapshots reports whether redacted vision snapshots are enabled
// for agentID. Ownership is verified via GetAgent.
func (s *Store) AgentVisionSnapshots(ctx context.Context, userID, agentID string) (bool, error) {
	agent, err := s.GetAgent(ctx, userID, agentID)
	if err != nil {
		return false, err
	}
	var on int
	err = s.readDB().QueryRowContext(ctx, `SELECT COALESCE(vision_snapshots, 0) FROM agents
WHERE id = ? AND user_id = ? AND workspace_id = ? AND deleted_at IS NULL`,
		agent.ID, userID, agent.WorkspaceID).Scan(&on)
	if err != nil {
		return false, scanErr(err)
	}
	return on == 1, nil
}

// SetAgentVisionSnapshots toggles redacted vision snapshots for an agent owned by userID.
func (s *Store) SetAgentVisionSnapshots(ctx context.Context, userID, agentID string, enabled bool) error {
	agent, err := s.GetAgent(ctx, userID, agentID)
	if err != nil {
		return err
	}
	flag := 0
	if enabled {
		flag = 1
	}
	res, err := s.db.ExecContext(ctx, `UPDATE agents SET vision_snapshots = ?
WHERE id = ? AND user_id = ? AND workspace_id = ? AND deleted_at IS NULL`,
		flag, agent.ID, userID, agent.WorkspaceID)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}
