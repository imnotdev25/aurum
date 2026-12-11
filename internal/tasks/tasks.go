// Package tasks runs background work (shell commands and agent turns) with
// logs on disk, and schedules prompts with cron expressions.
package tasks

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Task struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"` // shell | agent | cron
	Title    string    `json:"title"`
	Status   string    `json:"status"` // running | done | failed | killed
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended,omitempty"`
	Log      string    `json:"log"`
	Result   string    `json:"result,omitempty"`
	ExitCode int       `json:"exit_code"`

	cancel context.CancelFunc
}

type Manager struct {
	Dir string
	// Notify receives a task when it finishes. Buffered; drops when full.
	Notify chan Task

	mu    sync.Mutex
	seq   int
	tasks []*Task
}

func NewManager(dir string) *Manager {
	return &Manager{Dir: dir, Notify: make(chan Task, 32)}
}

// Start runs fn in the background with a log file; fn's return value becomes the result.
func (m *Manager) Start(kind, title string, fn func(ctx context.Context, log io.Writer) (string, error)) (*Task, error) {
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.seq++
	id := fmt.Sprintf("t%d", m.seq)
	m.mu.Unlock()
	path := filepath.Join(m.Dir, fmt.Sprintf("%s-%s.log", time.Now().Format("20060102-150405"), id))
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &Task{ID: id, Kind: kind, Title: title, Status: "running", Started: time.Now(), Log: path, cancel: cancel}
	m.mu.Lock()
	m.tasks = append(m.tasks, t)
	m.mu.Unlock()

	go func() {
		defer f.Close()
		res, err := fn(ctx, f)
		m.mu.Lock()
		t.Ended, t.Result = time.Now(), res
		switch {
		case t.Status == "killed":
		case err != nil:
			t.Status = "failed"
			if t.Result == "" {
				t.Result = err.Error()
			}
			if ee, ok := err.(*exec.ExitError); ok {
				t.ExitCode = ee.ExitCode()
			} else {
				t.ExitCode = 1
			}
		default:
			t.Status = "done"
		}
		snap := *t
		m.mu.Unlock()
		select {
		case m.Notify <- snap:
		default:
		}
	}()
	return t, nil
}

// StartShell runs a command built by mk (so callers can sandbox it).
func (m *Manager) StartShell(title string, mk func(ctx context.Context) *exec.Cmd) (*Task, error) {
	return m.Start("shell", title, func(ctx context.Context, log io.Writer) (string, error) {
		cmd := mk(ctx)
		cmd.Stdout, cmd.Stderr = log, log
		return "", cmd.Run()
	})
}

func (m *Manager) List() []Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Task, len(m.tasks))
	for i, t := range m.tasks {
		out[i] = *t
	}
	return out
}

func (m *Manager) Get(id string) (Task, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.tasks {
		if t.ID == id {
			return *t, true
		}
	}
	return Task{}, false
}

func (m *Manager) Kill(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.tasks {
		if t.ID == id {
			if t.Status != "running" {
				return fmt.Errorf("%s is %s", id, t.Status)
			}
			t.Status = "killed"
			t.cancel()
			return nil
		}
	}
	return fmt.Errorf("no task %s", id)
}

func (m *Manager) Running() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, t := range m.tasks {
		if t.Status == "running" {
			n++
		}
	}
	return n
}

// Output returns the last tail bytes of a task's log.
func (m *Manager) Output(id string, tail int) (string, error) {
	t, ok := m.Get(id)
	if !ok {
		return "", fmt.Errorf("no task %s", id)
	}
	b, err := os.ReadFile(t.Log)
	if err != nil {
		return "", err
	}
	if tail <= 0 {
		tail = 8000
	}
	s := string(b)
	if len(s) > tail {
		s = "...\n" + s[len(s)-tail:]
	}
	head := fmt.Sprintf("[%s %s · %s · %s]", t.ID, t.Kind, t.Status, t.Title)
	if t.Status != "running" && t.Result != "" {
		s += "\n[result]\n" + t.Result
	}
	return head + "\n" + strings.TrimRight(s, "\n"), nil
}
