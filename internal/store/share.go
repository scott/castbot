package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// AgentShare is one grant to use a bot's primary chat.
// UserID is the bot owner. MemberID is the person who was granted access.
type AgentShare struct {
	AgentID     string
	MemberID    string
	UserID      string
	WorkspaceID string
	CreatedAt   string
}

// SharedAgent is a bot shared with the caller.
// Place fields are that person's sidebar row. Agent.SectionID and Agent.Position
// stay empty here so the owner's layout is not reused as the viewer's.
type SharedAgent struct {
	Agent
	PlaceSection string
	Pinned       bool
	PinnedAt     string
	LastUsedAt   string
	SharedAt     string
}

// migrateV41 stores who may use one bot's primary chat, and where that
// person places the card. A grant is not a copy of the bot or the thread.
func (s *Store) migrateV41() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS agent_shares (
  agent_id TEXT NOT NULL,
  member_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (agent_id, member_id)
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_agent_shares_member ON agent_shares(member_id, workspace_id)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS agent_share_places (
  agent_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL,
  section_id TEXT NOT NULL DEFAULT '',
  pinned INTEGER NOT NULL DEFAULT 0,
  pinned_at TEXT NOT NULL DEFAULT '',
  last_used_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (agent_id, user_id)
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_agent_share_places_user ON agent_share_places(user_id, workspace_id)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (41) ON CONFLICT(version) DO NOTHING`)
	return err
}

// ShareAgent grants one workspace member the owner's primary chat.
// The caller must own the bot. A repeat grant succeeds and writes nothing.
// Sharing with yourself, or with someone who is not a live member of this
// workspace, is ErrInvalid.
func (s *Store) ShareAgent(ctx context.Context, ownerID, agentID, memberID string) error {
	agent, err := s.GetAgent(ctx, ownerID, agentID)
	if err != nil {
		return err
	}
	owner, err := s.GetUser(ctx, ownerID)
	if err != nil {
		return err
	}
	member, err := s.liveWorkspaceMember(ctx, owner, memberID)
	if err != nil {
		return err
	}
	// The only connection is held once a transaction starts.
	thread, err := s.DMThread(ctx, owner.ID, agent.ID)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.insertShareTx(ctx, tx, thread, agent, owner.ID, member); err != nil {
		return err
	}
	return tx.Commit()
}

// RevokeShare removes one grant. A missing grant succeeds and writes nothing.
// The viewer's place row goes with the grant so a later grant starts unpinned.
func (s *Store) RevokeShare(ctx context.Context, ownerID, agentID, memberID string) error {
	agent, err := s.GetAgent(ctx, ownerID, agentID)
	if err != nil {
		return err
	}
	memberID = strings.TrimSpace(memberID)
	name := "Former member"
	member, err := s.GetUser(ctx, memberID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err == nil && member.DisplayName != "" {
		name = member.DisplayName
	}
	thread, err := s.DMThread(ctx, ownerID, agent.ID)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.deleteShareTx(ctx, tx, thread, agent, ownerID, memberID, name); err != nil {
		return err
	}
	return tx.Commit()
}

// SetAgentShares makes the grant set match memberIDs.
// An empty set revokes everyone. A set that already matches writes nothing.
// Any id that is not a live member of the bot's workspace is ErrInvalid,
// and nothing is written.
func (s *Store) SetAgentShares(ctx context.Context, ownerID, agentID string, memberIDs []string) error {
	agent, err := s.GetAgent(ctx, ownerID, agentID)
	if err != nil {
		return err
	}
	owner, err := s.GetUser(ctx, ownerID)
	if err != nil {
		return err
	}
	want := make([]User, 0, len(memberIDs))
	seen := map[string]bool{}
	for _, id := range memberIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			return ErrInvalid
		}
		if seen[id] {
			continue
		}
		member, err := s.liveWorkspaceMember(ctx, owner, id)
		if err != nil {
			return err
		}
		seen[id] = true
		want = append(want, member)
	}
	// One transaction so a failure cannot leave a mix of the old and new grants.
	thread, err := s.DMThread(ctx, owner.ID, agent.ID)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT member_id FROM agent_shares WHERE agent_id = ? AND user_id = ? AND workspace_id = ? ORDER BY created_at, member_id`, agent.ID, owner.ID, agent.WorkspaceID)
	if err != nil {
		return err
	}
	var current []string
	have := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		current = append(current, id)
		have[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(want) == len(current) {
		same := true
		for _, member := range want {
			if !have[member.ID] {
				same = false
				break
			}
		}
		if same {
			return nil
		}
	}
	for _, member := range want {
		if have[member.ID] {
			continue
		}
		if err := s.insertShareTx(ctx, tx, thread, agent, owner.ID, member); err != nil {
			return err
		}
	}
	for _, id := range current {
		if seen[id] {
			continue
		}
		var name string
		err := tx.QueryRowContext(ctx, `SELECT display_name FROM users WHERE id = ?`, id).Scan(&name)
		if err == sql.ErrNoRows || (err == nil && name == "") {
			name = "Former member"
		} else if err != nil {
			return err
		}
		if err := s.deleteShareTx(ctx, tx, thread, agent, owner.ID, id, name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListShares returns grants for a bot the caller owns.
func (s *Store) ListShares(ctx context.Context, ownerID, agentID string) ([]AgentShare, error) {
	agent, err := s.GetAgent(ctx, ownerID, agentID)
	if err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT agent_id, member_id, user_id, workspace_id, created_at FROM agent_shares WHERE agent_id = ? AND user_id = ? AND workspace_id = ? ORDER BY created_at, member_id`, agent.ID, agent.UserID, agent.WorkspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentShare
	for rows.Next() {
		var row AgentShare
		if err := rows.Scan(&row.AgentID, &row.MemberID, &row.UserID, &row.WorkspaceID, &row.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ListSharedAgents returns bots shared with the caller.
// Place fields come from that viewer's row. The owner's section, position,
// and last_used_at are not read. Unpinned cards sort by when they were
// shared. An empty pinned_at is not a key, or a place row would outrank
// a share that has none.
func (s *Store) ListSharedAgents(ctx context.Context, callerID string) ([]SharedAgent, error) {
	if _, err := s.GetUser(ctx, callerID); err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT a.id, a.workspace_id, a.user_id, a.name, a.title, a.description, a.can_delegate, a.avatar_color, a.model, a.avatar_path, a.status, a.activity, a.unread, a.approvals, a.idle_timeout, a.size, a.created_at,
  COALESCE(p.section_id, ''), COALESCE(p.pinned, 0), COALESCE(p.pinned_at, ''), COALESCE(p.last_used_at, ''), s.created_at
FROM agent_shares s
JOIN agents a ON a.id = s.agent_id AND a.user_id = s.user_id AND a.workspace_id = s.workspace_id AND a.deleted_at IS NULL
JOIN users owner ON owner.id = a.user_id AND owner.workspace_id = s.workspace_id AND owner.disabled_at IS NULL
JOIN users viewer ON viewer.id = ? AND viewer.workspace_id = s.workspace_id AND viewer.disabled_at IS NULL
LEFT JOIN agent_share_places p ON p.agent_id = s.agent_id AND p.user_id = ? AND p.workspace_id = s.workspace_id
WHERE s.member_id = ?
ORDER BY CASE WHEN COALESCE(p.pinned, 0) = 1 THEN 0 ELSE 1 END, CASE WHEN COALESCE(p.pinned, 0) = 1 THEN p.pinned_at END DESC, s.created_at DESC, a.name ASC`, callerID, callerID, callerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SharedAgent
	for rows.Next() {
		var card SharedAgent
		var pinned int
		if err := rows.Scan(&card.ID, &card.WorkspaceID, &card.UserID, &card.Name, &card.Title, &card.Description, &card.CanDelegate, &card.Color, &card.Model, &card.AvatarPath, &card.Status, &card.Activity, &card.Unread, &card.Approvals, &card.IdleTimeout, &card.Size, &card.CreatedAt, &card.PlaceSection, &pinned, &card.PinnedAt, &card.LastUsedAt, &card.SharedAt); err != nil {
			return nil, err
		}
		card.Pinned = pinned == 1
		out = append(out, card)
	}
	return out, rows.Err()
}

// ListSharedOpenRuns returns open runs on the primary DM thread of bots shared
// with callerID, keyed by agent id. Replaces per-card DMThread + ListOpenRuns
// loops when rendering the sidebar.
func (s *Store) ListSharedOpenRuns(ctx context.Context, callerID string) (map[string]OpenRun, error) {
	if _, err := s.GetUser(ctx, callerID); err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT r.id, r.workspace_id, r.thread_id, r.agent_id, r.user_id, r.routine_run_id, r.status, r.stream_offset, r.started_at, r.finished_at, r.error,
  EXISTS(SELECT 1 FROM run_events e WHERE e.run_id = r.id AND e.kind = 'text'),
  COALESCE((SELECT e.payload_json FROM run_events e WHERE e.run_id = r.id AND e.kind = 'tool' ORDER BY e.seq DESC LIMIT 1), '')
FROM agent_shares s
JOIN agents a ON a.id = s.agent_id AND a.user_id = s.user_id AND a.workspace_id = s.workspace_id AND a.deleted_at IS NULL
JOIN users owner ON owner.id = a.user_id AND owner.workspace_id = s.workspace_id AND owner.disabled_at IS NULL
JOIN users viewer ON viewer.id = ? AND viewer.workspace_id = s.workspace_id AND viewer.disabled_at IS NULL
JOIN runs r ON r.user_id = s.user_id AND r.agent_id = s.agent_id AND r.status IN ('queued', 'streaming', 'waiting_approval')
WHERE s.member_id = ?
  AND r.thread_id = (
    SELECT t.id FROM threads t
    WHERE t.user_id = s.user_id AND t.agent_id = s.agent_id AND t.kind = 'dm'
    ORDER BY t.created_at LIMIT 1
  )
ORDER BY r.started_at, r.rowid`, callerID, callerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]OpenRun{}
	for rows.Next() {
		var run OpenRun
		var routine, finished sql.NullString
		var has int
		if err := rows.Scan(&run.ID, &run.WorkspaceID, &run.ThreadID, &run.AgentID, &run.UserID, &routine, &run.Status, &run.StreamOffset, &run.StartedAt, &finished, &run.Error, &has, &run.ToolPayload); err != nil {
			return nil, err
		}
		run.RoutineRunID = routine.String
		run.FinishedAt = finished.String
		run.HasText = has != 0
		out[run.AgentID] = run
	}
	return out, rows.Err()
}

// TeamAccess loads a bot shared with the caller.
// The returned user and agent belong to the owner. A missing grant, a
// disabled account, or a deleted bot is ErrNotFound.
func (s *Store) TeamAccess(ctx context.Context, callerID, agentID string) (User, Agent, error) {
	if strings.TrimSpace(callerID) == "" || strings.TrimSpace(agentID) == "" {
		return User{}, Agent{}, ErrNotFound
	}
	caller, err := s.GetUser(ctx, callerID)
	if err != nil {
		return User{}, Agent{}, err
	}
	if caller.Disabled {
		return User{}, Agent{}, ErrNotFound
	}
	var ownerID string
	err = s.readDB().QueryRowContext(ctx, `SELECT a.user_id
FROM agent_shares s
JOIN agents a ON a.id = s.agent_id AND a.user_id = s.user_id AND a.workspace_id = s.workspace_id AND a.deleted_at IS NULL
JOIN users owner ON owner.id = a.user_id AND owner.workspace_id = s.workspace_id AND owner.disabled_at IS NULL
JOIN users grantee ON grantee.id = ? AND grantee.workspace_id = s.workspace_id AND grantee.disabled_at IS NULL
WHERE s.agent_id = ? AND s.member_id = ?`, callerID, agentID, callerID).Scan(&ownerID)
	if err != nil {
		return User{}, Agent{}, scanErr(err)
	}
	owner, err := s.GetUser(ctx, ownerID)
	if err != nil {
		return User{}, Agent{}, err
	}
	agent, err := s.GetAgent(ctx, ownerID, agentID)
	if err != nil {
		return User{}, Agent{}, err
	}
	return owner, agent, nil
}

// TeamDM returns the owner's primary chat for a bot shared with the caller.
func (s *Store) TeamDM(ctx context.Context, callerID, agentID string) (Thread, error) {
	owner, agent, err := s.TeamAccess(ctx, callerID, agentID)
	if err != nil {
		return Thread{}, err
	}
	return s.DMThread(ctx, owner.ID, agent.ID)
}

// TeamRun loads one run by id, then requires the caller to be a grantee of
// that run's primary chat. The id lookup is not scoped to the caller because
// the owner is not known until the row is read. Any other thread kind,
// owner, or missing grant is ErrNotFound.
func (s *Store) TeamRun(ctx context.Context, callerID, runID string) (User, Agent, Run, error) {
	if strings.TrimSpace(callerID) == "" || strings.TrimSpace(runID) == "" {
		return User{}, Agent{}, Run{}, ErrNotFound
	}
	var run Run
	var routine, finished sql.NullString
	err := s.readDB().QueryRowContext(ctx, `SELECT id, workspace_id, thread_id, agent_id, user_id, routine_run_id, status, stream_offset, started_at, finished_at, error FROM runs WHERE id = ?`, runID).
		Scan(&run.ID, &run.WorkspaceID, &run.ThreadID, &run.AgentID, &run.UserID, &routine, &run.Status, &run.StreamOffset, &run.StartedAt, &finished, &run.Error)
	if err != nil {
		return User{}, Agent{}, Run{}, scanErr(err)
	}
	run.RoutineRunID = routine.String
	run.FinishedAt = finished.String
	owner, agent, err := s.TeamAccess(ctx, callerID, run.AgentID)
	if err != nil {
		return User{}, Agent{}, Run{}, err
	}
	if owner.ID != run.UserID {
		return User{}, Agent{}, Run{}, ErrNotFound
	}
	dm, err := s.DMThread(ctx, owner.ID, run.AgentID)
	if err != nil {
		return User{}, Agent{}, Run{}, err
	}
	if dm.ID != run.ThreadID {
		return User{}, Agent{}, Run{}, ErrNotFound
	}
	return owner, agent, run, nil
}

// CreateSharedMessage stores a grantee's line on the owner's primary chat.
// user_id is the thread owner. author_id is the person who posted.
func (s *Store) CreateSharedMessage(ctx context.Context, callerID, agentID, body string) (Message, error) {
	th, err := s.TeamDM(ctx, callerID, agentID)
	if err != nil {
		return Message{}, err
	}
	body = strings.TrimSpace(body)
	if body == "" || len(body) > 8000 {
		return Message{}, ErrInvalid
	}
	id, err := newID()
	if err != nil {
		return Message{}, err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO messages(id, workspace_id, user_id, thread_id, author_kind, author_id, body_md, created_at) VALUES (?, ?, ?, ?, 'user', ?, ?, ?)`,
		id, th.WorkspaceID, th.UserID, th.ID, callerID, body, s.stamp(s.Now())); err != nil {
		return Message{}, err
	}
	return s.GetMessage(ctx, th.UserID, id)
}

// TouchSharedUse records that this viewer opened the shared bot or sent a
// message. The stamp matches agents.last_used_at so the two columns sort
// together. The owner's agent row is not written.
func (s *Store) TouchSharedUse(ctx context.Context, callerID, agentID string) error {
	owner, agent, err := s.TeamAccess(ctx, callerID, agentID)
	if err != nil {
		return err
	}
	stamp := s.Now().UTC().Format(agentUseLayout)
	_, err = s.db.ExecContext(ctx, `INSERT INTO agent_share_places(agent_id, user_id, workspace_id, last_used_at) VALUES (?, ?, ?, ?)
ON CONFLICT(agent_id, user_id) DO UPDATE SET last_used_at = excluded.last_used_at`, agent.ID, callerID, owner.WorkspaceID, stamp)
	return err
}

// PlaceSharedAgent stores the viewer's section and pin for a shared bot.
// It does not move the owner's agent. A missing grant is ErrNotFound.
func (s *Store) PlaceSharedAgent(ctx context.Context, callerID, agentID, sectionID string, pinned bool) error {
	owner, agent, err := s.TeamAccess(ctx, callerID, agentID)
	if err != nil {
		return err
	}
	sectionID = strings.TrimSpace(sectionID)
	pin := 0
	pinnedAt := ""
	if pinned {
		pin = 1
		pinnedAt = s.stamp(s.Now())
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO agent_share_places(agent_id, user_id, workspace_id, section_id, pinned, pinned_at) VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(agent_id, user_id) DO UPDATE SET section_id = excluded.section_id, pinned = excluded.pinned, pinned_at = excluded.pinned_at`,
		agent.ID, callerID, owner.WorkspaceID, sectionID, pin, pinnedAt)
	return err
}

// liveWorkspaceMember is a person already in the owner's workspace.
// The owner, a pending invite, a disabled account, and another workspace
// are ErrInvalid.
func (s *Store) liveWorkspaceMember(ctx context.Context, owner User, memberID string) (User, error) {
	memberID = strings.TrimSpace(memberID)
	if memberID == "" || memberID == owner.ID {
		return User{}, ErrInvalid
	}
	member, err := s.GetUser(ctx, memberID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return User{}, ErrInvalid
		}
		return User{}, err
	}
	if member.Disabled || member.WorkspaceID != owner.WorkspaceID {
		return User{}, ErrInvalid
	}
	return member, nil
}

// insertShareTx adds one grant. A row that is already there writes nothing.
// The notice commits with the grant, on the caller's transaction.
func (s *Store) insertShareTx(ctx context.Context, tx *sql.Tx, thread Thread, agent Agent, ownerID string, member User) error {
	stamp := s.stamp(s.Now())
	res, err := tx.ExecContext(ctx, `INSERT INTO agent_shares(agent_id, member_id, user_id, workspace_id, created_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(agent_id, member_id) DO NOTHING`, agent.ID, member.ID, ownerID, agent.WorkspaceID, stamp)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	body := member.DisplayName + " can now use this chat."
	return s.insertShareNotice(ctx, tx, thread, agent, ownerID, member.ID, body, "share.granted")
}

// deleteShareTx removes one grant and that viewer's place row.
// A missing grant writes nothing.
func (s *Store) deleteShareTx(ctx context.Context, tx *sql.Tx, thread Thread, agent Agent, ownerID, memberID, name string) error {
	res, err := tx.ExecContext(ctx, `DELETE FROM agent_shares WHERE agent_id = ? AND member_id = ? AND user_id = ? AND workspace_id = ?`, agent.ID, memberID, ownerID, agent.WorkspaceID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_share_places WHERE agent_id = ? AND user_id = ? AND workspace_id = ?`, agent.ID, memberID, agent.WorkspaceID); err != nil {
		return err
	}
	body := name + " can no longer use this chat."
	return s.insertShareNotice(ctx, tx, thread, agent, ownerID, memberID, body, "share.revoked")
}

func (s *Store) insertShareNotice(ctx context.Context, tx *sql.Tx, thread Thread, agent Agent, ownerID, memberID, body, action string) error {
	id, err := newID()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO messages(id, workspace_id, user_id, thread_id, author_kind, author_id, body_md, origin, created_at) VALUES (?, ?, ?, ?, 'system', ?, ?, 'share', ?)`,
		id, thread.WorkspaceID, thread.UserID, thread.ID, ownerID, body, s.stamp(s.Now())); err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]string{"member_id": memberID})
	if err != nil {
		return err
	}
	return s.insertAudit(ctx, tx, thread.WorkspaceID, ownerID, "user", ownerID, action, "agent:"+agent.ID, string(raw))
}
