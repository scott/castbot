package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// CLIToken is one Cast CLI credential. The raw value is never stored.
type CLIToken struct {
	ID         string
	AgentID    string
	Kind       string
	Prefix     string
	CreatedAt  string
	LastUsedAt string
	RevokedAt  string
	ViewedAt   string
}

// CLIHash is the hash castlet stores. It is not the raw token.
type CLIHash struct {
	ID      string `json:"id"`
	Hash    string `json:"hash"`
	Revoked bool   `json:"revoked"`
}

// JournalEntry is one turn record pushed or pulled from castlet.
type JournalEntry struct {
	Seq        int    `json:"seq"`
	At         string `json:"at"`
	SessionID  string `json:"session_id"`
	Caller     string `json:"caller"`
	Kind       string `json:"kind"`
	Text       string `json:"text"`
	Tool       string `json:"tool"`
	RequestID  string `json:"request_id"`
	Decision   string `json:"decision"`
	MessageID  string `json:"message_id"`
	StreamID   string `json:"stream_id"`
	Incomplete bool   `json:"incomplete"`
}

// IssueCLIToken mints a CLI token for one of the caller's agents.
// The plain value is returned once. Only its hash is stored.
func (s *Store) IssueCLIToken(ctx context.Context, userID, agentID string) (id, plain string, err error) {
	agent, err := s.GetAgent(ctx, userID, agentID)
	if err != nil {
		return "", "", err
	}
	plain, err = newToken()
	if err != nil {
		return "", "", err
	}
	id, err = newID()
	if err != nil {
		return "", "", err
	}
	prefix := plain
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	if err := s.bumpCLIMint(ctx, tx, agent.WorkspaceID, userID, agentID); err != nil {
		return "", "", err
	}
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM cli_tokens WHERE user_id = ? AND agent_id = ? AND revoked_at IS NULL`, userID, agentID).Scan(&active); err != nil {
		return "", "", err
	}
	if active >= cliActiveCap {
		return "", "", ErrCLICap
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO cli_tokens(id, workspace_id, user_id, agent_id, kind, token_hash, prefix, scopes, created_at) VALUES (?, ?, ?, ?, 'agent_direct', ?, ?, '', ?)`,
		id, agent.WorkspaceID, userID, agentID, tokenHash(plain), prefix, s.stamp(s.Now()))
	if err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return id, plain, nil
}

// TouchCLIToken records that castlet accepted this token.
// A revoked token is left unchanged.
func (s *Store) TouchCLIToken(ctx context.Context, userID, agentID, tokenID string) error {
	if _, err := s.GetAgent(ctx, userID, agentID); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE cli_tokens SET last_used_at = ? WHERE id = ? AND user_id = ? AND agent_id = ? AND revoked_at IS NULL`,
		s.stamp(s.Now()), tokenID, userID, agentID)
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

// MarkCLITokenViewed records that the export page showed this token.
// A second call leaves the first time in place.
func (s *Store) MarkCLITokenViewed(ctx context.Context, userID, agentID, tokenID string) error {
	if _, err := s.GetAgent(ctx, userID, agentID); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE cli_tokens SET viewed_at = ? WHERE id = ? AND user_id = ? AND agent_id = ? AND viewed_at IS NULL`,
		s.stamp(s.Now()), tokenID, userID, agentID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	var have int
	if err := s.readDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM cli_tokens WHERE id = ? AND user_id = ? AND agent_id = ?`, tokenID, userID, agentID).Scan(&have); err != nil {
		return err
	}
	if have == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) bumpCLIMint(ctx context.Context, tx *sql.Tx, workspaceID, userID, agentID string) error {
	subject := userID + ":" + agentID
	row, err := readLimitQ(ctx, tx, "cli_mint", subject)
	if err != nil {
		return err
	}
	now := s.Now()
	failures := 1
	window := now
	if row.present && now.Sub(row.window) <= cliMintWindow {
		if row.failures >= cliMintMax {
			return ErrCLIRate
		}
		failures = row.failures + 1
		window = row.window
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO login_limits(scope, subject, workspace_id, user_id, failures, window_start, locked_until)
		VALUES (?, ?, ?, ?, ?, ?, NULL)
		ON CONFLICT(scope, subject) DO UPDATE SET
		  workspace_id = excluded.workspace_id,
		  user_id = excluded.user_id,
		  failures = excluded.failures,
		  window_start = excluded.window_start,
		  locked_until = NULL`,
		"cli_mint", subject, workspaceID, userID, failures, s.stamp(window))
	return err
}

