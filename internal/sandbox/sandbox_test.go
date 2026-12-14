package sandbox

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNilPolicyRunsDirectly(t *testing.T) {
	var p *Policy
	out, err := p.Cmd(context.Background(), t.TempDir(), "echo hi").Output()
	if err != nil || strings.TrimSpace(string(out)) != "hi" || p.Active() {
		t.Fatalf("%q %v", out, err)
	}
}

func TestWorkspaceSandboxBlocksOutsideWrites(t *testing.T) {
	if Backend() == "" {
		t.Skip("no sandbox backend on this machine")
	}
	ws, outside := t.TempDir(), t.TempDir()
	// Only allow the workspace: drop temp dirs from the policy by using an
	// outside dir under $HOME, which the default policy does not allow.
	home, _ := os.UserHomeDir()
	outside = filepath.Join(home, ".aurum-sandbox-test")
	os.MkdirAll(outside, 0o755)
	defer os.RemoveAll(outside)

	p := &Policy{Mode: Workspace, Network: true}
	if err := p.Cmd(context.Background(), ws, "echo ok > inside.txt").Run(); err != nil {
		t.Fatalf("write inside workspace should work: %v", err)
	}
	if err := p.Cmd(context.Background(), ws, "echo bad > "+filepath.Join(outside, "x.txt")).Run(); err == nil {
		t.Fatal("write outside workspace should be denied")
	}
	// Read-only allows temp dirs, so use a workspace outside them.
	ro := &Policy{Mode: ReadOnly, Network: true}
	if err := ro.Cmd(context.Background(), outside, "echo bad > inside2.txt").Run(); err == nil {
		t.Fatal("read-only mode should deny workspace writes")
	}
}

func TestSandboxMasksAurumSecrets(t *testing.T) {
	ah := t.TempDir()
	cfg := filepath.Join(ah, "config.toml")
	if err := os.WriteFile(cfg, []byte("secret=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AURUM_HOME", ah)
	p := &Policy{Mode: Workspace}
	if sb := p.seatbelt(t.TempDir()); !strings.Contains(sb, "config.toml") || !strings.Contains(sb, "deny file-read-data") {
		t.Fatalf("expected seatbelt to mask config.toml: %s", sb)
	}
	if args := strings.Join(p.bwrapArgs(t.TempDir()), " "); !strings.Contains(args, "config.toml") {
		t.Fatalf("expected bwrapArgs to mask config.toml: %s", args)
	}
}

func TestRemoteSandboxProvidersDaytonaE2BNebius(t *testing.T) {
	mux := http.NewServeMux()
	deleted := false
	mux.HandleFunc("/sandbox", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"id": "sb-1"})
	})
	mux.HandleFunc("/sandbox/sb-1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			deleted = true
		}
		w.WriteHeader(200)
	})
	mux.HandleFunc("/toolbox/sb-1/toolbox/process/execute", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"exitCode": 0, "result": "daytona-ok"})
	})
	mux.HandleFunc("/sandboxes", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"sandboxID": "e2b-1", "id": "neb-1"})
	})
	mux.HandleFunc("/sandboxes/e2b-1/commands", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"exitCode": 0, "stdout": "e2b-ok"})
	})
	mux.HandleFunc("/sandboxes/neb-1/exec", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"exit_code": 0, "stdout": "nebius-ok"})
	})
	mux.HandleFunc("/sandboxes/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, tc := range []struct {
		prov, want string
	}{
		{"daytona", "daytona-ok"},
		{"e2b", "e2b-ok"},
		{"nebius", "nebius-ok"},
	} {
		p := &Policy{
			Mode: Workspace,
			Remote: &RemoteConfig{
				Provider: tc.prov,
				BaseURL:  srv.URL,
				APIKey:   "test-key",
				Client:   srv.Client(),
			},
		}
		out, err := p.Run(context.Background(), t.TempDir(), "echo hi")
		if err != nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%s: out=%q err=%v", tc.prov, out, err)
		}
	}
	if !deleted {
		t.Fatal("expected daytona ephemeral sandbox to be deleted")
	}
}

func TestBrickieSandboxProvider(t *testing.T) {
	const tenant = "707d0855-80ab-4e1f-a156-f1c4546cbf52"
	var sawCreate, sawCmd, sawDestroy bool
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stable/tenants/"+tenant+"/workflow-runs/trigger", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			WorkflowName string         `json:"workflowName"`
			Input        map[string]any `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.WorkflowName != brickieWorkflow {
			t.Fatalf("unexpected workflow: %s", body.WorkflowName)
		}
		runID := "run-other"
		switch body.Input["fn"] {
		case "$create":
			sawCreate = true
			runID = "run-create"
		case "$command":
			sawCmd = true
			runID = "run-cmd"
		case "$destroy":
			sawDestroy = true
			runID = "run-destroy"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"run": map[string]any{"metadata": map[string]any{"id": runID}, "status": "QUEUED"}})
	})
	mux.HandleFunc("/api/v1/stable/workflow-runs/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/stable/workflow-runs/")
		var out map[string]any
		switch id {
		case "run-create":
			out = map[string]any{"sandboxId": "sb-brick-1", "output": map[string]any{"created": true}}
		case "run-cmd":
			out = map[string]any{
				"sandboxId":  "sb-brick-1",
				"snapshotId": "sb-brick-1/run-cmd",
				"output":     map[string]any{"stdout": "brickie-ok\n", "stderr": "", "exitCode": 0},
			}
		default:
			out = map[string]any{"sandboxId": "sb-brick-1", "output": map[string]any{}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"run":   map[string]any{"metadata": map[string]any{"id": id}, "status": "COMPLETED"},
			"tasks": []map[string]any{{"status": "COMPLETED", "output": out}},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Dummy JWT carrying tenant sub + self-hosted server_url.
	tok := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiI3MDdkMDg1NS04MGFiLTRlMWYtYTE1Ni1mMWM0NTQ2Y2JmNTIifQ.sig"
	p := &Policy{
		Mode: Workspace,
		Remote: &RemoteConfig{
			Provider: "brickie",
			BaseURL:  srv.URL,
			APIKey:   tok,
			Image:    "alpine:3",
			Client:   srv.Client(),
		},
	}
	out, err := p.Run(context.Background(), t.TempDir(), "echo hi")
	if err != nil || strings.TrimSpace(out) != "brickie-ok" {
		t.Fatalf("brickie: out=%q err=%v", out, err)
	}
	if !sawCreate || !sawCmd || !sawDestroy {
		t.Fatalf("missing brickie lifecycle calls: create=%v cmd=%v destroy=%v", sawCreate, sawCmd, sawDestroy)
	}
}
