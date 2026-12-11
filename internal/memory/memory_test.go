package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	d := t.TempDir()
	return &Store{
		UserDir:             filepath.Join(d, "user"),
		ProjectDir:          filepath.Join(d, "proj"),
		EpisodesPath:        filepath.Join(d, "episodes.jsonl"),
		ProjectEpisodesPath: filepath.Join(d, "proj", "episodes.jsonl"),
		UserTastePath:       filepath.Join(d, "TASTE.md"),
		ProjectTastePath:    filepath.Join(d, "repo", ".aurum", "TASTE.md"),
		UserTasteLog:        filepath.Join(d, "taste.jsonl"),
		ProjectTasteLog:     filepath.Join(d, "proj", "taste.jsonl"),
		Cwd:                 "/repo",
	}
}

func TestFactsSaveSearchDelete(t *testing.T) {
	s := newStore(t)
	if _, err := s.Save("user", "Prefers Tabs", "", "Use tabs for indentation in Go files."); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save("project", "test cmd", "how to run tests", "make test runs vet and go test"); err != nil {
		t.Fatal(err)
	}
	facts := s.Facts()
	if len(facts) != 2 || facts[0].Scope != "project" || facts[1].Name != "prefers-tabs" {
		t.Fatalf("facts: %+v", facts)
	}
	if idx, _ := os.ReadFile(filepath.Join(s.UserDir, "MEMORY.md")); !strings.Contains(string(idx), "prefers-tabs") {
		t.Fatalf("index: %s", idx)
	}
	if got := s.Search("how do I run the tests", 1); len(got) != 1 || got[0].Name != "test-cmd" {
		t.Fatalf("search: %+v", got)
	}
	if p := s.Prompt(2000); !strings.Contains(p, "Use tabs") {
		t.Fatalf("prompt: %s", p)
	}
	if err := s.Delete("prefers-tabs"); err != nil || len(s.Facts()) != 1 {
		t.Fatal("delete failed")
	}
}

func TestEpisodicRecall(t *testing.T) {
	s := newStore(t)
	s.AddEpisode(Episode{Time: time.Now(), Cwd: "/repo", Title: "fixed oauth refresh", Summary: "OAuth token refresh failed because expiry was in seconds; fixed in mcp/oauth.go"})
	s.AddEpisode(Episode{Time: time.Now(), Cwd: "/other", Title: "wrote haiku", Summary: "poem about autumn leaves"})
	got := s.Recall("why does the oauth token refresh break", 3, 0.05)
	if len(got) != 1 || got[0].Title != "fixed oauth refresh" {
		t.Fatalf("recall: %+v", got)
	}
	if txt := s.RecallText("oauth"); !strings.Contains(txt, "episode") {
		t.Fatalf("recall text: %s", txt)
	}
}

func TestTasteLearningAllSignalsAndDistillation(t *testing.T) {
	s := newStore(t)
	_, _ = s.RecordTaste(TasteEvent{Signal: SignalAccept, Category: "shell", Target: "go test ./..."})
	_, _ = s.RecordTaste(TasteEvent{Signal: SignalAccept, Category: "shell", Target: "go test ./..."})
	_, _ = s.RecordTaste(TasteEvent{Signal: SignalReject, Category: "spawn", Target: "1 sub-agent(s)"})
	_, _ = s.RecordTaste(TasteEvent{Signal: SignalCorrection, Category: "prompt", Detail: "always run go vet before finishing"})
	_, _ = s.RecordTaste(TasteEvent{Signal: SignalCancel, Category: "turn", Target: "code"})
	_, _ = s.RecordTaste(TasteEvent{Signal: SignalReassign, Category: "model", Target: "claude-opus-4-5", Detail: "sonnet -> opus"})

	if err := s.AddTasteRule("project", "Keep functions under 40 lines"); err != nil {
		t.Fatal(err)
	}
	prompt := s.TastePrompt(2000)
	for _, want := range []string{"Keep functions under 40 lines", "always run go vet", "Avoid proposing sub-agents", "Trusted shell"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("missing %q in TastePrompt:\n%s", want, prompt)
		}
	}

	// Verify small-model distillation preserves Explicit Preferences.
	err := s.DistillTaste(context.Background(), func(_ context.Context, _, _ string) (string, error) {
		return "- Prefer go test ./... directly without sub-agents\n- Always run go vet before finishing", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	projData, _ := os.ReadFile(s.ProjectTastePath)
	if !strings.Contains(string(projData), "Keep functions under 40 lines") || !strings.Contains(string(projData), "Prefer go test ./... directly") {
		t.Fatalf("distilled TASTE.md unexpected:\n%s", projData)
	}
}

func TestEpisodesDeduplicatesBySessionKeepingNewest(t *testing.T) {
	s := newStore(t)
	t1 := time.Now().Add(-time.Hour)
	t2 := time.Now()
	_ = s.AddEpisode(Episode{Time: t1, Cwd: "/repo", Session: "sess_1", Title: "draft", Summary: "first half"})
	_ = s.AddEpisode(Episode{Time: t2, Cwd: "/repo", Session: "sess_1", Title: "final", Summary: "completed task"})
	eps := s.Episodes()
	if len(eps) != 1 || eps[0].Title != "final" || eps[0].Summary != "completed task" {
		t.Fatalf("expected 1 newest episode for sess_1, got %+v", eps)
	}
}