// ListCLITokens returns CLI token metadata for one of the caller's agents.
func (s *Store) ListCLITokens(ctx context.Context, userID, agentID string) ([]CLIToken, error) {
	if _, err := s.GetAgent(ctx, userID, agentID); err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT id, agent_id, kind, prefix, created_at, COALESCE(last_used_at, ''), COALESCE(revoked_at, ''), COALESCE(viewed_at, '') FROM cli_tokens WHERE user_id = ? AND agent_id = ? ORDER BY created_at, id`, userID, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CLIToken
	for rows.Next() {
		var t CLIToken
		if err := rows.Scan(&t.ID, &t.AgentID, &t.Kind, &t.Prefix, &t.CreatedAt, &t.LastUsedAt, &t.RevokedAt, &t.ViewedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListCLITokenHashes returns hashes for the guest. The raw token is not included.
func (s *Store) ListCLITokenHashes(ctx context.Context, userID, agentID string) ([]CLIHash, error) {
	if _, err := s.GetAgent(ctx, userID, agentID); err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT id, token_hash, revoked_at IS NOT NULL FROM cli_tokens WHERE user_id = ? AND agent_id = ? ORDER BY created_at, id`, userID, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CLIHash
	for rows.Next() {
		var t CLIHash
		if err := rows.Scan(&t.ID, &t.Hash, &t.Revoked); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeCLIToken revokes one of the caller's CLI tokens.
func (s *Store) RevokeCLIToken(ctx context.Context, userID, agentID, tokenID string) error {
	if _, err := s.GetAgent(ctx, userID, agentID); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE cli_tokens SET revoked_at = ? WHERE id = ? AND user_id = ? AND agent_id = ? AND revoked_at IS NULL`,
		s.stamp(s.Now()), tokenID, userID, agentID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
		return nil
	}
	var exists int
	err = s.readDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM cli_tokens WHERE id = ? AND user_id = ? AND agent_id = ?`, tokenID, userID, agentID).Scan(&exists)
	if err != nil {
		return err
	}
	if exists == 0 {
		return ErrNotFound
	}
	return nil
}

// JournalDecision is the latest decision the castlet journal stored for one
// request on the agent's current machine. Rows are matched on agent_vm_id, so
// a replaced machine never matches a decision an earlier machine journaled.
// found is false when that request has no decision row yet.
func (s *Store) JournalDecision(ctx context.Context, userID, agentID, requestID string) (string, bool, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return "", false, nil
	}
	key, err := s.agentVMKey(ctx, userID, agentID)
	if err != nil {
		return "", false, err
	}
	var decision string
	err = s.readDB().QueryRowContext(ctx, `SELECT decision FROM journal_entries WHERE agent_vm_id = ? AND user_id = ? AND agent_id = ? AND request_id = ? AND request_id != '' AND kind = 'decision' AND decision != '' ORDER BY seq DESC LIMIT 1`, key, userID, agentID, requestID).Scan(&decision)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return decision, true, nil
}

// JournalDecisionBetween is a decision after minSeq and at or below maxSeq.
// Recovery uses that window for an earlier attempt. A row written by the
// attempt in progress is above the cursor captured before the post.
func (s *Store) JournalDecisionBetween(ctx context.Context, userID, agentID, requestID string, minSeq, maxSeq int) (string, bool, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" || maxSeq < 1 || maxSeq <= minSeq {
		return "", false, nil
	}
	key, err := s.agentVMKey(ctx, userID, agentID)
	if err != nil {
		return "", false, err
	}
	var decision string
	err = s.readDB().QueryRowContext(ctx, `SELECT decision FROM journal_entries WHERE agent_vm_id = ? AND user_id = ? AND agent_id = ? AND request_id = ? AND request_id != '' AND kind = 'decision' AND decision != '' AND seq > ? AND seq <= ? ORDER BY seq DESC LIMIT 1`, key, userID, agentID, requestID, minSeq, maxSeq).Scan(&decision)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return decision, true, nil
}

