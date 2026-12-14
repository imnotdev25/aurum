package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/hooks"
	"github.com/bhavik/aurum/internal/memory"
	"github.com/bhavik/aurum/internal/provider"
)

// byTask answers each sub-agent by matching its task text; safe for parallel use.
type byTask struct {
	mu    sync.Mutex
	seen  []string
	delay time.Duration
}

func (b *byTask) Complete(_ context.Context, r provider.Request) (provider.Response, error) {
	time.Sleep(b.delay)
	task := r.Messages[0].Content[0].Text
	b.mu.Lock()
	b.seen = append(b.seen, task)
	b.mu.Unlock()
	return text("report for " + task), nil
}

func TestParallelSpawns(t *testing.T) {
	sub := &byTask{delay: 200 * time.Millisecond}
	b1, _ := json.Marshal(map[string]string{"type": "general", "task": "A"})
	b2, _ := json.Marshal(map[string]string{"type": "general", "task": "B"})
	main := &scripted{responses: []provider.Response{
		{Content: []provider.Block{
			{Type: "tool_use", ID: "1", Name: "spawn_agent", Input: b1},
			{Type: "tool_use", ID: "2", Name: "spawn_agent", Input: b2},
		}},
		text("both done"),
	}}
	a, _ := newAgent(t, nil)
	// Sub-agents run on the main provider; route their calls to sub.
	a.Provider = &split{main: main, sub: sub}
	start := time.Now()
	if _, err := a.Turn(context.Background(), "refactor the parser and update the tests in this repo"); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > 350*time.Millisecond {
		t.Fatalf("spawns should run in parallel, took %v", el)
	}
	res := main.requests[1].Messages[len(main.requests[1].Messages)-1].Content
	if len(res) != 2 || !strings.Contains(res[0].Content, "report for A") || !strings.Contains(res[1].Content, "report for B") {
		t.Fatalf("results out of order: %+v", res)
	}
}

// split sends sub-agent requests (custom system prompt) to sub, the rest to main.
type split struct {
	main, sub provider.Provider
}

func (s *split) Complete(ctx context.Context, r provider.Request) (provider.Response, error) {
	if strings.HasPrefix(r.System, "You are a sub-agent") {
		return s.sub.Complete(ctx, r)
	}
	return s.main.Complete(ctx, r)
}

func TestRepairKeepsHistoryValid(t *testing.T) {
	use := provider.Block{Type: "tool_use", ID: "x", Name: "grep", Input: json.RawMessage(`{}`)}
	h := []provider.Message{
		{Role: "assistant", Content: []provider.Block{{Type: "text", Text: "stray"}}},
		{Role: "user", Content: []provider.Block{{Type: "text", Text: "q"}}},
		{Role: "assistant", Content: []provider.Block{{Type: "text", Text: "looking"}, use}},
		// tool result for x removed by the user
		{Role: "user", Content: []provider.Block{{Type: "text", Text: "follow-up"}, {Type: "tool_result", ToolUseID: "gone"}}},
	}
	out := repair(h)
	if len(out) != 3 || out[0].Role != "user" {
		t.Fatalf("repair: %+v", out)
	}
	for _, m := range out {
		for _, b := range m.Content {
			if b.Type == "tool_use" || b.Type == "tool_result" {
				t.Fatalf("orphan survived: %+v", b)
			}
		}
	}
}

func TestRewindEditsAndRevertsFiles(t *testing.T) {
	p := &scripted{responses: []provider.Response{
		text("first answer"),
		toolUse("1", "write_file", map[string]any{"path": "x.txt", "content": "v2"}),
		text("wrote it"),
	}}
	a, dir := newAgent(t, p)
	os.WriteFile(filepath.Join(dir, "x.txt"), []byte("v1"), 0o644)
	a.Turn(context.Background(), "hello there")
	a.Turn(context.Background(), "write v2 into x.txt in this repo")
	turns := a.UserTurns()
	if len(turns) != 2 {
		t.Fatalf("user turns: %+v", turns)
	}
	files, err := a.Rewind(turns[1].Index, true)
	if err != nil || len(files) != 1 {
		t.Fatalf("rewind: %v %v", files, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "x.txt")); string(b) != "v1" {
		t.Fatalf("file not reverted: %s", b)
	}
	if a.Messages() != 2 {
		t.Fatalf("history should keep only the first exchange, has %d", a.Messages())
	}
	if err := a.EditMessage(0, "hi edited"); err != nil {
		t.Fatal(err)
	}
	if txt, _ := a.MessageText(0); txt != "hi edited" {
		t.Fatalf("edit: %q", txt)
	}
	if n := a.RemoveMessages([]int{1}); n != 1 || a.Messages() != 1 {
		t.Fatalf("remove: %d left %d", n, a.Messages())
	}
	if ci := a.Context(); len(ci.Items) != 1 || ci.Window == 0 {
		t.Fatalf("context: %+v", ci)
	}
}

