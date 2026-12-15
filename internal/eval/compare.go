package eval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// CompareConfig configures a cross-harness comparison benchmark run.
type CompareConfig struct {
	Harnesses   []string // aurum | claude | codex | pi
	AurumBin    string
	AurumModel  string
	ClaudeModel string
	CodexModel  string
	PiProvider  string
	PiModel     string
	Timeout     time.Duration
}

// CompareTaskResult holds one harness's result on a shared coding task.
type CompareTaskResult struct {
	TaskID       string
	Harness      string
	Model        string
	Passed       bool
	Err          string
	Duration     time.Duration
	InputTokens  int
	CachedTokens int
	OutputTokens int
	CostUSD      float64
	ToolCalls    int
}

// HarnessSummary aggregates metrics for one CLI harness across all tasks.
type HarnessSummary struct {
	Harness      string
	Model        string
	Passed       int
	Total        int
	Duration     time.Duration
	InputTokens  int
	CachedTokens int
	OutputTokens int
	CostUSD      float64
	ToolCalls    int
	Results      []CompareTaskResult
}

// ComparisonReport compares multiple harnesses on identical isolated tasks.
type ComparisonReport struct {
	Summaries []HarnessSummary
	Duration  time.Duration
}

type compareTask struct {
	ID     string
	Prompt string
	Setup  func(dir string) error
	Verify func(dir, answer string) error
}

func sharedComparisonTasks() []compareTask {
	return []compareTask{
		{
			ID:     "fix-bug-and-test",
			Prompt: "Fix the bug in Sub inside calc.go so go test ./... passes cleanly. Reply briefly with what you changed.",
			Setup: func(dir string) error {
				if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/calc\n\ngo 1.21\n"), 0o644); err != nil {
					return err
				}
				if err := os.WriteFile(filepath.Join(dir, "calc.go"), []byte("package calc\n\nfunc Sub(a, b int) int {\n\treturn a + b\n}\n"), 0o644); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(dir, "calc_test.go"), []byte("package calc\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) {\n\tif got := Sub(9, 4); got != 5 {\n\t\tt.Fatalf(\"got %d want 5\", got)\n\t}\n}\n"), 0o644)
			},
			Verify: func(dir, _ string) error {
				cmd := exec.Command("go", "test", "./...")
				cmd.Dir = dir
				out, err := cmd.CombinedOutput()
				if err != nil {
					return fmt.Errorf("go test failed: %v (%s)", err, strings.TrimSpace(string(out)))
				}
				return nil
			},
		},
		{
			ID:     "search-and-patch",
			Prompt: "Find where MaxRetries is defined under cfg/ and update its value from 1 to 3. Verify no syntax errors.",
			Setup: func(dir string) error {
				if err := os.MkdirAll(filepath.Join(dir, "cfg"), 0o755); err != nil {
					return err
				}
				_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/cfgapp\n\ngo 1.21\n"), 0o644)
				_ = os.WriteFile(filepath.Join(dir, "cfg", "retry.go"), []byte("package cfg\n\nconst MaxRetries = 1\n"), 0o644)
				return os.WriteFile(filepath.Join(dir, "cfg", "other.go"), []byte("package cfg\n\nconst TimeoutSec = 30\n"), 0o644)
			},
			Verify: func(dir, _ string) error {
				raw, err := os.ReadFile(filepath.Join(dir, "cfg", "retry.go"))
				if err != nil || !strings.Contains(string(raw), "MaxRetries = 3") {
					return fmt.Errorf("cfg/retry.go does not contain MaxRetries = 3")
				}
				return nil
			},
		},
		{
			ID:     "log-error-hunt",
			Prompt: "Inspect logs/build.log (do not modify any files) and state the exact missing environment variable name causing the build error.",
			Setup: func(dir string) error {
				if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
					return err
				}
				var sb strings.Builder
				for i := 1; i <= 250; i++ {
					if i == 210 {
						sb.WriteString("2026-12-15 ERROR: missing TLS_CERT_PATH environment variable in worker\n")
					} else {
						fmt.Fprintf(&sb, "2026-12-15 INFO: compiling module unit #%03d status=ok duration=12ms\n", i)
					}
				}
				return os.WriteFile(filepath.Join(dir, "logs", "build.log"), []byte(sb.String()), 0o644)
			},
			Verify: func(_, answer string) error {
				if !strings.Contains(answer, "TLS_CERT_PATH") {
					return fmt.Errorf("missing TLS_CERT_PATH in final answer: %q", truncStr(answer, 120))
				}
				return nil
			},
		},
	}
}

