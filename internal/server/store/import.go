package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
)

// EmptyDurable reports whether presets and tabs are both empty (used to guard
// one-time legacy SQLite import).
func (s *Store) EmptyDurable() (bool, error) {
	var presets, tabs int
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM presets`).Scan(&presets); err != nil {
		return false, err
	}
	if err := s.db.QueryRow(`SELECT COUNT(1) FROM tabs`).Scan(&tabs); err != nil {
		return false, err
	}
	return presets == 0 && tabs == 0, nil
}

// ImportFromSQLite imports legacy SQLite presets and tabs into the current store
// when the destination is empty. The legacy SQLite file is opened read-only so
// it is never mutated during import.
func (s *Store) ImportFromSQLite(sqlitePath string) (imported bool, err error) {
	empty, err := s.EmptyDurable()
	if err != nil || !empty {
		return false, err
	}
	if _, err := os.Stat(sqlitePath); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	srcDB, err := sql.Open("sqlite", sqliteDSN(sqlitePath, true))
	if err != nil {
		return false, fmt.Errorf("打开旧 sqlite 失败: %w", err)
	}
	defer func() { _ = srcDB.Close() }()
	srcDB.SetMaxOpenConns(1)

	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if s.dialect == dialectPostgres {
		if _, err := tx.Exec(`LOCK TABLE presets, tabs IN EXCLUSIVE MODE`); err != nil {
			return false, err
		}
	}
	var present int
	if err := tx.QueryRow(`SELECT (SELECT COUNT(*) FROM presets) + (SELECT COUNT(*) FROM tabs)`).Scan(&present); err != nil {
		return false, err
	}
	if present != 0 {
		return false, nil
	}

	if hasPresets, err := sqliteTableExists(srcDB, "presets"); err != nil {
		return false, err
	} else if hasPresets {
		hasMachine, err := s.sqliteColumnExists(srcDB, "presets", "machine")
		if err != nil {
			return false, err
		}
		presetQuery := `SELECT id, email, name, command, '' AS machine, sort_order, created_at, updated_at FROM presets`
		if hasMachine {
			presetQuery = `SELECT id, email, name, command, machine, sort_order, created_at, updated_at FROM presets`
		}
		presets, err := srcDB.Query(presetQuery)
		if err != nil {
			return false, err
		}
		defer func() { _ = presets.Close() }()
		for presets.Next() {
			var p Preset
			var created, updated string
			if err := presets.Scan(&p.ID, &p.Email, &p.Name, &p.Command, &p.Machine, &p.SortOrder, &created, &updated); err != nil {
				return false, err
			}
			if _, err := tx.Exec(s.q(
				`INSERT INTO presets (id, email, name, command, machine, sort_order, created_at, updated_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`),
				p.ID, p.Email, p.Name, p.Command, p.Machine, p.SortOrder, created, updated,
			); err != nil {
				return false, err
			}
			if err := s.audit(tx, "system:import", "preset.import", p.ID); err != nil {
				return false, err
			}
		}
		if err := presets.Err(); err != nil {
			return false, err
		}
	}

	if hasDefaults, err := sqliteTableExists(srcDB, "preset_defaults_applied"); err != nil {
		return false, err
	} else if hasDefaults {
		defaults, err := srcDB.Query(`SELECT email, applied_at FROM preset_defaults_applied`)
		if err != nil {
			return false, err
		}
		defer func() { _ = defaults.Close() }()
		for defaults.Next() {
			var email, applied string
			if err := defaults.Scan(&email, &applied); err != nil {
				return false, err
			}
			if _, err := tx.Exec(s.q(
				`INSERT INTO preset_defaults_applied (email, applied_at) VALUES (?, ?)
				 ON CONFLICT (email) DO NOTHING`), email, applied); err != nil {
				return false, err
			}
			if err := s.audit(tx, "system:import", "preset.defaults.import", email); err != nil {
				return false, err
			}
		}
		if err := defaults.Err(); err != nil {
			return false, err
		}
	}

	if hasTabs, err := sqliteTableExists(srcDB, "tabs"); err != nil {
		return false, err
	} else if hasTabs {
		tabs, err := srcDB.Query(`SELECT id, email, machine, title, command, created_at FROM tabs ORDER BY created_at ASC`)
		if err != nil {
			return false, err
		}
		defer func() { _ = tabs.Close() }()
		for tabs.Next() {
			var tab Tab
			var created string
			if err := tabs.Scan(&tab.ID, &tab.Email, &tab.Machine, &tab.Title, &tab.Command, &created); err != nil {
				return false, err
			}
			if _, err := tx.Exec(s.q(`INSERT INTO tabs (id,email,machine,title,command,created_at) VALUES (?,?,?,?,?,?)`),
				tab.ID, tab.Email, tab.Machine, tab.Title, tab.Command, created); err != nil {
				return false, err
			}
			if err := s.audit(tx, "system:import", "tab.import", tab.ID); err != nil {
				return false, err
			}
		}
		if err := tabs.Err(); err != nil {
			return false, err
		}
	}

	return true, tx.Commit()
}

func sqliteTableExists(db *sql.DB, table string) (bool, error) {
	var count int
	if err := db.QueryRow(`SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}