// JournalDecisionBefore is JournalDecision limited to rows at or below maxSeq.
// Recovery trusts only the journal it had seen before its own first re-post.
func (s *Store) JournalDecisionBefore(ctx context.Context, userID, agentID, requestID string, maxSeq int) (string, bool, error) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" || maxSeq < 1 {
		return "", false, nil
	}
	key, err := s.agentVMKey(ctx, userID, agentID)
	if err != nil {
		return "", false, err
	}
	var decision string
	err = s.readDB().QueryRowContext(ctx, `SELECT decision FROM journal_entries WHERE agent_vm_id = ? AND user_id = ? AND agent_id = ? AND request_id = ? AND request_id != '' AND kind = 'decision' AND decision != '' AND seq <= ? ORDER BY seq DESC LIMIT 1`, key, userID, agentID, requestID, maxSeq).Scan(&decision)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return decision, true, nil
}

// JournalCursor is the last journal sequence stored for the caller's machine.
func (s *Store) JournalCursor(ctx context.Context, userID, agentID string) (int, error) {
	key, err := s.agentVMKey(ctx, userID, agentID)
	if err != nil {
		return 0, err
	}
	var last int
	err = s.readDB().QueryRowContext(ctx, `SELECT last_seq FROM turn_journal_cursor WHERE agent_vm_id = ? AND user_id = ?`, key, userID).Scan(&last)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return last, nil
}

