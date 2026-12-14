package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/refine"
	"github.com/bhavik/aurum/internal/router"
	"github.com/bhavik/aurum/internal/tools"
)

// scripted replays canned responses and records the requests it received.
type scripted struct {
	responses []provider.Response
	requests  []provider.Request
}

func (s *scripted) Complete(_ context.Context, r provider.Request) (provider.Response, error) {
	s.requests = append(s.requests, r)
	if len(s.responses) == 0 {
		return provider.Response{}, fmt.Errorf("script exhausted")
	}
	res := s.responses[0]
	s.responses = s.responses[1:]
	return res, nil
}

func text(s string) provider.Response {
	return provider.Response{Content: []provider.Block{{Type: "text", Text: s}}}
}

func toolUse(id, name string, input any) provider.Response {
	b, _ := json.Marshal(input)
	return provider.Response{Content: []provider.Block{{Type: "tool_use", ID: id, Name: name, Input: b}}}
}

func newAgent(t *testing.T, p provider.Provider) (*Agent, string) {
	dir := t.TempDir()
	return &Agent{
		Provider: p, Model: "main", Router: router.New(nil),
		Tools: &tools.Context{Cwd: dir, ScratchDir: filepath.Join(dir, ".scratch")},
		Out:   &bytes.Buffer{},
	}, dir
}

func toolNames(r provider.Request) map[string]bool {
	m := map[string]bool{}
	for _, s := range r.Tools {
		m[s.Name] = true
	}
	return m
}

// lastResult returns the content of the last tool_result the model was sent.
func lastResult(r provider.Request) string {
	msgs := r.Messages
	for _, b := range msgs[len(msgs)-1].Content {
		if b.Type == "tool_result" {
			return b.Content
		}
	}
	return ""
}

func TestCodeTurnEditsFile(t *testing.T) {
	p := &scripted{responses: []provider.Response{
		toolUse("1", "edit_file", map[string]any{"path": "main.go", "old_string": "return 1", "new_string": "return 2"}),
		text("done"),
	}}
	a, dir := newAgent(t, p)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("func f() int {\n\treturn 1\n}\n"), 0o644)

	out, err := a.Turn(context.Background(), "fix the bug in main.go so f returns 2")
	if err != nil || out != "done" {
		t.Fatalf("turn: %q %v", out, err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "main.go"))
	if !strings.Contains(string(data), "return 2") {
		t.Fatalf("file not edited: %s", data)
	}
	names := toolNames(p.requests[0])
	// Code mode ships fs+search+core, not web, and offers load_pack for the rest.
	if !names["edit_file"] || !names["todo_write"] || names["fetch_url"] || !names["load_pack"] {
		t.Fatalf("unexpected toolset: %v", names)
	}
}

func TestNormalTurnHasNoToolsButCanLoadPackAndSuggestsCodeMode(t *testing.T) {
	p := &scripted{responses: []provider.Response{toolUse("1", "load_pack", map[string]string{"pack": "fs"}), text("ok")}}
	a, _ := newAgent(t, p)
	if _, err := a.Turn(context.Background(), "hi there"); err != nil {
		t.Fatal(err)
	}
	if n := len(p.requests[0].Tools); n != 1 || p.requests[0].Tools[0].Name != "load_pack" {
		t.Fatalf("normal mode should start with only load_pack, got %d tools", n)
	}
	if !strings.Contains(p.requests[0].System, "<built_in_tools>") || !strings.Contains(p.requests[0].System, "code_tree") {
		t.Fatalf("expected built-in tool instructions in agent system prompt:\n%s", p.requests[0].System)
	}
	if !toolNames(p.requests[1])["read_file"] {
		t.Fatal("fs tools should be available after load_pack")
	}

	// Coding question while pinned to normal mode should inject the code-mode suggestion.
	p2 := &scripted{responses: []provider.Response{text("use /mode code")}}
	a2, _ := newAgent(t, p2)
	a2.Pinned = "normal"
	if _, err := a2.Turn(context.Background(), "help me debug this Go function"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p2.requests[0].System, "code mode") || !strings.Contains(p2.requests[0].System, "/mode code") {
		t.Fatalf("expected code-mode suggestion in system prompt, got:\n%s", p2.requests[0].System)
	}
}

