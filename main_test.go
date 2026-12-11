package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bhavik/aurum/internal/agent"
	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/router"
	"github.com/bhavik/aurum/internal/tools"
)

type stubProvider struct{}

func (stubProvider) Complete(_ context.Context, _ provider.Request) (provider.Response, error) {
	time.Sleep(15 * time.Millisecond)
	var res provider.Response
	res.Content = []provider.Block{{Type: "text", Text: "ok"}}
	res.Usage.InputTokens = 1000
	res.Usage.OutputTokens = 50
	return res, nil
}

func TestSlashModelSwitchesProviderAndModels(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	t.Setenv("OPENAI_API_KEY", "sk-test")
	t.Setenv("ANTHROPIC_API_KEY", "ant-test")

	ap := &app{
		cwd:     dir,
		home:    dir,
		base:    dir,
		cfgPath: cfgPath,
		cfg: config.Config{
			Provider: "anthropic",
			Model:    "claude-sonnet-5-5",
			Providers: map[string]config.CustomProvider{
				"my-proxy": {
					Type:    "openai-compatible",
					BaseURL: "http://127.0.0.1:8000/v1",
					Model:   "qwen3-coder",
				},
			},
		},
		router: router.New(nil),
	}
	ap.agent = &agent.Agent{
		Router: ap.router,
		Tools:  &tools.Context{Cwd: dir},
	}

	ap.command("model", "claude-opus-4-5")
	if ap.cfg.Model != "claude-opus-4-5" || ap.agent.Model != "claude-opus-4-5" {
		t.Fatalf("direct /model failed: cfg=%q agent=%q", ap.cfg.Model, ap.agent.Model)
	}

	ap.command("model", "my-proxy/qwen3-coder-32b")
	if ap.cfg.Provider != "my-proxy" || ap.cfg.Model != "qwen3-coder-32b" || ap.agent.Model != "qwen3-coder-32b" {
		t.Fatalf("provider/model switch failed: %+v agent=%q", ap.cfg, ap.agent.Model)
	}

	ap.command("model", "small openai/gpt-4o-mini")
	if ap.cfg.SmallProvider != "openai" || ap.cfg.SmallModel != "gpt-4o-mini" {
		t.Fatalf("small model switch failed: %+v", ap.cfg)
	}
}

func TestConfigurableStatusLineEffortAndSessionFilename(t *testing.T) {
	dir := t.TempDir()
	sessDir := filepath.Join(dir, "sessions")
	ap := &app{
		cwd:     dir,
		home:    dir,
		base:    dir,
		cfgPath: filepath.Join(dir, "config.toml"),
		router:  router.New(nil),
	}
	ap.agent = &agent.Agent{
		Provider:      stubProvider{},
		Model:         "claude-sonnet-5-5",
		ContextWindow: 200_000,
		Router:        ap.router,
		Tools:         &tools.Context{Cwd: dir, Approve: tools.ApproveEdit},
		SessionDir:    sessDir,
		Out:           os.Stdout,
	}

	ap.command("effort", "high")
	ap.command("statusline", "model,effort,context,cost,tps,time")
	if _, err := ap.agent.Turn(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	if ap.agent.LastDuration <= 0 || ap.agent.LastTPS <= 0 || ap.agent.LastCost <= 0 {
		t.Fatalf("expected positive telemetry: dur=%v tps=%v cost=%v", ap.agent.LastDuration, ap.agent.LastTPS, ap.agent.LastCost)
	}
	line := ap.renderStatusLine()
	if !strings.Contains(line, "claude-sonnet-5-5") || !strings.Contains(line, "effort:high") || !strings.Contains(line, "ctx ") || !strings.Contains(line, "$") || !strings.Contains(line, "tok/s") {
		t.Fatalf("unexpected status line: %q", line)
	}
	if strings.Contains(line, "approve:") {
		t.Fatalf("status line should only show configured fields, got: %q", line)
	}
	entries, err := os.ReadDir(sessDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 session file, got %v err=%v", entries, err)
	}
	re := regexp.MustCompile(`^[a-z]+_[a-z]+_\d{8}_\d{6}\.jsonl$`)
	if !re.MatchString(entries[0].Name()) {
		t.Fatalf("expected random_name_date_time.jsonl, got %q", entries[0].Name())
	}

	// Verify /resume restores and renders previous messages.
	ap.agent.Clear()
	if ap.agent.Messages() != 0 {
		t.Fatal("expected cleared history")
	}
	ap.command("resume", "last")
	if ap.agent.Messages() != 2 || ap.agent.SessionTitle != "hello" {
		t.Fatalf("expected 2 restored messages and title 'hello' after /resume last, got msgs=%d title=%q", ap.agent.Messages(), ap.agent.SessionTitle)
	}
	if hist := ap.agent.RenderHistory(10); !strings.Contains(hist, "Session: hello") || !strings.Contains(hist, "hello") || !strings.Contains(hist, "ok") {
		t.Fatalf("expected session title and previous user & assistant messages in RenderHistory, got %q", hist)
	}
	ap.agent.Clear()
	ap.command("resume", "hello")
	if ap.agent.Messages() != 2 || ap.agent.SessionTitle != "hello" {
		t.Fatalf("expected /resume by title to match, got msgs=%d title=%q", ap.agent.Messages(), ap.agent.SessionTitle)
	}
}
