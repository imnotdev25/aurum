// Package queue manages local FIFO prompt queueing, non-interrupting /btw
// side questions, and optional delegation of tasks and crons to Hatchet
// (Cloud or self-hosted).
package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/hatchet"
	"github.com/bhavik/aurum/internal/tasks"
)

const (
	KindPrompt   = "prompt"
	KindBTW      = "btw"
	KindCron     = "cron"
	KindWorkflow = "workflow"

	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Job represents one queued message, /btw side question, or delegated Hatchet run.
type Job struct {
	ID          string         `json:"id"`
	Kind        string         `json:"kind"`
	Backend     string         `json:"backend"` // local | hatchet
	Prompt      string         `json:"prompt,omitempty"`
	Workflow    string         `json:"workflow,omitempty"`
	Payload     map[string]any `json:"payload,omitempty"`
	Status      string         `json:"status"`
	Result      string         `json:"result,omitempty"`
	Error       string         `json:"error,omitempty"`
	RemoteRunID string         `json:"remote_run_id,omitempty"`
	Created     time.Time      `json:"created"`
	Started     time.Time      `json:"started,omitempty"`
	Finished    time.Time      `json:"finished,omitempty"`
}

// Handlers executes queued items locally when processed by the queue worker.
type Handlers struct {
	RunPrompt func(ctx context.Context, prompt string) (string, error)
	RunBTW    func(ctx context.Context, question string) (string, error)
	OnUpdate  func(job Job)
}

// Manager coordinates the local sequential queue, parallel /btw lane, and
// optional Hatchet Cloud / self-hosted delegation.
type Manager struct {
	storePath string
	cfg       config.QueueConfig
	handlers  Handlers

	mu      sync.Mutex
	jobs    []Job
	pending []string
	seq     atomic.Int64
	busy    atomic.Bool
	notify  chan struct{}
	stopCh  chan struct{}
	started bool

	hatchet *hatchet.Client
}

// NewManager initializes a queue Manager backed by storePath and cfg.
func NewManager(storePath string, cfg config.QueueConfig, h Handlers) *Manager {
	m := &Manager{
		storePath: storePath,
		cfg:       cfg,
		handlers:  h,
		notify:    make(chan struct{}, 32),
		stopCh:    make(chan struct{}),
	}
	m.load()
	m.refreshHatchet()
	return m
}

func (m *Manager) refreshHatchet() {
	hc, err := hatchet.NewClient(hatchet.Config{
		Token:       m.cfg.HatchetToken,
		TokenEnv:    m.cfg.HatchetTokenEnv,
		APIURL:      m.cfg.HatchetAPIURL,
		ServerURL:   m.cfg.HatchetServerURL,
		TLSStrategy: m.cfg.HatchetTLSStrategy,
		TenantID:    m.cfg.HatchetTenantID,
	})
	if err == nil {
		m.hatchet = hc
	} else {
		m.hatchet = nil
	}
}

// Start begins the background local FIFO worker loop.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	m.mu.Unlock()
	go m.workerLoop(ctx)
}

// Close halts the queue worker loop.
func (m *Manager) Close() {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return
	}
	m.started = false
	close(m.stopCh)
	m.mu.Unlock()
}

// Backend returns the active queue backend ("local" or "hatchet").
func (m *Manager) Backend() string {
	b := strings.ToLower(strings.TrimSpace(m.cfg.Backend))
	if b == "hatchet" {
		return "hatchet"
	}
	return "local"
}

// SetBackend switches between "local" and "hatchet".
func (m *Manager) SetBackend(backend string) error {
	b := strings.ToLower(strings.TrimSpace(backend))
	if b != "local" && b != "hatchet" {
		return fmt.Errorf("queue backend must be local or hatchet, got %q", backend)
	}
	m.mu.Lock()
	m.cfg.Backend = b
	m.refreshHatchet()
	hc := m.hatchet
	m.mu.Unlock()
	if b == "hatchet" && hc == nil {
		return fmt.Errorf("hatchet backend selected, but HATCHET_CLIENT_TOKEN is not configured")
	}
	return nil
}

// UpdateConfig refreshes queue/Hatchet configuration at runtime.
func (m *Manager) UpdateConfig(cfg config.QueueConfig) {
	m.mu.Lock()
	m.cfg = cfg
	m.refreshHatchet()
	m.mu.Unlock()
}

// HatchetClient returns the configured Hatchet REST client, or nil if unconfigured.
func (m *Manager) HatchetClient() *hatchet.Client {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hatchet
}

// SetBusy marks whether a direct foreground agent turn is running. When cleared,
// any pending queued prompts start draining automatically.
func (m *Manager) SetBusy(busy bool) {
	m.busy.Store(busy)
	if !busy {
		m.poke()
	}
}

// IsBusy reports whether the main agent turn runner is busy.
func (m *Manager) IsBusy() bool {
	return m.busy.Load()
}