func TestGoalModeStopsOnGoalDone(t *testing.T) {
	p := &scripted{responses: []provider.Response{
		text("did part one"),
		{Content: []provider.Block{{Type: "text", Text: `{"done": false, "reason": "tests not run", "next": "run tests"}`}}},
		toolUse("g", "goal_done", map[string]string{"summary": "all tests pass"}),
		text("finished"),
	}}
	a, _ := newAgent(t, p)
	var iters []int
	out, err := a.RunGoal(context.Background(), "make the parser handle empty input", 5, func(i, _ int, _ string) { iters = append(iters, i) })
	if err != nil || out != "all tests pass" || len(iters) != 2 {
		t.Fatalf("goal: %q %v iters=%v", out, err, iters)
	}
	if !toolNames(p.requests[2])["goal_done"] {
		t.Fatal("goal_done should be offered during a goal")
	}
	if !strings.Contains(p.requests[2].Messages[len(p.requests[2].Messages)-1].Content[0].Text, "tests not run") {
		t.Fatal("judge feedback should steer the next iteration")
	}
	if a.GoalActive() {
		t.Fatal("goal should be cleared after finishing")
	}
}

func TestMemoryInPromptAndTools(t *testing.T) {
	p := &scripted{responses: []provider.Response{
		toolUse("1", "remember", map[string]string{"name": "pkg manager", "body": "use pnpm, not npm", "scope": "project"}),
		text("noted"),
	}}
	a, dir := newAgent(t, p)
	store := &memory.Store{UserDir: filepath.Join(dir, "mu"), ProjectDir: filepath.Join(dir, "mp"), EpisodesPath: filepath.Join(dir, "ep.jsonl"), Cwd: dir}
	store.AddEpisode(memory.Episode{Time: time.Now(), Cwd: dir, Title: "parser refactor", Summary: "split the parser package into lexer and parser files"})
	a.Memory, a.Tools.Memory = store, store
	if _, err := a.Turn(context.Background(), "remember that this repo uses pnpm for the parser build"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.requests[0].System, "<episodic_memory>") || !strings.Contains(p.requests[0].System, "parser refactor") {
		t.Fatal("related episode should be recalled into the prompt")
	}
	if f := store.Facts(); len(f) != 1 || f[0].Scope != "project" {
		t.Fatalf("facts: %+v", f)
	}
}

func TestEffortPassedToProvider(t *testing.T) {
	p := &scripted{responses: []provider.Response{text("ok")}}
	a, _ := newAgent(t, p)
	a.Effort, a.Style = "high", "Answer in haiku."
	a.Turn(context.Background(), "hello")
	if p.requests[0].Effort != "high" || !strings.Contains(p.requests[0].System, "<output_style>") {
		t.Fatalf("effort=%q", p.requests[0].Effort)
	}
}

func TestVerifyGuardContinuesAfterEdit(t *testing.T) {
	p := &scripted{responses: []provider.Response{
		toolUse("1", "write_file", map[string]any{"path": "a.go", "content": "package main\n"}),
		text("done without checking"),
		toolUse("2", "bash", map[string]any{"command": "echo verified"}),
		text("all verified"),
	}}
	a, _ := newAgent(t, p)
	a.VerifyEdits = true
	a.Pinned = "code"
	out, err := a.Turn(context.Background(), "create a.go and run tests via bash")
	if err != nil || out != "all verified" {
		t.Fatalf("verify guard: %q %v", out, err)
	}
	if len(p.requests) != 4 {
		t.Fatalf("expected 4 model calls with verify continuation, got %d", len(p.requests))
	}
}

