package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

const (
	MaxKnowledgeTitleBytes = 160
	MaxKnowledgeSlugBytes  = 80
	MaxKnowledgeTagsBytes  = 200
	MaxKnowledgeBodyBytes  = 64 << 10
	MaxKnowledgePerSpace   = 200
)

// ErrKnowledgeForbidden reports that a workspace member tried to modify or
// delete a shared workspace knowledge note created by someone else.
var ErrKnowledgeForbidden = errors.New("knowledge forbidden")

// ErrKnowledgeLimit reports that the workspace already reached its note cap.
var ErrKnowledgeLimit = errors.New("knowledge limit reached")

// MessageMemoryHit is one cross-thread FTS5 match from an agent's history.
type MessageMemoryHit struct {
	MessageID   string
	ThreadID    string
	ThreadKind  string
	ThreadTitle string
	AuthorKind  string
	Origin      string
	Snippet     string
	CreatedAt   string
}

// WorkspaceKnowledge is one shared markdown knowledge note scoped to a workspace.
type WorkspaceKnowledge struct {
	ID          string
	WorkspaceID string
	UserID      string
	AuthorName  string
	Slug        string
	Title       string
	BodyMD      string
	Tags        string
	Revision    int
	CreatedAt   string
	UpdatedAt   string
}

// WorkspaceKnowledgeHit is one ranked FTS5 match across workspace knowledge.
type WorkspaceKnowledgeHit struct {
	Note    WorkspaceKnowledge
	Snippet string
}

var knowledgeSlugRe = regexp.MustCompile(`[^a-z0-9-]+`)

// NormalizeKnowledgeSlug turns an arbitrary slug or title into a URL-safe
// lowercase slug using ASCII letters, digits, and hyphens.
func NormalizeKnowledgeSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	s = knowledgeSlugRe.ReplaceAllString(s, "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	s = strings.Trim(s, "-")
	if len(s) > MaxKnowledgeSlugBytes {
		s = strings.Trim(s[:MaxKnowledgeSlugBytes], "-")
	}
	return s
}

// fts5Query converts a free-text search query into a safe FTS5 MATCH string.
// Each word token is quoted and combined with implicit AND so punctuation or
// operator words cannot trigger FTS5 syntax errors.
func fts5Query(raw string) string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() == 0 {
			return
		}
		tok := cur.String()
		cur.Reset()
		if len(tok) > 64 {
			tok = tok[:64]
		}
		tokens = append(tokens, `"`+strings.ReplaceAll(tok, `"`, `""`)+`"`)
	}
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
		}
		if len(tokens) >= 12 {
			break
		}
	}
	flush()
	return strings.Join(tokens, " ")
}

