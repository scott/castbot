package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"unicode/utf8"
)

// migrateV42 records whether an invite creates an account or replaces a password.
func (s *Store) migrateV42() error {
	if err := s.ensureColumn("invites", "kind", `ALTER TABLE invites ADD COLUMN kind TEXT NOT NULL DEFAULT 'join'`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (42) ON CONFLICT(version) DO NOTHING`)
	return err
}

// BotsSectionName is the sidebar section that receives a removed person's bots.
// The result fits the 40 byte section name limit.
func BotsSectionName(display string) string {
	display = strings.TrimSpace(display)
	if display == "" {
		display = "Former member"
	}
	const suffix = "'s bots"
	name := display + suffix
	if len(name) <= 40 {
		return name
	}
	budget := 40 - len(suffix)
	cut := display
	for len(cut) > budget {
		_, size := utf8.DecodeLastRuneInString(cut)
		if size <= 0 {
			break
		}
		cut = cut[:len(cut)-size]
	}
	cut = strings.TrimSpace(cut)
	if cut == "" {
		cut = "Member"
	}
	name = cut + suffix
	if len(name) > 40 {
		return "Member" + suffix
	}
	return name
}

// StewardOwnerForAgent checks whether agentID belongs to an active workspace
// member under owner, avoiding redundant GetUser and GetAgent roundtrips when
// the owner already owns the agent (the common case in requireUser).
func (s *Store) StewardOwnerForAgent(ctx context.Context, owner User, agentID string) (User, bool) {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" || owner.Role != "owner" || owner.Disabled {
		return owner, false
	}
	var ownerID string
	err := s.readDB().QueryRowContext(ctx, `SELECT user_id FROM agents WHERE id = ? AND workspace_id = ? AND deleted_at IS NULL`, agentID, owner.WorkspaceID).Scan(&ownerID)
	if err != nil || ownerID == owner.ID {
		return owner, false
	}
	member, err := s.GetUser(ctx, ownerID)
	if err != nil || member.Disabled || member.Role != "member" || member.WorkspaceID != owner.WorkspaceID {
		return owner, false
	}
	return member, true
}

// StewardAccount is the account that owns an agent the caller may manage.
// The caller owns it, or the caller is an owner and a member of the same
// workspace created it. Another owner, a disabled account, and another
// workspace are ErrNotFound.
func (s *Store) StewardAccount(ctx context.Context, callerID, agentID string) (User, Agent, error) {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return User{}, Agent{}, ErrNotFound
	}
	if agent, err := s.GetAgent(ctx, callerID, agentID); err == nil {
		caller, uerr := s.GetUser(ctx, callerID)
		if uerr != nil {
			return User{}, Agent{}, uerr
		}
		return caller, agent, nil
	} else if !isNotFound(err) {
		return User{}, Agent{}, err
	}
	caller, err := s.GetUser(ctx, callerID)
	if err != nil {
		return User{}, Agent{}, err
	}
	if caller.Role != "owner" || caller.Disabled {
		return User{}, Agent{}, ErrNotFound
	}
	var ownerID string
	err = s.readDB().QueryRowContext(ctx, `
		SELECT a.user_id FROM agents a
		JOIN users u ON u.id = a.user_id AND u.workspace_id = a.workspace_id
		WHERE a.id = ? AND a.workspace_id = ? AND a.deleted_at IS NULL
		  AND u.role = 'member' AND u.disabled_at IS NULL`, agentID, caller.WorkspaceID).Scan(&ownerID)
	if err != nil {
		return User{}, Agent{}, scanErr(err)
	}
	owner, err := s.GetUser(ctx, ownerID)
	if err != nil {
		return User{}, Agent{}, err
	}
	agent, err := s.GetAgent(ctx, owner.ID, agentID)
	if err != nil {
		return User{}, Agent{}, err
	}
	return owner, agent, nil
}

// StewardRun is a run on a member's bot that a workspace owner may open.
// The caller's own run is ErrNotFound so the caller path stays the normal one.
func (s *Store) StewardRun(ctx context.Context, callerID, runID string) (User, Run, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return User{}, Run{}, ErrNotFound
	}
	caller, err := s.GetUser(ctx, callerID)
	if err != nil {
		return User{}, Run{}, err
	}
	if caller.Role != "owner" || caller.Disabled {
		return User{}, Run{}, ErrNotFound
	}
	var ownerID string
	err = s.readDB().QueryRowContext(ctx, `SELECT user_id FROM runs WHERE id = ? AND workspace_id = ?`, runID, caller.WorkspaceID).Scan(&ownerID)
	if err != nil {
		return User{}, Run{}, scanErr(err)
	}
	if ownerID == caller.ID {
		return User{}, Run{}, ErrNotFound
	}
	owner, err := s.GetUser(ctx, ownerID)
	if err != nil {
		return User{}, Run{}, err
	}
	if owner.Role != "member" || owner.Disabled || owner.WorkspaceID != caller.WorkspaceID {
		return User{}, Run{}, ErrNotFound
	}
	run, err := s.GetRun(ctx, owner.ID, runID)
	if err != nil {
		return User{}, Run{}, err
	}
	return owner, run, nil
}

func isNotFound(err error) bool {
	return err == ErrNotFound
}

// SetMemberRole changes a person in the caller's workspace to owner or member.
// The caller must be an owner. Changing your own role is ErrNotFound.
func (s *Store) SetMemberRole(ctx context.Context, actorID, memberID, role string) error {
	if role != "owner" && role != "member" {
		return ErrInvalid
	}
	actor, member, err := s.ownerAndPerson(ctx, actorID, memberID)
	if err != nil {
		return err
	}
	if member.Role == role {
		return nil
	}
	res, err := s.db.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ? AND workspace_id = ? AND disabled_at IS NULL`, role, member.ID, actor.WorkspaceID)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}

