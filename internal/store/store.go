// Package store is the only layer that reads or writes SQLite.
// Every method that touches owned rows takes the caller's user id and adds it to the query.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/scott/castbot/internal/auth"
	_ "modernc.org/sqlite"
)

const (
	timeLayout   = time.RFC3339
	lockFailures = 5
	lockWindow   = 15 * time.Minute
)

var (
	ErrNotFound  = errors.New("not found")
	ErrConflict  = errors.New("conflict")
	ErrProtected = errors.New("protected")
	ErrInvalid   = errors.New("invalid")
	// ErrQuota is the per-user machine cap. It is not a billing product.
	ErrQuota = errors.New("agent limit reached")
	// ErrCLICap is the active Cast CLI token cap for one agent.
	ErrCLICap = errors.New("cli token cap")
	// ErrCLIRate is the short window on minting Cast CLI tokens.
	ErrCLIRate = errors.New("cli token rate")
	// ErrRejected is a handoff the control plane refuses.
	// It is not a missing row. Callers map it to 409.
	ErrRejected = errors.New("rejected")
	// ErrPageCap is the page count for one agent or one workspace.
	ErrPageCap = errors.New("page limit reached")
	// ErrRevision is an update that named a stale page revision.
	ErrRevision = errors.New("page revision")
)

const (
	cliActiveCap  = 10
	cliMintMax    = 5
	cliMintWindow = time.Minute
)

// Store scopes every owned-row query by the caller's user id.
type Store struct {
	db                *sql.DB
	ro                *sql.DB
	openedAt          time.Time
	clockMu           sync.RWMutex
	now               func() time.Time
	stepFail          string
	cleanupWriteFault bool
	argon             auth.Params
	dummy             string

	// restartWanted is the first moment a bundle or secret reload had to wait,
	// keyed by user and agent. It is process memory, so a restart of this
	// process starts the wait again. Cleared once the reload is no longer wanted.
	restartMu     sync.Mutex
	restartWanted map[string]time.Time

	// replaceDone releases work that waited on a machine replacement.
	// Routines register it. Other slices can chain it.
	replaceMu   sync.Mutex
	replaceDone func(userID, agentID string)

	boxMu sync.RWMutex
	box   *[32]byte
}

// Options tunes a store. Zero values use the production defaults.
// SecretsKey is the 32-byte vault key. An empty key leaves the vault
// locked until SetSecretsKey. Production passes the key here so a
// migration can encrypt existing rows. Tests may set it after Open.
type Options struct {
	Now        func() time.Time
	Argon      auth.Params
	SecretsKey []byte
}

// sqliteFileURI builds a safe SQLite file: URI by escaping URI-significant
// characters (% ? #) in path so a filename cannot inject SQLite URI pragmas.
func sqliteFileURI(path, query string) (string, error) {
	if path == "" || strings.ContainsAny(path, "\x00\r\n") {
		return "", ErrInvalid
	}
	escaped := strings.NewReplacer(
		"%", "%25",
		"?", "%3F",
		"#", "%23",
	).Replace(path)
	if query == "" {
		return "file:" + escaped, nil
	}
	return "file:" + escaped + "?" + query, nil
}

// Open opens a SQLite database in WAL mode and runs migrations.
func Open(path string, opt Options) (*Store, error) {
	dsn, err := sqliteFileURI(path, "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-64000)&_pragma=mmap_size(268435456)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		db.Close()
		return nil, err
	}
	if !strings.EqualFold(mode, "wal") {
		db.Close()
		return nil, fmt.Errorf("journal mode %q, want wal", mode)
	}
	argon := opt.Argon
	if argon.Memory == 0 {
		argon = auth.DefaultParams
	}
	dummy, err := auth.Hash("castbot-dummy-password", argon)
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, openedAt: time.Now(), now: opt.Now, argon: argon, dummy: dummy}
	if len(opt.SecretsKey) > 0 {
		if err := s.SetSecretsKey(opt.SecretsKey); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	_, _ = db.Exec(`PRAGMA analysis_limit=400`)
	_, _ = db.Exec(`PRAGMA optimize(0x10002)`)
	roDSN, err := sqliteFileURI(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-32000)&_pragma=mmap_size(268435456)")
	if err != nil {
		db.Close()
		return nil, err
	}
	ro, err := sql.Open("sqlite", roDSN)
	if err != nil {
		db.Close()
		return nil, err
	}
	readers := runtime.NumCPU()
	if readers < 4 {
		readers = 4
	}
	if readers > 8 {
		readers = 8
	}
	ro.SetMaxOpenConns(readers)
	ro.SetMaxIdleConns(readers)
	s.ro = ro
	return s, nil
}

// readDB returns the concurrent read-only pool when available.
func (s *Store) readDB() *sql.DB {
	if s.ro != nil {
		return s.ro
	}
	return s.db
}

// Close closes the database.
func (s *Store) Close() error {
	if !s.openedAt.IsZero() && time.Since(s.openedAt) >= time.Minute {
		_, _ = s.db.Exec(`PRAGMA analysis_limit=400`)
		_, _ = s.db.Exec(`PRAGMA optimize`)
	}
	var roErr error
	if s.ro != nil {
		roErr = s.ro.Close()
	}
	err := s.db.Close()
	if err != nil {
		return err
	}
	return roErr
}

// Now returns the store clock.
func (s *Store) Now() time.Time {
	s.clockMu.RLock()
	fn := s.now
	s.clockMu.RUnlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

// SetNow replaces the clock. Tests use it.
// The expiry loop reads the clock from another goroutine.
func (s *Store) SetNow(fn func() time.Time) {
	s.clockMu.Lock()
	s.now = fn
	s.clockMu.Unlock()
}

// FailStepUpdate makes SetReplacementStep fail for one step name. Tests use it.
func (s *Store) FailStepUpdate(step string) {
	s.clockMu.Lock()
	s.stepFail = strings.TrimSpace(step)
	s.clockMu.Unlock()
}

func (s *Store) stepUpdateBlocked(step string) bool {
	s.clockMu.RLock()
	defer s.clockMu.RUnlock()
	return s.stepFail != "" && s.stepFail == step
}

// FailCleanupWrite makes RecordCleanupStopped fail before its commit. Tests use it.
func (s *Store) FailCleanupWrite(on bool) {
	s.clockMu.Lock()
	s.cleanupWriteFault = on
	s.clockMu.Unlock()
}

func (s *Store) cleanupWriteBlocked() bool {
	s.clockMu.RLock()
	defer s.clockMu.RUnlock()
	return s.cleanupWriteFault
}

// Argon returns the password hashing parameters this store was opened with.
func (s *Store) Argon() auth.Params { return s.argon }

// JournalMode returns the SQLite journal mode.
func (s *Store) JournalMode(ctx context.Context) (string, error) {
	var mode string
	err := s.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode)
	return mode, err
}

func (s *Store) stamp(t time.Time) string { return t.UTC().Format(timeLayout) }

func parseTime(v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	return time.Parse(timeLayout, v)
}

func newID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func scanErr(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
