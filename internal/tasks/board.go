package tasks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	TaskPending    = "pending"
	TaskInProgress = "in_progress"
	TaskBlocked    = "blocked"
	TaskDone       = "done"
	TaskCancelled  = "cancelled"
)

var validTaskStatuses = []string{TaskPending, TaskInProgress, TaskBlocked, TaskDone, TaskCancelled}

// BoardTask is a persistent project-level work item tracked in .aurum/tasks.json.
type BoardTask struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description,omitempty"`
	Status      string    `json:"status"`
	Priority    string    `json:"priority,omitempty"` // low | medium | high
	DependsOn   []string  `json:"depends_on,omitempty"`
	Assignee    string    `json:"assignee,omitempty"`
	Notes       string    `json:"notes,omitempty"`
	Created     time.Time `json:"created"`
	Updated     time.Time `json:"updated"`
}

// Board manages persistent project tasks on disk.
type Board struct {
	Path string
	mu   sync.Mutex
}

// NewBoard returns a task Board stored at path (default .aurum/tasks.json).
func NewBoard(path string) *Board {
	return &Board{Path: path}
}

func (b *Board) loadLocked() []BoardTask {
	if b == nil || b.Path == "" {
		return nil
	}
	raw, err := os.ReadFile(b.Path)
	if err != nil {
		return nil
	}
	var ts []BoardTask
	_ = json.Unmarshal(raw, &ts)
	return ts
}

func (b *Board) saveLocked(ts []BoardTask) error {
	if b == nil || b.Path == "" {
		return fmt.Errorf("task board path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(b.Path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(ts, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(b.Path, data, 0o644)
}

func nextTaskID(ts []BoardTask) string {
	maxN := 0
	for _, t := range ts {
		if num, ok := strings.CutPrefix(t.ID, "t"); ok {
			if n, err := strconv.Atoi(num); err == nil && n > maxN {
				maxN = n
			}
		}
	}
	return fmt.Sprintf("t%d", maxN+1)
}

// Create adds a new task to the board.
func (b *Board) Create(title, desc, priority, assignee string, dependsOn []string) (BoardTask, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return BoardTask{}, fmt.Errorf("task title is required")
	}
	prio := normalizePriority(priority)
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	ts := b.loadLocked()
	t := BoardTask{
		ID:          nextTaskID(ts),
		Title:       title,
		Description: strings.TrimSpace(desc),
		Status:      TaskPending,
		Priority:    prio,
		DependsOn:   dependsOn,
		Assignee:    strings.TrimSpace(assignee),
		Created:     now,
		Updated:     now,
	}
	ts = append(ts, t)
	return t, b.saveLocked(ts)
}

// List returns tasks, optionally filtered by status.
func (b *Board) List(statusFilter string) []BoardTask {
	b.mu.Lock()
	defer b.mu.Unlock()
	all := b.loadLocked()
	if statusFilter == "" || statusFilter == "all" {
		return all
	}
	var out []BoardTask
	for _, t := range all {
		if t.Status == statusFilter {
			out = append(out, t)
		}
	}
	return out
}

// Get retrieves a task by ID.
func (b *Board) Get(id string) (BoardTask, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, t := range b.loadLocked() {
		if t.ID == id {
			return t, true
		}
	}
	return BoardTask{}, false
}

// Update modifies fields on an existing task.
func (b *Board) Update(id string, status, title, desc, priority, assignee, notes *string) (BoardTask, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ts := b.loadLocked()
	for i := range ts {
		if ts[i].ID != id {
			continue
		}
		if status != nil {
			s := strings.ToLower(strings.TrimSpace(*status))
			if !slices.Contains(validTaskStatuses, s) {
				return BoardTask{}, fmt.Errorf("invalid status %q (want: %s)", s, strings.Join(validTaskStatuses, ", "))
			}
			ts[i].Status = s
		}
		if title != nil && strings.TrimSpace(*title) != "" {
			ts[i].Title = strings.TrimSpace(*title)
		}
		if desc != nil {
			ts[i].Description = strings.TrimSpace(*desc)
		}
		if priority != nil && *priority != "" {
			ts[i].Priority = normalizePriority(*priority)
		}
		if assignee != nil {
			ts[i].Assignee = strings.TrimSpace(*assignee)
		}
		if notes != nil {
			ts[i].Notes = strings.TrimSpace(*notes)
		}
		ts[i].Updated = time.Now()
		return ts[i], b.saveLocked(ts)
	}
	return BoardTask{}, fmt.Errorf("task %q not found", id)
}

// Delete removes a task by ID.
func (b *Board) Delete(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	ts := b.loadLocked()
	for i := range ts {
		if ts[i].ID == id {
			return b.saveLocked(append(ts[:i], ts[i+1:]...))
		}
	}
	return fmt.Errorf("task %q not found", id)
}

// ClearDone removes completed and cancelled tasks and returns count removed.
func (b *Board) ClearDone() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	ts := b.loadLocked()
	var keep []BoardTask
	removed := 0
	for _, t := range ts {
		if t.Status == TaskDone || t.Status == TaskCancelled {
			removed++
			continue
		}
		keep = append(keep, t)
	}
	_ = b.saveLocked(keep)
	return removed
}

// Counts returns open/active/blocked/done totals.
func (b *Board) Counts() (pending, inProg, blocked, done int) {
	for _, t := range b.List("") {
		switch t.Status {
		case TaskPending:
			pending++
		case TaskInProgress:
			inProg++
		case TaskBlocked:
			blocked++
		case TaskDone:
			done++
		}
	}
	return
}

// Render formats the task board cleanly for agent prompts or terminal display.
func (b *Board) Render(statusFilter string) string {
	ts := b.List(statusFilter)
	if len(ts) == 0 {
		return "(no tasks)"
	}
	var out strings.Builder
	for _, t := range ts {
		mark := "[ ]"
		switch t.Status {
		case TaskInProgress:
			mark = "[~]"
		case TaskBlocked:
			mark = "[!]"
		case TaskDone:
			mark = "[x]"
		case TaskCancelled:
			mark = "[-]"
		}
		meta := t.Priority
		if t.Assignee != "" {
			meta += " @" + t.Assignee
		}
		if len(t.DependsOn) > 0 {
			meta += " deps:" + strings.Join(t.DependsOn, ",")
		}
		fmt.Fprintf(&out, "%s %-4s (%s) %s\n", mark, t.ID, meta, t.Title)
		if t.Notes != "" {
			fmt.Fprintf(&out, "       note: %s\n", t.Notes)
		}
	}
	return strings.TrimSpace(out.String())
}

func normalizePriority(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "high", "p0", "p1":
		return "high"
	case "low", "p3":
		return "low"
	default:
		return "medium"
	}
}