// RemoveMember disables a member and moves their bots to the caller.
// The bots land in a section named with BotsSectionName.
// An owner is ErrConflict until they are a member. The caller is ErrNotFound.
func (s *Store) RemoveMember(ctx context.Context, actorID, memberID string) error {
	_, err := s.RemoveMemberReturningBots(ctx, actorID, memberID)
	return err
}

// RemoveMemberReturningBots disables a member, revokes their active CLI tokens,
// moves their bots to the caller, and returns the reassigned agent IDs.
func (s *Store) RemoveMemberReturningBots(ctx context.Context, actorID, memberID string) ([]string, error) {
	actor, member, err := s.ownerAndPerson(ctx, actorID, memberID)
	if err != nil {
		return nil, err
	}
	if member.Role != "member" {
		return nil, ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE cli_tokens SET revoked_at = ? WHERE user_id = ? AND workspace_id = ? AND revoked_at IS NULL`, s.stamp(s.Now()), member.ID, actor.WorkspaceID); err != nil {
		return nil, err
	}
	moved, err := s.moveMemberBots(ctx, tx, actor, member)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_shares WHERE member_id = ? AND workspace_id = ?`, member.ID, actor.WorkspaceID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_share_places WHERE user_id = ? AND workspace_id = ?`, member.ID, actor.WorkspaceID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM thread_members WHERE member_id = ? AND workspace_id = ?`, member.ID, actor.WorkspaceID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, member.ID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM trusted_devices WHERE user_id = ?`, member.ID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_challenges WHERE user_id = ?`, member.ID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_limits WHERE scope = ? AND subject = ?`, scopeEmail, member.Email); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM invites WHERE workspace_id = ? AND email = ? AND accepted_user_id = ''`, actor.WorkspaceID, member.Email); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM invites WHERE user_id = ? AND accepted_user_id = ''`, member.ID); err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE users SET disabled_at = ? WHERE id = ? AND workspace_id = ? AND disabled_at IS NULL`, s.stamp(s.Now()), member.ID, actor.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if err := rowsAffected(res); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return moved, nil
}

