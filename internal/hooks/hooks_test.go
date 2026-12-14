package hooks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bhavik/aurum/internal/config"
)

func TestProtectedPathsAndPreToolHook(t *testing.T) {
	dir := t.TempDir()
	r := New(config.HooksConfig{
		ProtectedPaths: []string{".env", ".env.*", "secrets/*"},
		PreTool: []config.HookRule{
			{Match: "bash:rm -rf", Command: "echo dangerous rm blocked >&2; exit 2"},
		},
	}, dir)

	res := r.Run(context.Background(), EventPreTool, Info{
		Tool:  "edit_file",
		Input: json.RawMessage(`{"path":".env.local","old_string":"A","new_string":"B"}`),
	})
	if !res.Blocked || !strings.Contains(res.Reason, "protected_paths") {
		t.Fatalf("expected protected_paths block, got %+v", res)
	}

	res = r.Run(context.Background(), EventPreTool, Info{
		Tool:  "write_file",
		Input: json.RawMessage(`{"path":"secrets/key.txt","content":"abc"}`),
	})
	if !res.Blocked {
		t.Fatalf("expected secrets/* block, got %+v", res)
	}

	res = r.Run(context.Background(), EventPreTool, Info{
		Tool:  "bash",
		Input: json.RawMessage(`{"command":"rm -rf /tmp/foo"}`),
	})
	if !res.Blocked || !strings.Contains(res.Reason, "dangerous rm blocked") {
		t.Fatalf("expected bash pre_tool hook block, got %+v", res)
	}

	res = r.Run(context.Background(), EventPreTool, Info{
		Tool:  "edit_file",
		Input: json.RawMessage(`{"path":"main.go","old_string":"a","new_string":"b"}`),
	})
	if res.Blocked {
		t.Fatalf("did not expect main.go to be blocked: %+v", res)
	}
}

func TestPostEditHookRunsOnMatchingFile(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "hook.ran")
	r := New(config.HooksConfig{
		PostEdit: []config.HookRule{
			{Match: "file:*.go", Command: `printf "%s:%s" "$AURUM_EVENT" "$AURUM_FILE" > ` + marker + ` && echo formatted`},
		},
	}, dir)

	res := r.Run(context.Background(), EventPostEdit, Info{
		Tool:  "edit_file",
		Input: json.RawMessage(`{"path":"pkg/a.go"}`),
	})
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "formatted") {
		t.Fatalf("unexpected post_edit notes: %+v", res.Notes)
	}
	b, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("marker file missing: %v", err)
	}
	if string(b) != "post_edit:pkg/a.go" {
		t.Fatalf("unexpected marker contents: %q", string(b))
	}

	// Non-matching extension should not fire file:*.go rule.
	res2 := r.Run(context.Background(), EventPostEdit, Info{
		Tool:  "write_file",
		Input: json.RawMessage(`{"path":"README.md"}`),
	})
	if len(res2.Notes) != 0 {
		t.Fatalf("expected no hook run for README.md, got %+v", res2.Notes)
	}
}

func TestAgentHooksMatchEnableDisable(t *testing.T) {
	dir := t.TempDir()
	r := New(config.HooksConfig{}, dir)

	if _, err := r.AddAgentHook("fastapi-tests", []string{"app/", ".py"}, "Update FastAPI pytest cases for changed endpoints."); err != nil {
		t.Fatal(err)
	}
	if _, err := r.AddAgentHook("docs-sync", []string{"docs/**"}, "Sync table of contents."); err != nil {
		t.Fatal(err)
	}

	m := r.MatchAgentHooks([]string{filepath.Join(dir, "app/routes/users.py"), "README.md"})
	if len(m) != 1 || m[0].Hook.Name != "fastapi-tests" || len(m[0].MatchedFiles) != 1 || m[0].MatchedFiles[0] != "app/routes/users.py" {
		t.Fatalf("unexpected matched hooks: %+v", m)
	}

	if err := r.SetAgentHookEnabled("fastapi-tests", false); err != nil {
		t.Fatal(err)
	}
	if m2 := r.MatchAgentHooks([]string{"app/main.py"}); len(m2) != 0 {
		t.Fatalf("disabled hook should not match, got %+v", m2)
	}
	if err := r.SetAgentHookEnabled("fastapi-tests", true); err != nil {
		t.Fatal(err)
	}
	if m3 := r.MatchAgentHooks([]string{"app/main.py"}); len(m3) != 1 {
		t.Fatalf("re-enabled hook should match, got %+v", m3)
	}
}
