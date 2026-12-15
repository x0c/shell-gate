package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"hash/fnv"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

type dialect int

const (
	dialectSQLite dialect = iota
	dialectPostgres
)

// Fixed precision preserves chronological order when compared or sorted as SQL text.
const sqlTimeFormat = "2006-01-02T15:04:05.000000000Z"

type Store struct {
	db       *sql.DB
	dialect  dialect
	Defaults []DefaultPreset
	wakeMu   sync.Mutex // SQLite / unit tests: in-process wake serialization
}

// Open selects PostgreSQL by DSN scheme, or local SQLite by file path.
func Open(dsnOrPath string) (*Store, error) {
	if isPostgresDSN(dsnOrPath) {
		return openPostgres(dsnOrPath)
	}
	return openSQLite(dsnOrPath)
}

func isPostgresDSN(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(lower, "postgres://") ||
		strings.HasPrefix(lower, "postgresql://") ||
		strings.HasPrefix(lower, "pgx://")
}

func openPostgres(dsn string) (*Store, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("could not open PostgreSQL; check connection settings")
	}
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(time.Hour)
	s := &Store{db: db, dialect: dialectPostgres}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("could not connect to PostgreSQL; check connection settings and network")
	}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func sqliteDSN(path string, readOnly bool) string {
	if path == ":memory:" {
		return path
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	if readOnly {
		q.Set("mode", "ro")
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "foreign_keys(1)")
	}
	return (&url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(path),
		RawQuery: q.Encode(),
	}).String()
}

func openSQLite(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}
	// SQLite derives journal permissions from the database file. Restrict it
	// before enabling WAL, including when an older database already exists.
	if path != ":memory:" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err := errors.Join(f.Chmod(0o600), f.Close()); err != nil {
			return nil, err
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if err := os.Chmod(path+suffix, 0o600); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
	}
	db, err := sql.Open("sqlite", sqliteDSN(path, false))
	if err != nil {
		return nil, fmt.Errorf("打开 sqlite 失败: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if path != ":memory:" {
		if err := os.Chmod(path, 0o600); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	s := &Store{db: db, dialect: dialectSQLite}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the underlying database pool.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Ping checks database reachability for health probes.
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("存储未初始化")
	}
	return s.db.PingContext(ctx)
}

// DialectPostgres reports whether the store is backed by PostgreSQL.
func (s *Store) DialectPostgres() bool {
	return s != nil && s.dialect == dialectPostgres
}

// q rewrites positional '?' placeholders to PostgreSQL '$N' placeholders,
// skipping single-quoted SQL string literals.
func (s *Store) q(query string) string {
	if s.dialect != dialectPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 8)
	n := 0
	inSingleQuote := false
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if ch == '\'' {
			inSingleQuote = !inSingleQuote
			b.WriteByte(ch)
			continue
		}
		if !inSingleQuote && ch == '?' {
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// WithWakeLock serializes wake attempts per machine across gateway instances
// using a PostgreSQL session advisory lock (or an in-process mutex on SQLite).
func (s *Store) WithWakeLock(ctx context.Context, machine string, fn func() error) error {
	if s == nil {
		return fn()
	}
	if s.dialect != dialectPostgres {
		s.wakeMu.Lock()
		defer s.wakeMu.Unlock()
		return fn()
	}
	key := wakeLockKey(machine)
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("取连接做唤醒锁失败: %w", err)
	}
	discardConn := func() {
		// Force database/sql to discard the connection rather than returning
		// a session that may still hold a PostgreSQL advisory lock to the pool.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
		// If ctx was canceled right as Postgres granted the lock, discard the
		// connection so the pool never reuses a locked session.
		discardConn()
		return fmt.Errorf("获取唤醒锁失败: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, unlockErr := conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock($1)`, key); unlockErr != nil {
			discardConn()
		}
	}()
	return fn()
}

func wakeLockKey(machine string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("shell-gate-wake:" + machine))
	return int64(h.Sum64() & 0x7fffffffffffffff)
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func randID() string { return rand.Text() }