func (s *Store) moveMemberBots(ctx context.Context, tx *sql.Tx, actor, member User) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM agents WHERE user_id = ? AND workspace_id = ? AND deleted_at IS NULL ORDER BY created_at, id`, member.ID, member.WorkspaceID)
	if err != nil {
		return nil, err
	}
	var agents []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		agents = append(agents, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(agents) == 0 {
		return nil, nil
	}
	threads, err := s.idsFor(ctx, tx, `SELECT id FROM threads WHERE user_id = ? AND agent_id IN (`+sqlIn(len(agents))+`)`, append([]any{member.ID}, stringsToAny(agents)...)...)
	if err != nil {
		return nil, err
	}
	runs, err := s.idsFor(ctx, tx, `SELECT id FROM runs WHERE user_id = ? AND agent_id IN (`+sqlIn(len(agents))+`)`, append([]any{member.ID}, stringsToAny(agents)...)...)
	if err != nil {
		return nil, err
	}
	pages, err := s.idsFor(ctx, tx, `SELECT id FROM pages WHERE user_id = ? AND agent_id IN (`+sqlIn(len(agents))+`)`, append([]any{member.ID}, stringsToAny(agents)...)...)
	if err != nil {
		return nil, err
	}
	secrets, err := s.idsFor(ctx, tx, `SELECT DISTINCT secret_id FROM agent_secret_grants WHERE user_id = ? AND agent_id IN (`+sqlIn(len(agents))+`)`, append([]any{member.ID}, stringsToAny(agents)...)...)
	if err != nil {
		return nil, err
	}
	tableCols, err := s.txTableColumns(ctx, tx)
	if err != nil {
		return nil, err
	}
	if err := s.reassignColumn(ctx, tx, tableCols, member.ID, actor.ID, "thread_id", threads, true); err != nil {
		return nil, err
	}
	if err := s.reassignColumn(ctx, tx, tableCols, member.ID, actor.ID, "run_id", runs, true); err != nil {
		return nil, err
	}
	if err := s.reassignColumn(ctx, tx, tableCols, member.ID, actor.ID, "page_id", pages, true); err != nil {
		return nil, err
	}
	if err := s.reassignColumn(ctx, tx, tableCols, member.ID, actor.ID, "agent_id", agents, false); err != nil {
		return nil, err
	}
	sectionID, err := s.botsSection(ctx, tx, actor, BotsSectionName(member.DisplayName))
	if err != nil {
		return nil, err
	}
	var pos int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), -1) FROM agents WHERE user_id = ? AND section_id = ?`, actor.ID, sectionID).Scan(&pos); err != nil {
		return nil, err
	}
	for _, id := range agents {
		pos++
		res, err := tx.ExecContext(ctx, `UPDATE agents SET user_id = ?, section_id = ?, position = ? WHERE id = ? AND user_id = ? AND deleted_at IS NULL`, actor.ID, sectionID, pos, id, member.ID)
		if err != nil {
			return nil, err
		}
		if err := rowsAffected(res); err != nil {
			return nil, err
		}
	}
	if err := s.moveGrantedSecrets(ctx, tx, member.ID, actor.ID, secrets); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_shares WHERE workspace_id = ? AND member_id = ? AND agent_id IN (`+sqlIn(len(agents))+`)`, append([]any{actor.WorkspaceID, actor.ID}, stringsToAny(agents)...)...); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_share_places WHERE workspace_id = ? AND user_id = ? AND agent_id IN (`+sqlIn(len(agents))+`)`, append([]any{actor.WorkspaceID, actor.ID}, stringsToAny(agents)...)...); err != nil {
		return nil, err
	}
	return agents, nil
}

func (s *Store) botsSection(ctx context.Context, tx *sql.Tx, actor User, name string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM sections WHERE user_id = ? AND workspace_id = ? AND kind = 'custom' AND name = ? ORDER BY position LIMIT 1`, actor.ID, actor.WorkspaceID, name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	var pos int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), 0) + 1 FROM sections WHERE user_id = ?`, actor.ID).Scan(&pos); err != nil {
		return "", err
	}
	return insertSection(ctx, tx, actor.WorkspaceID, actor.ID, name, "custom", pos, s.stamp(s.Now()))
}