func TestDoomLoopStops(t *testing.T) {
	var res []provider.Response
	for i := range 6 {
		res = append(res, toolUse(fmt.Sprint(i), "read_file", map[string]string{"path": "missing.txt"}))
	}
	p := &scripted{responses: append(res, text("giving up"))}
	a, _ := newAgent(t, p)
	if _, err := a.Turn(context.Background(), "read missing.txt in this repo"); err != nil {
		t.Fatal(err)
	}
	if got := lastResult(p.requests[len(p.requests)-1]); !strings.Contains(got, "doom loop") {
		t.Fatalf("expected doom-loop stop, got %q", got)
	}
}

func TestLargeOutputIsRefinedVerbatim(t *testing.T) {
	small := &scripted{responses: []provider.Response{text(`{"ranges":[[2999,3001]],"note":"definition of target"}`)}}
	main := &scripted{responses: []provider.Response{
		toolUse("1", "read_file", map[string]any{"path": "big.go", "limit": 5000, "focus": "func target"}),
		text("found it"),
	}}
	a, dir := newAgent(t, main)
	a.Refiner = &refine.Refiner{Provider: small, Model: "small"}
	var b strings.Builder
	for i := 1; i <= 4000; i++ {
		if i == 3000 {
			b.WriteString("func target() {}\n")
			continue
		}
		fmt.Fprintf(&b, "// filler line %d\n", i)
	}
	os.WriteFile(filepath.Join(dir, "big.go"), []byte(b.String()), 0o644)

	if _, err := a.Turn(context.Background(), "find func target in big.go"); err != nil {
		t.Fatal(err)
	}
	got := lastResult(main.requests[1])
	if !strings.Contains(got, "func target() {}") || !strings.Contains(got, "[refined by small model") || len(got) > 2000 {
		t.Fatalf("expected small verbatim excerpt, got %d bytes: %.300s", len(got), got)
	}
	if !strings.Contains(small.requests[0].Messages[0].Content[0].Text, "<focus>func target</focus>") {
		t.Fatal("focus should be forwarded to the small model")
	}
	if !toolNames(main.requests[0])["spawn_agent"] {
		t.Fatal("spawn_agent should be offered in code mode")
	}
}

func TestExploreAgentRunsOnSmallModel(t *testing.T) {
	small := &scripted{responses: []provider.Response{
		toolUse("s1", "grep", map[string]string{"pattern": "ParseConfig"}),
		text("ParseConfig is defined at pkg/a.go:2"),
	}}
	main := &scripted{responses: []provider.Response{
		toolUse("1", "spawn_agent", map[string]string{"type": "explore", "task": "where is ParseConfig defined"}),
		text("it's in pkg/a.go"),
	}}
	a, dir := newAgent(t, main)
	a.Refiner = &refine.Refiner{Provider: small, Model: "small"}
	os.MkdirAll(filepath.Join(dir, "pkg"), 0o755)
	os.WriteFile(filepath.Join(dir, "pkg", "a.go"), []byte("package pkg\nfunc ParseConfig() {}\n"), 0o644)

	if _, err := a.Turn(context.Background(), "find where ParseConfig is defined in this repo"); err != nil {
		t.Fatal(err)
	}
	if got := lastResult(main.requests[1]); !strings.Contains(got, `<agent_report type="explore">`) || !strings.Contains(got, "pkg/a.go:2") {
		t.Fatalf("agent report missing: %q", got)
	}
	sub := toolNames(small.requests[0])
	if !sub["grep"] || sub["spawn_agent"] || sub["load_pack"] || sub["edit_file"] || sub["bash"] {
		t.Fatalf("explore must be read-only and non-recursive: %v", sub)
	}
	if small.requests[0].Model != "small" {
		t.Fatalf("explore used model %q", small.requests[0].Model)
	}
	if _, calls, _, _ := a.Refiner.Stats(); calls == 0 {
		t.Fatal("sub-agent usage should be counted on the small model")
	}
}

