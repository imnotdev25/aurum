package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

type Verdict int

const (
	Allow Verdict = iota
	Ask
	Block
)

var blocked = []*regexp.Regexp{
	regexp.MustCompile(`\brm\s+(-[a-zA-Z]*r[a-zA-Z]*f|-[a-zA-Z]*f[a-zA-Z]*r)[a-zA-Z]*\s+(/|~|\$HOME)(\s|/?$|/\*)`),
	regexp.MustCompile(`\bmkfs(\.\w+)?\b|\bdd\s+.*of=/dev/`),
	regexp.MustCompile(`:\(\)\s*\{\s*:\|:&\s*\};:`),
	regexp.MustCompile(`\b(curl|wget)\b[^|]*\|\s*(sudo\s+)?(ba|z)?sh\b`),
	regexp.MustCompile(`>\s*/dev/(sd|disk|nvme)`),
}

var risky = []*regexp.Regexp{
	regexp.MustCompile(`\brm\s+-[a-zA-Z]*[rf]`),
	regexp.MustCompile(`\bgit\s+(push\s+.*(-f\b|--force)|reset\s+--hard|clean\s+-[a-zA-Z]*f|branch\s+-D|checkout\s+--\s)`),
	regexp.MustCompile(`\b(sudo|chmod\s+-R|chown\s+-R|kubectl\s+delete|terraform\s+(apply|destroy)|docker\s+system\s+prune)\b`),
	regexp.MustCompile(`(?i)\b(drop\s+(table|database)|truncate\s+table)\b`),
	regexp.MustCompile(`\b(npm|pnpm|yarn)\s+publish\b|\bcargo\s+publish\b`),
}

// Guard classifies a shell command. Patterns are a backstop, not a sandbox:
// run untrusted repos in a container.
func Guard(cmd string) Verdict {
	for _, re := range blocked {
		if re.MatchString(cmd) {
			return Block
		}
	}
	for _, re := range risky {
		if re.MatchString(cmd) {
			return Ask
		}
	}
	return Allow
}

var bashTool = Tool{
	Name: "bash", Pack: "shell", Refine: "select",
	Description: "Run a shell command in the workspace (OS-sandboxed when enabled). Destructive commands need user approval. Set background=true for servers, watchers and long builds, then poll with task_output.",
	Schema: obj([]string{"command"}, map[string]any{
		"command":     str("Command to run with sh -c"),
		"timeout_sec": intp("Timeout in seconds (default 120, max 600; ignored in background)"),
		"background":  boolp("Run detached as a task; returns a task id"),
	}),
	Run: func(ctx context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct {
			Command    string
			TimeoutSec int  `json:"timeout_sec"`
			Background bool `json:"background"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		v := Guard(in.Command)
		if v == Allow && (tc.HighRisk || tc.Approve == ApproveManual) {
			v = Ask
		}
		switch v {
		case Block:
			return "", fmt.Errorf("blocked by safety guard: %q", in.Command)
		case Ask:
			if err := tc.Authorize("shell", in.Command, "Run: "+in.Command); err != nil {
				return "", err
			}
		}
		if in.Background {
			if tc.Tasks == nil {
				return "", fmt.Errorf("background tasks are not available here")
			}
			t, err := tc.Tasks.StartShell(in.Command, func(c context.Context) *exec.Cmd { return tc.Sandbox.Cmd(c, tc.Cwd, in.Command) })
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("started task %s (log %s). Check it with task_output.", t.ID, t.Log), nil
		}
		if tc.Sandbox != nil && tc.Sandbox.IsRemote() {
			tctx, cancel := context.WithTimeout(ctx, time.Duration(clamp(in.TimeoutSec, 120, 600))*time.Second)
			defer cancel()
			return tc.Sandbox.Run(tctx, tc.Cwd, in.Command)
		}
		return runExec(ctx, clamp(in.TimeoutSec, 120, 600), func(c context.Context) *exec.Cmd {
			return tc.Sandbox.Cmd(c, tc.Cwd, in.Command)
		})
	},
}

var taskOutputTool = Tool{
	Name: "task_output", Pack: "shell", Refine: "select",
	Description: "Show the status and recent log of a background task, or list tasks when id is empty.",
	Schema: obj(nil, map[string]any{
		"id":   str("Task id, e.g. t3"),
		"tail": intp("Bytes from the end of the log (default 8000)"),
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct {
			ID   string
			Tail int
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		if tc.Tasks == nil {
			return "", fmt.Errorf("background tasks are not available here")
		}
		if in.ID == "" {
			var b strings.Builder
			for _, t := range tc.Tasks.List() {
				fmt.Fprintf(&b, "%s %-7s %-6s %s\n", t.ID, t.Status, t.Kind, t.Title)
			}
			return or(b.String(), "no tasks"), nil
		}
		return tc.Tasks.Output(in.ID, in.Tail)
	},
}

var taskKillTool = Tool{
	Name: "task_kill", Pack: "shell",
	Description: "Stop a running background task.",
	Schema:      obj([]string{"id"}, map[string]any{"id": str("Task id")}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct{ ID string }
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		if tc.Tasks == nil {
			return "", fmt.Errorf("background tasks are not available here")
		}
		if err := tc.Tasks.Kill(in.ID); err != nil {
			return "", err
		}
		return "killed " + in.ID, nil
	},
}

var gitReadOnly = []string{"status", "diff", "log", "show", "blame", "branch", "remote", "rev-parse", "ls-files", "shortlog", "describe", "tag"}

var gitTool = Tool{
	Name: "git", Pack: "git", Refine: "select",
	Description: "Run a read-only git subcommand (status, diff, log, show, blame, branch, ...). Use bash for writes.",
	Schema: obj([]string{"args"}, map[string]any{
		"args": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Arguments, e.g. [\"log\", \"-5\", \"--oneline\"]"},
	}),
	Run: func(ctx context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct{ Args []string }
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		if len(in.Args) == 0 || !slices.Contains(gitReadOnly, in.Args[0]) {
			return "", fmt.Errorf("git tool is read-only; allowed: %s", strings.Join(gitReadOnly, ", "))
		}
		args := append([]string{"--no-pager", "-c", "color.ui=never"}, in.Args...)
		return runCmd(ctx, tc.Cwd, 60, "git", args...)
	},
}

func runCmd(ctx context.Context, dir string, timeoutSec int, name string, args ...string) (string, error) {
	return runExec(ctx, timeoutSec, func(c context.Context) *exec.Cmd {
		cmd := exec.CommandContext(c, name, args...)
		cmd.Dir = dir
		return cmd
	})
}

func runExec(ctx context.Context, timeoutSec int, mk func(context.Context) *exec.Cmd) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()
	cmd := mk(ctx)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	res := out.String()
	if ctx.Err() == context.DeadlineExceeded {
		return res, fmt.Errorf("timed out after %ds", timeoutSec)
	}
	if err != nil {
		return fmt.Sprintf("%s\n[exit: %v]", res, err), nil // non-zero exit is information, not a tool failure
	}
	return or(res, "(no output)"), nil
}

func clamp(v, def, maxv int) int {
	if v <= 0 {
		return def
	}
	return min(v, maxv)
}