func TestSpawnRequiresExplicitApproval(t *testing.T) {
	sub := &byTask{}
	b1, _ := json.Marshal(map[string]string{"type": "general", "task": "A"})
	main := &scripted{responses: []provider.Response{
		{Content: []provider.Block{{Type: "tool_use", ID: "1", Name: "spawn_agent", Input: b1}}},
		text("handled directly"),
	}}
	a, _ := newAgent(t, main)
	a.Provider = &split{main: main, sub: sub}
	a.RequireSpawnApproval = true
	a.Tools.Interactive = true
	a.Tools.Confirm = func(string) bool { return false }

	out, err := a.Turn(context.Background(), "refactor the parser in this repo")
	if err != nil || out != "handled directly" {
		t.Fatalf("expected direct fallback when denied, got %q err=%v", out, err)
	}
	if len(sub.seen) != 0 {
		t.Fatalf("sub-agent must not run without explicit approval, ran: %v", sub.seen)
	}
	if got := lastResult(main.requests[1]); !strings.Contains(got, "declined") {
		t.Fatalf("expected declined tool result, got %q", got)
	}

	// Run a two-stage sub-agent workflow directly.
	a.Provider = sub
	steps, err := ParseWorkflow("explore:find parser -> review:check bugs")
	if err != nil || len(steps) != 2 {
		t.Fatalf("ParseWorkflow: %+v err=%v", steps, err)
	}
	wfOut, err := a.RunWorkflow(context.Background(), steps, nil)
	if err != nil || !strings.Contains(wfOut, "Stage 1 (explore)") || !strings.Contains(wfOut, "Stage 2 (review)") {
		t.Fatalf("RunWorkflow: %q err=%v", wfOut, err)
	}
	if len(sub.seen) != 2 || !strings.Contains(sub.seen[1], "<previous_stage_output>") {
		t.Fatalf("expected stage 2 to receive stage 1 output, got: %v", sub.seen)
	}
}

func TestUserTasteInjectedIntoPrompt(t *testing.T) {
	p := &scripted{responses: []provider.Response{text("ok")}}
	a, dir := newAgent(t, p)
	store := &memory.Store{
		UserDir:          filepath.Join(dir, "mu"),
		ProjectDir:       filepath.Join(dir, "mp"),
		EpisodesPath:     filepath.Join(dir, "ep.jsonl"),
		UserTastePath:    filepath.Join(dir, "TASTE.md"),
		ProjectTastePath: filepath.Join(dir, ".aurum", "TASTE.md"),
		UserTasteLog:     filepath.Join(dir, "taste.jsonl"),
		ProjectTasteLog:  filepath.Join(dir, "mp", "taste.jsonl"),
		Cwd:              dir,
	}
	a.Memory, a.Tools.Memory = store, store
	a.LearnTaste(memory.SignalReject, "spawn", "explore", "user declined")
	if _, err := a.Turn(context.Background(), "no, don't use subagents in this repo"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.requests[0].System, "<user_taste>") || !strings.Contains(p.requests[0].System, "Avoid proposing sub-agents") {
		t.Fatalf("expected <user_taste> in system prompt, got:\n%s", p.requests[0].System)
	}
}

type fakeAutoLSP struct{}

func (fakeAutoLSP) Diagnostics(_ context.Context, path string) (string, error) {
	return "ok", nil
}
func (fakeAutoLSP) Definition(_ context.Context, _ string, _, _ int) (string, error) { return "", nil }
func (fakeAutoLSP) References(_ context.Context, _ string, _, _ int) (string, error) { return "", nil }
func (fakeAutoLSP) Hover(_ context.Context, _ string, _, _ int) (string, error)      { return "", nil }
func (fakeAutoLSP) Symbols(_ context.Context, _ string) (string, error)              { return "", nil }
func (fakeAutoLSP) AutoDiagnostics(_ context.Context, path string) string {
	return "1 diagnostic(s) for " + filepath.Base(path) + ":\n  " + filepath.Base(path) + ":1:1 [error] type mismatch"
}