// RunComparison runs identical tasks in fresh workspaces across the requested harnesses.
func RunComparison(ctx context.Context, cfg CompareConfig) ComparisonReport {
	tStart := time.Now()
	if cfg.Timeout <= 0 {
		cfg.Timeout = 90 * time.Second
	}
	if len(cfg.Harnesses) == 0 {
		cfg.Harnesses = []string{"aurum", "claude", "codex", "pi"}
	}
	tasks := sharedComparisonTasks()
	var rep ComparisonReport

	for _, h := range cfg.Harnesses {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		sum := HarnessSummary{Harness: h, Total: len(tasks)}
		for _, tc := range tasks {
			r := runCompareTask(ctx, cfg, h, tc)
			sum.Results = append(sum.Results, r)
			if r.Passed {
				sum.Passed++
			}
			if sum.Model == "" && r.Model != "" {
				sum.Model = r.Model
			}
			sum.Duration += r.Duration
			sum.InputTokens += r.InputTokens
			sum.CachedTokens += r.CachedTokens
			sum.OutputTokens += r.OutputTokens
			sum.CostUSD += r.CostUSD
			sum.ToolCalls += r.ToolCalls
		}
		rep.Summaries = append(rep.Summaries, sum)
	}
	rep.Duration = time.Since(tStart)
	return rep
}

func runCompareTask(ctx context.Context, cfg CompareConfig, harness string, tc compareTask) CompareTaskResult {
	dir, err := os.MkdirTemp("", "aurum-cmp-"+harness+"-*")
	if err != nil {
		return CompareTaskResult{TaskID: tc.ID, Harness: harness, Err: err.Error()}
	}
	defer os.RemoveAll(dir)
	if tc.Setup != nil {
		if err := tc.Setup(dir); err != nil {
			return CompareTaskResult{TaskID: tc.ID, Harness: harness, Err: err.Error()}
		}
	}

	tctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	cmd, parseFn, perr := buildHarnessCmd(tctx, cfg, harness, dir, tc.Prompt)
	if perr != nil {
		return CompareTaskResult{TaskID: tc.ID, Harness: harness, Err: perr.Error()}
	}
	t0 := time.Now()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	elapsed := time.Since(t0)

	parsed := parseFn(stdout.Bytes())
	res := CompareTaskResult{
		TaskID:       tc.ID,
		Harness:      harness,
		Model:        parsed.Model,
		Duration:     elapsed,
		InputTokens:  parsed.InputTokens,
		CachedTokens: parsed.CachedTokens,
		OutputTokens: parsed.OutputTokens,
		CostUSD:      parsed.CostUSD,
		ToolCalls:    parsed.ToolCalls,
	}
	if parsed.Duration > 0 {
		res.Duration = parsed.Duration
	}
	if parsed.Err != "" {
		res.Err = parsed.Err
		return res
	}
	if runErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = runErr.Error()
		}
		res.Err = truncStr(msg, 180)
		return res
	}
	if tc.Verify != nil {
		if verr := tc.Verify(dir, parsed.Text); verr != nil {
			res.Err = verr.Error()
			return res
		}
	}
	res.Passed = true
	return res
}

type parsedHarnessOut struct {
	Text         string
	Model        string
	Err          string
	InputTokens  int
	CachedTokens int
	OutputTokens int
	CostUSD      float64
	ToolCalls    int
	Duration     time.Duration
}

