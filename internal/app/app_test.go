package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bhavik/aurum/internal/agent"
	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/queue"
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

func TestQueueBTWAndBrickieSandboxWiring(t *testing.T) {
	dir := t.TempDir()
	ap := &app{
		cwd:     dir,
		home:    dir,
		base:    dir,
		cfgPath: filepath.Join(dir, "config.toml"),
		cfg: config.Config{
			SandboxProvider: "brickie",
			Queue: config.QueueConfig{
				Backend:       "local",
				HatchetAPIURL: "http://localhost:8888",
				HatchetToken:  "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiI3MDdkMDg1NS04MGFiLTRlMWYtYTE1Ni1mMWM0NTQ2Y2JmNTIifQ.sig",
			},
		},
		router: router.New(nil),
	}
	ap.agent = &agent.Agent{
		Provider:      stubProvider{},
		Model:         "claude-sonnet-5-5",
		ContextWindow: 200_000,
		Router:        ap.router,
		Tools:         &tools.Context{Cwd: dir, Approve: tools.ApproveEdit},
		Out:           os.Stdout,
	}
	ap.queue = queue.NewManager(filepath.Join(dir, "queue.json"), ap.cfg.Queue, queue.Handlers{
		RunPrompt: func(_ context.Context, p string) (string, error) {
			return ap.agent.Turn(context.Background(), p)
		},
		RunBTW: func(ctx context.Context, q string) (string, error) {
			return ap.agent.AskBTW(ctx, q)
		},
	})

	sb := newSandboxPolicy(ap.cfg, "workspace", "")
	if sb.Remote == nil || sb.Remote.Provider != "brickie" || sb.Remote.BaseURL != "http://localhost:8888" {
		t.Fatalf("expected brickie policy inheriting Hatchet config, got %+v", sb.Remote)
	}

	ap.queue.SetBusy(true)
	ap.send("queued while busy")
	if ap.queue.PendingCount() != 1 {
		t.Fatalf("expected send while busy to queue prompt, got pending=%d", ap.queue.PendingCount())
	}

	ap.command("btw", "quick check")
	if ap.agent.Messages() != 0 {
		t.Fatalf("/btw should not alter main agent history, got %d", ap.agent.Messages())
	}
}

func TestGlobalDotAgentsSkillInstallAndAutoApprove(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	base := t.TempDir()
	ap := &app{
		cwd:     cwd,
		home:    home,
		base:    base,
		cfgPath: filepath.Join(base, "config.toml"),
		router:  router.New(nil),
	}
	ap.agent = &agent.Agent{
		Router: ap.router,
		Tools: &tools.Context{
			Cwd: cwd,
			SafetyCheck: func(kind, target, detail string) (string, float64, string) {
				if strings.Contains(detail, "rm -rf") {
					return "block", 0.96, "destructive"
				}
				return "allow", 0.1, "safe"
			},
		},
		Out: os.Stdout,
	}

	if code := ap.runAdd([]string{"skill", "go-pro", "--global", "--description", "Go conventions"}); code != 0 {
		t.Fatalf("add skill --global failed with %d", code)
	}
	wantPath := filepath.Join(home, ".agents", "skills", "go-pro", "SKILL.md")
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected skill in global ~/.agents/skills home (%s): %v", wantPath, err)
	}

	ap.command("approve", "auto")
	if ap.agent.Tools.Approve != tools.ApproveAuto {
		t.Fatalf("expected ApproveAuto, got %s", ap.agent.Tools.Approve)
	}
	if err := ap.agent.Tools.Authorize("edit", "main.go", "Edit main.go"); err != nil {
		t.Fatalf("safe action should auto-approve: %v", err)
	}
	if err := ap.agent.Tools.Authorize("shell", "bash", "rm -rf /"); err == nil {
		t.Fatal("destructive action should be blocked in auto mode")
	}
}