func TestLifecycleHooksAndLSPAutoDiagnostics(t *testing.T) {
	blockedWrite, _ := json.Marshal(map[string]any{"path": ".env", "content": "SECRET=1"})
	okWrite, _ := json.Marshal(map[string]any{"path": "main.go", "content": "package main\n"})
	p := &scripted{responses: []provider.Response{
		{Content: []provider.Block{{Type: "tool_use", ID: "1", Name: "write_file", Input: blockedWrite}}},
		{Content: []provider.Block{{Type: "tool_use", ID: "2", Name: "write_file", Input: okWrite}}},
		text("done"),
	}}
	a, dir := newAgent(t, p)
	a.VerifyEdits = false
	a.Tools.LSP = fakeAutoLSP{}
	a.Hooks = hooks.New(config.HooksConfig{
		ProtectedPaths: []string{".env"},
		PostEdit: []config.HookRule{
			{Match: "file:*.go", Command: "echo formatted:$AURUM_FILE"},
		},
		PreExit: []config.HookRule{
			{Match: "*", Command: "echo bye"},
		},
	}, dir)

	out, err := a.Turn(context.Background(), "write config and code")
	if err != nil || out != "done" {
		t.Fatalf("Turn: %q err=%v", out, err)
	}
	// First tool_result should be blocked by protected_paths.
	if r1 := lastResult(p.requests[1]); !strings.Contains(r1, "protected_paths") {
		t.Fatalf("expected protected_paths error, got %q", r1)
	}
	// Second tool_result should include both post_edit note and <lsp_diagnostics>.
	r2 := lastResult(p.requests[2])
	if !strings.Contains(r2, "formatted:main.go") || !strings.Contains(r2, "<lsp_diagnostics>") || !strings.Contains(r2, "type mismatch") {
		t.Fatalf("expected post_edit hook + lsp diagnostics in tool result, got:\n%s", r2)
	}
	if a.Stats.ToolCalls != 2 || a.Stats.ToolErrors != 1 {
		t.Fatalf("unexpected telemetry stats: %+v", a.Stats)
	}
	notes := a.RunPreExitHooks(context.Background())
	if len(notes) != 1 || !strings.Contains(notes[0], "bye") {
		t.Fatalf("expected pre_exit hook note, got %+v", notes)
	}
}

func TestBackfillEpisodesOnStartupSkipsExisting(t *testing.T) {
	p := &scripted{responses: []provider.Response{
		text(`{"title":"added oauth","summary":"wired oauth callback handler"}`),
	}}
	a, dir := newAgent(t, p)
	store := &memory.Store{
		UserDir:             filepath.Join(dir, "mu"),
		ProjectDir:          filepath.Join(dir, "mp"),
		EpisodesPath:        filepath.Join(dir, "ep.jsonl"),
		ProjectEpisodesPath: filepath.Join(dir, "mp", "ep.jsonl"),
		Cwd:                 dir,
	}
	a.Memory, a.Tools.Memory = store, store
	now := time.Now()
	_ = store.AddEpisode(memory.Episode{Time: now, Cwd: dir, Session: "old_done", Title: "done", Summary: "already saved"})

	hist := []provider.Message{
		{Role: "user", Content: []provider.Block{{Type: "text", Text: "1"}}},
		{Role: "assistant", Content: []provider.Block{{Type: "text", Text: "2"}}},
		{Role: "user", Content: []provider.Block{{Type: "text", Text: "3"}}},
		{Role: "assistant", Content: []provider.Block{{Type: "text", Text: "4"}}},
	}
	sessions := []Session{
		{ID: "old_done", Cwd: dir, Updated: now.Add(-time.Minute), History: hist},
		{ID: "unsummarized", Cwd: dir, Updated: now, History: hist},
	}
	got := a.BackfillEpisodes(context.Background(), sessions, 3)
	if got != 1 || len(p.requests) != 1 {
		t.Fatalf("expected 1 backfilled episode and 1 LLM call, got count=%d calls=%d", got, len(p.requests))
	}
	eps := store.Episodes()
	if len(eps) != 2 {
		t.Fatalf("expected 2 episodes total, got %+v", eps)
	}
}

func TestAskBTWIsolatedDoesNotMutateHistory(t *testing.T) {
	p := &scripted{responses: []provider.Response{
		text("main turn answer"),
		text("side answer: 8080"),
	}}
	a, _ := newAgent(t, p)
	if _, err := a.Turn(context.Background(), "hello main turn"); err != nil {
		t.Fatal(err)
	}
	beforeMsgs := a.Messages()
	btw, err := a.AskBTW(context.Background(), "what port?")
	if err != nil || !strings.Contains(btw, "8080") {
		t.Fatalf("AskBTW: %q err=%v", btw, err)
	}
	if a.Messages() != beforeMsgs {
		t.Fatalf("AskBTW must not mutate session history: got %d want %d", a.Messages(), beforeMsgs)
	}
	if len(p.requests[1].Tools) != 0 {
		t.Fatalf("AskBTW should not attach tool schemas, got %d", len(p.requests[1].Tools))
	}
}