func buildHarnessCmd(ctx context.Context, cfg CompareConfig, harness, dir, prompt string) (*exec.Cmd, func([]byte) parsedHarnessOut, error) {
	switch harness {
	case "aurum":
		bin := cfg.AurumBin
		if bin == "" {
			if exe, err := os.Executable(); err == nil {
				bin = exe
			}
		}
		if bin == "" {
			var err error
			if bin, err = exec.LookPath("aurum"); err != nil {
				return nil, nil, err
			}
		}
		args := []string{"-mode", "code", "-approve", "edit", "-sandbox", "off", "-json"}
		if cfg.AurumModel != "" {
			args = append(args, "-model", cfg.AurumModel)
		}
		args = append(args, "-p", prompt)
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		return cmd, parseAurumJSON, nil

	case "claude":
		bin, err := findBin("claude", filepath.Join(os.Getenv("HOME"), ".local", "bin", "claude"))
		if err != nil {
			return nil, nil, err
		}
		args := []string{"-p", prompt, "--output-format", "json", "--dangerously-skip-permissions", "--no-session-persistence"}
		if cfg.ClaudeModel != "" {
			args = append(args, "--model", cfg.ClaudeModel)
		}
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		return cmd, parseClaudeJSON, nil

	case "codex":
		bin, err := findBin("codex")
		if err != nil {
			return nil, nil, err
		}
		args := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "-C", dir}
		if cfg.CodexModel != "" {
			args = append(args, "-m", cfg.CodexModel)
		}
		args = append(args, prompt)
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		return cmd, parseCodexJSONL, nil

	case "pi":
		bin, err := findBin("pi")
		if err != nil {
			return nil, nil, err
		}
		prov := cfg.PiProvider
		model := cfg.PiModel
		if prov == "" && model == "" {
			prov, model = "openai", "gpt-4o-mini"
		}
		args := []string{"-p", "--mode", "json", "--no-session", "--no-extensions", "--no-mcp", "--no-skills", "--offline"}
		if prov != "" {
			args = append(args, "--provider", prov)
		}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, prompt)
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		return cmd, parsePiJSONL, nil

	default:
		return nil, nil, fmt.Errorf("unknown harness %q (supported: aurum, claude, codex, pi)", harness)
	}
}

func findBin(name string, fallbacks ...string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, fb := range fallbacks {
		if fb != "" {
			if st, err := os.Stat(fb); err == nil && !st.IsDir() {
				return fb, nil
			}
		}
	}
	return "", fmt.Errorf("%s binary not found in PATH", name)
}

func parseAurumJSON(raw []byte) parsedHarnessOut {
	var out struct {
		Text       string  `json:"text"`
		Model      string  `json:"model"`
		Error      string  `json:"error"`
		CostUSD    float64 `json:"cost_usd"`
		DurationMs int64   `json:"duration_ms"`
		ToolCalls  int     `json:"tool_calls"`
		Usage      struct {
			In        int `json:"input_tokens"`
			Out       int `json:"output_tokens"`
			CacheRead int `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(raw), &out); err != nil {
		return parsedHarnessOut{Err: fmt.Sprintf("aurum json parse: %v", err)}
	}
	return parsedHarnessOut{
		Text:         out.Text,
		Model:        out.Model,
		Err:          out.Error,
		InputTokens:  out.Usage.In,
		CachedTokens: out.Usage.CacheRead,
		OutputTokens: out.Usage.Out,
		CostUSD:      out.CostUSD,
		ToolCalls:    out.ToolCalls,
		Duration:     time.Duration(out.DurationMs) * time.Millisecond,
	}
}

func parseClaudeJSON(raw []byte) parsedHarnessOut {
	// Claude may log a warning line before the single JSON result object.
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var out struct {
			Type         string  `json:"type"`
			Result       string  `json:"result"`
			IsError      bool    `json:"is_error"`
			DurationMs   int64   `json:"duration_ms"`
			TotalCostUSD float64 `json:"total_cost_usd"`
			NumTurns     int     `json:"num_turns"`
			Usage        struct {
				InputTokens     int `json:"input_tokens"`
				CacheReadTokens int `json:"cache_read_input_tokens"`
				OutputTokens    int `json:"output_tokens"`
			} `json:"usage"`
			ModelUsage map[string]struct {
				InputTokens  int     `json:"inputTokens"`
				OutputTokens int     `json:"outputTokens"`
				CacheRead    int     `json:"cacheReadInputTokens"`
				CostUSD      float64 `json:"costUSD"`
			} `json:"modelUsage"`
		}
		if json.Unmarshal([]byte(line), &out) != nil || out.Type != "result" {
			continue
		}
		var model string
		inTok, cacheTok, outTok := out.Usage.InputTokens, out.Usage.CacheReadTokens, out.Usage.OutputTokens
		cost := out.TotalCostUSD
		for m, mu := range out.ModelUsage {
			model = m
			if inTok == 0 {
				inTok = mu.InputTokens
			}
			if cacheTok == 0 {
				cacheTok = mu.CacheRead
			}
			if outTok == 0 {
				outTok = mu.OutputTokens
			}
			if cost == 0 {
				cost = mu.CostUSD
			}
			break
		}
		res := parsedHarnessOut{
			Text:         out.Result,
			Model:        model,
			InputTokens:  inTok,
			CachedTokens: cacheTok,
			OutputTokens: outTok,
			CostUSD:      cost,
			Duration:     time.Duration(out.DurationMs) * time.Millisecond,
		}
		if out.NumTurns > 1 {
			res.ToolCalls = out.NumTurns - 1
		}
		if out.IsError {
			res.Err = truncStr(out.Result, 180)
		}
		return res
	}
	return parsedHarnessOut{Err: "no result JSON found in claude output"}
}

func parseCodexJSONL(raw []byte) parsedHarnessOut {
	var res parsedHarnessOut
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev struct {
			Type string `json:"type"`
			Item *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
			Usage *struct {
				InputTokens       int `json:"input_tokens"`
				CachedInputTokens int `json:"cached_input_tokens"`
				OutputTokens      int `json:"output_tokens"`
			} `json:"usage"`
			Message string `json:"message"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "error", "turn.failed":
			if ev.Message != "" {
				res.Err = truncStr(ev.Message, 180)
			}
		case "item.completed":
			if ev.Item != nil {
				if ev.Item.Type == "agent_message" && ev.Item.Text != "" {
					res.Text = ev.Item.Text
				} else if ev.Item.Type != "" && ev.Item.Type != "reasoning" {
					res.ToolCalls++
				}
			}
		case "turn.completed":
			if ev.Usage != nil {
				res.InputTokens += ev.Usage.InputTokens
				res.CachedTokens += ev.Usage.CachedInputTokens
				res.OutputTokens += ev.Usage.OutputTokens
			}
		}
	}
	return res
}