func TestModeNormalizationAndStatusLine(t *testing.T) {
	dir := t.TempDir()
	ap := &app{
		cwd:     dir,
		home:    dir,
		base:    dir,
		cfgPath: filepath.Join(dir, "config.toml"),
		cfg:     config.Config{StatusLine: []string{"mode"}},
		router:  router.New(nil),
	}
	ap.agent = &agent.Agent{
		Provider: stubProvider{},
		Model:    "gpt-4o",
		Router:   ap.router,
		Tools:    &tools.Context{Cwd: dir},
		Out:      os.Stdout,
	}

	if _, err := ap.agent.Turn(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	if ap.agent.Last.Mode != "normal" {
		t.Fatalf("expected normal mode, got %q", ap.agent.Last.Mode)
	}
	if got := ap.renderStatusLine(); got != "auto" {
		t.Fatalf("expected plain 'auto' for normal unpinned mode, got %q", got)
	}

	ap.command("mode", "coding")
	if ap.agent.Pinned != "code" {
		t.Fatalf("expected 'coding' alias to normalize to 'code', got %q", ap.agent.Pinned)
	}
	ap.command("mode", "chat")
	if ap.agent.Pinned != "normal" {
		t.Fatalf("expected 'chat' alias to normalize to 'normal', got %q", ap.agent.Pinned)
	}
}

func TestPasteRefsIncludedInContext(t *testing.T) {
	dir := t.TempDir()
	pasteDir := filepath.Join(dir, ".aurum", "pastes")
	if err := os.MkdirAll(pasteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pastePath := filepath.Join(pasteDir, "amber-cedar-1234.txt")
	if err := os.WriteFile(pastePath, []byte("line1\nline2\nerror here"), 0o600); err != nil {
		t.Fatal(err)
	}
	ap := &app{cwd: dir}
	ctxText := ap.pasteRefs("please fix [pasted .aurum/pastes/amber-cedar-1234.txt · 3 lines · 22B] and [pasted ../escape.txt · 1 lines · 1B]")
	if !strings.Contains(ctxText, `<pasted_text path=".aurum/pastes/amber-cedar-1234.txt"`) || !strings.Contains(ctxText, "error here") {
		t.Fatalf("expected referenced paste content in context, got:\n%s", ctxText)
	}
	if strings.Contains(ctxText, "escape.txt") {
		t.Fatalf("path traversal paste reference must be ignored, got:\n%s", ctxText)
	}
}

func TestExportBudgetMCPServerCompletionAndUpdate(t *testing.T) {
	dir := t.TempDir()
	ap := &app{
		cwd:     dir,
		home:    dir,
		base:    dir,
		cfgPath: filepath.Join(dir, "config.toml"),
		router:  router.New(nil),
	}
	ap.agent = &agent.Agent{
		Provider:   stubProvider{},
		Model:      "claude-sonnet-5-5",
		Router:     ap.router,
		Tools:      &tools.Context{Cwd: dir},
		SessionDir: filepath.Join(dir, "sessions"),
		Out:        os.Stdout,
	}

	if _, err := ap.agent.Turn(context.Background(), "hello world"); err != nil {
		t.Fatal(err)
	}

	// /export html, markdown, jsonl
	for _, fmtName := range []string{"html", "markdown", "jsonl"} {
		outFile := filepath.Join(dir, "out."+fmtName)
		ap.command("export", fmtName+" "+outFile)
		if _, err := os.Stat(outFile); err != nil {
			t.Fatalf("expected export file %s: %v", outFile, err)
		}
	}

	// /budget sets config and status line
	ap.command("budget", "2.50")
	if ap.agent.SessionBudgetUSD != 2.50 || ap.cfg.SessionBudgetUSD != 2.50 {
		t.Fatalf("budget mismatch: agent=%v cfg=%v", ap.agent.SessionBudgetUSD, ap.cfg.SessionBudgetUSD)
	}
	if !slices.Contains(allStatusFields, "budget") {
		t.Fatalf("expected budget in allStatusFields: %v", allStatusFields)
	}
	if seg := ap.statusSegment("budget"); !strings.Contains(seg, "rem:$2.50") {
		t.Fatalf("expected rem:$2.50 in budget status segment, got %q", seg)
	}

	// /style & /context edit/rm
	ap.command("style", "concise")
	if !strings.Contains(ap.agent.Style, "concise") {
		t.Fatalf("expected concise style, got %q", ap.agent.Style)
	}
	ap.command("context", "edit 0 hi edited")
	if txt, ok := ap.agent.MessageText(0); !ok || txt != "hi edited" {
		t.Fatalf("expected edited msg 0, got %q ok=%v", txt, ok)
	}

	// Built-in tools exposed via MCP server helper (read-only excludes write/bash; always excludes ask_user)
	roTools := buildMCPExportedTools(&tools.Context{Cwd: dir}, nil, true, nil)
	names := map[string]bool{}
	for _, tool := range roTools {
		names[tool.Name] = true
	}
	if !names["code_tree"] || !names["bm25_search"] || !names["read_file"] || names["write_file"] || names["bash"] || names["ask_user"] {
		t.Fatalf("unexpected read-only MCP exported tools: %+v", names)
	}

	// Shell completions
	for _, sh := range []string{"bash", "zsh", "fish"} {
		sc, err := completionScript(sh)
		if err != nil || !strings.Contains(sc, "aurum") {
			t.Fatalf("completion %s failed: %v", sh, err)
		}
	}

	// Self-update --check against mock GitHub releases server
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v9.9.9",
			"assets": []map[string]any{{
				"name":                 releaseBinaryName(runtime.GOOS, runtime.GOARCH),
				"browser_download_url": "http://127.0.0.1/bin",
			}},
		})
	}))
	defer srv.Close()
	prevURL := releaseLatestURL
	releaseLatestURL = srv.URL
	defer func() { releaseLatestURL = prevURL }()
	if code := ap.runUpdateCmd(context.Background(), []string{"--check"}); code != 0 {
		t.Fatalf("expected update --check exit 0, got %d", code)
	}
}