func TestUndoRestoresFilesAndHistory(t *testing.T) {
	p := &scripted{responses: []provider.Response{
		toolUse("1", "edit_file", map[string]any{"path": "a.txt", "old_string": "one", "new_string": "two"}),
		toolUse("2", "write_file", map[string]any{"path": "new.txt", "content": "fresh"}),
		text("done"),
	}}
	a, dir := newAgent(t, p)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644)
	if _, err := a.Turn(context.Background(), "edit a.txt and create new.txt"); err != nil {
		t.Fatal(err)
	}
	files, err := a.Undo()
	if err != nil || len(files) != 2 {
		t.Fatalf("undo: %v %v", files, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(data) != "one\n" {
		t.Fatalf("a.txt not restored: %q", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("new.txt should be removed")
	}
	if a.Messages() != 0 {
		t.Fatalf("history should be empty after undo, has %d", a.Messages())
	}
	if _, err := a.Undo(); err == nil {
		t.Fatal("second undo should fail")
	}
}

func TestAutoCompactMidTurn(t *testing.T) {
	big := toolUse("1", "list_dir", map[string]string{})
	big.Usage.InputTokens = 900 // over 80% of a 1000-token window
	p := &scripted{responses: []provider.Response{big, text("## Summary\nlisted the dir"), text("all done")}}
	a, _ := newAgent(t, p)
	a.ContextWindow = 1000
	out, err := a.Turn(context.Background(), "list the files in this project")
	if err != nil || out != "all done" {
		t.Fatalf("turn: %q %v", out, err)
	}
	if p.requests[1].System != compactPrompt {
		t.Fatal("second call should be the compaction")
	}
	final := p.requests[2].Messages
	if len(final) != 1 || !strings.Contains(final[0].Content[0].Text, "<conversation_summary>") ||
		!strings.Contains(final[0].Content[0].Text, "list the files") {
		t.Fatalf("history after compaction: %+v", final)
	}
}

func TestSessionSaveAndResume(t *testing.T) {
	p := &scripted{responses: []provider.Response{text("hello back")}}
	a, dir := newAgent(t, p)
	a.SessionDir = filepath.Join(dir, "sessions")
	if _, err := a.Turn(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	ss := Sessions(a.SessionDir, a.Tools.Cwd)
	if len(ss) != 1 || ss[0].Title != "hello" || len(ss[0].History) != 2 {
		t.Fatalf("sessions: %+v", ss)
	}
	b, _ := newAgent(t, p)
	b.Resume(ss[0])
	if b.Messages() != 2 || b.Session != a.Session {
		t.Fatal("resume did not restore history")
	}
}

func TestPlanModeIsReadOnly(t *testing.T) {
	p := &scripted{responses: []provider.Response{text("plan: ...")}}
	a, _ := newAgent(t, p)
	a.ReadOnly = true
	if _, err := a.Turn(context.Background(), "refactor the parser and run the tests"); err != nil {
		t.Fatal(err)
	}
	names := toolNames(p.requests[0])
	if names["edit_file"] || names["write_file"] || names["bash"] || !names["read_file"] {
		t.Fatalf("plan mode toolset: %v", names)
	}
	if !strings.Contains(p.requests[0].System, "PLAN MODE") {
		t.Fatal("system prompt should announce plan mode")
	}
}

func TestOfflineTurnFailsClearly(t *testing.T) {
	a, _ := newAgent(t, nil)
	a.Provider = nil
	if _, err := a.Turn(context.Background(), "hi"); err == nil || !strings.Contains(err.Error(), "/connect") {
		t.Fatalf("want connect hint, got %v", err)
	}
}
