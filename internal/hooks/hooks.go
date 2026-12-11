// Package hooks executes configurable lifecycle hooks (pre_tool, post_edit,
// post_tool, pre_exit) and enforces protected path guards.
package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bhavik/aurum/internal/config"
)

const (
	EventPreTool  = "pre_tool"
	EventPostEdit = "post_edit"
	EventPostTool = "post_tool"
	EventPreExit  = "pre_exit"
)

// Info describes the event context passed to hooks via env vars and JSON stdin.
type Info struct {
	Tool    string          `json:"tool,omitempty"`
	File    string          `json:"file,omitempty"`
	Command string          `json:"command,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
	IsError bool            `json:"is_error,omitempty"`
}

// Result captures hook output and whether pre_tool blocked execution.
type Result struct {
	Blocked bool
	Reason  string
	Notes   []string
}

// Runner evaluates configured lifecycle hooks against a workspace.
type Runner struct {
	cfg config.HooksConfig
	cwd string
}

// New creates a Runner for cfg rooted at cwd.
func New(cfg config.HooksConfig, cwd string) *Runner {
	return &Runner{cfg: cfg, cwd: cwd}
}

// Update refreshes hook configuration at runtime.
func (r *Runner) Update(cfg config.HooksConfig) {
	if r != nil {
		r.cfg = cfg
	}
}

// Config returns the active hook configuration.
func (r *Runner) Config() config.HooksConfig {
	if r == nil {
		return config.HooksConfig{}
	}
	return r.cfg
}

// CheckProtected returns an error when path matches any protected_paths glob.
func (r *Runner) CheckProtected(path string) error {
	if r == nil || path == "" || len(r.cfg.ProtectedPaths) == 0 {
		return nil
	}
	rel := path
	if r.cwd != "" && filepath.IsAbs(path) {
		if p, err := filepath.Rel(r.cwd, path); err == nil {
			rel = p
		}
	}
	rel = filepath.ToSlash(filepath.Clean(rel))
	base := filepath.Base(rel)
	for _, pat := range r.cfg.ProtectedPaths {
		pat = strings.TrimSpace(filepath.ToSlash(pat))
		if pat == "" {
			continue
		}
		if matchPattern(pat, rel) || matchPattern(pat, base) {
			return fmt.Errorf("blocked by protected_paths rule %q (%s)", pat, rel)
		}
	}
	return nil
}

// Run executes all rules matching event and info.
func (r *Runner) Run(ctx context.Context, event string, info Info) Result {
	if r == nil {
		return Result{}
	}
	ExtractTarget(&info)

	if event == EventPreTool && (info.Tool == "write_file" || info.Tool == "edit_file") {
		if err := r.CheckProtected(info.File); err != nil {
			return Result{Blocked: true, Reason: err.Error()}
		}
	}

	rules := r.rulesFor(event)
	if len(rules) == 0 {
		return Result{}
	}
	payload, _ := json.Marshal(struct {
		Event string `json:"event"`
		Cwd   string `json:"cwd"`
		Info
	}{Event: event, Cwd: r.cwd, Info: info})

	var res Result
	for _, rule := range rules {
		if !ruleMatches(rule.Match, info) {
			continue
		}
		out, err := r.execRule(ctx, event, rule, info, payload)
		if err != nil {
			msg := strings.TrimSpace(out)
			if msg == "" {
				msg = err.Error()
			}
			if event == EventPreTool {
				res.Blocked = true
				res.Reason = fmt.Sprintf("pre_tool hook %q blocked call: %s", rule.Command, trunc(msg, 400))
				return res
			}
			res.Notes = append(res.Notes, fmt.Sprintf("[%s error: %s] %s", event, err, trunc(msg, 1200)))
			continue
		}
		if trimmed := strings.TrimSpace(out); trimmed != "" {
			res.Notes = append(res.Notes, fmt.Sprintf("[%s: %s] %s", event, rule.Command, trunc(trimmed, 1200)))
		}
	}
	return res
}

func (r *Runner) rulesFor(event string) []config.HookRule {
	switch event {
	case EventPreTool:
		return r.cfg.PreTool
	case EventPostEdit:
		return r.cfg.PostEdit
	case EventPostTool:
		return r.cfg.PostTool
	case EventPreExit:
		return r.cfg.PreExit
	default:
		return nil
	}
}

func (r *Runner) execRule(ctx context.Context, event string, rule config.HookRule, info Info, payload []byte) (string, error) {
	timeout := time.Duration(rule.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(tctx, "sh", "-c", rule.Command)
	if r.cwd != "" {
		cmd.Dir = r.cwd
	}
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Env = append(os.Environ(),
		"AURUM_EVENT="+event,
		"AURUM_TOOL="+info.Tool,
		"AURUM_FILE="+info.File,
		"AURUM_COMMAND="+info.Command,
		"AURUM_CWD="+r.cwd,
		fmt.Sprintf("AURUM_IS_ERROR=%v", info.IsError),
	)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

// ExtractTarget fills File and Command from Input JSON when unset.
func ExtractTarget(info *Info) {
	if len(info.Input) == 0 || (info.File != "" && info.Command != "") {
		return
	}
	var in struct {
		Path    string `json:"path"`
		File    string `json:"file"`
		Command string `json:"command"`
	}
	if json.Unmarshal(info.Input, &in) == nil {
		if info.File == "" {
			info.File = in.Path
			if info.File == "" {
				info.File = in.File
			}
		}
		if info.Command == "" {
			info.Command = in.Command
		}
	}
}

func ruleMatches(match string, info Info) bool {
	m := strings.TrimSpace(match)
	if m == "" || m == "*" {
		return true
	}
	for _, part := range strings.Split(m, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		switch {
		case strings.HasPrefix(p, "bash:"):
			needle := strings.TrimPrefix(p, "bash:")
			if info.Tool == "bash" && strings.Contains(info.Command, needle) {
				return true
			}
		case strings.HasPrefix(p, "file:"):
			glob := strings.TrimPrefix(p, "file:")
			if info.File != "" && (matchPattern(glob, filepath.ToSlash(info.File)) || matchPattern(glob, filepath.Base(info.File))) {
				return true
			}
		default:
			if ok, _ := filepath.Match(p, info.Tool); ok || p == info.Tool {
				return true
			}
		}
	}
	return false
}

func matchPattern(pat, val string) bool {
	if pat == val {
		return true
	}
	if strings.HasSuffix(pat, "/*") {
		dir := strings.TrimSuffix(pat, "/*")
		if val == dir || strings.HasPrefix(val, dir+"/") {
			return true
		}
	}
	if strings.HasPrefix(pat, "**/") {
		sub := strings.TrimPrefix(pat, "**/")
		if matchPattern(sub, val) || matchPattern(sub, filepath.Base(val)) {
			return true
		}
	}
	ok, _ := filepath.Match(pat, val)
	return ok
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