func TestVisionImageAttachmentsAndResponsesConfig(t *testing.T) {
	dir := t.TempDir()
	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	if err := os.WriteFile(filepath.Join(dir, "shot.png"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	pasteDir := filepath.Join(dir, ".aurum", "pastes")
	if err := os.MkdirAll(pasteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pasteDir, "clip.webp"), png, 0o600); err != nil {
		t.Fatal(err)
	}

	ap := &app{cwd: dir, attached: []string{".aurum/pastes/clip.webp"}}
	promptText, blocks := ap.buildTurnInputs("inspect @shot.png please")
	if len(blocks) != 2 {
		t.Fatalf("expected 2 image blocks, got %d (%+v)", len(blocks), blocks)
	}
	if blocks[0].Type != "image" || blocks[0].Source == nil || blocks[0].Source.MediaType != "image/png" {
		t.Fatalf("unexpected first image block: %+v", blocks[0])
	}
	if blocks[1].Type != "image" || blocks[1].Source == nil || blocks[1].Source.MediaType != "image/webp" {
		t.Fatalf("unexpected second image block: %+v", blocks[1])
	}
	if !strings.Contains(promptText, "[attached image: shot.png (image/png") || strings.Contains(promptText, "<file path=\"shot.png\">") {
		t.Fatalf("unexpected image prompt text: %q", promptText)
	}

	spec := (config.CustomProvider{
		Type:    "openai-responses",
		BaseURL: "https://api.openai.com/v1",
		Model:   "gpt-5-codex",
		KeyEnv:  "OPENAI_API_KEY",
	}).Spec("codex")
	if spec.Kind != "openai" || spec.API != "responses" {
		t.Fatalf("unexpected custom responses spec: %+v", spec)
	}
}

func TestUpdateSHA256VerificationAndRollback(t *testing.T) {
	dir := t.TempDir()
	binPath := filepath.Join(dir, "aurum")
	if err := os.WriteFile(binPath, []byte("old-binary-v0.1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	newBin := []byte("new-binary-v0.2.0")
	sumBytes := sha256.Sum256(newBin)
	goodSum := hex.EncodeToString(sumBytes[:])
	badSum := strings.Repeat("0", 64)

	assetName := releaseBinaryName(runtime.GOOS, runtime.GOARCH)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bin":
			w.Write(newBin)
		case "/checksums.txt":
			w.Write([]byte(goodSum + "  " + assetName + "\n"))
		}
	}))
	defer srv.Close()

	// 1. Parse checksums.txt + fetchAssetSHA256
	gotSum, err := fetchAssetSHA256(context.Background(), srv.URL+"/checksums.txt", assetName)
	if err != nil || gotSum != goodSum {
		t.Fatalf("fetchAssetSHA256: got=%q want=%q err=%v", gotSum, goodSum, err)
	}

	// 2. Mismatched SHA-256 aborts before replacing old binary.
	if _, _, err := downloadVerifyAndReplace(context.Background(), srv.URL+"/bin", badSum, binPath, dir); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}
	cur, _ := os.ReadFile(binPath)
	if string(cur) != "old-binary-v0.1.0" {
		t.Fatalf("old binary should remain intact on mismatch, got %q", cur)
	}

	// 3. Matching SHA-256 creates backup and atomically replaces binary.
	bak, actual, err := downloadVerifyAndReplace(context.Background(), srv.URL+"/bin", gotSum, binPath, dir)
	if err != nil || actual != goodSum || bak == "" {
		t.Fatalf("downloadVerifyAndReplace failed: bak=%q actual=%q err=%v", bak, actual, err)
	}
	cur, _ = os.ReadFile(binPath)
	if string(cur) != string(newBin) {
		t.Fatalf("expected updated binary content, got %q", cur)
	}

	// 4. Rollback restores old binary cleanly.
	restoredFrom, err := rollbackBinary(binPath, dir)
	if err != nil || restoredFrom == "" {
		t.Fatalf("rollbackBinary failed: from=%q err=%v", restoredFrom, err)
	}
	cur, _ = os.ReadFile(binPath)
	if string(cur) != "old-binary-v0.1.0" {
		t.Fatalf("expected rolled back old binary, got %q", cur)
	}
}

func TestEvalAllCommand(t *testing.T) {
	dir := t.TempDir()
	ap := &app{
		cwd:    dir,
		base:   dir,
		router: router.New(nil),
	}
	// Smoke-test --all flag parsing & execution across router, safety, and offline harness.
	ap.evalCommand("--all")
}
