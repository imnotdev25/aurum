package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/memory"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/router"
	"github.com/bhavik/aurum/internal/tools"
	"github.com/bhavik/aurum/internal/tui"
	"github.com/bhavik/aurum/internal/ui"
)

var allStatusFields = []string{"model", "provider", "effort", "context", "cost", "tps", "time", "mode", "approve", "sandbox", "worktree", "branch", "cwd", "mcp", "tasks"}

func (ap *app) statusFields() []string {
	if len(ap.cfg.StatusLine) > 0 {
		return ap.cfg.StatusLine
	}
	return config.DefaultStatusLine()
}

func (ap *app) renderStatusLine() string {
	fields := ap.statusFields()
	var parts []string
	for _, f := range fields {
		if s := ap.statusSegment(strings.ToLower(strings.TrimSpace(f))); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ui.Dim(" · "))
}

func (ap *app) statusSegment(name string) string {
	switch name {
	case "model":
		if ap.agent == nil || ap.agent.Model == "" {
			return ui.Yellow("offline")
		}
		return ui.Gold(ap.agent.Model)
	case "provider":
		if ap.res.Spec.ID == "" {
			return ""
		}
		return ui.Dim(ap.res.Spec.ID)
	case "effort":
		eff := "off"
		if ap.agent != nil && ap.agent.Effort != "" {
			eff = ap.agent.Effort
		}
		if eff == "off" {
			return ui.Dim("effort:off")
		}
		return ui.Amber("effort:" + eff)
	case "context":
		if ap.agent == nil {
			return ""
		}
		pct := ap.agent.ContextPercent()
		win := ap.agent.ContextWindow
		if win <= 0 {
			win = 200_000
		}
		ci := ap.agent.Context()
		used := ci.Used()
		bar := contextBar(pct, 6)
		txt := fmt.Sprintf("ctx %s %d%% (%s/%s)", bar, pct, shortTok(used), shortTok(win))
		switch {
		case pct >= 80:
			return ui.Red(txt)
		case pct >= 60:
			return ui.Yellow(txt)
		default:
			return ui.Green(txt)
		}
	case "cost":
		if ap.agent == nil {
			return ""
		}
		if c := provider.EstimateCost(ap.agent.Model, ap.agent.Usage); c > 0 {
			return ui.Dim(fmt.Sprintf("$%.4f", c))
		}
		return ui.Dim("$0.00")
	case "tps":
		if ap.agent == nil || ap.agent.LastTPS <= 0 {
			return ""
		}
		return ui.Dim(fmt.Sprintf("%.1f tok/s", ap.agent.LastTPS))
	case "time":
		if ap.agent == nil || ap.agent.LastDuration <= 0 {
			return ""
		}
		return ui.Dim(fmt.Sprintf("%.2fs", ap.agent.LastDuration.Seconds()))
	case "mode":
		if ap.agent == nil {
			return "auto"
		}
		if ap.agent.ReadOnly {
			return ui.Yellow("plan")
		}
		if ap.agent.Pinned != "" {
			return ui.Cyan(ap.agent.Pinned)
		}
		if ap.agent.Last.Mode != "" {
			return ui.Dim("auto(") + ui.Cyan(ap.agent.Last.Mode) + ui.Dim(")")
		}
		return ui.Dim("auto")
	case "approve":
		if ap.agent == nil || ap.agent.Tools == nil {
			return ""
		}
		return ui.Dim("approve:" + or(string(ap.agent.Tools.Approve), "manual"))
	case "sandbox":
		if ap.agent == nil || ap.agent.Tools == nil || ap.agent.Tools.Sandbox == nil {
			return ""
		}
		return ui.Dim("sb:" + ap.agent.Tools.Sandbox.ProviderName())
	case "worktree":
		if ap.worktree == nil {
			return ""
		}
		return ui.Amber("wt:" + ap.worktree.Name)
	case "branch":
		if b := ap.gitBranch(); b != "" {
			return ui.Amber("⎇ " + b)
		}
		return ""
	case "cwd":
		return ui.Dim(filepath.Base(ap.cwd))
	case "mcp":
		if ap.agent == nil || ap.agent.MCP == nil {
			return ""
		}
		n := len(ap.agent.MCP.Connected())
		if n == 0 {
			return ""
		}
		return ui.Dim(fmt.Sprintf("mcp:%d", n))
	case "tasks":
		if ap.agent == nil || ap.agent.Tools == nil || ap.agent.Tools.Tasks == nil {
			return ""
		}
		if n := ap.agent.Tools.Tasks.Running(); n > 0 {
			return ui.Cyan(fmt.Sprintf("tasks:%d", n))
		}
		return ""
	}
	return ""
}

