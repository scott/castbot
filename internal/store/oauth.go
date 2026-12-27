package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/scott/castbot/internal/connect"
)

// migrateV40 stores the authorization state until the callback.
// The verifier is not a token. Expired rows are removed on take.
func (s *Store) migrateV40() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS oauth_states (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  connection TEXT NOT NULL,
  verifier TEXT NOT NULL DEFAULT '',
  expires_at TEXT NOT NULL,
  created_at TEXT NOT NULL
)`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_oauth_states_user ON oauth_states(user_id, created_at)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO schema_migrations(version) VALUES (40) ON CONFLICT(version) DO NOTHING`)
	return err
}

// CreateOAuthState stores 32 random bytes as base64 raw url.
// workspace_id is copied from the user. expiry is the caller's deadline.
func (s *Store) CreateOAuthState(ctx context.Context, userID, connection, verifier string, expiry time.Time) (string, error) {
	if _, ok := connect.Lookup(connection); !ok || expiry.IsZero() {
		return "", ErrInvalid
	}
	if len(verifier) > 128 || strings.ContainsAny(verifier, "\r\n\x00") {
		return "", ErrInvalid
	}
	user, err := s.GetUser(ctx, userID)
	if err != nil {
		return "", err
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	id := base64.RawURLEncoding.EncodeToString(buf)
	stamp := s.stamp(s.Now())
	_, err = s.db.ExecContext(ctx, `INSERT INTO oauth_states(id, workspace_id, user_id, connection, verifier, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, user.WorkspaceID, userID, connection, verifier, s.stamp(expiry.UTC()), stamp)
	if err != nil {
		return "", err
	}
	return id, nil
}

// TakeOAuthState returns the connection and verifier when the row belongs
// to this user and is unexpired, then deletes it. Another user, a second
// take, or an expired row returns ErrNotFound. An expired row for another
// user is left in place. Expired rows for this user are deleted.
func (s *Store) TakeOAuthState(ctx context.Context, userID, state string) (connection, verifier string, err error) {
	state = strings.TrimSpace(state)
	if userID == "" || state == "" {
		return "", "", ErrNotFound
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	now := s.stamp(s.Now())
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_states WHERE user_id = ? AND expires_at <= ?`, userID, now); err != nil {
		return "", "", err
	}
	err = tx.QueryRowContext(ctx, `DELETE FROM oauth_states WHERE id = ? AND user_id = ? RETURNING connection, verifier`, state, userID).Scan(&connection, &verifier)
	if errors.Is(err, sql.ErrNoRows) {
		if cerr := tx.Commit(); cerr != nil {
			return "", "", cerr
		}
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return connection, verifier, nil
}

// ResolvePendingSecretRequests marks every pending card for this user and
// connection as saved. The audit shape matches a single card save.
// The returned agent ids are the ones the caller should notify.
func (s *Store) ResolvePendingSecretRequests(ctx context.Context, userID, connection string) ([]string, error) {
	if _, ok := connect.Lookup(connection); !ok {
		return nil, ErrInvalid
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT id, agent_id FROM secret_requests WHERE user_id = ? AND connection = ? AND status = 'pending' ORDER BY created_at, id`, userID, connection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type pending struct{ id, agent string }
	var list []pending
	for rows.Next() {
		var row pending
		if err := rows.Scan(&row.id, &row.agent); err != nil {
			return nil, err
		}
		list = append(list, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var agents []string
	seen := map[string]bool{}
	for _, row := range list {
		if _, err := s.finishSecret(ctx, userID, row.id, "saved"); err != nil {
			return nil, err
		}
		if !seen[row.agent] {
			seen[row.agent] = true
			agents = append(agents, row.agent)
		}
	}
	return agents, nil
}