func (s *Store) moveGrantedSecrets(ctx context.Context, tx *sql.Tx, fromID, toID string, secretIDs []string) error {
	if len(secretIDs) == 0 {
		return nil
	}
	taken := map[string]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT name FROM secrets WHERE user_id = ?`, toID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		taken[name] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range secretIDs {
		var name string
		err := tx.QueryRowContext(ctx, `SELECT name FROM secrets WHERE id = ? AND user_id = ?`, id, fromID).Scan(&name)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return err
		}
		next := uniqueSecretName(name, taken)
		if next == "" {
			return ErrConflict
		}
		res, err := tx.ExecContext(ctx, `UPDATE secrets SET user_id = ?, name = ? WHERE id = ? AND user_id = ?`, toID, next, id, fromID)
		if err != nil {
			return err
		}
		if err := rowsAffected(res); err != nil {
			return err
		}
		taken[next] = true
	}
	return nil
}

func uniqueSecretName(base string, taken map[string]bool) string {
	if !taken[base] {
		return base
	}
	for i := 2; i < 50; i++ {
		suffix := "_" + strconv.Itoa(i)
		cand := base + suffix
		if len(cand) > 64 {
			cand = cand[:64-len(suffix)] + suffix
		}
		if !taken[cand] {
			return cand
		}
	}
	return ""
}

func (s *Store) idsFor(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// reassignColumn moves user_id on rows tied to the removed person's bots.
// skipAgentColumn leaves tables that also have agent_id for the agent pass,
// so a row is not asked to match a user id that an earlier pass already changed.
func (s *Store) reassignColumn(ctx context.Context, tx *sql.Tx, tableCols []tableColumnSet, fromID, toID, column string, ids []string, skipAgentColumn bool) error {
	if len(ids) == 0 || !idColumn(column) {
		return nil
	}
	const chunkSize = 500
	for _, tc := range tableCols {
		if tc.name == "agents" || tc.name == "agent_share_places" {
			continue
		}
		if !tc.cols[column] || !tc.cols["user_id"] {
			continue
		}
		if skipAgentColumn && tc.cols["agent_id"] {
			continue
		}
		for start := 0; start < len(ids); start += chunkSize {
			end := start + chunkSize
			if end > len(ids) {
				end = len(ids)
			}
			part := ids[start:end]
			q := `UPDATE "` + tc.name + `" SET user_id = ? WHERE user_id = ? AND "` + column + `" IN (` + sqlIn(len(part)) + `)`
			args := append([]any{toID, fromID}, stringsToAny(part)...)
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return err
			}
		}
	}
	return nil
}

type tableColumnSet struct {
	name string
	cols map[string]bool
}

func (s *Store) txTableColumns(ctx context.Context, tx *sql.Tx) ([]tableColumnSet, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		if !safeTable(name) {
			continue
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := make([]tableColumnSet, 0, len(tables))
	for _, table := range tables {
		cols, err := s.txColumns(ctx, tx, table)
		if err != nil {
			return nil, err
		}
		set := make(map[string]bool, len(cols))
		for _, col := range cols {
			set[col] = true
		}
		out = append(out, tableColumnSet{name: table, cols: set})
	}
	return out, nil
}

func idColumn(column string) bool {
	switch column {
	case "agent_id", "thread_id", "run_id", "page_id":
		return true
	default:
		return false
	}
}

func (s *Store) txColumns(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	if !safeTable(table) {
		return nil, ErrInvalid
	}
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info("`+table+`")`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	return cols, rows.Err()
}

func safeTable(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return name[0] >= 'a' && name[0] <= 'z'
}

func sqlIn(n int) string {
	if n <= 0 {
		return "NULL"
	}
	return strings.TrimRight(strings.Repeat("?,", n), ",")
}

func stringsToAny(ids []string) []any {
	out := make([]any, len(ids))
	for i, id := range ids {
		out[i] = id
	}
	return out
}

