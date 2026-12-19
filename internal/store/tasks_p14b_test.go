package store

import (
	"testing"
)

func openTaskStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestTaskTriggersMigrationIdempotent(t *testing.T) {
	st := openTaskStore(t)
	// First call creates the table.
	if err := st.MigrateTaskTriggersP14b(); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	// Second call must be a no-op.
	if err := st.MigrateTaskTriggersP14b(); err != nil {
		t.Fatalf("second migration (idempotent): %v", err)
	}
}

func TestTaskTriggersSetGetRoundTrip(t *testing.T) {
	st := openTaskStore(t)
	taskID := DeterministicID("task:library-scan")

	triggers := []TaskTrigger{
		{Type: "IntervalTrigger", IntervalTicks: int64Ptr(1800000000)},
		{Type: "DailyTrigger", TimeOfDayTicks: int64Ptr(43200000000), MaxRuntimeTicks: int64Ptr(3600000000)},
	}
	if err := st.SetTaskTriggersP14b(taskID, triggers); err != nil {
		t.Fatalf("set triggers: %v", err)
	}

	got, err := st.GetTaskTriggersP14b(taskID)
	if err != nil {
		t.Fatalf("get triggers: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 triggers, got %d", len(got))
	}
	if got[0].Type != "IntervalTrigger" || got[0].IntervalTicks == nil || *got[0].IntervalTicks != 1800000000 {
		t.Fatalf("trigger 0 mismatch: %+v", got[0])
	}
	if got[1].Type != "DailyTrigger" || got[1].TimeOfDayTicks == nil || *got[1].TimeOfDayTicks != 43200000000 {
		t.Fatalf("trigger 1 mismatch: %+v", got[1])
	}
	if got[1].MaxRuntimeTicks == nil || *got[1].MaxRuntimeTicks != 3600000000 {
		t.Fatalf("trigger 1 max runtime mismatch: %+v", got[1])
	}
}

func TestTaskTriggersReplace(t *testing.T) {
	st := openTaskStore(t)
	taskID := DeterministicID("task:library-scan")

	// Set initial triggers.
	initial := []TaskTrigger{{Type: "IntervalTrigger", IntervalTicks: int64Ptr(1000)}}
	if err := st.SetTaskTriggersP14b(taskID, initial); err != nil {
		t.Fatalf("set initial: %v", err)
	}

	// Replace with new triggers.
	replacement := []TaskTrigger{{Type: "DailyTrigger", TimeOfDayTicks: int64Ptr(2000)}}
	if err := st.SetTaskTriggersP14b(taskID, replacement); err != nil {
		t.Fatalf("replace: %v", err)
	}

	got, err := st.GetTaskTriggersP14b(taskID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(got) != 1 || got[0].Type != "DailyTrigger" {
		t.Fatalf("expected 1 DailyTrigger, got %+v", got)
	}
}

func TestTaskTriggersClear(t *testing.T) {
	st := openTaskStore(t)
	taskID := DeterministicID("task:library-scan")

	triggers := []TaskTrigger{{Type: "IntervalTrigger", IntervalTicks: int64Ptr(1000)}}
	if err := st.SetTaskTriggersP14b(taskID, triggers); err != nil {
		t.Fatalf("set: %v", err)
	}

	// Clear by setting empty slice.
	if err := st.SetTaskTriggersP14b(taskID, []TaskTrigger{}); err != nil {
		t.Fatalf("clear: %v", err)
	}

	got, err := st.GetTaskTriggersP14b(taskID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 triggers after clear, got %d", len(got))
	}
}

func TestTaskTriggersUnknownTask(t *testing.T) {
	st := openTaskStore(t)
	got, err := st.GetTaskTriggersP14b("nonexistent-task-id")
	if err != nil {
		t.Fatalf("get unknown task: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 triggers for unknown task, got %d", len(got))
	}
}

func int64Ptr(v int64) *int64 { return &v }