// IngestJournal stores journal rows and the messages they represent.
// A second copy of the same (agent_vm_id, seq) does not add a message.
// last is the highest sequence stored for this machine.
func (s *Store) IngestJournal(ctx context.Context, userID, agentID string, entries []JournalEntry) (int, error) {
	agent, err := s.GetAgent(ctx, userID, agentID)
	if err != nil {
		return 0, err
	}
	for _, e := range entries {
		if err := validEntry(e); err != nil {
			return 0, err
		}
	}
	key, err := s.agentVMKey(ctx, userID, agentID)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	last := 0
	for _, e := range entries {
		if e.Seq > last {
			last = e.Seq
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO journal_entries(agent_vm_id, seq, workspace_id, user_id, agent_id, session_id, caller, kind, body, tool, request_id, decision, incomplete, at, message_id, stream_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(agent_vm_id, seq) DO NOTHING`,
			key, e.Seq, agent.WorkspaceID, userID, agentID, e.SessionID, e.Caller, e.Kind, e.Text, e.Tool, e.RequestID, e.Decision, boolInt(e.Incomplete), entryStamp(s, e.At), e.MessageID, e.StreamID)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		if n == 0 {
			continue
		}
		if err := s.journalMessage(ctx, tx, agent, key, e); err != nil {
			return 0, err
		}
		if err := s.backfillDecisionTool(ctx, tx, agent, key, e); err != nil {
			return 0, err
		}
		if id, ok := cliCaller(e.Caller); ok {
			_, _ = tx.ExecContext(ctx, `UPDATE cli_tokens SET last_used_at = ? WHERE id = ? AND user_id = ? AND agent_id = ?`,
				s.stamp(s.Now()), id, userID, agentID)
		}
	}
	if last > 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO turn_journal_cursor(agent_vm_id, workspace_id, user_id, last_seq, synced_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(agent_vm_id) DO UPDATE SET last_seq = MAX(turn_journal_cursor.last_seq, excluded.last_seq), synced_at = excluded.synced_at
WHERE turn_journal_cursor.user_id = excluded.user_id`,
			key, agent.WorkspaceID, userID, last, s.stamp(s.Now()))
		if err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return s.JournalCursor(ctx, userID, agentID)
}

func (s *Store) journalMessage(ctx context.Context, tx *sql.Tx, agent Agent, vmKey string, e JournalEntry) error {
	if e.Kind == "decision" && strings.TrimSpace(e.Tool) == "" && e.RequestID != "" {
		var tool string
		err := tx.QueryRowContext(ctx, `SELECT tool FROM journal_entries WHERE agent_vm_id = ? AND user_id = ? AND request_id = ? AND request_id != '' AND kind = 'permission' AND tool != '' ORDER BY seq DESC LIMIT 1`, vmKey, agent.UserID, e.RequestID).Scan(&tool)
		if err == nil && tool != "" {
			e.Tool = tool
			if _, err := tx.ExecContext(ctx, `UPDATE journal_entries SET tool = ? WHERE agent_vm_id = ? AND seq = ? AND user_id = ?`, tool, vmKey, e.Seq, agent.UserID); err != nil {
				return err
			}
		} else if err != nil && err != sql.ErrNoRows {
			return err
		}
	}
	body := journalBody(e)
	if strings.TrimSpace(body) == "" {
		return nil
	}
	if len(body) > replyLimit {
		body = body[:replyLimit]
	}
	// Only a CLI token may open a Cast CLI thread. A control-plane turn
	// whose session is the web thread id is already stored there.
	if _, ok := cliCaller(e.Caller); ok {
		session := strings.TrimSpace(e.SessionID)
		if session == "" && e.Kind == "decision" && e.RequestID != "" {
			// castlet journals the decision before the permission, with an
			// empty session. Use the permission's session when it is already
			// stored. Otherwise wait for that permission to place this row.
			var permSession string
			err := tx.QueryRowContext(ctx, `SELECT session_id FROM journal_entries WHERE agent_vm_id = ? AND user_id = ? AND request_id = ? AND request_id != '' AND kind = 'permission' AND session_id != '' ORDER BY seq DESC LIMIT 1`, vmKey, agent.UserID, e.RequestID).Scan(&permSession)
			if err == nil {
				session = permSession
			} else if err != sql.ErrNoRows {
				return err
			}
			if session == "" {
				return nil
			}
		}
		if session == "" {
			session = cliCatchAllSession
		}
		th, err := s.cliThreadTx(ctx, tx, agent, session)
		if err != nil {
			return err
		}
		if err := s.insertJournalMessage(ctx, tx, agent, vmKey, th, e, body, "cli"); err != nil {
			return err
		}
		if e.Kind == "reply" {
			return s.placeOrphanDecisions(ctx, tx, agent, vmKey, e.Caller, e.Seq)
		}
		return nil
	}
	if e.Caller != "control_plane" {
		return nil
	}
	th, ok, err := s.resolveSessionTx(ctx, tx, agent, e.SessionID)
	if err != nil || !ok {
		return err
	}
	if e.Kind == "request" || e.Kind == "reply" {
		attached, err := s.attachJournalMessage(ctx, tx, agent, vmKey, th.ID, e)
		if err != nil || attached {
			return err
		}
		if th.Kind != "cli" {
			return nil
		}
	}
	// A web turn's permission and decision belong to the approvals table.
	// Castlet also journals them on the web thread. Leaving them here would
	// draw a second, read-only card beside the real one.
	if (e.Kind == "permission" || e.Kind == "decision") && th.Kind != "cli" {
		return nil
	}
	return s.insertJournalMessage(ctx, tx, agent, vmKey, th, e, body, "web")
}

// backfillDecisionTool copies a permission's tool onto an earlier decision
// that castlet stored without one, and rewrites that message.
func (s *Store) backfillDecisionTool(ctx context.Context, tx *sql.Tx, agent Agent, vmKey string, e JournalEntry) error {
	if e.Kind != "permission" || strings.TrimSpace(e.Tool) == "" || e.RequestID == "" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT seq, decision FROM journal_entries WHERE agent_vm_id = ? AND user_id = ? AND request_id = ? AND request_id != '' AND kind = 'decision' AND tool = ''`, vmKey, agent.UserID, e.RequestID)
	if err != nil {
		return err
	}
	type prior struct {
		seq      int
		decision string
	}
	var found []prior
	for rows.Next() {
		var row prior
		if err := rows.Scan(&row.seq, &row.decision); err != nil {
			rows.Close()
			return err
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	session := strings.TrimSpace(e.SessionID)
	var th Thread
	if session != "" {
		if _, ok := cliCaller(e.Caller); ok {
			th, err = s.cliThreadTx(ctx, tx, agent, session)
			if err != nil {
				return err
			}
		}
	}
	// The decision was journaled first. Place it after the ask so the thread
	// reads asked, then decided.
	follow := entryStamp(s, e.At)
	if t, err := parseTime(follow); err == nil && !t.IsZero() {
		follow = s.stamp(t.Add(time.Second))
	}
	for _, row := range found {
		body := journalBody(JournalEntry{Kind: "decision", Tool: e.Tool, Decision: row.decision})
		if _, err := tx.ExecContext(ctx, `UPDATE journal_entries SET tool = ? WHERE agent_vm_id = ? AND seq = ? AND user_id = ?`, e.Tool, vmKey, row.seq, agent.UserID); err != nil {
			return err
		}
		var msgID, threadID string
		err := tx.QueryRowContext(ctx, `SELECT m.id, m.thread_id FROM messages m
JOIN threads t ON t.id = m.thread_id AND t.user_id = m.user_id AND t.agent_id = ?
WHERE m.user_id = ? AND m.journal_seq = ? AND m.author_kind = 'system'
AND (m.agent_vm_id = ? OR m.agent_vm_id = '')
ORDER BY CASE WHEN m.agent_vm_id = ? THEN 0 ELSE 1 END, m.rowid LIMIT 1`, agent.ID, agent.UserID, row.seq, vmKey, vmKey).Scan(&msgID, &threadID)
		if err == sql.ErrNoRows {
			if th.ID == "" {
				continue
			}
			placed := JournalEntry{Seq: row.seq, Kind: "decision", Tool: e.Tool, Decision: row.decision, At: follow}
			if err := s.insertJournalMessage(ctx, tx, agent, vmKey, th, placed, body, "cli"); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE messages SET created_at = ? WHERE user_id = ? AND thread_id = ? AND journal_seq = ? AND agent_vm_id = ?`, follow, agent.UserID, th.ID, row.seq, vmKey); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if th.ID != "" && threadID != th.ID {
			if _, err := tx.ExecContext(ctx, `UPDATE messages SET thread_id = ?, body_md = ?, created_at = ? WHERE id = ? AND user_id = ?`, th.ID, body, follow, msgID, agent.UserID); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE messages SET body_md = ?, created_at = ? WHERE id = ? AND user_id = ?`, body, follow, msgID, agent.UserID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) attachJournalMessage(ctx context.Context, tx *sql.Tx, agent Agent, vmKey, threadID string, e JournalEntry) (bool, error) {
	if e.Kind == "request" && e.MessageID != "" {
		res, err := tx.ExecContext(ctx, `UPDATE messages SET journal_seq = ?, agent_vm_id = ? WHERE id = ? AND user_id = ? AND thread_id = ? AND author_kind = 'user' AND journal_seq IS NULL`,
			e.Seq, vmKey, e.MessageID, agent.UserID, threadID)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		return n == 1, err
	}
	if e.Kind == "reply" && e.StreamID != "" {
		res, err := tx.ExecContext(ctx, `UPDATE messages SET journal_seq = ?, agent_vm_id = ? WHERE user_id = ? AND thread_id = ? AND author_kind = 'agent' AND run_id = ? AND journal_seq IS NULL`,
			e.Seq, vmKey, agent.UserID, threadID, e.StreamID)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		return n >= 1, err
	}
	return false, nil
}

func (s *Store) insertJournalMessage(ctx context.Context, tx *sql.Tx, agent Agent, vmKey string, th Thread, e JournalEntry, body, origin string) error {
	author := "system"
	switch e.Kind {
	case "request":
		author = "user"
	case "reply":
		author = "agent"
	}
	id, err := newID()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO messages(id, workspace_id, user_id, thread_id, author_kind, author_id, body_md, origin, journal_seq, agent_vm_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, agent.WorkspaceID, agent.UserID, th.ID, author, agent.ID, body, origin, e.Seq, vmKey, entryStamp(s, e.At))
	if err != nil && !strings.Contains(err.Error(), "UNIQUE") {
		return err
	}
	// placed is per machine journal row. A later machine reuses sequence numbers.
	_, err = tx.ExecContext(ctx, `UPDATE journal_entries SET placed = 1 WHERE agent_vm_id = ? AND seq = ? AND user_id = ?`, vmKey, e.Seq, agent.UserID)
	return err
}

func (s *Store) resolveSessionTx(ctx context.Context, tx *sql.Tx, agent Agent, session string) (Thread, bool, error) {
	if session == "" {
		return Thread{}, false, nil
	}
	t, err := scanThread(tx.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, kind, COALESCE(agent_id, ''), title, cast_session_id, created_at FROM threads WHERE user_id = ? AND agent_id = ? AND kind = 'cli' AND cast_session_id = ? AND cast_session_id != ''`,
		agent.UserID, agent.ID, session))
	if err == nil {
		return t, true, nil
	}
	if err != sql.ErrNoRows {
		return Thread{}, false, err
	}
	t, err = scanThread(tx.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, kind, COALESCE(agent_id, ''), title, cast_session_id, created_at FROM threads WHERE id = ? AND user_id = ? AND agent_id = ?`,
		session, agent.UserID, agent.ID))
	if err == sql.ErrNoRows {
		return Thread{}, false, nil
	}
	if err != nil {
		return Thread{}, false, err
	}
	return t, true, nil
}

func scanThread(row *sql.Row) (Thread, error) {
	var t Thread
	err := row.Scan(&t.ID, &t.WorkspaceID, &t.UserID, &t.Kind, &t.AgentID, &t.Title, &t.CastSessionID, &t.CreatedAt)
	return t, err
}

func (s *Store) cliThreadTx(ctx context.Context, tx *sql.Tx, agent Agent, session string) (Thread, error) {
	t, err := scanThread(tx.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, kind, COALESCE(agent_id, ''), title, cast_session_id, created_at FROM threads WHERE user_id = ? AND agent_id = ? AND kind = 'cli' AND cast_session_id = ? AND cast_session_id != ''`,
		agent.UserID, agent.ID, session))
	if err == nil {
		return t, nil
	}
	if err != sql.ErrNoRows {
		return Thread{}, err
	}
	id, err := newID()
	if err != nil {
		return Thread{}, err
	}
	stamp := s.stamp(s.Now())
	_, err = tx.ExecContext(ctx, `INSERT INTO threads(id, workspace_id, user_id, kind, agent_id, title, cast_session_id, created_at) VALUES (?, ?, ?, 'cli', ?, 'Cast CLI', ?, ?)`,
		id, agent.WorkspaceID, agent.UserID, agent.ID, session, stamp)
	if err != nil {
		if !strings.Contains(err.Error(), "UNIQUE") {
			return Thread{}, err
		}
		return scanThread(tx.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, kind, COALESCE(agent_id, ''), title, cast_session_id, created_at FROM threads WHERE user_id = ? AND agent_id = ? AND kind = 'cli' AND cast_session_id = ? AND cast_session_id != ''`,
			agent.UserID, agent.ID, session))
	}
	t = Thread{ID: id, WorkspaceID: agent.WorkspaceID, UserID: agent.UserID, Kind: "cli", AgentID: agent.ID, Title: "Cast CLI", CastSessionID: session, CreatedAt: stamp}
	return t, nil
}

const (
	// cliCatchAllSession is the Cast CLI thread used when a turn has no session.
	cliCatchAllSession = "cli"
	// orphanDecisionWait is how long a CLI decision with no permission row
	// waits for the turn's reply before it is filed on the catch-all thread.
	orphanDecisionWait = 5 * time.Minute
)

// placeOrphanDecisions files CLI decisions that never got a permission row.
// They land on the catch-all Cast CLI thread once this turn's reply arrives.
func (s *Store) placeOrphanDecisions(ctx context.Context, tx *sql.Tx, agent Agent, vmKey, caller string, beforeSeq int) error {
	if _, ok := cliCaller(caller); !ok || beforeSeq < 1 {
		return nil
	}
	found, err := orphanDecisions(ctx, tx, `SELECT seq, tool, decision, at FROM journal_entries
WHERE agent_vm_id = ? AND user_id = ? AND kind = 'decision' AND caller = ? AND seq < ? AND placed = 0
ORDER BY seq`, vmKey, agent.UserID, caller, beforeSeq)
	if err != nil || len(found) == 0 {
		return err
	}
	th, err := s.cliThreadTx(ctx, tx, agent, cliCatchAllSession)
	if err != nil {
		return err
	}
	for _, row := range found {
		body := journalBody(JournalEntry{Kind: "decision", Tool: row.tool, Decision: row.decision})
		placed := JournalEntry{Seq: row.seq, Kind: "decision", Tool: row.tool, Decision: row.decision, At: row.at}
		if err := s.insertJournalMessage(ctx, tx, agent, vmKey, th, placed, body, "cli"); err != nil {
			return err
		}
	}
	return nil
}

type orphanDecision struct {
	seq      int
	tool     string
	decision string
	at       string
}

func orphanDecisions(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, query string, args ...any) ([]orphanDecision, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []orphanDecision
	for rows.Next() {
		var row orphanDecision
		if err := rows.Scan(&row.seq, &row.tool, &row.decision, &row.at); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// SweepOrphanCLIDecisions files CLI decisions that still have no thread
// five minutes after they were journaled. The sweep is the control plane.
func (s *Store) SweepOrphanCLIDecisions(ctx context.Context) (int, error) {
	cutoff := s.stamp(s.Now().Add(-orphanDecisionWait))
	rows, err := s.readDB().QueryContext(ctx, `SELECT agent_vm_id, workspace_id, user_id, agent_id, seq, tool, decision, at FROM journal_entries
WHERE kind = 'decision' AND caller LIKE 'cli:%' AND at <= ? AND placed = 0
ORDER BY user_id, agent_id, seq`, cutoff)
	if err != nil {
		return 0, err
	}
	type item struct {
		agent Agent
		vmKey string
		row   orphanDecision
	}
	var pending []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.vmKey, &it.agent.WorkspaceID, &it.agent.UserID, &it.agent.ID, &it.row.seq, &it.row.tool, &it.row.decision, &it.row.at); err != nil {
			rows.Close()
			return 0, err
		}
		pending = append(pending, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	if len(pending) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n := 0
	var th Thread
	var thAgent string
	for _, it := range pending {
		var err error
		if thAgent != it.agent.ID {
			th, err = s.cliThreadTx(ctx, tx, it.agent, cliCatchAllSession)
			if err != nil {
				return 0, err
			}
			thAgent = it.agent.ID
		}
		body := journalBody(JournalEntry{Kind: "decision", Tool: it.row.tool, Decision: it.row.decision})
		placed := JournalEntry{Seq: it.row.seq, Kind: "decision", Tool: it.row.tool, Decision: it.row.decision, At: it.row.at}
		if err := s.insertJournalMessage(ctx, tx, it.agent, it.vmKey, th, placed, body, "cli"); err != nil {
			return 0, err
		}
		n++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

func (s *Store) agentVMKey(ctx context.Context, userID, agentID string) (string, error) {
	if _, err := s.GetAgent(ctx, userID, agentID); err != nil {
		return "", err
	}
	vm, err := s.LiveVM(ctx, userID, agentID)
	if err == nil && vm.ID != "" {
		return vm.ID, nil
	}
	if err != nil && err != ErrNotFound {
		return "", err
	}
	return "agent:" + agentID, nil
}

// SweepExpiredDrafts deletes import drafts whose hour has passed.
func (s *Store) SweepExpiredDrafts(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM import_drafts WHERE expires_at <= ?`, s.stamp(s.Now()))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func validEntry(e JournalEntry) error {
	if e.Seq < 1 || len(e.Text) > replyLimit || len(e.SessionID) > 128 || len(e.Caller) > 80 || len(e.MessageID) > 80 || len(e.StreamID) > 80 {
		return ErrInvalid
	}
	switch e.Kind {
	case "request", "reply", "permission", "decision":
	default:
		return ErrInvalid
	}
	if e.Caller != "control_plane" && !strings.HasPrefix(e.Caller, "cli:") {
		return ErrInvalid
	}
	return nil
}

func cliCaller(caller string) (string, bool) {
	id, ok := strings.CutPrefix(caller, "cli:")
	if !ok || id == "" || len(id) > 64 {
		return "", false
	}
	return id, true
}

func journalBody(e JournalEntry) string {
	switch e.Kind {
	case "request", "reply":
		text := e.Text
		if e.Incomplete && strings.TrimSpace(text) != "" && !strings.Contains(text, "This turn did not finish.") {
			text += "\n\nThis turn did not finish."
		}
		if e.Incomplete && strings.TrimSpace(text) == "" {
			return "This turn did not finish."
		}
		return text
	case "permission":
		tool := strings.TrimSpace(e.Tool)
		if tool == "" {
			return "An approval was asked. Answer it in the Cast CLI."
		}
		return "An approval was asked for " + tool + ". Answer it in the Cast CLI."
	case "decision":
		tool := strings.TrimSpace(e.Tool)
		word := "recorded"
		switch e.Decision {
		case "approved":
			word = "approved"
		case "denied":
			word = "denied"
		}
		if tool == "" {
			return "An approval was " + word + "."
		}
		return "An approval for " + tool + " was " + word + "."
	default:
		return ""
	}
}

func entryStamp(s *Store, at string) string {
	if t, err := parseTime(at); err == nil && !t.IsZero() {
		return s.stamp(t)
	}
	return s.stamp(s.Now())
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// CLISlug is the name cast import accepts for this agent.
// A slug saved at the first export stays put. Before that, the result is
// the name that export would save, and it is not stored yet.
func (s *Store) CLISlug(ctx context.Context, userID, agentID string) (string, error) {
	agent, stored, err := s.cliSlugRow(ctx, userID, agentID)
	if err != nil {
		return "", err
	}
	if stored != "" {
		return stored, nil
	}
	return s.candidateSlug(ctx, userID, agent)
}

// AssignCLISlug saves the CLI name on the first export and returns it.
// A later rename or another agent's delete does not change it.
func (s *Store) AssignCLISlug(ctx context.Context, userID, agentID string) (string, error) {
	agent, stored, err := s.cliSlugRow(ctx, userID, agentID)
	if err != nil {
		return "", err
	}
	if stored != "" {
		return stored, nil
	}
	slug, err := s.candidateSlug(ctx, userID, agent)
	if err != nil {
		return "", err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE agents SET cli_slug = ? WHERE id = ? AND user_id = ? AND deleted_at IS NULL AND cli_slug = ''`,
		slug, agentID, userID)
	if err != nil {
		if !strings.Contains(err.Error(), "UNIQUE") {
			return "", err
		}
		slug, err = s.candidateSlug(ctx, userID, agent)
		if err != nil {
			return "", err
		}
		res, err = s.db.ExecContext(ctx, `UPDATE agents SET cli_slug = ? WHERE id = ? AND user_id = ? AND deleted_at IS NULL AND cli_slug = ''`,
			slug, agentID, userID)
		if err != nil {
			return "", err
		}
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if n == 1 {
		return slug, nil
	}
	_, stored, err = s.cliSlugRow(ctx, userID, agentID)
	if err != nil {
		return "", err
	}
	if stored == "" {
		return "", ErrConflict
	}
	return stored, nil
}

func (s *Store) cliSlugRow(ctx context.Context, userID, agentID string) (Agent, string, error) {
	agent, err := s.GetAgent(ctx, userID, agentID)
	if err != nil {
		return Agent{}, "", err
	}
	var stored string
	err = s.readDB().QueryRowContext(ctx, `SELECT cli_slug FROM agents WHERE id = ? AND user_id = ? AND deleted_at IS NULL`, agentID, userID).Scan(&stored)
	if err != nil {
		return Agent{}, "", err
	}
	return agent, stored, nil
}

func (s *Store) candidateSlug(ctx context.Context, userID string, agent Agent) (string, error) {
	rows, err := s.readDB().QueryContext(ctx, `SELECT cli_slug FROM agents WHERE user_id = ? AND deleted_at IS NULL AND id <> ? AND cli_slug <> ''`, userID, agent.ID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	used := map[string]struct{}{}
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			return "", err
		}
		used[slug] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return claimSlug(slugBase(agent.Name), agent.ID, used), nil
}

func claimSlug(base, id string, used map[string]struct{}) string {
	if base == "" {
		base = "agent"
	}
	if _, ok := used[base]; !ok {
		return base
	}
	suffix := id
	if len(suffix) > 6 {
		suffix = suffix[:6]
	}
	candidate := base + "-" + suffix
	if _, ok := used[candidate]; !ok {
		return candidate
	}
	return base + "-" + id
}

func slugBase(name string) string {
	var b strings.Builder
	prevHyphen := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			prevHyphen = false
		case r == '\'' || r == '\u2019':
		default:
			if b.Len() > 0 && !prevHyphen {
				b.WriteByte('-')
				prevHyphen = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 48 {
		out = strings.Trim(out[:48], "-")
	}
	return out
}