func contextBar(pct, width int) string {
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	fill := (pct * width) / 100
	return strings.Repeat("█", fill) + strings.Repeat("░", width-fill)
}

func shortTok(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return fmt.Sprint(n)
}

func (ap *app) gitBranch() string {
	if ap.branchAt.Add(3*time.Second).After(time.Now()) && ap.branchChecked {
		return ap.branchName
	}
	out, err := exec.Command("git", "-C", ap.cwd, "rev-parse", "--abbrev-ref", "HEAD").Output()
	ap.branchAt = time.Now()
	ap.branchChecked = true
	if err != nil {
		ap.branchName = ""
		return ""
	}
	ap.branchName = strings.TrimSpace(string(out))
	return ap.branchName
}

func (ap *app) setStatusLine(args string) {
	a := strings.TrimSpace(args)
	switch {
	case a == "":
		cur := ap.statusFields()
		opts := make([]string, 0, len(allStatusFields)+2)
		opts = append(opts, "reset (default)", "all")
		for _, f := range allStatusFields {
			mark := "[ ]"
			if slices.Contains(cur, f) {
				mark = "[x]"
			}
			opts = append(opts, mark+" toggle "+f)
		}
		pick, err := tools.Pick("status line (current: "+strings.Join(cur, ",")+")", opts, false)
		if err != nil {
			fmt.Println("status_line: " + strings.Join(cur, ", "))
			return
		}
		switch {
		case strings.HasPrefix(pick, "reset"):
			ap.cfg.StatusLine = nil
		case pick == "all":
			ap.cfg.StatusLine = slices.Clone(allStatusFields)
		default:
			field := strings.TrimSpace(strings.TrimPrefix(pick[4:], "toggle "))
			if slices.Contains(cur, field) {
				cur = slices.DeleteFunc(slices.Clone(cur), func(s string) bool { return s == field })
			} else {
				cur = append(slices.Clone(cur), field)
			}
			ap.cfg.StatusLine = cur
		}
	case a == "reset" || a == "default":
		ap.cfg.StatusLine = nil
	case a == "all":
		ap.cfg.StatusLine = slices.Clone(allStatusFields)
	default:
		var next []string
		for _, part := range strings.Split(strings.ReplaceAll(a, " ", ","), ",") {
			p := strings.ToLower(strings.TrimSpace(part))
			if p != "" && slices.Contains(allStatusFields, p) && !slices.Contains(next, p) {
				next = append(next, p)
			}
		}
		if len(next) == 0 {
			fmt.Println(ui.Yellow("valid fields: " + strings.Join(allStatusFields, ", ")))
			return
		}
		ap.cfg.StatusLine = next
	}
	ap.saveConfig()
	fmt.Println("status_line: " + strings.Join(ap.statusFields(), ", "))
}

func (ap *app) setEffort(args string) {
	levels := []string{"off", "low", "medium", "high", "max"}
	lvl := strings.ToLower(strings.TrimSpace(args))
	if lvl == "" {
		pick, err := tools.Pick("reasoning effort", levels, false)
		if err != nil {
			fmt.Println("effort: " + or(ap.agent.Effort, "off"))
			return
		}
		lvl = pick
	}
	if !slices.Contains(levels, lvl) {
		fmt.Println(ui.Yellow("effort must be one of: " + strings.Join(levels, ", ")))
		return
	}
	ap.agent.Effort = lvl
	ap.cfg.Effort = lvl
	ap.saveConfig()
	fmt.Println("effort: " + lvl)
}