// EnqueuePrompt queues a user prompt onto the FIFO queue to run once idle.
func (m *Manager) EnqueuePrompt(prompt string) Job {
	id := m.nextID("q")
	j := Job{
		ID:      id,
		Kind:    KindPrompt,
		Backend: "local",
		Prompt:  strings.TrimSpace(prompt),
		Status:  StatusQueued,
		Created: time.Now(),
	}
	m.mu.Lock()
	m.jobs = append(m.jobs, j)
	m.pending = append(m.pending, id)
	m.saveLocked()
	m.mu.Unlock()
	m.poke()
	return j
}

// RunBTW executes a non-interrupting side question asynchronously in its own
// lane without waiting behind or mutating the active agent run.
func (m *Manager) RunBTW(ctx context.Context, question string) <-chan Job {
	ch := make(chan Job, 1)
	id := m.nextID("btw")
	j := Job{
		ID:      id,
		Kind:    KindBTW,
		Backend: "local",
		Prompt:  strings.TrimSpace(question),
		Status:  StatusRunning,
		Created: time.Now(),
		Started: time.Now(),
	}
	m.mu.Lock()
	m.jobs = append(m.jobs, j)
	m.saveLocked()
	m.mu.Unlock()

	go func() {
		defer close(ch)
		if m.handlers.RunBTW == nil {
			j.Status, j.Error, j.Finished = StatusFailed, "btw handler unavailable", time.Now()
		} else {
			out, err := m.handlers.RunBTW(ctx, question)
			j.Finished = time.Now()
			if err != nil {
				j.Status, j.Error = StatusFailed, err.Error()
			} else {
				j.Status, j.Result = StatusCompleted, out
			}
		}
		m.updateJob(j)
		if m.handlers.OnUpdate != nil {
			m.handlers.OnUpdate(j)
		}
		ch <- j
	}()
	return ch
}

// DelegateHatchet submits a workflow job to Hatchet (Cloud or self-hosted).
func (m *Manager) DelegateHatchet(ctx context.Context, workflow string, input map[string]any, meta map[string]string) (Job, error) {
	hc := m.HatchetClient()
	if hc == nil {
		return Job{}, fmt.Errorf("hatchet is not configured (set HATCHET_CLIENT_TOKEN or [queue] in config.toml)")
	}
	if workflow == "" {
		workflow = m.cfg.HatchetWorkflow
	}
	if workflow == "" {
		workflow = "aurum-task"
	}
	runID, err := hc.TriggerRun(ctx, workflow, input, meta)
	j := Job{
		ID:          m.nextID("h"),
		Kind:        KindWorkflow,
		Backend:     "hatchet",
		Workflow:    workflow,
		Payload:     input,
		RemoteRunID: runID,
		Created:     time.Now(),
		Started:     time.Now(),
	}
	if err != nil {
		j.Status, j.Error, j.Finished = StatusFailed, err.Error(), time.Now()
	} else {
		j.Status = StatusQueued
	}
	m.mu.Lock()
	m.jobs = append(m.jobs, j)
	m.saveLocked()
	m.mu.Unlock()
	return j, err
}

// ScheduleCron registers a cron job either in Hatchet or in local Cron storage.
func (m *Manager) ScheduleCron(ctx context.Context, localCron *tasks.Cron, name, schedule, prompt, cwd string, forceHatchet bool) (string, error) {
	useHatchet := forceHatchet || m.Backend() == "hatchet"
	if useHatchet {
		hc := m.HatchetClient()
		if hc == nil {
			return "", fmt.Errorf("hatchet cron requested, but HATCHET_CLIENT_TOKEN is not configured")
		}
		expr, err := toCronExpr(schedule)
		if err != nil {
			return "", err
		}
		wf := m.cfg.HatchetCronWorkflow
		if wf == "" {
			wf = m.cfg.HatchetWorkflow
		}
		if wf == "" {
			wf = "aurum-cron"
		}
		if name == "" {
			name = fmt.Sprintf("aurum-%d", time.Now().Unix()%100000)
		}
		tr, err := hc.CreateCron(ctx, wf, name, expr, map[string]any{
			"prompt": prompt,
			"cwd":    cwd,
		}, map[string]string{"source": "aurum"})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("hatchet cron %s (%s -> %s, workflow %s, %s)", tr.Metadata.ID, expr, name, wf, hc.Mode()), nil
	}
	if localCron == nil {
		return "", fmt.Errorf("local cron store is nil")
	}
	j, err := localCron.Add(schedule, prompt, cwd)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("local cron %s (%s, next=%s)", j.ID, j.Schedule, j.NextRun.Format("Jan 02 15:04")), nil
}

// PendingCount returns how many prompts are currently queued locally.
func (m *Manager) PendingCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.pending)
}