// WorkspaceAgents lists live bots in the caller's workspace.
// The caller must be an owner.
func (s *Store) WorkspaceAgents(ctx context.Context, actorID string) ([]Agent, error) {
	actor, err := s.GetUser(ctx, actorID)
	if err != nil {
		return nil, err
	}
	if actor.Role != "owner" || actor.Disabled {
		return nil, ErrNotFound
	}
	rows, err := s.readDB().QueryContext(ctx, agentSelect+`
		JOIN users u ON u.id = a.user_id AND u.workspace_id = a.workspace_id AND u.disabled_at IS NULL
		WHERE a.workspace_id = ? AND a.deleted_at IS NULL
		ORDER BY a.name, a.created_at`, actor.WorkspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAgents(rows)
}

// MemberAccess returns the bot ids shared with a person in the caller's workspace.
func (s *Store) MemberAccess(ctx context.Context, actorID, memberID string) ([]string, error) {
	actor, member, err := s.ownerAndPerson(ctx, actorID, memberID)
	if err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT agent_id FROM agent_shares WHERE member_id = ? AND workspace_id = ? ORDER BY created_at, agent_id`, member.ID, actor.WorkspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SetMemberAccess makes one person's shared bots match agentIDs.
// Bots they already own are ErrInvalid. An unknown bot is ErrNotFound.
// An empty list removes every share. access is checked by the handler.
func (s *Store) SetMemberAccess(ctx context.Context, actorID, memberID string, agentIDs []string) error {
	actor, member, err := s.ownerAndPerson(ctx, actorID, memberID)
	if err != nil {
		return err
	}
	live, err := s.WorkspaceAgents(ctx, actor.ID)
	if err != nil {
		return err
	}
	byID := map[string]Agent{}
	for _, agent := range live {
		byID[agent.ID] = agent
	}
	want := map[string]Agent{}
	for _, id := range agentIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			return ErrInvalid
		}
		agent, ok := byID[id]
		if !ok {
			return ErrNotFound
		}
		if agent.UserID == member.ID {
			return ErrInvalid
		}
		want[id] = agent
	}
	current, err := s.MemberAccess(ctx, actor.ID, member.ID)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, id := range current {
		have[id] = true
	}
	type shareChange struct {
		agent  Agent
		thread Thread
		add    bool
		dropID string
	}
	var changes []shareChange
	for _, id := range current {
		if want[id].ID != "" {
			continue
		}
		agent, ok := byID[id]
		if !ok {
			var ownerID string
			qerr := s.readDB().QueryRowContext(ctx, `SELECT user_id FROM agents WHERE id = ? AND workspace_id = ? AND deleted_at IS NULL`, id, actor.WorkspaceID).Scan(&ownerID)
			if qerr == sql.ErrNoRows {
				changes = append(changes, shareChange{dropID: id})
				continue
			}
			if qerr != nil {
				return qerr
			}
			agent, err = s.GetAgent(ctx, ownerID, id)
			if err != nil {
				return err
			}
		}
		thread, err := s.DMThread(ctx, agent.UserID, agent.ID)
		if err != nil {
			return err
		}
		changes = append(changes, shareChange{agent: agent, thread: thread})
	}
	for id, agent := range want {
		if have[id] {
			continue
		}
		thread, err := s.DMThread(ctx, agent.UserID, agent.ID)
		if err != nil {
			return err
		}
		changes = append(changes, shareChange{agent: agent, thread: thread, add: true})
	}
	if len(changes) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, change := range changes {
		if change.dropID != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM agent_shares WHERE agent_id = ? AND member_id = ? AND workspace_id = ?`, change.dropID, member.ID, actor.WorkspaceID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM agent_share_places WHERE agent_id = ? AND user_id = ? AND workspace_id = ?`, change.dropID, member.ID, actor.WorkspaceID); err != nil {
				return err
			}
			continue
		}
		if change.add {
			if err := s.insertShareTx(ctx, tx, change.thread, change.agent, change.agent.UserID, member); err != nil {
				return err
			}
			continue
		}
		if err := s.deleteShareTx(ctx, tx, change.thread, change.agent, change.agent.UserID, member.ID, member.DisplayName); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CreateResetInvite starts or refreshes a one-time link so a person can set a new password.
// The plain token is returned once and is not stored.
func (s *Store) CreateResetInvite(ctx context.Context, actorID, memberID string) (Invite, string, error) {
	actor, member, err := s.ownerAndPerson(ctx, actorID, memberID)
	if err != nil {
		return Invite{}, "", err
	}
	plain, err := newInviteToken()
	if err != nil {
		return Invite{}, "", err
	}
	hash := tokenHash(plain)
	now := s.Now()
	stamp := s.stamp(now)
	exp := s.stamp(now.Add(InviteWindow))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Invite{}, "", err
	}
	defer tx.Rollback()
	var pending string
	err = tx.QueryRowContext(ctx, `SELECT id FROM invites WHERE workspace_id = ? AND email = ? AND accepted_user_id = ''`, actor.WorkspaceID, member.Email).Scan(&pending)
	if err == sql.ErrNoRows {
		id, err := newID()
		if err != nil {
			return Invite{}, "", err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO invites(id, workspace_id, user_id, email, display_name, token_hash, expires_at, created_at, kind) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'reset')`,
			id, actor.WorkspaceID, actor.ID, member.Email, member.DisplayName, hash, exp, stamp); err != nil {
			return Invite{}, "", err
		}
	} else if err != nil {
		return Invite{}, "", err
	} else {
		res, err := tx.ExecContext(ctx, `UPDATE invites SET user_id = ?, display_name = ?, token_hash = ?, expires_at = ?, created_at = ?, kind = 'reset' WHERE id = ? AND workspace_id = ? AND accepted_user_id = ''`,
			actor.ID, member.DisplayName, hash, exp, stamp, pending, actor.WorkspaceID)
		if err != nil {
			return Invite{}, "", err
		}
		if err := rowsAffected(res); err != nil {
			return Invite{}, "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return Invite{}, "", err
	}
	row, err := s.pendingByEmail(ctx, actor.ID, member.Email)
	if err != nil {
		return Invite{}, "", err
	}
	return row, plain, nil
}

