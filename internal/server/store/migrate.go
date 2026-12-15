package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

func (s *Store) migrate() error {
	if err := s.migrateAudit(); err != nil {
		return err
	}
	if err := s.migrateTOTP(); err != nil {
		return err
	}
	if err := s.migratePasskeys(); err != nil {
		return err
	}
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS presets (
  id TEXT PRIMARY KEY,
  email TEXT NOT NULL,
  name TEXT NOT NULL,
  command TEXT NOT NULL,
  machine TEXT NOT NULL DEFAULT '',
  sort_order INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
)`)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_presets_email ON presets(email, sort_order, name)`); err != nil {
		return err
	}
	_, err = s.db.Exec(`
CREATE TABLE IF NOT EXISTS preset_defaults_applied (
  email TEXT PRIMARY KEY,
  applied_at TEXT NOT NULL
)`)
	if err != nil {
		return err
	}
	if err := s.migrateTabs(); err != nil {
		return err
	}
	if s.dialect == dialectSQLite {
		hasMachine, err := s.sqliteColumnExists(s.db, "presets", "machine")
		if err != nil {
			return err
		}
		if !hasMachine {
			if _, err := s.db.Exec(`ALTER TABLE presets ADD COLUMN machine TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	} else {
		if _, err := s.db.Exec(`ALTER TABLE presets ADD COLUMN IF NOT EXISTS machine TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	return s.markExistingDefaults()
}

func (s *Store) sqliteColumnExists(db *sql.DB, table, column string) (exists bool, err error) {
	rows, err := db.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return false, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("关闭表结构查询: %w", closeErr))
		}
	}()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull int
		var dflt any
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

func (s *Store) markExistingDefaults() error {
	rows, err := s.db.Query(`SELECT DISTINCT email FROM presets WHERE email NOT IN (SELECT email FROM preset_defaults_applied)`)
	if err != nil {
		return err
	}
	var emails []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			_ = rows.Close()
			return err
		}
		emails = append(emails, email)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	now := time.Now().UTC().Format(sqlTimeFormat)
	for _, email := range emails {
		if _, err := s.mutate("system:migration", "preset.defaults.migrate", email, `INSERT INTO preset_defaults_applied (email,applied_at) VALUES (?,?) ON CONFLICT (email) DO NOTHING`, email, now); err != nil {
			return err
		}
	}
	return nil
}
