package store

import (
	"context"
	"database/sql"
	"strings"
)

// MessageReaction is one emoji reaction attached to a message in a thread.
// UserID is the thread owner. AuthorID is the reacting user or agent.
type MessageReaction struct {
	ID          string
	WorkspaceID string
	UserID      string
	ThreadID    string
	MessageID   string
	AuthorKind  string
	AuthorID    string
	Emoji       string
	CreatedAt   string
}

// AddReaction records one emoji reaction on a message belonging to userID.
// Duplicate reactions by the same author with the same emoji are idempotent.
func (s *Store) AddReaction(ctx context.Context, userID, threadID, messageID, authorKind, authorID, emoji string) (MessageReaction, error) {
	if authorKind != "user" && authorKind != "agent" {
		return MessageReaction{}, ErrInvalid
	}
	authorID = strings.TrimSpace(authorID)
	emoji = strings.TrimSpace(emoji)
	if authorID == "" || emoji == "" || len(emoji) > 32 {
		return MessageReaction{}, ErrInvalid
	}
	msg, err := s.GetMessage(ctx, userID, messageID)
	if err != nil {
		return MessageReaction{}, err
	}
	if threadID != "" && msg.ThreadID != threadID {
		return MessageReaction{}, ErrNotFound
	}
	id, err := newID()
	if err != nil {
		return MessageReaction{}, err
	}
	stamp := s.stamp(s.Now())
	_, err = s.db.ExecContext(ctx, `INSERT INTO message_reactions(id, workspace_id, user_id, thread_id, message_id, author_kind, author_id, emoji, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(message_id, author_kind, author_id, emoji) DO NOTHING`,
		id, msg.WorkspaceID, userID, msg.ThreadID, msg.ID, authorKind, authorID, emoji, stamp)
	if err != nil {
		return MessageReaction{}, err
	}
	var out MessageReaction
	err = s.readDB().QueryRowContext(ctx, `SELECT id, workspace_id, user_id, thread_id, message_id, author_kind, author_id, emoji, created_at
FROM message_reactions
WHERE user_id = ? AND message_id = ? AND author_kind = ? AND author_id = ? AND emoji = ?`,
		userID, msg.ID, authorKind, authorID, emoji).
		Scan(&out.ID, &out.WorkspaceID, &out.UserID, &out.ThreadID, &out.MessageID, &out.AuthorKind, &out.AuthorID, &out.Emoji, &out.CreatedAt)
	if err != nil {
		return MessageReaction{}, scanErr(err)
	}
	return out, nil
}

// ListThreadReactions returns all emoji reactions in one thread owned by userID.
func (s *Store) ListThreadReactions(ctx context.Context, userID, threadID string) ([]MessageReaction, error) {
	if _, err := s.GetThread(ctx, userID, threadID); err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT id, workspace_id, user_id, thread_id, message_id, author_kind, author_id, emoji, created_at
FROM message_reactions
WHERE user_id = ? AND thread_id = ?
ORDER BY created_at, rowid`, userID, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanReactions(rows)
}

// ListMessageReactions returns all emoji reactions on one message owned by userID.
func (s *Store) ListMessageReactions(ctx context.Context, userID, messageID string) ([]MessageReaction, error) {
	if _, err := s.GetMessage(ctx, userID, messageID); err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT id, workspace_id, user_id, thread_id, message_id, author_kind, author_id, emoji, created_at
FROM message_reactions
WHERE user_id = ? AND message_id = ?
ORDER BY created_at, rowid`, userID, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanReactions(rows)
}

// MarkMessageOrigin updates the origin field of one message owned by userID.
func (s *Store) MarkMessageOrigin(ctx context.Context, userID, messageID, origin string) error {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return ErrInvalid
	}
	res, err := s.db.ExecContext(ctx, `UPDATE messages SET origin = ? WHERE id = ? AND user_id = ?`, origin, messageID, userID)
	if err != nil {
		return err
	}
	return rowsAffected(res)
}

func scanReactions(rows *sql.Rows) ([]MessageReaction, error) {
	var out []MessageReaction
	for rows.Next() {
		var r MessageReaction
		if err := rows.Scan(&r.ID, &r.WorkspaceID, &r.UserID, &r.ThreadID, &r.MessageID, &r.AuthorKind, &r.AuthorID, &r.Emoji, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