// Jobs returns recent jobs newest-first (or all if limit <= 0).
func (m *Manager) Jobs(limit int) []Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := slices.Clone(m.jobs)
	slices.Reverse(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// ClearPending cancels all not-yet-started queued prompts and returns count cleared.
func (m *Manager) ClearPending() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.pending)
	for _, id := range m.pending {
		for i := range m.jobs {
			if m.jobs[i].ID == id && m.jobs[i].Status == StatusQueued {
				m.jobs[i].Status = StatusCancelled
				m.jobs[i].Finished = time.Now()
			}
		}
	}
	m.pending = nil
	m.saveLocked()
	return n
}

// StatusLine summarizes backend, Hatchet mode, and pending/running counts.
func (m *Manager) StatusLine() string {
	hc := m.HatchetClient()
	hInfo := "hatchet:unconfigured"
	if hc != nil {
		hInfo = fmt.Sprintf("hatchet:%s (%s)", hc.Mode(), hc.APIURL)
	}
	return fmt.Sprintf("backend=%s · %s · pending=%d", m.Backend(), hInfo, m.PendingCount())
}

func (m *Manager) workerLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stopCh:
			return
		case <-m.notify:
			m.Drain(ctx)
		}
	}
}

// Drain processes queued prompts sequentially while not busy.
func (m *Manager) Drain(ctx context.Context) {
	for {
		if ctx.Err() != nil || m.busy.Load() {
			return
		}
		j, ok := m.popPending()
		if !ok {
			return
		}
		j.Status = StatusRunning
		j.Started = time.Now()
		m.updateJob(j)
		if m.handlers.RunPrompt == nil {
			j.Status, j.Error, j.Finished = StatusFailed, "prompt handler unavailable", time.Now()
		} else {
			out, err := m.handlers.RunPrompt(ctx, j.Prompt)
			j.Finished = time.Now()
			if err != nil {
				j.Status, j.Error = StatusFailed, err.Error()
			} else {
				j.Status, j.Result = StatusCompleted, out
			}
		}
		m.updateJob(j)
		if m.handlers.OnUpdate != nil {
			m.handlers.OnUpdate(j)
		}
	}
}

func (m *Manager) popPending() (Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for len(m.pending) > 0 {
		id := m.pending[0]
		m.pending = m.pending[1:]
		for _, j := range m.jobs {
			if j.ID == id && j.Status == StatusQueued {
				return j, true
			}
		}
	}
	return Job{}, false
}

func (m *Manager) updateJob(j Job) {
	m.mu.Lock()
	for i := range m.jobs {
		if m.jobs[i].ID == j.ID {
			m.jobs[i] = j
			break
		}
	}
	m.saveLocked()
	m.mu.Unlock()
}

func (m *Manager) poke() {
	select {
	case m.notify <- struct{}{}:
	default:
	}
}

func (m *Manager) nextID(prefix string) string {
	return fmt.Sprintf("%s%d_%d", prefix, time.Now().Unix()%100000, m.seq.Add(1))
}

func (m *Manager) load() {
	if m.storePath == "" {
		return
	}
	b, err := os.ReadFile(m.storePath)
	if err != nil {
		return
	}
	var loaded []Job
	if json.Unmarshal(b, &loaded) == nil {
		// Interrupted in-flight jobs from a previous run stay marked failed so they don't wedge.
		for i := range loaded {
			if loaded[i].Status == StatusRunning || loaded[i].Status == StatusQueued {
				loaded[i].Status = StatusCancelled
			}
		}
		m.jobs = loaded
	}
}

func (m *Manager) saveLocked() {
	if m.storePath == "" {
		return
	}
	if len(m.jobs) > 200 {
		m.jobs = m.jobs[len(m.jobs)-200:]
	}
	_ = os.MkdirAll(filepath.Dir(m.storePath), 0o700)
	b, _ := json.MarshalIndent(m.jobs, "", "  ")
	_ = os.WriteFile(m.storePath, b, 0o600)
}

func toCronExpr(s string) (string, error) {
	s = strings.TrimSpace(s)
	macros := map[string]string{
		"@hourly": "0 * * * *", "@daily": "0 0 * * *", "@midnight": "0 0 * * *",
		"@weekly": "0 0 * * 0", "@monthly": "0 0 1 * *", "@yearly": "0 0 1 1 *",
	}
	if m, ok := macros[s]; ok {
		return m, nil
	}
	if d, err := time.ParseDuration(strings.TrimSpace(strings.TrimPrefix(s, "every "))); err == nil {
		mins := int(d / time.Minute)
		if mins < 1 {
			return "", fmt.Errorf("interval must be at least 1m for cron")
		}
		if mins < 60 && 60%mins == 0 {
			return fmt.Sprintf("*/%d * * * *", mins), nil
		}
		hrs := int(d / time.Hour)
		if hrs >= 1 && hrs < 24 && d%time.Hour == 0 {
			return fmt.Sprintf("0 */%d * * *", hrs), nil
		}
		return fmt.Sprintf("*/%d * * * *", mins), nil
	}
	if len(strings.Fields(s)) != 5 {
		return "", fmt.Errorf("want 5 cron fields, \"every 30m\", or @daily; got %q", s)
	}
	return s, nil
}
