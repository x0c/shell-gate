package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Preset 是用户可配置的「新开 Tab 默认程序」。
type Preset struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Command   string    `json:"command"`
	Machine   string    `json:"machine"` // 绑定的上游机器名；空 = 跟随当前选择
	SortOrder int       `json:"sortOrder"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// DefaultPreset is an operator-configured launcher seeded once per account.
type DefaultPreset struct {
	Name    string `json:"name"`
	Command string `json:"command"`
}

var ErrInvalidPreset = errors.New("name and command are required")

// EnsureDefaults 只在该邮箱首次进入预置列表时写入默认项。
func (s *Store) EnsureDefaults(email string) error {
	email = normalizeEmail(email)
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC().Format(sqlTimeFormat)
	res, err := tx.Exec(s.q(`INSERT INTO preset_defaults_applied (email, applied_at) VALUES (?, ?) ON CONFLICT (email) DO NOTHING`), email, now)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return tx.Commit()
	}
	if err := s.audit(tx, email, "preset.defaults", email); err != nil {
		return err
	}
	for i, d := range s.Defaults {
		id := "preset_" + randID()
		if _, err := tx.Exec(s.q(`INSERT INTO presets (id, email, name, command, sort_order, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`), id, email, d.Name, d.Command, i, now, now); err != nil {
			return err
		}
		if err := s.audit(tx, email, "preset.create", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// List 列出某邮箱的预置，按排序。
func (s *Store) List(email string) (out []Preset, err error) {
	email = normalizeEmail(email)
	if err := s.EnsureDefaults(email); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(s.q(
		`SELECT id, email, name, command, machine, sort_order, created_at, updated_at
		 FROM presets WHERE email = ? ORDER BY sort_order ASC, name ASC`),
		email,
	)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("关闭预置查询结果: %w", closeErr))
		}
	}()
	out = make([]Preset, 0)
	for rows.Next() {
		var p Preset
		var created, updated string
		if err := rows.Scan(&p.ID, &p.Email, &p.Name, &p.Command, &p.Machine, &p.SortOrder, &created, &updated); err != nil {
			return nil, err
		}
		p.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		p.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
		out = append(out, p)
	}
	return out, rows.Err()
}

// Get 按 id 取预置，且必须属于该邮箱。
func (s *Store) Get(email, id string) (*Preset, error) {
	email = normalizeEmail(email)
	var p Preset
	var created, updated string
	err := s.db.QueryRow(s.q(
		`SELECT id, email, name, command, machine, sort_order, created_at, updated_at
		 FROM presets WHERE id = ? AND email = ?`),
		id, email,
	).Scan(&p.ID, &p.Email, &p.Name, &p.Command, &p.Machine, &p.SortOrder, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	p.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return &p, nil
}

// Create 新建预置。
func (s *Store) Create(email, name, command, machine string, sortOrder int) (*Preset, error) {
	email = normalizeEmail(email)
	name = strings.TrimSpace(name)
	command = strings.TrimSpace(command)
	machine = strings.TrimSpace(machine)
	if name == "" || command == "" {
		return nil, ErrInvalidPreset
	}
	now := time.Now().UTC()
	ts := now.Format(sqlTimeFormat)
	p := &Preset{
		ID:        "preset_" + randID(),
		Email:     email,
		Name:      name,
		Command:   command,
		Machine:   machine,
		SortOrder: sortOrder,
		CreatedAt: now,
		UpdatedAt: now,
	}
	_, err := s.mutate(email, "preset.create", p.ID,
		`INSERT INTO presets (id, email, name, command, machine, sort_order, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Email, p.Name, p.Command, p.Machine, p.SortOrder, ts, ts,
	)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// Update 更新预置。
func (s *Store) Update(email, id, name, command, machine string, sortOrder int) (*Preset, error) {
	email = normalizeEmail(email)
	name = strings.TrimSpace(name)
	command = strings.TrimSpace(command)
	machine = strings.TrimSpace(machine)
	if name == "" || command == "" {
		return nil, ErrInvalidPreset
	}
	now := time.Now().UTC().Format(sqlTimeFormat)
	n, err := s.mutate(email, "preset.update", id,
		`UPDATE presets SET name = ?, command = ?, machine = ?, sort_order = ?, updated_at = ?
		 WHERE id = ? AND email = ?`,
		name, command, machine, sortOrder, now, id, email,
	)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	return s.Get(email, id)
}

// Delete 删除预置。
func (s *Store) Delete(email, id string) (bool, error) {
	email = normalizeEmail(email)
	n, err := s.mutate(email, "preset.delete", id, `DELETE FROM presets WHERE id = ? AND email = ?`, id, email)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