func (s *Store) migrateV52() error {
	var done int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 52`).Scan(&done); err != nil {
		return err
	}
	stmts := []string{
		`CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
		  body_md,
		  content='messages',
		  content_rowid='rowid',
		  tokenize='porter unicode61'
		)`,
		`CREATE TRIGGER IF NOT EXISTS messages_fts_ai AFTER INSERT ON messages BEGIN
		  INSERT INTO messages_fts(rowid, body_md) VALUES (new.rowid, new.body_md);
		END`,
		`CREATE TRIGGER IF NOT EXISTS messages_fts_ad AFTER DELETE ON messages BEGIN
		  INSERT INTO messages_fts(messages_fts, rowid, body_md) VALUES ('delete', old.rowid, old.body_md);
		END`,
		`CREATE TRIGGER IF NOT EXISTS messages_fts_au AFTER UPDATE OF body_md ON messages BEGIN
		  INSERT INTO messages_fts(messages_fts, rowid, body_md) VALUES ('delete', old.rowid, old.body_md);
		  INSERT INTO messages_fts(rowid, body_md) VALUES (new.rowid, new.body_md);
		END`,
		`CREATE TABLE IF NOT EXISTS workspace_knowledge (
		  id TEXT PRIMARY KEY,
		  workspace_id TEXT NOT NULL,
		  user_id TEXT NOT NULL,
		  slug TEXT NOT NULL,
		  title TEXT NOT NULL,
		  body_md TEXT NOT NULL DEFAULT '',
		  tags TEXT NOT NULL DEFAULT '',
		  revision INTEGER NOT NULL DEFAULT 1,
		  created_at TEXT NOT NULL,
		  updated_at TEXT NOT NULL,
		  deleted_at TEXT
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_workspace_knowledge_ws_slug
		  ON workspace_knowledge (workspace_id, slug)
		  WHERE deleted_at IS NULL`,
		`CREATE INDEX IF NOT EXISTS idx_workspace_knowledge_ws_updated
		  ON workspace_knowledge (workspace_id, updated_at DESC)
		  WHERE deleted_at IS NULL`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS workspace_knowledge_fts USING fts5(
		  title,
		  tags,
		  body_md,
		  content='workspace_knowledge',
		  content_rowid='rowid',
		  tokenize='porter unicode61'
		)`,
		`CREATE TRIGGER IF NOT EXISTS workspace_knowledge_fts_ai AFTER INSERT ON workspace_knowledge BEGIN
		  INSERT INTO workspace_knowledge_fts(rowid, title, tags, body_md) VALUES (new.rowid, new.title, new.tags, new.body_md);
		END`,
		`CREATE TRIGGER IF NOT EXISTS workspace_knowledge_fts_ad AFTER DELETE ON workspace_knowledge BEGIN
		  INSERT INTO workspace_knowledge_fts(workspace_knowledge_fts, rowid, title, tags, body_md) VALUES ('delete', old.rowid, old.title, old.tags, old.body_md);
		END`,
		`CREATE TRIGGER IF NOT EXISTS workspace_knowledge_fts_au AFTER UPDATE OF title, tags, body_md ON workspace_knowledge BEGIN
		  INSERT INTO workspace_knowledge_fts(workspace_knowledge_fts, rowid, title, tags, body_md) VALUES ('delete', old.rowid, old.title, old.tags, old.body_md);
		  INSERT INTO workspace_knowledge_fts(rowid, title, tags, body_md) VALUES (new.rowid, new.title, new.tags, new.body_md);
		END`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	if done == 0 {
		if _, err := s.db.Exec(`INSERT INTO messages_fts(messages_fts) VALUES('rebuild')`); err != nil {
			return err
		}
		if _, err := s.db.Exec(`INSERT INTO workspace_knowledge_fts(workspace_knowledge_fts) VALUES('rebuild')`); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (52) ON CONFLICT(version) DO NOTHING`)
	return err
}

// SearchAgentMessages runs an FTS5 full-text search across all threads owned
// by userID for agentID. Results are strictly scoped to userID and agentID.
func (s *Store) SearchAgentMessages(ctx context.Context, userID, agentID, query string, limit int) ([]MessageMemoryHit, error) {
	match := fts5Query(query)
	if match == "" || strings.TrimSpace(userID) == "" || strings.TrimSpace(agentID) == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 12
	}
	if limit > 50 {
		limit = 50
	}
	rows, err := s.readDB().QueryContext(ctx, `
		SELECT m.id, m.thread_id, t.kind, t.title, m.author_kind, m.origin,
		       snippet(messages_fts, 0, '', '', ' ... ', 24),
		       m.created_at
		FROM messages_fts
		JOIN messages m ON m.rowid = messages_fts.rowid
		JOIN threads t ON t.id = m.thread_id AND t.user_id = m.user_id
		WHERE messages_fts MATCH ?
		  AND m.user_id = ?
		  AND t.agent_id = ?
		  AND m.author_kind IN ('user', 'agent')
		  AND m.origin NOT IN ('look', 'waiting', 'created', 'setup')
		ORDER BY bm25(messages_fts), m.created_at DESC
		LIMIT ?`,
		match, userID, agentID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []MessageMemoryHit
	for rows.Next() {
		var h MessageMemoryHit
		if err := rows.Scan(&h.MessageID, &h.ThreadID, &h.ThreadKind, &h.ThreadTitle, &h.AuthorKind, &h.Origin, &h.Snippet, &h.CreatedAt); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func (s *Store) activeWorkspaceUser(ctx context.Context, userID string) (User, error) {
	u, err := s.GetUser(ctx, userID)
	if err != nil {
		return User{}, err
	}
	if u.Disabled || u.WorkspaceID == "" {
		return User{}, ErrNotFound
	}
	return u, nil
}

// CountWorkspaceKnowledge returns the number of active shared knowledge notes
// visible to userID's workspace without fetching note bodies.
func (s *Store) CountWorkspaceKnowledge(ctx context.Context, userID string) (int, error) {
	u, err := s.activeWorkspaceUser(ctx, userID)
	if err != nil {
		return 0, err
	}
	var n int
	if err := s.readDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_knowledge WHERE workspace_id = ? AND deleted_at IS NULL`, u.WorkspaceID).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// ListWorkspaceKnowledge lists active shared knowledge notes visible to userID's workspace.
func (s *Store) ListWorkspaceKnowledge(ctx context.Context, userID string) ([]WorkspaceKnowledge, error) {
	u, err := s.activeWorkspaceUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `
		SELECT k.id, k.workspace_id, k.user_id, COALESCE(a.display_name, ''), k.slug, k.title,
		       k.body_md, k.tags, k.revision, k.created_at, k.updated_at
		FROM workspace_knowledge k
		LEFT JOIN users a ON a.id = k.user_id
		WHERE k.workspace_id = ? AND k.deleted_at IS NULL
		ORDER BY k.updated_at DESC, k.title ASC`,
		u.WorkspaceID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WorkspaceKnowledge
	for rows.Next() {
		var k WorkspaceKnowledge
		if err := rows.Scan(&k.ID, &k.WorkspaceID, &k.UserID, &k.AuthorName, &k.Slug, &k.Title, &k.BodyMD, &k.Tags, &k.Revision, &k.CreatedAt, &k.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// GetWorkspaceKnowledge reads one active shared workspace knowledge note by ID or slug.
func (s *Store) GetWorkspaceKnowledge(ctx context.Context, userID, idOrSlug string) (WorkspaceKnowledge, error) {
	u, err := s.activeWorkspaceUser(ctx, userID)
	if err != nil {
		return WorkspaceKnowledge{}, err
	}
	key := strings.TrimSpace(idOrSlug)
	if key == "" {
		return WorkspaceKnowledge{}, ErrNotFound
	}
	norm := NormalizeKnowledgeSlug(key)
	var k WorkspaceKnowledge
	err = s.readDB().QueryRowContext(ctx, `
		SELECT k.id, k.workspace_id, k.user_id, COALESCE(a.display_name, ''), k.slug, k.title,
		       k.body_md, k.tags, k.revision, k.created_at, k.updated_at
		FROM workspace_knowledge k
		LEFT JOIN users a ON a.id = k.user_id
		WHERE k.workspace_id = ? AND k.deleted_at IS NULL
		  AND (k.id = ? OR k.slug = ? OR k.slug = ?)
		LIMIT 1`,
		u.WorkspaceID, key, key, norm,
	).Scan(&k.ID, &k.WorkspaceID, &k.UserID, &k.AuthorName, &k.Slug, &k.Title, &k.BodyMD, &k.Tags, &k.Revision, &k.CreatedAt, &k.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceKnowledge{}, ErrNotFound
	}
	return k, err
}

// SearchWorkspaceKnowledge runs an FTS5 search over active shared knowledge notes
// belonging to userID's workspace.
func (s *Store) SearchWorkspaceKnowledge(ctx context.Context, userID, query string, limit int) ([]WorkspaceKnowledgeHit, error) {
	u, err := s.activeWorkspaceUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	match := fts5Query(query)
	if match == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}
	rows, err := s.readDB().QueryContext(ctx, `
		SELECT k.id, k.workspace_id, k.user_id, COALESCE(a.display_name, ''), k.slug, k.title,
		       k.body_md, k.tags, k.revision, k.created_at, k.updated_at,
		       snippet(workspace_knowledge_fts, 2, '', '', ' ... ', 24)
		FROM workspace_knowledge_fts
		JOIN workspace_knowledge k ON k.rowid = workspace_knowledge_fts.rowid
		LEFT JOIN users a ON a.id = k.user_id
		WHERE workspace_knowledge_fts MATCH ?
		  AND k.workspace_id = ?
		  AND k.deleted_at IS NULL
		ORDER BY bm25(workspace_knowledge_fts, 4.0, 2.0, 1.0), k.updated_at DESC
		LIMIT ?`,
		match, u.WorkspaceID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []WorkspaceKnowledgeHit
	for rows.Next() {
		var h WorkspaceKnowledgeHit
		if err := rows.Scan(
			&h.Note.ID, &h.Note.WorkspaceID, &h.Note.UserID, &h.Note.AuthorName,
			&h.Note.Slug, &h.Note.Title, &h.Note.BodyMD, &h.Note.Tags,
			&h.Note.Revision, &h.Note.CreatedAt, &h.Note.UpdatedAt, &h.Snippet,
		); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// SaveWorkspaceKnowledge creates or updates a shared workspace knowledge note.
// Any active member of the workspace may create a note; editing an existing
// note requires either workspace owner role or being the note's creator.
func (s *Store) SaveWorkspaceKnowledge(ctx context.Context, userID, id, rawSlug, title, bodyMD, tags string) (WorkspaceKnowledge, error) {
	u, err := s.activeWorkspaceUser(ctx, userID)
	if err != nil {
		return WorkspaceKnowledge{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" || len(title) > MaxKnowledgeTitleBytes {
		return WorkspaceKnowledge{}, ErrInvalid
	}
	if len(bodyMD) > MaxKnowledgeBodyBytes {
		return WorkspaceKnowledge{}, ErrInvalid
	}
	tags = normalizeKnowledgeTags(tags)
	if len(tags) > MaxKnowledgeTagsBytes {
		return WorkspaceKnowledge{}, ErrInvalid
	}
	slug := NormalizeKnowledgeSlug(rawSlug)
	if slug == "" {
		slug = NormalizeKnowledgeSlug(title)
	}
	if slug == "" {
		return WorkspaceKnowledge{}, ErrInvalid
	}
	now := s.stamp(s.Now())
	id = strings.TrimSpace(id)
	if id != "" {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return WorkspaceKnowledge{}, err
		}
		defer tx.Rollback()
		var ownerID string
		var rev int
		err = tx.QueryRowContext(ctx, `
			SELECT user_id, revision
			FROM workspace_knowledge
			WHERE id = ? AND workspace_id = ? AND deleted_at IS NULL`,
			id, u.WorkspaceID,
		).Scan(&ownerID, &rev)
		if errors.Is(err, sql.ErrNoRows) {
			return WorkspaceKnowledge{}, ErrNotFound
		}
		if err != nil {
			return WorkspaceKnowledge{}, err
		}
		if u.Role != "owner" && ownerID != u.ID {
			return WorkspaceKnowledge{}, ErrKnowledgeForbidden
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE workspace_knowledge
			SET slug = ?, title = ?, body_md = ?, tags = ?, revision = revision + 1, updated_at = ?
			WHERE id = ? AND workspace_id = ? AND deleted_at IS NULL`,
			slug, title, bodyMD, tags, now, id, u.WorkspaceID,
		)
		if err != nil {
			if isUniqueErr(err) {
				return WorkspaceKnowledge{}, ErrConflict
			}
			return WorkspaceKnowledge{}, err
		}
		if err := tx.Commit(); err != nil {
			return WorkspaceKnowledge{}, err
		}
		return s.GetWorkspaceKnowledge(ctx, u.ID, id)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkspaceKnowledge{}, err
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_knowledge WHERE workspace_id = ? AND deleted_at IS NULL`, u.WorkspaceID).Scan(&count); err != nil {
		return WorkspaceKnowledge{}, err
	}
	if count >= MaxKnowledgePerSpace {
		return WorkspaceKnowledge{}, ErrKnowledgeLimit
	}
	newID, err := newID()
	if err != nil {
		return WorkspaceKnowledge{}, err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO workspace_knowledge (id, workspace_id, user_id, slug, title, body_md, tags, revision, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`,
		newID, u.WorkspaceID, u.ID, slug, title, bodyMD, tags, now, now,
	)
	if err != nil {
		if isUniqueErr(err) {
			return WorkspaceKnowledge{}, ErrConflict
		}
		return WorkspaceKnowledge{}, err
	}
	if err := tx.Commit(); err != nil {
		return WorkspaceKnowledge{}, err
	}
	return s.GetWorkspaceKnowledge(ctx, u.ID, newID)
}

// DeleteWorkspaceKnowledge soft-deletes a shared knowledge note and removes
// its entry from the FTS5 index so deleted notes do not pollute search ranking.
// Only the creator or a workspace owner may delete it.
func (s *Store) DeleteWorkspaceKnowledge(ctx context.Context, userID, id string) error {
	u, err := s.activeWorkspaceUser(ctx, userID)
	if err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var rowID int64
	var ownerID, title, tags, bodyMD string
	err = tx.QueryRowContext(ctx, `
		SELECT rowid, user_id, title, tags, body_md
		FROM workspace_knowledge
		WHERE id = ? AND workspace_id = ? AND deleted_at IS NULL`,
		id, u.WorkspaceID,
	).Scan(&rowID, &ownerID, &title, &tags, &bodyMD)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if u.Role != "owner" && ownerID != u.ID {
		return ErrKnowledgeForbidden
	}
	now := s.stamp(s.Now())
	res, err := tx.ExecContext(ctx, `
		UPDATE workspace_knowledge
		SET deleted_at = ?, updated_at = ?
		WHERE id = ? AND workspace_id = ? AND deleted_at IS NULL`,
		now, now, id, u.WorkspaceID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO workspace_knowledge_fts(workspace_knowledge_fts, rowid, title, tags, body_md) VALUES ('delete', ?, ?, ?, ?)`,
		rowID, title, tags, bodyMD); err != nil {
		return err
	}
	return tx.Commit()
}

func normalizeKnowledgeTags(raw string) string {
	parts := strings.Split(raw, ",")
	seen := map[string]struct{}{}
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		key := strings.ToLower(p)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, p)
	}
	return strings.Join(out, ", ")
}

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint failed") || strings.Contains(msg, "constraint failed: unique")
}

// FormatKnowledgeList renders a compact markdown index for agent tool replies.
func FormatKnowledgeList(notes []WorkspaceKnowledge) string {
	if len(notes) == 0 {
		return "No shared workspace knowledge notes yet."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Shared workspace knowledge (%d notes):\n", len(notes))
	for _, n := range notes {
		fmt.Fprintf(&b, "- %s (%s)", n.Title, n.Slug)
		if n.Tags != "" {
			fmt.Fprintf(&b, " [%s]", n.Tags)
		}
		fmt.Fprintf(&b, " updated %s\n", n.UpdatedAt)
	}
	return strings.TrimSpace(b.String())
}