func (ap *app) cycleMode() {
	order := append([]string{"auto"}, router.Modes...)
	cur := or(ap.agent.Pinned, "auto")
	idx := slices.Index(order, cur)
	next := order[(idx+1)%len(order)]
	if next == "auto" {
		ap.agent.Pinned = ""
	} else {
		ap.agent.Pinned = next
	}
	ap.agent.ReadOnly = false
	if next != cur {
		ap.agent.LearnTaste(memory.SignalReassign, "mode", next, cur+" -> "+next)
	}
	fmt.Println(ui.Dim("mode: " + next))
}

func (ap *app) completeInput(before string) ([]tui.Item, int) {
	if strings.HasPrefix(before, "/") && !strings.Contains(before, " ") {
		cmds := []tui.Item{
			{Text: "/help", Desc: "show commands", Submit: true},
			{Text: "/model", Desc: "switch model (id | provider/id | small)"},
			{Text: "/connect", Desc: "connect provider & API key", Submit: true},
			{Text: "/effort", Desc: "set reasoning effort (off..max)"},
			{Text: "/statusline", Desc: "configure status line fields"},
			{Text: "/mode", Desc: "pin chat, code, research, or auto"},
			{Text: "/approve", Desc: "set approval mode (manual, edit)"},
			{Text: "/sandbox", Desc: "set sandbox mode or provider"},
			{Text: "/plan", Desc: "toggle read-only plan mode", Submit: true},
			{Text: "/loop", Desc: "run recurring prompt (/loop 2m ...)"},
			{Text: "/goal", Desc: "autonomous verify-and-judge goal loop"},
			{Text: "/cron", Desc: "manage scheduled cron prompts"},
			{Text: "/add", Desc: "add mcp, provider, skill, or sandbox"},
			{Text: "/mcp", Desc: "list or login to MCP servers"},
			{Text: "/hooks", Desc: "manage lifecycle hooks & protected paths"},
			{Text: "/lsp", Desc: "check language servers & diagnostics"},
			{Text: "/worktree", Desc: "manage isolated git worktrees"},
			{Text: "/eval", Desc: "router calibration ECE & harness telemetry", Submit: true},
			{Text: "/agents", Desc: "list or run sub-agent workflows"},
			{Text: "/resume", Desc: "resume a saved session (or last)"},
			{Text: "/sessions", Desc: "resume a saved session", Submit: true},
			{Text: "/compact", Desc: "summarize conversation", Submit: true},
			{Text: "/scroll", Desc: "scroll through session responses", Submit: true},
			{Text: "/memory", Desc: "inspect project/global/episodic/taste memory"},
			{Text: "/taste", Desc: "inspect or distill learned user taste"},
			{Text: "/pin", Desc: "pin invariant across compaction"},
			{Text: "/diff", Desc: "show uncommitted git diff", Submit: true},
			{Text: "/undo", Desc: "revert last turn edits", Submit: true},
			{Text: "/clear", Desc: "start a new session", Submit: true},
			{Text: "/doctor", Desc: "check environment status", Submit: true},
			{Text: "/quit", Desc: "exit aurum", Submit: true},
		}
		var out []tui.Item
		for _, c := range cmds {
			if strings.HasPrefix(c.Text, before) {
				out = append(out, c)
			}
		}
		return out, 0
	}
	if idx := strings.LastIndex(before, "@"); idx >= 0 && (idx == 0 || before[idx-1] == ' ') {
		prefix := strings.ToLower(before[idx+1:])
		var out []tui.Item
		for _, f := range listWorkspaceFiles(ap.cwd, 60) {
			if prefix == "" || strings.Contains(strings.ToLower(f), prefix) {
				out = append(out, tui.Item{Text: "@" + f, Desc: "attach file"})
			}
			if len(out) >= 8 {
				break
			}
		}
		return out, idx
	}
	return nil, 0
}

func listWorkspaceFiles(root string, limit int) []string {
	var out []string
	entries, _ := filepath.Glob(filepath.Join(root, "*"))
	for _, p := range entries {
		base := filepath.Base(p)
		if strings.HasPrefix(base, ".") {
			continue
		}
		out = append(out, base)
		if len(out) >= limit {
			break
		}
	}
	return out
}
