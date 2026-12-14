package tasks

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskBoardCRUDAndPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".aurum", "tasks.json")
	b := NewBoard(path)

	t1, err := b.Create("Add auth tests", "Cover login & token refresh", "high", "general", nil)
	if err != nil || t1.ID != "t1" || t1.Status != TaskPending {
		t.Fatalf("Create t1: %+v err=%v", t1, err)
	}
	t2, err := b.Create("Wire CI workflow", "", "low", "", []string{"t1"})
	if err != nil || t2.ID != "t2" {
		t.Fatalf("Create t2: %+v err=%v", t2, err)
	}

	inProg := TaskInProgress
	note := "working on tests"
	updated, err := b.Update("t1", &inProg, nil, nil, nil, nil, &note)
	if err != nil || updated.Status != TaskInProgress || updated.Notes != note {
		t.Fatalf("Update: %+v err=%v", updated, err)
	}

	// Re-open board from disk to verify persistence.
	b2 := NewBoard(path)
	rendered := b2.Render("")
	if !strings.Contains(rendered, "[~] t1") || !strings.Contains(rendered, "deps:t1") {
		t.Fatalf("unexpected rendered board:\n%s", rendered)
	}

	done := TaskDone
	_, _ = b2.Update("t1", &done, nil, nil, nil, nil, nil)
	if removed := b2.ClearDone(); removed != 1 {
		t.Fatalf("expected 1 cleared task, got %d", removed)
	}
	if len(b2.List("")) != 1 {
		t.Fatalf("expected 1 remaining task, got %d", len(b2.List("")))
	}
}