// PendingReset returns the caller's pending sign-in reset for this email.
func (s *Store) PendingReset(ctx context.Context, actorID, email string) (Invite, error) {
	actor, err := s.GetUser(ctx, actorID)
	if err != nil {
		return Invite{}, err
	}
	if actor.Role != "owner" || actor.Disabled {
		return Invite{}, ErrNotFound
	}
	return s.pendingByEmail(ctx, actor.ID, email)
}

func (s *Store) pendingByEmail(ctx context.Context, actorID, email string) (Invite, error) {
	actor, err := s.GetUser(ctx, actorID)
	if err != nil {
		return Invite{}, err
	}
	var row Invite
	err = s.readDB().QueryRowContext(ctx, `SELECT id, workspace_id, user_id, email, display_name, expires_at, created_at, kind FROM invites WHERE workspace_id = ? AND email = ? AND accepted_user_id = '' AND kind = 'reset'`,
		actor.WorkspaceID, normalizeEmail(email)).Scan(&row.ID, &row.WorkspaceID, &row.UserID, &row.Email, &row.DisplayName, &row.ExpiresAt, &row.CreatedAt, &row.Kind)
	if err != nil {
		return Invite{}, scanErr(err)
	}
	return row, nil
}

func (s *Store) acceptReset(ctx context.Context, row Invite, passwordHash string) (User, error) {
	if passwordHash == "" || row.Kind != "reset" {
		return User{}, ErrInvalid
	}
	owner, err := s.GetUser(ctx, row.UserID)
	if err != nil || owner.Disabled || owner.Role != "owner" {
		return User{}, ErrNotFound
	}
	user, _, _, err := s.userByEmail(ctx, row.Email)
	if err != nil {
		return User{}, err
	}
	if user.Disabled || user.WorkspaceID != row.WorkspaceID {
		return User{}, ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	stamp := s.stamp(s.Now())
	res, err := tx.ExecContext(ctx, `UPDATE invites SET accepted_user_id = ? WHERE id = ? AND accepted_user_id = '' AND kind = 'reset' AND expires_at > ?`,
		user.ID, row.ID, stamp)
	if err != nil {
		return User{}, err
	}
	if err := rowsAffected(res); err != nil {
		return User{}, err
	}
	res, err = tx.ExecContext(ctx, `UPDATE credentials SET data = ?, created_at = ? WHERE user_id = ? AND kind = 'password'`, passwordHash, stamp, user.ID)
	if err != nil {
		return User{}, err
	}
	if err := rowsAffected(res); err != nil {
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET password_changed_at = ? WHERE id = ?`, stamp, user.ID); err != nil {
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM credentials WHERE user_id = ? AND kind = 'totp'`, user.ID); err != nil {
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM totp_pending WHERE user_id = ?`, user.ID); err != nil {
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, user.ID); err != nil {
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM trusted_devices WHERE user_id = ?`, user.ID); err != nil {
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_challenges WHERE user_id = ?`, user.ID); err != nil {
		return User{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_limits WHERE scope = ? AND subject = ?`, scopeEmail, user.Email); err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		return User{}, err
	}
	return s.GetUser(ctx, user.ID)
}

func (s *Store) ownerAndPerson(ctx context.Context, actorID, memberID string) (User, User, error) {
	actor, err := s.GetUser(ctx, actorID)
	if err != nil {
		return User{}, User{}, err
	}
	if actor.Role != "owner" || actor.Disabled {
		return User{}, User{}, ErrNotFound
	}
	memberID = strings.TrimSpace(memberID)
	if memberID == "" || memberID == actor.ID {
		return User{}, User{}, ErrNotFound
	}
	member, err := s.GetUser(ctx, memberID)
	if err != nil {
		return User{}, User{}, ErrNotFound
	}
	if member.Disabled || member.WorkspaceID != actor.WorkspaceID {
		return User{}, User{}, ErrNotFound
	}
	return actor, member, nil
}