func TestAgentHookFiresPostTurnOnlyWhenEnabledAndMatched(t *testing.T) {
	writeApp, _ := json.Marshal(map[string]any{"path": "app/api.py", "content": "def endpoint(): return 1\n"})
	p := &scripted{responses: []provider.Response{
		{Content: []provider.Block{{Type: "tool_use", ID: "1", Name: "write_file", Input: writeApp}}},
		text("updated endpoint"),
		text("updated FastAPI tests and verified"),
	}}
	a, dir := newAgent(t, p)
	a.VerifyEdits = false
	a.Hooks = hooks.New(config.HooksConfig{}, dir)
	if _, err := a.Hooks.AddAgentHook("fastapi-tests", []string{"app/", ".py"}, "Any changes in app should update pytest test cases."); err != nil {
		t.Fatal(err)
	}

	out, err := a.Turn(context.Background(), "add endpoint in app/api.py")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "updated endpoint") || !strings.Contains(out, "updated FastAPI tests") {
		t.Fatalf("expected main reply + post-turn agent hook reply, got:\n%s", out)
	}
	if len(p.requests) != 3 {
		t.Fatalf("expected 3 total model requests (2 main + 1 hook), got %d", len(p.requests))
	}
}

func TestSessionExportHTMLMarkdownJSONL(t *testing.T) {
	p := &scripted{responses: []provider.Response{text("hello from aurum <script>alert(1)</script>")}}
	a, dir := newAgent(t, p)
	a.Model = "claude-sonnet-5-5"
	if _, err := a.Turn(context.Background(), "hi there"); err != nil {
		t.Fatal(err)
	}

	md, err := a.Export("markdown")
	if err != nil || !strings.Contains(md, "## You") || !strings.Contains(md, "## Aurum") {
		t.Fatalf("markdown export failed: %v\n%s", err, md)
	}
	htmlOut, err := a.Export("html")
	if err != nil || !strings.Contains(htmlOut, "<!DOCTYPE html>") || strings.Contains(htmlOut, "<script>alert(1)</script>") {
		t.Fatalf("html export failed or unescaped script: %v\n%s", err, htmlOut)
	}
	jsonlOut, err := a.Export("jsonl")
	if err != nil || !strings.Contains(jsonlOut, `"type":"meta"`) || !strings.Contains(jsonlOut, `"type":"message"`) {
		t.Fatalf("jsonl export failed: %v\n%s", err, jsonlOut)
	}
	dest, err := WriteExport("", filepath.Join(dir, ".aurum"), a.Session, "html", htmlOut)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("expected written export at %s: %v", dest, err)
	}
}

func TestSessionCostBudgetEnforced(t *testing.T) {
	// Opus rate is $15/M input + $75/M output. 100k input = $1.50.
	highUsageResp := provider.Response{Content: []provider.Block{{Type: "text", Text: "step1"}}}
	highUsageResp.Usage.InputTokens = 100_000
	highUsageResp.Usage.OutputTokens = 1_000

	p := &scripted{responses: []provider.Response{highUsageResp, text("step2")}}
	a, _ := newAgent(t, p)
	a.Model = "claude-opus-4-5"
	a.SessionBudgetUSD = 1.00

	if _, err := a.Turn(context.Background(), "first turn"); err != nil {
		t.Fatal(err)
	}
	if a.SessionCost() < 1.0 {
		t.Fatalf("expected cost >= $1.00, got %.4f", a.SessionCost())
	}
	if _, err := a.Turn(context.Background(), "second turn"); err == nil || !strings.Contains(err.Error(), "budget reached") {
		t.Fatalf("expected budget error on second turn, got %v", err)
	}
}

func TestSessionForkAndTranscriptSearch(t *testing.T) {
	sessDir := t.TempDir()
	p := &scripted{responses: []provider.Response{text("initial migration plan"), text("forked rollback notes")}}
	a, cwd := newAgent(t, p)
	a.SessionDir = sessDir

	if _, err := a.Turn(context.Background(), "help migrate postgres schema"); err != nil {
		t.Fatal(err)
	}
	origID := a.Session
	oldFrom, forkedID, err := a.Fork("schema rollback branch")
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	if oldFrom != origID || forkedID == "" || forkedID == origID || a.SessionTitle != "schema rollback branch" {
		t.Fatalf("unexpected fork metadata: old=%q new=%q title=%q", oldFrom, forkedID, a.SessionTitle)
	}
	if _, err := a.Turn(context.Background(), "write rollback SQL script"); err != nil {
		t.Fatal(err)
	}

	all := Sessions(sessDir, cwd)
	if len(all) != 2 {
		t.Fatalf("expected both original and forked sessions saved, got %d", len(all))
	}
	hits := SearchSessions(all, "rollback sql")
	if len(hits) != 1 || hits[0].Session.ID != forkedID || hits[0].MatchCount == 0 {
		t.Fatalf("unexpected SearchSessions result: %+v", hits)
	}
	migHits := SearchSessions(all, "initial migration plan")
	if len(migHits) != 2 {
		t.Fatalf("expected both original & fork to match shared prefix, got %d", len(migHits))
	}
}