func parsePiJSONL(raw []byte) parsedHarnessOut {
	var res parsedHarnessOut
	var durMs int64
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Message *struct {
				Role         string `json:"role"`
				Model        string `json:"model"`
				StopReason   string `json:"stopReason"`
				ErrorMessage string `json:"errorMessage"`
				DurationMs   int64  `json:"durationMs"`
				Content      []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
				Usage *struct {
					Input     int `json:"input"`
					Output    int `json:"output"`
					CacheRead int `json:"cacheRead"`
					Cost      *struct {
						Total float64 `json:"total"`
					} `json:"cost"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil || ev.Type != "message_end" || ev.Message == nil {
			continue
		}
		m := ev.Message
		if m.Model != "" {
			res.Model = m.Model
		}
		if m.StopReason == "error" && m.ErrorMessage != "" {
			res.Err = truncStr(m.ErrorMessage, 180)
		}
		durMs += m.DurationMs
		for _, c := range m.Content {
			switch c.Type {
			case "text":
				if c.Text != "" {
					res.Text = c.Text
				}
			case "toolCall":
				res.ToolCalls++
			}
		}
		if m.Usage != nil {
			res.InputTokens += m.Usage.Input
			res.CachedTokens += m.Usage.CacheRead
			res.OutputTokens += m.Usage.Output
			if m.Usage.Cost != nil {
				res.CostUSD += m.Usage.Cost.Total
			}
		}
	}
	res.Duration = time.Duration(durMs) * time.Millisecond
	return res
}

// FormatComparison renders a side-by-side summary table + per-task details.
func FormatComparison(rep ComparisonReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Cross-harness comparison benchmark (%s)\n", rep.Duration.Round(time.Millisecond))
	fmt.Fprintf(&b, "  %-8s %-20s %-6s %-8s %-10s %-10s %-10s %-9s\n",
		"HARNESS", "MODEL", "PASS", "TIME", "INPUT", "CACHED", "OUTPUT", "COST")
	for _, s := range rep.Summaries {
		model := s.Model
		if model == "" {
			model = "-"
		}
		if len(model) > 20 {
			model = model[:19] + "…"
		}
		cost := "-"
		if s.CostUSD > 0 {
			cost = fmt.Sprintf("$%.4f", s.CostUSD)
		}
		fmt.Fprintf(&b, "  %-8s %-20s %d/%-4d %-8s %-10d %-10d %-10d %-9s\n",
			s.Harness, model, s.Passed, s.Total, s.Duration.Round(time.Millisecond),
			s.InputTokens, s.CachedTokens, s.OutputTokens, cost)
	}
	for _, s := range rep.Summaries {
		fmt.Fprintf(&b, "\n%s tasks:\n", s.Harness)
		for _, r := range s.Results {
			mark := "PASS"
			extra := ""
			if !r.Passed {
				mark = "FAIL"
				if r.Err != "" {
					extra = " — " + r.Err
				}
			}
			fmt.Fprintf(&b, "  [%s] %-18s %s  in=%d cached=%d out=%d%s\n",
				mark, r.TaskID, r.Duration.Round(time.Millisecond),
				r.InputTokens, r.CachedTokens, r.OutputTokens, extra)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func truncStr(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}
