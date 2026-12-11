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

func Dim(s string) string    { return wrap("2", s) }
func Bold(s string) string   { return wrap("1", s) }
func Gold(s string) string   { return wrap("38;5;220", s) }
func Amber(s string) string  { return wrap("38;5;178", s) }
func Cyan(s string) string   { return wrap("36", s) }
func Red(s string) string    { return wrap("31", s) }
func Yellow(s string) string { return wrap("33", s) }
func Green(s string) string  { return wrap("32", s) }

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
	`   ◇    aurum · agentic harness`,
	`  ╱│╲   minimal tokens · AST + BM25 · MCP + ACP`,
	` ◇─┴─◇  chat · code · research · autonomous loops`,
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
	fmt.Fprintf(w, "\n  %s\n", Dim("/help · /loop · /goal · /add · @file · !cmd · ctrl-c cancels"))
}

var (
	sparks  = []string{"✦", "✧", "✶", "✷", "✸", "✹", "✺", "✹", "✸", "✷", "✶", "✧"}
	thinkin = []string{"prospecting", "panning for context", "smelting", "assaying", "thinking", "refining"}
)

// Thinking returns a random gold-themed progress word.
func Thinking() string { return thinkin[rand.IntN(len(thinkin))] }

// Spin shows an animated status line until the returned stop func is called.
// It is a no-op when colour/TTY output is off, so logs stay clean.
func Spin(w io.Writer, msg string) func() {
	if !Color {
		return func() {}
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	start := time.Now()
	go func() {
		defer wg.Done()
		t := time.NewTicker(80 * time.Millisecond)
		defer t.Stop()
		for i := 0; ; i++ {
			fmt.Fprintf(w, "\r\033[K%s %s %s", Gold(sparks[i%len(sparks)]), shimmer(msg, i), Dim(fmt.Sprintf("%.0fs", time.Since(start).Seconds())))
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
  aurum acp                                  run as an Agent Client Protocol (ACP) stdio server
  aurum cron                                 run due scheduled cron prompts once
  aurum route "text"                         print routing decision (offline)
  aurum eval [dataset.txt]                   evaluate router accuracy & ECE calibration
  aurum doctor                               check providers, tools, sandbox, and search backends
  aurum models                               list models for the active provider

Slash commands:
  /help, /?               show this help
  /mode [m]               switch mode (chat, code, research, auto)
  /approve [m]            approval mode (manual, edit)
  /plan                   toggle read-only plan mode
  /sandbox [mode|prov]    configure sandbox mode or provider (local, docker, daytona, modal, e2b, nebius)
  /worktree [cmd]         manage isolated git worktrees (new, diff, merge, drop)
  /hooks [cmd]            manage lifecycle hooks (pre_tool, post_edit, post_tool, pre_exit, protect)
  /lsp [status|diag]      inspect language servers or run diagnostics
  /loop <dur> <prompt>    run recurring agent prompt (/loop stop to end)
  /goal <objective>       autonomous plan/act/verify/judge loop
  /cron [add|list|rm]     manage scheduled prompts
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
  /eval [file]            router calibration ECE & harness token-savings telemetry
  /todo                   show task list
  /init                   generate AGENTS.md for this repo
  /doctor                 check environment status
  /quit                   exit
`)
}
