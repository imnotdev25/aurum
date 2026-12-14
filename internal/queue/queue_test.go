package queue

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/tasks"
)

func TestLocalQueueWaitsWhileBusyAndRunsBTWIsolated(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	var prompts []string
	var btws []string
	donePrompt := make(chan Job, 2)

	m := NewManager(filepath.Join(dir, "queue.json"), config.QueueConfig{Backend: "local"}, Handlers{
		RunPrompt: func(_ context.Context, p string) (string, error) {
			mu.Lock()
			prompts = append(prompts, p)
			mu.Unlock()
			return "done:" + p, nil
		},
		RunBTW: func(_ context.Context, q string) (string, error) {
			mu.Lock()
			btws = append(btws, q)
			mu.Unlock()
			return "answer:" + q, nil
		},
		OnUpdate: func(j Job) {
			if j.Kind == KindPrompt && j.Status == StatusCompleted {
				donePrompt <- j
			}
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.Start(ctx)
	defer m.Close()

	// Mark agent as busy with an active foreground turn.
	m.SetBusy(true)
	j1 := m.EnqueuePrompt("first queued task")
	if j1.Status != StatusQueued || m.PendingCount() != 1 {
		t.Fatalf("expected queued prompt while busy, got %+v pending=%d", j1, m.PendingCount())
	}

	// /btw runs immediately in parallel even while main run is busy.
	btwRes := <-m.RunBTW(ctx, "what port does server listen on?")
	if btwRes.Status != StatusCompleted || btwRes.Result != "answer:what port does server listen on?" {
		t.Fatalf("unexpected /btw job result: %+v", btwRes)
	}
	if m.PendingCount() != 1 {
		t.Fatalf("/btw should not consume queued prompts; pending=%d", m.PendingCount())
	}

	// Clearing busy drains the queued prompt FIFO.
	m.SetBusy(false)
	select {
	case fin := <-donePrompt:
		if fin.Result != "done:first queued task" {
			t.Fatalf("unexpected drained prompt result: %+v", fin)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for queued prompt to drain")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(prompts) != 1 || len(btws) != 1 {
		t.Fatalf("unexpected execution counts: prompts=%v btws=%v", prompts, btws)
	}
}

func TestHatchetCronAndWorkflowDelegation(t *testing.T) {
	const tenant = "707d0855-80ab-4e1f-a156-f1c4546cbf52"
	var cronExprSeen, wfSeen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/crons"):
			var req struct {
				CronExpression string `json:"cronExpression"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			cronExprSeen = req.CronExpression
			_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"id": "hcron-1"}, "cronExpression": req.CronExpression})
		case strings.Contains(r.URL.Path, "/workflow-runs/trigger"):
			var req struct {
				WorkflowName string `json:"workflowName"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			wfSeen = req.WorkflowName
			_ = json.NewEncoder(w).Encode(map[string]any{"run": map[string]any{"metadata": map[string]any{"id": "hrun-9"}, "status": "QUEUED"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tok := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiI3MDdkMDg1NS04MGFiLTRlMWYtYTE1Ni1mMWM0NTQ2Y2JmNTIifQ.sig"
	dir := t.TempDir()
	m := NewManager(filepath.Join(dir, "queue.json"), config.QueueConfig{
		Backend:            "hatchet",
		HatchetToken:       tok,
		HatchetAPIURL:      srv.URL,
		HatchetTLSStrategy: "none",
		HatchetWorkflow:    "aurum-agent",
	}, Handlers{})

	msg, err := m.ScheduleCron(context.Background(), &tasks.Cron{Path: filepath.Join(dir, "cron.json")}, "check", "every 15m", "run tests", dir, false)
	if err != nil || cronExprSeen != "*/15 * * * *" || !strings.Contains(msg, "hcron-1") {
		t.Fatalf("ScheduleCron hatchet: msg=%q expr=%q err=%v", msg, cronExprSeen, err)
	}

	j, err := m.DelegateHatchet(context.Background(), "", map[string]any{"prompt": "audit"}, nil)
	if err != nil || wfSeen != "aurum-agent" || j.RemoteRunID != "hrun-9" {
		t.Fatalf("DelegateHatchet: job=%+v wf=%q err=%v", j, wfSeen, err)
	}
}
