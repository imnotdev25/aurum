// Package ui holds terminal styling: the gold palette, the animated banner,
// the spinner and help text. Everything degrades to plain text when stdout is
// not a terminal or NO_COLOR is set.
package ui

import (
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"time"
)

var Color = os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && IsTTY(os.Stdout)

func IsTTY(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func wrap(code, s string) string {
	if !Color {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

func Dim(s string) string     { return wrap("2", s) }
func Bold(s string) string    { return wrap("1", s) }
func Gold(s string) string    { return wrap("38;5;220", s) }
func Amber(s string) string   { return wrap("38;5;178", s) }
func Cyan(s string) string    { return wrap("36", s) }
func Blue(s string) string    { return wrap("38;5;75", s) }
func Teal(s string) string    { return wrap("38;5;43", s) }
func Magenta(s string) string { return wrap("38;5;177", s) }
func Purple(s string) string  { return wrap("38;5;141", s) }
func Red(s string) string     { return wrap("31", s) }
func Yellow(s string) string  { return wrap("33", s) }
func Green(s string) string   { return wrap("32", s) }

// UserLabel returns the styled speaker label for user turns, distinct from body text.
func UserLabel() string {
	if !Color {
		return "◆ You:"
	}
	return "\033[1;38;5;81;48;5;235m ◆ You \033[0m" + Dim(" ▸")
}

// AssistantLabel returns the styled speaker label for Aurum turns, distinct from response text.
func AssistantLabel() string {
	if !Color {
		return "✦ Aurum:"
	}
	return "\033[1;38;5;220;48;5;235m ✦ Aurum \033[0m" + Gold(" ▸")
}

// SkillBadge formats active skills with a distinct emoji and badge color.
func SkillBadge(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("🧩 %s %s", Magenta("skills:"), Bold(Purple(strings.Join(names, ", "))))
}

// ToolStyle returns an emoji icon and colored display name for a built-in or MCP tool.
func ToolStyle(name string) (emoji, styled string) {
	switch {
	case strings.HasPrefix(name, "mcp__"):
		return "🔌", Purple(name)
	case name == "read_file" || name == "list_dir":
		return "📖", Blue(name)
	case name == "code_tree" || name == "bm25_search" || name == "grep" || name == "find_files" || name == "lsp":
		return "🔍", Cyan(name)
	case name == "write_file" || name == "edit_file":
		return "✏️", Gold(name)
	case name == "bash" || name == "task_output" || name == "task_kill":
		return "⚡", Yellow(name)
	case name == "git":
		return "🌿", Green(name)
	case name == "web_search" || name == "fetch_url":
		return "🌐", Teal(name)
	case name == "remember" || name == "recall":
		return "🧠", Magenta(name)
	case name == "todo_write" || name == "task_manager":
		return "📋", Amber(name)
	case name == "ask_user":
		return "❓", Cyan(name)
	case name == "load_pack":
		return "📦", Amber(name)
	case name == "spawn_agent":
		return "🤖", Purple(name)
	case name == "goal_done":
		return "🏁", Green(name)
	default:
		return "🔧", Cyan(name)
	}
}

// ToolCallLine formats a tool invocation with category emoji, colored name, and dimmed arguments.
func ToolCallLine(name, args string) string {
	emoji, styled := ToolStyle(name)
	if args == "" {
		return fmt.Sprintf("%s %s", emoji, Bold(styled))
	}
	return fmt.Sprintf("%s %s %s", emoji, Bold(styled), Dim(args))
}

// ToolResultSummary formats a concise, color-coded tool output summary line.
func ToolResultSummary(isErr bool, output string) string {
	if isErr {
		line, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
		if len(line) > 160 {
			line = line[:160] + "…"
		}
		return "  " + Red("❌ "+line)
	}
	lines := strings.Count(output, "\n") + 1
	size := len(output)
	sizeStr := fmt.Sprintf("%dB", size)
	if size >= 1024 {
		sizeStr = fmt.Sprintf("%.1fKB", float64(size)/1024.0)
	}
	return "  " + Green("✓") + " " + Teal(fmt.Sprintf("%d lines · %s", lines, sizeStr))
}

// gold ramp, light to deep, as 256-colour codes
var ramp = []int{230, 229, 228, 227, 221, 220, 214, 178, 172, 136, 172, 178, 214, 220, 221}

// Gradient colours each rune along the ramp; offset slides the shine.
func Gradient(s string, offset int) string {
	if !Color {
		return s
	}
	var b strings.Builder
	i := 0
	for _, r := range s {
		if r == ' ' {
			b.WriteRune(r)
			i++
			continue
		}
		fmt.Fprintf(&b, "\033[38;5;%dm%c", ramp[(i/2+offset)%len(ramp)], r)
		i++
	}
	b.WriteString("\033[0m")
	return b.String()
}

var logo = []string{
	`   ◇    ₇₉Au · aurum agentic harness`,
	`  ╱│╲   minimal tokens · AST + BM25 · MCP + ACP`,
	` ◇─┴─◇  normal · code · research · autonomous loops`,
}

// Banner draws the minimalist agentic logo with a short gold shimmer, then the status lines.
func Banner(w io.Writer, status [][2]string) {
	frames := 1
	if Color {
		frames = 10
	}
	for f := 0; f < frames; f++ {
		if f > 0 {
			fmt.Fprintf(w, "\033[%dA", len(logo))
		}
		for _, l := range logo {
			fmt.Fprintf(w, "\r%s\033[K\n", Gradient(l, f))
		}
		if frames > 1 {
			time.Sleep(30 * time.Millisecond)
		}
	}
	fmt.Fprintln(w)
	for _, kv := range status {
		fmt.Fprintf(w, "  %s %s\n", Amber(fmt.Sprintf("%-9s", kv[0])), kv[1])
	}
	fmt.Fprintf(w, "\n  %s\n", Dim("/help · /scroll · /loop · /goal · /add · @file · !cmd · F2/Alt-M mouse"))
}

var (
	goldFrames = []string{
		"✦ ◇ ✧",
		"✧ ◈ ✦",
		"✶ ◆ ✶",
		"✸ ❖ ✸",
		"✺ ◇ ✺",
		"☉ ★ ☉",
		"✸ ◆ ✸",
		"✶ ◈ ✶",
		"❖ ✧ ❖",
	}
	thinkin = []string{
		"assaying",
		"smelting",
		"refining gold",
		"panning for context",
		"forging",
		"casting",
		"gilding",
		"crystallizing",
		"prospecting",
		"cupelling",
		"transmuting",
		"tempering",
		"polishing",
	}
)

// Thinking returns a random gold-themed progress word.
func Thinking() string { return thinkin[rand.IntN(len(thinkin))] }

// ThinkingCycle returns a rotating gold-themed progress verb for tick so
// long-running operations cycle smoothly through multiple aurum motifs.
func ThinkingCycle(tick, seed int) string {
	idx := (seed + tick/15) % len(thinkin)
	return thinkin[idx]
}

// SpinFrame renders one animated gold/aurum processing frame at tick.
func SpinFrame(msg string, tick, seed int, elapsed time.Duration) string {
	label := msg
	if label == "" {
		label = ThinkingCycle(tick, seed)
	}
	glyph := Gradient(goldFrames[tick%len(goldFrames)], tick)
	badge := Bold(Gold("₇₉Au"))
	bar := goldPulseBar(tick, 9)
	el := Dim(fmt.Sprintf("%.1fs", elapsed.Seconds()))
	if !Color {
		return fmt.Sprintf("✦ Au · %s · %.1fs", label, elapsed.Seconds())
	}
	return fmt.Sprintf("%s %s %s %s %s", glyph, badge, shimmer(label, tick), bar, el)
}

// Spin shows a gold-themed animated status line until the returned stop func is called.
// It is a no-op when colour/TTY output is off, so logs stay clean.
func Spin(w io.Writer, msg string) func() {
	if !Color {
		return func() {}
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	start := time.Now()
	seed := rand.IntN(len(thinkin))
	go func() {
		defer wg.Done()
		t := time.NewTicker(80 * time.Millisecond)
		defer t.Stop()
		for i := 0; ; i++ {
			fmt.Fprintf(w, "\r\033[K%s", SpinFrame(msg, i, seed, time.Since(start)))
			select {
			case <-done:
				fmt.Fprint(w, "\r\033[K")
				return
			case <-t.C:
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(done); wg.Wait() }) }
}

func goldPulseBar(tick, width int) string {
	pos := tick % (width * 2)
	if pos >= width {
		pos = width*2 - 1 - pos
	}
	var b strings.Builder
	for i := 0; i < width; i++ {
		switch i {
		case pos:
			b.WriteString("\033[38;5;230m◆\033[0m")
		case pos - 1, pos + 1:
			b.WriteString("\033[38;5;220m━\033[0m")
		default:
			b.WriteString("\033[38;5;136m─\033[0m")
		}
	}
	return b.String()
}

// shimmer moves a bright highlight across the message.
func shimmer(msg string, tick int) string {
	rs := []rune(msg)
	pos := tick % (len(rs) + 6)
	var b strings.Builder
	for i, r := range rs {
		c := 136
		switch d := pos - i; {
		case d == 0:
			c = 230
		case d == 1 || d == -1:
			c = 221
		case d == 2 || d == -2:
			c = 178
		}
		fmt.Fprintf(&b, "\033[38;5;%dm%c", c, r)
	}
	b.WriteString("\033[0m")
	return b.String()
}

// Help returns CLI and slash-command usage text.
func Help() string {
	return strings.TrimSpace(`
Usage:
  aurum [flags]                              interactive REPL
  aurum -p "prompt"                          one-shot prompt (-json for JSON output)
  aurum goal "objective"                     run autonomous verify-and-judge goal loop
  aurum add <mcp|provider|skill|sandbox>     configure MCP, provider, skill, or sandbox
  aurum add skill <name> [--global]          install project skill or global (~/.agents/skills)
  aurum mcp serve [--read-only]              expose aurum built-in tools as an MCP stdio server
  aurum export [id|last] [--format fmt]      export session to html, markdown, or jsonl
  aurum acp                                  run as an Agent Client Protocol (ACP) stdio server
  aurum cron                                 run due scheduled cron prompts once
  aurum route "text"                         print routing decision (offline)
  aurum eval [dataset.txt]                   evaluate router accuracy & ECE calibration
  aurum queue [status|backend|trigger]       inspect or trigger local/Hatchet queue jobs
  aurum completion <bash|zsh|fish>           generate shell completions
  aurum update [--check|--source]            update aurum from GitHub releases or source
  aurum version                              print aurum version
  aurum doctor                               check providers, tools, sandbox, and search backends
  aurum models                               list models for the active provider

Slash commands:
  /help, /?               show this help
  /mode [m]               switch mode (normal, code, research, auto)
  /approve [m]            approval mode (manual, edit, auto via onnx/clef/jev/local)
  /harness [cmd]          customize system prompts, top-K tools, and harness components
  /safety [cmd]           configure auto-mode harmful action classifier (onnx, clef, jev, local)
  /plan                   toggle read-only plan mode
  /sandbox [mode|prov]    configure sandbox mode or provider (local, docker, daytona, modal, e2b, nebius, brickie)
  /worktree [cmd]         manage isolated git worktrees (new, diff, merge, drop)
  /btw <question>         ask a quick side question without interrupting the active run
  /queue [cmd]            inspect/manage local FIFO queue & Hatchet (Cloud/self-hosted) jobs
  /cron [add|list|rm]     manage scheduled prompts (local or --hatchet)
  /hooks [cmd]            manage lifecycle hooks, protected paths, and agent hooks
  /agenthooks [cmd]       post-turn prompt hooks (/hooks agent add <name> --paths <p> <prompt>)
  /tasks [cmd]            manage persistent project tasks (.aurum/tasks.json) & bg tasks
  /lsp [status|diag]      inspect language servers or run diagnostics
  /loop <dur> <prompt>    run recurring agent prompt (/loop stop to end)
  /goal <objective>       autonomous plan/act/verify/judge loop
  /mcp                    list/manage MCP servers
  /agents [run|workflow]  list or run sub-agent workflows
  /add                    add MCP, provider, skill, or sandbox interactively
  /skills                 list loaded skills
  /memory [query]         inspect project/global/episodic/taste memory
  /taste [show|distill]   inspect or distill learned user taste (.aurum/TASTE.md)
  /connect                choose provider & API key
  /model [id|small|list]  switch main/small model (supports provider/model)
  /effort [level]         set reasoning effort (off, low, medium, high, max)
  /statusline [fields]    configure bottom status line widgets
  /verbose                toggle detailed tool/thinking output
  /files                  attach files (@path also works)
  /compact                summarize conversation to free context
  /scroll                 scroll through session responses (or PgUp / wheel up)
  /pin [note|list|clear]  pin invariants preserved across compaction
  /diff                   show uncommitted git diff
  /undo                   revert last turn's file edits
  /sessions               resume a saved session
  /clear, /new            start a new session
  /cost                   show token usage
  /budget [usd|off]       set or inspect per-session USD cost limit
  /export [fmt] [path]    export conversation to html, markdown, or jsonl
  /context [rm|edit]      inspect token breakdown, drop or edit messages
  /style [name]           set output style (concise, explanatory, learning)
  /config [show|set]      inspect or update config.toml settings
  /edit                   rewind and edit an earlier prompt (or Esc Esc)
  /update [--check]       check for or install the latest release
  /eval [file]            router calibration ECE & harness token-savings telemetry
  /todo                   show session todo list
  /init                   generate AGENTS.md for this repo
  /doctor                 check environment status
  /quit                   exit
`)
}
