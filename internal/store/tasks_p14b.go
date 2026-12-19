package store

import (
	"encoding/json"
	"fmt"
)

// TaskTrigger represents one Jellyfin TaskTriggerInfo entry persisted for a
// scheduled task. Fields map to the official 10.10.7 TaskTriggerInfo schema:
// DayOfWeek, IntervalTicks, MaxRuntimeTicks, TimeOfDayTicks, Type.
type TaskTrigger struct {
	Type            string `json:"Type"`
	IntervalTicks   *int64 `json:"IntervalTicks,omitempty"`
	TimeOfDayTicks  *int64 `json:"TimeOfDayTicks,omitempty"`
	MaxRuntimeTicks *int64 `json:"MaxRuntimeTicks,omitempty"`
	DayOfWeek       *int   `json:"DayOfWeek,omitempty"`
}

// MigrateTaskTriggersP14b creates the task_triggers table if it does not exist.
// It is idempotent: safe to call on every Store open. The integrator wires this
// into Store.migrate() or calls it directly from tests.
func (s *Store) MigrateTaskTriggersP14b() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS task_triggers (
	task_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	trigger_json TEXT NOT NULL,
	PRIMARY KEY (task_id, seq)
);
CREATE INDEX IF NOT EXISTS idx_task_triggers_task ON task_triggers(task_id);
`)
	if err != nil {
		return fmt.Errorf("create task_triggers table: %w", err)
	}
	return nil
}

// SetTaskTriggersP14b replaces all triggers for a task atomically. The trigger
// list is bounded by the caller (handler enforces <=16 KiB body).
func (s *Store) SetTaskTriggersP14b(taskID string, triggers []TaskTrigger) error {
	if err := s.MigrateTaskTriggersP14b(); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM task_triggers WHERE task_id = ?`, taskID); err != nil {
		return err
	}
	for i, tr := range triggers {
		raw, err := json.Marshal(tr)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO task_triggers (task_id, seq, trigger_json) VALUES (?, ?, ?)`,
			taskID, i, string(raw),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetTaskTriggersP14b returns all persisted triggers for a task in sequence order.
func (s *Store) GetTaskTriggersP14b(taskID string) ([]TaskTrigger, error) {
	if err := s.MigrateTaskTriggersP14b(); err != nil {
		return nil, err
	}
	rows, err := s.reader().Query(
		`SELECT trigger_json FROM task_triggers WHERE task_id = ? ORDER BY seq`, taskID,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]TaskTrigger, 0, 4)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var tr TaskTrigger
		if err := json.Unmarshal([]byte(raw), &tr); err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	return out, rows.Err()
}
