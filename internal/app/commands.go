package app

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bhavik/aurum/internal/agent"
	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/eval"
	"github.com/bhavik/aurum/internal/hooks"
	"github.com/bhavik/aurum/internal/lsp"
	"github.com/bhavik/aurum/internal/memory"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/router"
	"github.com/bhavik/aurum/internal/runtime"
	"github.com/bhavik/aurum/internal/safety"
	"github.com/bhavik/aurum/internal/sandbox"
	"github.com/bhavik/aurum/internal/skills"
	"github.com/bhavik/aurum/internal/tasks"
	"github.com/bhavik/aurum/internal/tools"
	"github.com/bhavik/aurum/internal/tui"
	"github.com/bhavik/aurum/internal/ui"
)

const initPrompt = `Explore this repository and write AGENTS.md at its root (update it if it exists). Include: what the project does, directory layout, build/test/lint/run commands (verified from config files), code conventions, and gotchas. Keep it under 150 lines; facts only.`

// command runs a slash command and reports whether the REPL should exit.
func (ap *app) command(name, args string) bool {
	a := ap.agent
	switch name {
	case "quit", "exit", "q":
		if ap.loopCancel != nil {
			ap.loopCancel()
		}
		return true
	case "loop":
		ap.loopCommand(args)
	case "goal":
		if args == "" {
			fmt.Println("usage: /goal <objective>")
			break
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		ap.runGoal(ctx, args)
	case "cron":
		ap.cronCommand(args)
	case "help", "?":
		fmt.Println(ui.Help())
		if len(ap.commands) > 0 {
			names := make([]string, 0, len(ap.commands))
			for n := range ap.commands {
				names = append(names, "/"+n)
			}
			slices.Sort(names)
			fmt.Println("\nCustom commands\n  " + strings.Join(names, "  "))
		}
	case "mode":
		prev := or(a.Pinned, "auto")
		m := args
		if m == "" {
			m, _ = tools.Pick("mode", append(slices.Clone(router.Modes), "auto"), false)
		}
		if m != "" && m != "auto" {
			m = router.NormalizeMode(m)
		}
		switch {
		case m == "auto":
			a.Pinned = ""
		case slices.Contains(router.Modes, m):
			a.Pinned = m
		default:
			fmt.Println(ui.Yellow("unknown mode " + m))
		}
		next := or(a.Pinned, "auto")
		if next != prev {
			a.LearnTaste(memory.SignalReassign, "mode", next, prev+" -> "+next)
		}
		fmt.Println("mode: " + next)
	case "plan":
		a.ReadOnly = !a.ReadOnly
		fmt.Printf("plan mode: %v\n", a.ReadOnly)
	case "approve":
		ap.setApprove(args)
	case "effort":
		ap.setEffort(args)
	case "statusline":
		ap.setStatusLine(args)
	case "verbose":
		a.Verbose = !a.Verbose
		ap.cfg.Verbose = a.Verbose
		ap.saveConfig()
		fmt.Printf("verbose: %v\n", a.Verbose)
	case "sandbox":
		ap.setSandbox(args)
	case "add":
		ap.interactiveAdd(args)
	case "mcp":
		ap.mcpCommand(args)
	case "hooks", "hook":
		ap.hooksCommand(args)
	case "agenthooks", "agent-hooks":
		ap.agentHooksCommand(args)
	case "tasks", "task":
		ap.tasksCommand(args)
	case "lsp":
		ap.lspCommand(args)
	case "worktree", "wt":
		ap.worktreeCommand(args)
	case "eval":
		ap.evalCommand(args)
	case "btw":
		ap.btwCommand(args)
	case "queue", "q-status":
		ap.queueCommand(args)
	case "harness", "prompt":
		ap.harnessCommand(args)
	case "safety":
		ap.harnessCommand("safety " + args)
	case "skills":
		ap.skillsCommand(args)
	case "memory":
		ap.memoryCommand(args)
	case "taste":
		ap.tasteCommand(args)
	case "files":
		files, _ := tools.PickFiles(ap.cwd)
		ap.attached = append(ap.attached, files...)
		fmt.Println("attached: " + strings.Join(ap.attached, ", "))
	case "compact":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := a.Compact(ctx); err != nil {
			fmt.Println(ui.Red("compact: ") + err.Error())
		}
	case "undo":
		files, err := a.Undo()
		if err != nil {
			fmt.Println(ui.Yellow(err.Error()))
			break
		}
		fmt.Printf("undid last turn; restored %d file(s)\n", len(files))
		for _, f := range files {
			fmt.Println("  " + f)
		}
	case "clear", "new":
		a.SnapshotEpisodeAsync()
		a.Clear()
		fmt.Println("new session")
	case "fork":
		ap.forkSession(args)
	case "search":
		ap.searchSessionsCommand(args)
	case "sessions", "resume":
		if strings.HasPrefix(strings.TrimSpace(strings.ToLower(args)), "search ") {
			ap.searchSessionsCommand(strings.TrimSpace(args)[len("search "):])
		} else {
			ap.pickSession(args)
		}
	case "agents":
		ap.agentsCommand(args)
	case "connect", "login":
		ap.connectFlow()
	case "models", "model":
		ap.pickModel(args)
	case "cost", "usage":
		fmt.Println(a.Report())
	case "budget":
		ap.budgetCommand(args)
	case "export":
		ap.exportCommand(args)
	case "context":
		ap.contextCommand(args)
	case "edit", "rewind":
		if text := ap.rewindFlow(); text != "" {
			ap.prefill = text
		}
	case "style":
		ap.styleCommand(args)
	case "config":
		ap.configCommand(args)
	case "update":
		_ = ap.runUpdateCmd(context.Background(), strings.Fields(args))
	case "scroll":
		w := max(40, tui.Cols()-2)
		if ap.ed != nil {
			line, ev := ap.ed.ScrollPager("Responses", ui.RenderMarkdown(a.TranscriptText(), w), "")
			switch ev {
			case tui.Submit:
				if line != "" {
					return ap.dispatch(line)
				}
			case tui.Wake:
				ap.prefill = line
			case tui.CycleMode:
				ap.cycleMode()
				ap.prefill = line
			case tui.ToggleVerbose:
				a.Verbose = !a.Verbose
				ap.cfg.Verbose = a.Verbose
				ap.saveConfig()
				fmt.Printf("verbose: %v\n", a.Verbose)
				ap.prefill = line
			}
		} else {
			tui.Pager("Responses", ui.RenderMarkdown(a.TranscriptText(), w))
		}
	case "diff":
		ap.showDiff()
	case "pin":
		ap.pinCommand(args)
	case "todo", "todos":
		fmt.Print(tools.RenderTodos(a.Tools.Todos))
	case "init":
		pinned := a.Pinned
		a.Pinned = "code"
		ap.send(initPrompt)
		a.Pinned = pinned
	case "doctor":
		ap.doctor(context.Background())
	default:
		if tmpl, ok := ap.commands[name]; ok {
			ap.send(expandCommand(tmpl, args))
			break
		}
		fmt.Println(ui.Yellow("unknown command /" + name + " (try /help)"))
	}
	return false
}

// shell runs !cmd and queues its output for the next message.
func (ap *app) shell(cmd string) {
	if cmd == "" {
		return
	}
	switch tools.Guard(cmd) {
	case tools.Block:
		fmt.Println(ui.Red("blocked by safety guard"))
		return
	case tools.Ask:
		if !confirm("Run: " + cmd) {
			return
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c := exec.CommandContext(ctx, "sh", "-c", cmd)
	c.Dir = ap.cwd
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	fmt.Print(out.String())
	if err != nil {
		fmt.Println(ui.Dim("[" + err.Error() + "]"))
	}
	text := out.String()
	if len(text) > 20_000 {
		text = text[:20_000] + "\n... [truncated]"
	}
	ap.pending = append(ap.pending, fmt.Sprintf("<shell command=%q>\n%s</shell>", cmd, text))
	fmt.Println(ui.Dim("(output will be attached to your next message)"))
}

func (ap *app) allSessions() []agent.Session {
	ss := agent.Sessions(ap.agent.SessionDir, ap.cwd)
	legacy := filepath.Join(config.ProjectDir(ap.cwd), "sessions")
	if legacy != ap.agent.SessionDir {
		seen := map[string]bool{}
		for _, s := range ss {
			seen[s.ID] = true
		}
		for _, s := range agent.Sessions(legacy, ap.cwd) {
			if !seen[s.ID] {
				ss = append(ss, s)
			}
		}
	}
	return ss
}

func (ap *app) rewindFlow() string {
	turns := ap.agent.UserTurns()
	if len(turns) == 0 {
		fmt.Println("nothing to rewind")
		return ""
	}
	labels := make([]string, len(turns))
	for i, t := range turns {
		labels[i] = fmt.Sprintf("[%d] %s", t.Index, t.Preview)
	}
	pick, err := tools.Pick("rewind to", labels, false)
	if err != nil {
		return ""
	}
	for i, l := range labels {
		if l == pick {
			text, _ := ap.agent.MessageText(turns[i].Index)
			_, _ = ap.agent.Rewind(turns[i].Index, true)
			ap.agent.LearnTaste(memory.SignalCorrection, "prompt", "rewind", agent.Typed(text))
			return agent.Typed(text)
		}
	}
	return ""
}

func (ap *app) pickSession(args string) {
	ss := ap.allSessions()
	if len(ss) == 0 {
		fmt.Println("no saved sessions for this directory")
		return
	}
	var chosen *agent.Session
	q := strings.TrimSpace(args)
	switch {
	case q == "last":
		chosen = &ss[0]
	case q != "":
		ql := strings.ToLower(q)
		for i := range ss {
			if ss[i].ID == q || strings.HasPrefix(ss[i].ID, q) || strings.Contains(strings.ToLower(ss[i].Title), ql) {
				chosen = &ss[i]
				break
			}
		}
		if chosen == nil {
			fmt.Println(ui.Yellow("no saved session matching " + q))
			return
		}
	default:
		labels := make([]string, len(ss))
		for i, s := range ss {
			t := strings.Join(strings.Fields(or(s.Title, "(untitled)")), " ")
			if len(t) > 42 {
				t = t[:41] + "…"
			}
			labels[i] = fmt.Sprintf("%-42s  %s  (%d msgs)  #%s", t, s.Updated.Format("Jan 02 15:04"), len(s.History), s.ID)
		}
		pick, err := tools.Pick("resume session", labels, false)
		if err != nil {
			return
		}
		for i, l := range labels {
			if l == pick {
				chosen = &ss[i]
				break
			}
		}
	}
	if chosen == nil {
		return
	}
	ap.agent.Resume(*chosen)
	fmt.Printf("%s resumed: %s (%d messages)\n", ui.Green("✓"), chosen.Title, ap.agent.Messages())
	if hist := ap.agent.RenderHistory(12); hist != "" {
		fmt.Println(hist)
	}
}

func (ap *app) forkSession(titleArg string) {
	oldID, newID, err := ap.agent.Fork(titleArg)
	if err != nil {
		fmt.Println(ui.Yellow(err.Error()))
		return
	}
	from := "(unsaved)"
	if oldID != "" {
		from = "#" + oldID
	}
	fmt.Printf("%s forked %s → #%s (%s, %d messages)\n",
		ui.Green("✓"), from, newID, ap.agent.SessionTitle, ap.agent.Messages())
}

func (ap *app) searchSessionsCommand(query string) {
	query = strings.TrimSpace(query)
	if query == "" {
		fmt.Println("usage: /search <query>  (searches titles & full transcripts)")
		return
	}
	hits := agent.SearchSessions(ap.allSessions(), query)
	if len(hits) == 0 {
		fmt.Printf("no saved sessions matching %q\n", query)
		return
	}
	labels := make([]string, len(hits))
	for i, h := range hits {
		t := strings.Join(strings.Fields(or(h.Session.Title, "(untitled)")), " ")
		if len(t) > 32 {
			t = t[:31] + "…"
		}
		labels[i] = fmt.Sprintf("%-32s  (%d hits)  %s  #%s", t, h.MatchCount, h.MatchPreview, h.Session.ID)
	}
	if ap.agent != nil && ap.agent.Tools != nil && ap.agent.Tools.Interactive {
		pick, err := tools.Pick("search sessions: "+query, labels, false)
		if err != nil {
			return
		}
		for i, l := range labels {
			if l == pick {
				chosen := hits[i].Session
				ap.agent.Resume(chosen)
				fmt.Printf("%s resumed: %s (%d messages)\n", ui.Green("✓"), chosen.Title, ap.agent.Messages())
				if hist := ap.agent.RenderHistory(12); hist != "" {
					fmt.Println(hist)
				}
				return
			}
		}
		return
	}
	for _, l := range labels {
		fmt.Println("  " + l)
	}
}

// pickModel switches the main or small model directly ("/model <id>",
// "/model <provider>/<id>", "/model small [id]", "/model list") or via picker.
func (ap *app) pickModel(args string) {
	fields := strings.Fields(args)
	small := len(fields) > 0 && fields[0] == "small"
	if small {
		fields = fields[1:]
	}

	if len(fields) > 0 && fields[0] != "list" {
		target := fields[0]
		provID := ""
		if p, m, ok := strings.Cut(target, "/"); ok {
			if _, exists := ap.cfg.LookupSpec(p); exists {
				provID, target = p, m
			}
		}
		if small {
			if provID != "" {
				ap.cfg.SmallProvider = provID
			} else if ap.res.SmallSpec.ID != "" {
				ap.cfg.SmallProvider = ap.res.SmallSpec.ID
			}
			ap.cfg.SmallModel = target
		} else {
			if provID != "" {
				ap.cfg.Provider = provID
			} else if ap.res.Spec.ID != "" {
				ap.cfg.Provider = ap.res.Spec.ID
			}
			ap.cfg.Model = target
			ap.flagProvider, ap.flagModel = "", ""
		}
		ap.saveConfig()
		ap.connect(context.Background())
		role := "main"
		if small {
			role = "small"
		}
		fmt.Printf("%s %s model: %s (%s · %dk ctx)\n", ui.Green("✓"), role, target, or(ap.res.Spec.ID, "-"), ap.agent.ContextWindow/1000)
		return
	}

	spec, key, base := ap.res.Spec, ap.res.Key, ap.res.BaseURL
	if small {
		spec = ap.res.SmallSpec
		key, base = ap.cfg.Key(spec), ap.cfg.BaseURL(spec)
	}
	if spec.ID == "" {
		fmt.Println(ui.Yellow("no provider connected; run /connect or /add provider"))
		return
	}
	stop := ui.Spin(os.Stdout, "listing "+spec.Name+" models")
	models, err := provider.ListModels(context.Background(), spec, key, base, 10*time.Second)
	stop()
	if len(fields) > 0 && fields[0] == "list" {
		fmt.Printf("current main: %s · small: %s\n", or(ap.res.Model, "-"), or(ap.res.SmallModel, "-"))
		if err != nil {
			fmt.Println(ui.Yellow(fmt.Sprintf("could not list models: %v", err)))
			return
		}
		for _, m := range models {
			fmt.Println("  " + m)
		}
		return
	}
	var pick string
	if err != nil || len(models) == 0 {
		fmt.Println(ui.Yellow(fmt.Sprintf("could not list models (%v); enter model id manually:", err)))
		pick = promptLine("Model ID: ")
		if pick == "" {
			return
		}
	} else {
		pick, err = tools.Pick(spec.Name+" model", models, true)
		if err != nil {
			return
		}
	}
	if small {
		ap.cfg.SmallProvider, ap.cfg.SmallModel = spec.ID, pick
	} else {
		ap.cfg.Provider, ap.cfg.Model = spec.ID, pick
		ap.flagProvider, ap.flagModel = "", ""
	}
	prevModel := ap.agent.Model
	ap.saveConfig()
	ap.connect(context.Background())
	if ap.agent.Model != "" && ap.agent.Model != prevModel {
		ap.agent.LearnTaste(memory.SignalReassign, "model", ap.agent.Model, prevModel+" -> "+ap.agent.Model)
	}
	fmt.Printf("%s model: %s (%dk ctx)\n", ui.Green("✓"), pick, ap.agent.ContextWindow/1000)
}

func (ap *app) connectFlow() {
	specs := ap.cfg.AllSpecs()
	labels := make([]string, len(specs))
	for i, s := range specs {
		state := "needs key"
		switch {
		case s.Local:
			state = "local, no key"
		case ap.cfg.Key(s) != "":
			state = "key set"
		}
		labels[i] = fmt.Sprintf("%-18s %-20s %s", s.ID, s.Name, state)
	}
	pick, err := tools.Pick("provider", labels, false)
	if err != nil {
		return
	}
	spec, ok := ap.cfg.LookupSpec(strings.Fields(pick)[0])
	if !ok {
		return
	}
	if !spec.Local && ap.cfg.Key(spec) == "" {
		key := readSecret(spec.Name + " API key: ")
		if key == "" {
			fmt.Println("cancelled")
			return
		}
		if ap.cfg.Keys == nil {
			ap.cfg.Keys = map[string]string{}
		}
		ap.cfg.Keys[spec.ID] = key
	}
	stop := ui.Spin(os.Stdout, "connecting to "+spec.Name)
	models, err := provider.ListModels(context.Background(), spec, ap.cfg.Key(spec), ap.cfg.BaseURL(spec), 10*time.Second)
	stop()
	if err != nil {
		fmt.Println(ui.Red("connect failed: ") + err.Error())
		return
	}
	model := spec.Model
	if len(models) > 0 {
		if m, err := tools.Pick(spec.Name+" model", models, true); err == nil {
			model = m
		}
	}
	if model == "" {
		fmt.Println(ui.Yellow("no model selected"))
		return
	}
	ap.cfg.Provider, ap.cfg.Model = spec.ID, model
	ap.flagProvider, ap.flagModel = "", ""
	ap.saveConfig()
	ap.connect(context.Background())
	fmt.Printf("%s connected · %s\n", ui.Green("✓"), model)
}

func (ap *app) saveConfig() {
	if err := config.Save(ap.cfgPath, ap.cfg); err != nil {
		fmt.Println(ui.Red("saving config: ") + err.Error())
	}
}

// readSecret reads a line with terminal echo off.
func readSecret(prompt string) string {
	fmt.Fprint(os.Stderr, prompt)
	off := exec.Command("stty", "-echo")
	off.Stdin = os.Stdin
	_ = off.Run()
	line, _ := tools.Stdin.ReadString('\n')
	on := exec.Command("stty", "echo")
	on.Stdin = os.Stdin
	_ = on.Run()
	fmt.Fprintln(os.Stderr)
	return strings.TrimSpace(line)
}

func (ap *app) banner() {
	model := ui.Yellow("offline") + ui.Dim(" · /connect, or start Ollama / LM Studio")
	if ap.agent.Provider != nil {
		model = fmt.Sprintf("%s %s", ui.Bold(ap.res.Model), ui.Dim("· "+ap.res.Spec.Name+" ("+ap.res.Why+")"))
	} else if ap.res.Spec.ID != "" {
		model = ui.Yellow(ap.res.Spec.Name+" connected, no model") + ui.Dim(" · /models")
	}
	refinery := ui.Dim("off")
	if r := ap.agent.Refiner; r != nil {
		refinery = r.Model + ui.Dim(" (filters large tool output, runs scout)")
	}
	var bins []string
	for _, b := range []string{"rg", "fd", "fzf", "bat", "git"} {
		if tools.Has(b) {
			bins = append(bins, ui.Green(b))
		} else {
			bins = append(bins, ui.Dim(b))
		}
	}
	session := ui.Dim("new")
	if ap.agent.Session != "" {
		session = fmt.Sprintf("resumed · %s · %d messages", or(ap.agent.SessionTitle, ap.agent.Session), ap.agent.Messages())
	}
	mcpInfo := ui.Dim("none")
	if ap.agent.MCP != nil {
		if sv := ap.agent.MCP.Servers(); len(sv) > 0 {
			mcpInfo = fmt.Sprintf("%d configured (%d connected)", len(sv), len(ap.agent.MCP.Connected()))
		}
	}
	cwdLabel := ap.cwd
	if ap.worktree != nil {
		cwdLabel = fmt.Sprintf("%s %s", ap.cwd, ui.Amber("(worktree: "+ap.worktree.Branch+")"))
	}
	ui.Banner(os.Stdout, [][2]string{
		{"model", model},
		{"refinery", refinery},
		{"router", "local classifier" + ui.Dim(fmt.Sprintf(" · %d skills", len(ap.router.Skills)))},
		{"approve", or(string(ap.agent.Tools.Approve), "manual")},
		{"sandbox", ap.agent.Tools.Sandbox.String()},
		{"mcp", mcpInfo},
		{"search", strings.Join(tools.SearchOrder(), " → ")},
		{"tools", strings.Join(bins, " ")},
		{"session", session},
		{"cwd", cwdLabel},
	})
}

func (ap *app) doctor(ctx context.Context) {
	fmt.Println(ui.Amber("providers"))
	for _, s := range ap.cfg.AllSpecs() {
		state := ui.Dim("no key")
		switch {
		case s.Local:
			if m, err := provider.ListModels(ctx, s, "", ap.cfg.BaseURL(s), 400*time.Millisecond); err == nil {
				state = ui.Green(fmt.Sprintf("running, %d models", len(m)))
			} else {
				state = ui.Dim("not running")
			}
		case ap.cfg.Key(s) != "":
			state = ui.Green("key set")
		}
		env := s.KeyEnv
		if env == "" {
			env = s.BaseURL
		}
		fmt.Printf("  %-16s %-26s %s\n", s.ID, state, ui.Dim(env))
	}
	fmt.Println(ui.Amber("\nresolved"))
	fmt.Printf("  main     %s / %s (%s)\n", or(ap.res.Spec.ID, "-"), or(ap.res.Model, "-"), ap.res.Why)
	fmt.Printf("  small    %s / %s\n", or(ap.res.SmallSpec.ID, "-"), or(ap.res.SmallModel, "-"))
	if ap.agent != nil && ap.agent.Tools != nil {
		fmt.Printf("  approve  %s\n", or(string(ap.agent.Tools.Approve), "manual"))
		fmt.Printf("  sandbox  %s\n", ap.agent.Tools.Sandbox.String())
	}
	fmt.Println(ui.Amber("\nsearch") + "  " + strings.Join(tools.SearchOrder(), " → "))
	for _, k := range []string{"FIRECRAWL_API_KEY", "SERPER_API_KEY", "BRAVE_API_KEY", "TAVILY_API_KEY", "OPENSERP_URL", "TYPESAFE_API_KEY"} {
		fmt.Printf("  %-18s %v\n", k, os.Getenv(k) != "")
	}
	fmt.Println(ui.Amber("\nbinaries"))
	for _, b := range []string{"rg", "fd", "fzf", "bat", "git", "docker"} {
		state := ui.Dim("missing (built-in fallback)")
		if tools.Has(b) {
			state = ui.Green("ok")
		}
		fmt.Printf("  %-6s %s\n", b, state)
	}
	fmt.Println(ui.Amber("\nsandbox providers"))
	for _, s := range sandbox.Providers {
		var rc *sandbox.RemoteConfig
		if sc, ok := ap.cfg.SandboxConfigs[s.ID]; ok {
			rc = &sandbox.RemoteConfig{Provider: s.ID, BaseURL: sc.BaseURL, APIKey: sc.APIKey, APIKeyEnv: sc.APIKeyEnv, Image: sc.Image}
		}
		fmt.Printf("  %-10s %-26s %s\n", s.ID, sandbox.ProviderStatus(s, rc), ui.Dim(s.Name))
	}
	fmt.Printf("\nskills: %d · config: %s\n", len(ap.router.Skills), ap.cfgPath)
}

func (ap *app) printModels(ctx context.Context) {
	if ap.res.Spec.ID == "" {
		fmt.Println("offline: no provider configured")
		return
	}
	models, err := provider.ListModels(ctx, ap.res.Spec, ap.res.Key, ap.res.BaseURL, 10*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, m := range models {
		fmt.Println(m)
	}
}

// loadCommands reads custom slash commands from <dir>/<name>.md; project dirs win.
func loadCommands(cwd, home string) map[string]string {
	out := map[string]string{}
	for _, dir := range []string{
		filepath.Join(home, ".claude", "commands"), filepath.Join(home, ".aurum", "commands"),
		filepath.Join(cwd, ".claude", "commands"), filepath.Join(cwd, ".aurum", "commands"),
	} {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			name, ok := strings.CutSuffix(e.Name(), ".md")
			if !ok || e.IsDir() {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
				out[name] = string(b)
			}
		}
	}
	return out
}

func expandCommand(tmpl, args string) string {
	if strings.Contains(tmpl, "$ARGUMENTS") {
		return strings.ReplaceAll(tmpl, "$ARGUMENTS", args)
	}
	if args != "" {
		return tmpl + "\n\n" + args
	}
	return tmpl
}

func (ap *app) setApprove(args string) {
	if args == "" {
		pick, err := tools.Pick("approval mode", []string{"manual", "edit", "auto"}, false)
		if err != nil {
			fmt.Printf("approval mode: %s\n", ap.agent.Tools.Approve)
			return
		}
		args = pick
	}
	m, ok := tools.ParseApprovalMode(args)
	if !ok {
		fmt.Println(ui.Yellow(fmt.Sprintf("unknown approval mode %q (use manual, edit, or auto); keeping %s", args, ap.agent.Tools.Approve)))
		return
	}
	prev := string(ap.agent.Tools.Approve)
	ap.agent.Tools.Approve = m
	ap.cfg.ApprovalMode = string(m)
	ap.saveConfig()
	if string(m) != prev {
		ap.agent.LearnTaste(memory.SignalReassign, "approve", string(m), prev+" -> "+string(m))
	}
	fmt.Println("approval mode: " + string(m))
}

func (ap *app) setSandbox(args string) {
	if args == "" {
		pick, err := tools.Pick("sandbox", []string{"workspace", "read-only", "off", "provider: local", "provider: docker", "provider: daytona", "provider: modal", "provider: e2b", "provider: nebius", "provider: brickie"}, false)
		if err != nil {
			fmt.Println("sandbox: " + ap.agent.Tools.Sandbox.String())
			return
		}
		args = pick
	}
	if p, ok := strings.CutPrefix(args, "provider:"); ok {
		args = "provider " + strings.TrimSpace(p)
	}
	if p, ok := strings.CutPrefix(args, "provider "); ok {
		prov := strings.TrimSpace(p)
		ap.cfg.SandboxProvider = prov
		ap.saveConfig()
		ap.agent.Tools.Sandbox = newSandboxPolicy(ap.cfg, ap.cfg.Sandbox, prov)
		fmt.Println("sandbox: " + ap.agent.Tools.Sandbox.String())
		return
	}
	ap.agent.Tools.Sandbox.Mode = sandbox.Parse(args)
	ap.cfg.Sandbox = args
	ap.saveConfig()
	fmt.Println("sandbox: " + ap.agent.Tools.Sandbox.String())
}

func (ap *app) mcpCommand(args string) {
	mgr := ap.agent.MCP
	if mgr == nil {
		fmt.Println("MCP manager not initialized")
		return
	}
	fields := strings.Fields(args)
	if len(fields) == 0 || fields[0] == "list" {
		servers := mgr.Servers()
		if len(servers) == 0 {
			fmt.Println("no MCP servers configured (run /add mcp or aurum add mcp)")
			return
		}
		for _, s := range servers {
			fmt.Printf("  %-16s %-12s %d tools %s\n", s.Name, s.Status, len(s.Tools), ui.Dim(s.Err))
		}
		return
	}
	sub := fields[0]
	target := ""
	if len(fields) > 1 {
		target = fields[1]
	}
	switch sub {
	case "login":
		if target == "" {
			fmt.Println("usage: /mcp login <name>")
			return
		}
		if err := mgr.Login(context.Background(), target, openBrowser); err != nil {
			fmt.Println(ui.Red("mcp login: ") + err.Error())
		} else {
			fmt.Println(ui.Green("✓") + " connected " + target)
		}
	case "logout":
		if target == "" {
			fmt.Println("usage: /mcp logout <name>")
			return
		}
		if err := mgr.Logout(target); err != nil {
			fmt.Println(ui.Red("mcp logout: ") + err.Error())
		} else {
			fmt.Println("logged out " + target)
		}
	case "reconnect":
		if target == "" {
			fmt.Println("usage: /mcp reconnect <name>")
			return
		}
		if err := mgr.Connect(context.Background(), target); err != nil {
			fmt.Println(ui.Red("mcp reconnect: ") + err.Error())
		} else {
			fmt.Println(ui.Green("✓") + " reconnected " + target)
		}
	default:
		fmt.Println("usage: /mcp [list|login <name>|logout <name>|reconnect <name>]")
	}
}

func openBrowser(u string) error {
	fmt.Println("Open this URL to authorize:\n  " + u)
	return nil
}

func (ap *app) runGoal(ctx context.Context, objective string) {
	useWorktree := false
	if rest, ok := strings.CutPrefix(objective, "--worktree "); ok {
		useWorktree, objective = true, strings.TrimSpace(rest)
	}
	if objective == "" {
		fmt.Println("usage: /goal [--worktree] <objective>")
		return
	}
	if useWorktree {
		wt, err := sandbox.CreateWorktree(filepath.Join(ap.base, "worktrees"), ap.cwd, "goal")
		if err != nil {
			fmt.Fprintln(os.Stderr, ui.Red("goal worktree: ")+err.Error())
			return
		}
		prevCwd := ap.cwd
		ap.switchWorkspace(wt.Path)
		defer func() {
			ap.switchWorkspace(prevCwd)
		}()
		fmt.Printf("%s running goal in isolated worktree %s (%s)\n", ui.Gold("→"), wt.Path, wt.Branch)
		defer func() {
			diff, _ := sandbox.DiffWorktree(wt)
			if !strings.HasPrefix(diff, "(no changes") {
				fmt.Printf("\n%s goal worktree kept at %s (branch %s); inspect with `git -C %s diff` or merge with `git merge %s`\n",
					ui.Amber("note:"), wt.Path, wt.Branch, wt.Path, wt.Branch)
			}
		}()
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	res, err := ap.agent.RunGoal(ctx, objective, 10, func(i, max int, note string) {
		fmt.Printf("\n%s %s\n", ui.Gold(fmt.Sprintf("[goal %d/%d]", i, max)), ui.Dim(note))
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, ui.Red("goal: ")+err.Error())
		return
	}
	fmt.Println(ui.Green("✓ ") + res)
}

func (ap *app) loopCommand(args string) {
	fields := strings.Fields(args)
	if len(fields) == 0 || fields[0] == "status" {
		if ap.loopCancel == nil {
			fmt.Println("no active loop (usage: /loop <interval> <prompt>, e.g. /loop 2m check tests)")
		} else {
			fmt.Println("active loop: " + ap.loopLabel)
		}
		return
	}
	if fields[0] == "stop" {
		if ap.loopCancel != nil {
			ap.loopCancel()
			ap.loopCancel, ap.loopLabel = nil, ""
			fmt.Println("loop stopped")
		} else {
			fmt.Println("no active loop")
		}
		return
	}
	if len(fields) < 2 {
		fmt.Println("usage: /loop <interval> <prompt> (e.g. /loop 5m check build status)")
		return
	}
	dur, err := time.ParseDuration(strings.TrimPrefix(fields[0], "every "))
	if err != nil || dur < 10*time.Second {
		fmt.Println(ui.Yellow("interval must be a duration >= 10s (e.g. 30s, 2m, 1h)"))
		return
	}
	prompt := strings.TrimSpace(strings.TrimPrefix(args, fields[0]))
	if ap.loopCancel != nil {
		ap.loopCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	ap.loopCancel = cancel
	ap.loopLabel = fmt.Sprintf("every %s · %s", dur, prompt)
	fmt.Printf("%s started loop (%s)\n", ui.Green("✓"), ap.loopLabel)
	go func() {
		t := time.NewTicker(dur)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				fmt.Printf("\n%s %s\n", ui.Gold("[loop]"), ui.Dim(prompt))
				ap.turnMu.Lock()
				_, err := ap.agent.Turn(ctx, prompt)
				ap.turnMu.Unlock()
				if err != nil && ctx.Err() == nil {
					fmt.Fprintln(os.Stderr, ui.Red("loop error: ")+err.Error())
				}
			}
		}
	}()
}

func (ap *app) cronCommand(args string) {
	c := &tasks.Cron{Path: filepath.Join(ap.base, "cron.json")}
	fields := strings.Fields(args)
	if len(fields) == 0 || fields[0] == "list" {
		if ap.queue != nil {
			fmt.Println(ui.Dim("cron backend: " + ap.queue.Backend()))
		}
		jobs := c.Load()
		if len(jobs) == 0 {
			fmt.Println("no local cron jobs (use: /cron add [--hatchet] <schedule> <prompt>)")
			return
		}
		for _, j := range jobs {
			fmt.Printf("  %-10s %-18s next=%s  %s\n", j.ID, j.Schedule, j.NextRun.Format("15:04"), j.Prompt)
		}
		return
	}
	switch fields[0] {
	case "add":
		raw := strings.TrimSpace(strings.TrimPrefix(args, "add"))
		forceHatchet := false
		if strings.HasPrefix(raw, "--hatchet ") {
			forceHatchet = true
			raw = strings.TrimSpace(strings.TrimPrefix(raw, "--hatchet "))
		}
		f := strings.Fields(raw)
		if len(f) < 2 {
			fmt.Println(`usage: /cron add [--hatchet] "every 30m" <prompt> (or 5-field cron / @daily)`)
			return
		}
		sched := f[0]
		rest := strings.TrimSpace(strings.TrimPrefix(raw, sched))
		if strings.HasPrefix(raw, `"`) {
			if end := strings.Index(raw[1:], `"`); end >= 0 {
				sched = raw[1 : 1+end]
				rest = strings.TrimSpace(raw[2+end:])
			}
		}
		if ap.queue != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			summary, err := ap.queue.ScheduleCron(ctx, c, "", sched, rest, ap.cwd, forceHatchet)
			if err != nil {
				fmt.Println(ui.Red("cron add: ") + err.Error())
				return
			}
			fmt.Printf("%s scheduled %s\n", ui.Green("✓"), summary)
			return
		}
		j, err := c.Add(sched, rest, ap.cwd)
		if err != nil {
			fmt.Println(ui.Red("cron add: ") + err.Error())
			return
		}
		fmt.Printf("%s scheduled %s (%s)\n", ui.Green("✓"), j.ID, j.Schedule)
	case "rm", "remove":
		if len(fields) < 2 {
			fmt.Println("usage: /cron rm <id>")
			return
		}
		if err := c.Remove(fields[1]); err != nil {
			fmt.Println(ui.Red("cron rm: ") + err.Error())
		} else {
			fmt.Println("removed " + fields[1])
		}
	default:
		fmt.Println("usage: /cron [list|add <schedule> <prompt>|rm <id>]")
	}
}

func (ap *app) runDueCron(ctx context.Context) {
	c := &tasks.Cron{Path: filepath.Join(ap.base, "cron.json")}
	due := c.Due(time.Now())
	if len(due) == 0 {
		fmt.Println("no due cron jobs")
		return
	}
	for _, j := range due {
		fmt.Printf("%s %s: %s\n", ui.Gold("[cron]"), j.ID, j.Prompt)
		if _, err := ap.agent.Turn(ctx, j.Prompt); err != nil {
			fmt.Fprintln(os.Stderr, ui.Red("cron error: ")+err.Error())
		}
	}
}

func (ap *app) showDiff() {
	colorArg := "--color=never"
	if ui.Color {
		colorArg = "--color=always"
	}
	cmd := exec.Command("git", "-C", ap.cwd, "--no-pager", "diff", colorArg)
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		fmt.Println(ui.Yellow("git diff: ") + err.Error())
		return
	}
	s := strings.TrimSpace(string(out))
	if s == "" {
		fmt.Println("no uncommitted git changes")
		return
	}
	fmt.Println(s)
}

func (ap *app) pinCommand(args string) {
	a := ap.agent
	switch {
	case args == "" || args == "list":
		if len(a.Pins) == 0 {
			fmt.Println("no pinned invariants (use: /pin <rule or file invariant>)")
			return
		}
		for i, p := range a.Pins {
			fmt.Printf("  %d. %s\n", i+1, p)
		}
	case args == "clear":
		a.Pins = nil
		fmt.Println("cleared pinned invariants")
	default:
		a.Pins = append(a.Pins, args)
		fmt.Println(ui.Green("✓") + " pinned: " + args)
	}
}

func (ap *app) agentsCommand(args string) {
	fields := strings.Fields(args)
	if len(fields) == 0 || fields[0] == "list" {
		fmt.Println(ui.Amber("sub-agents"))
		for _, d := range ap.agent.AgentDefList() {
			src := "built-in"
			if d.Path != "" {
				src = d.Path
			}
			fmt.Printf("  %-12s %-52s %s\n", d.Name, d.Description, ui.Dim(src))
		}
		fmt.Println(ui.Dim("\nusage: /agents run <type> <task>  |  /agents workflow <type1>:<task1> -> <type2>:<task2>"))
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	switch fields[0] {
	case "run":
		if len(fields) < 3 {
			fmt.Println("usage: /agents run <type> <task>")
			return
		}
		typ := fields[1]
		task := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(args, "run")), typ))
		steps := []agent.WorkflowStep{{Type: typ, Task: task}}
		out, err := ap.agent.RunWorkflow(ctx, steps, func(i, total int, s agent.WorkflowStep) {
			fmt.Printf("%s [%s] %s\n", ui.Cyan("→ agent"), s.Type, ui.Dim(s.Task))
		})
		if err != nil {
			fmt.Println(ui.Red("agent: ") + err.Error())
			return
		}
		fmt.Println(ui.RenderMarkdown(out, 100))
	case "workflow":
		spec := strings.TrimSpace(strings.TrimPrefix(args, "workflow"))
		steps, err := agent.ParseWorkflow(spec)
		if err != nil {
			fmt.Println(ui.Yellow("workflow: ") + err.Error())
			return
		}
		out, err := ap.agent.RunWorkflow(ctx, steps, func(i, total int, s agent.WorkflowStep) {
			fmt.Printf("%s [%d/%d %s] %s\n", ui.Gold("→ stage"), i, total, s.Type, ui.Dim(s.Task))
		})
		if err != nil {
			fmt.Println(ui.Red("workflow: ") + err.Error())
			return
		}
		fmt.Println(ui.RenderMarkdown(out, 100))
	default:
		fmt.Println("usage: /agents [list | run <type> <task> | workflow <type1>:<task1> -> <type2>:<task2>]")
	}
}

func (ap *app) memoryCommand(args string) {
	m := ap.agent.Memory
	if m == nil {
		fmt.Println("memory is disabled")
		return
	}
	if args != "" {
		fmt.Println(m.RecallText(args))
		return
	}
	facts := m.Facts()
	fmt.Println(ui.Amber("long-term facts (project + global)"))
	if len(facts) == 0 {
		fmt.Println("  (none yet)")
	} else {
		for _, f := range facts {
			fmt.Printf("  [%s] %-20s %s\n", f.Scope, f.Name, f.Description)
		}
	}
	eps := m.Episodes()
	fmt.Println(ui.Amber("\nepisodic memory"))
	if len(eps) == 0 {
		fmt.Println("  (none yet)")
	} else {
		start := max(0, len(eps)-6)
		for _, e := range eps[start:] {
			fmt.Printf("  %s · %-22s %s\n", e.Time.Format("Jan 02"), e.Title, ui.Dim(e.Summary))
		}
	}
	if taste := m.TastePrompt(800); taste != "" {
		fmt.Println(ui.Amber("\nlearned taste"))
		fmt.Println(taste)
	}
}

func (ap *app) tasteCommand(args string) {
	m := ap.agent.Memory
	if m == nil {
		fmt.Println("memory is disabled")
		return
	}
	fields := strings.Fields(args)
	if len(fields) == 0 || fields[0] == "show" {
		if t := m.TastePrompt(2000); t != "" {
			fmt.Println(ui.RenderMarkdown(t, 100))
		} else {
			fmt.Println("no taste signals recorded yet (accept/reject/correct/cancel/reassign automatically teach aurum)")
		}
		return
	}
	switch fields[0] {
	case "distill":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := ap.agent.DistillTaste(ctx); err != nil {
			fmt.Println(ui.Red("taste distill: ") + err.Error())
			return
		}
		fmt.Println(ui.Green("✓") + " distilled taste into .aurum/TASTE.md")
	case "add":
		rule := strings.TrimSpace(strings.TrimPrefix(args, "add"))
		scope := "project"
		if strings.HasPrefix(rule, "global ") {
			scope = "global"
			rule = strings.TrimSpace(strings.TrimPrefix(rule, "global "))
		}
		if err := m.AddTasteRule(scope, rule); err != nil {
			fmt.Println(ui.Red("taste add: ") + err.Error())
			return
		}
		fmt.Printf("%s added %s taste rule: %s\n", ui.Green("✓"), scope, rule)
	default:
		fmt.Println("usage: /taste [show | distill | add [global] <rule>]")
	}
}

func (ap *app) switchWorkspace(dir string) {
	ap.cwd = dir
	ap.branchChecked = false
	if ap.agent != nil && ap.agent.Tools != nil {
		ap.agent.Tools.Cwd = dir
		ap.agent.Tools.TaskBoard = tasks.NewBoard(filepath.Join(dir, ".aurum", "tasks.json"))
	}
	if ap.hooks != nil {
		ap.hooks = hooks.New(ap.cfg.Hooks, dir)
		if ap.agent != nil {
			ap.agent.Hooks = ap.hooks
		}
	}
	if ap.lsp != nil {
		ap.lsp.Close()
		ap.lsp = lsp.NewManager(dir, ap.cfg.LSP)
		if ap.agent != nil && ap.agent.Tools != nil {
			ap.agent.Tools.LSP = ap.lsp
		}
	}
}

func (ap *app) runPreExit() {
	if ap.agent == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, note := range ap.agent.RunPreExitHooks(ctx) {
		fmt.Println(ui.Dim(note))
	}
}

func (ap *app) hooksCommand(args string) {
	fields := strings.Fields(args)
	if len(fields) == 0 || fields[0] == "list" {
		hc := ap.cfg.Hooks
		fmt.Println(ui.Amber("protected paths"))
		if len(hc.ProtectedPaths) == 0 {
			fmt.Println("  (none)")
		} else {
			fmt.Println("  " + strings.Join(hc.ProtectedPaths, ", "))
		}
		printHookList := func(label string, rules []config.HookRule) {
			fmt.Println(ui.Amber(label))
			if len(rules) == 0 {
				fmt.Println("  (none)")
				return
			}
			for i, r := range rules {
				m := or(r.Match, "*")
				fmt.Printf("  [%d] match=%-16s %s\n", i+1, m, r.Command)
			}
		}
		printHookList("pre_tool", hc.PreTool)
		printHookList("post_edit", hc.PostEdit)
		printHookList("post_tool", hc.PostTool)
		printHookList("pre_exit", hc.PreExit)
		if ap.hooks != nil {
			fmt.Println(ui.Amber("agent hooks (post-turn on changed paths)"))
			ah := ap.hooks.AgentHooks()
			if len(ah) == 0 {
				fmt.Println("  (none)")
			} else {
				for _, h := range ah {
					state := ui.Green("[on] ")
					if !h.Enabled {
						state = ui.Dim("[off]")
					}
					p := "*"
					if len(h.Paths) > 0 {
						p = strings.Join(h.Paths, ",")
					}
					fmt.Printf("  %s %-16s paths=%-20s %s\n", state, h.Name, p, ui.Dim(truncStr(h.Prompt, 60)))
				}
			}
		}
		return
	}
	switch fields[0] {
	case "agent":
		ap.agentHooksCommand(strings.TrimSpace(strings.TrimPrefix(args, "agent")))
	case "protect":
		if len(fields) < 2 {
			fmt.Println("usage: /hooks protect <glob>")
			return
		}
		pat := fields[1]
		if !slices.Contains(ap.cfg.Hooks.ProtectedPaths, pat) {
			ap.cfg.Hooks.ProtectedPaths = append(ap.cfg.Hooks.ProtectedPaths, pat)
		}
		ap.syncHooks()
		fmt.Println(ui.Green("✓") + " protected " + pat)
	case "unprotect":
		if len(fields) < 2 {
			fmt.Println("usage: /hooks unprotect <glob>")
			return
		}
		pat := fields[1]
		ap.cfg.Hooks.ProtectedPaths = slices.DeleteFunc(ap.cfg.Hooks.ProtectedPaths, func(s string) bool { return s == pat })
		ap.syncHooks()
		fmt.Println("removed protected path " + pat)
	case "add":
		if len(fields) < 4 {
			fmt.Println("usage: /hooks add <pre_tool|post_edit|post_tool|pre_exit> <match> <command>")
			return
		}
		ev, match := fields[1], fields[2]
		prefix := fields[0] + " " + ev + " " + match
		cmd := strings.TrimSpace(strings.TrimPrefix(args, prefix))
		if cmd == "" {
			cmd = strings.Join(fields[3:], " ")
		}
		rule := config.HookRule{Match: match, Command: cmd}
		switch ev {
		case hooks.EventPreTool:
			ap.cfg.Hooks.PreTool = append(ap.cfg.Hooks.PreTool, rule)
		case hooks.EventPostEdit:
			ap.cfg.Hooks.PostEdit = append(ap.cfg.Hooks.PostEdit, rule)
		case hooks.EventPostTool:
			ap.cfg.Hooks.PostTool = append(ap.cfg.Hooks.PostTool, rule)
		case hooks.EventPreExit:
			ap.cfg.Hooks.PreExit = append(ap.cfg.Hooks.PreExit, rule)
		default:
			fmt.Println(ui.Yellow("unknown hook event " + ev))
			return
		}
		ap.syncHooks()
		fmt.Printf("%s added %s hook (%s)\n", ui.Green("✓"), ev, match)
	case "rm", "remove":
		if len(fields) < 3 {
			fmt.Println("usage: /hooks rm <event> <1-based-index>")
			return
		}
		idx, err := strconv.Atoi(fields[2])
		if err != nil || idx < 1 {
			fmt.Println(ui.Yellow("invalid 1-based hook index"))
			return
		}
		rmAt := func(s []config.HookRule) ([]config.HookRule, bool) {
			if idx > len(s) {
				return s, false
			}
			return append(s[:idx-1], s[idx:]...), true
		}
		var ok bool
		switch fields[1] {
		case hooks.EventPreTool:
			ap.cfg.Hooks.PreTool, ok = rmAt(ap.cfg.Hooks.PreTool)
		case hooks.EventPostEdit:
			ap.cfg.Hooks.PostEdit, ok = rmAt(ap.cfg.Hooks.PostEdit)
		case hooks.EventPostTool:
			ap.cfg.Hooks.PostTool, ok = rmAt(ap.cfg.Hooks.PostTool)
		case hooks.EventPreExit:
			ap.cfg.Hooks.PreExit, ok = rmAt(ap.cfg.Hooks.PreExit)
		}
		if !ok {
			fmt.Println(ui.Yellow("hook not found"))
			return
		}
		ap.syncHooks()
		fmt.Println("removed hook")
	default:
		fmt.Println("usage: /hooks [list | protect <glob> | unprotect <glob> | add <event> <match> <cmd> | rm <event> <n> | agent ...]")
	}
}

func (ap *app) agentHooksCommand(args string) {
	if ap.hooks == nil {
		fmt.Println("hooks runner is not initialized")
		return
	}
	fields := strings.Fields(args)
	sub := "list"
	if len(fields) > 0 {
		sub = fields[0]
	}
	switch sub {
	case "list":
		hs := ap.hooks.AgentHooks()
		if len(hs) == 0 {
			fmt.Println("no agent hooks (add one: /hooks agent add <name> --paths app/,*.py <prompt>)")
			return
		}
		for _, h := range hs {
			state := ui.Green("[on] ")
			if !h.Enabled {
				state = ui.Dim("[off]")
			}
			p := "*"
			if len(h.Paths) > 0 {
				p = strings.Join(h.Paths, ",")
			}
			fmt.Printf("  %s %-16s paths=%-22s %s\n", state, h.Name, p, h.Prompt)
		}
	case "add":
		rest := strings.TrimSpace(strings.TrimPrefix(args, "add"))
		f := strings.Fields(rest)
		if len(f) < 2 {
			fmt.Println("usage: /hooks agent add <name> [--paths app/,*.py] <prompt>")
			return
		}
		name := f[0]
		afterName := strings.TrimSpace(strings.TrimPrefix(rest, name))
		var paths []string
		prompt := afterName
		if strings.HasPrefix(afterName, "--paths ") {
			pRest := strings.TrimSpace(strings.TrimPrefix(afterName, "--paths "))
			pTok, pPrompt, ok := strings.Cut(pRest, " ")
			if !ok || strings.TrimSpace(pPrompt) == "" {
				fmt.Println("usage: /hooks agent add <name> --paths app/,*.py <prompt>")
				return
			}
			paths = strings.Split(pTok, ",")
			prompt = strings.TrimSpace(pPrompt)
		}
		h, err := ap.hooks.AddAgentHook(name, paths, prompt)
		if err != nil {
			fmt.Println(ui.Red("agent hook add: ") + err.Error())
			return
		}
		fmt.Printf("%s added agent hook %q (paths: %s)\n", ui.Green("✓"), h.Name, or(strings.Join(h.Paths, ","), "*"))
	case "enable":
		if len(fields) < 2 {
			fmt.Println("usage: /hooks agent enable <name>")
			return
		}
		if err := ap.hooks.SetAgentHookEnabled(fields[1], true); err != nil {
			fmt.Println(ui.Red("agent hook: ") + err.Error())
			return
		}
		fmt.Printf("%s enabled agent hook %q\n", ui.Green("✓"), fields[1])
	case "disable":
		if len(fields) < 2 {
			fmt.Println("usage: /hooks agent disable <name>")
			return
		}
		if err := ap.hooks.SetAgentHookEnabled(fields[1], false); err != nil {
			fmt.Println(ui.Red("agent hook: ") + err.Error())
			return
		}
		fmt.Printf("disabled agent hook %q\n", fields[1])
	case "rm", "remove":
		if len(fields) < 2 {
			fmt.Println("usage: /hooks agent rm <name>")
			return
		}
		if err := ap.hooks.RemoveAgentHook(fields[1]); err != nil {
			fmt.Println(ui.Red("agent hook: ") + err.Error())
			return
		}
		fmt.Printf("removed agent hook %q\n", fields[1])
	default:
		fmt.Println("usage: /hooks agent [list | add <name> [--paths p1,p2] <prompt> | enable <name> | disable <name> | rm <name>]")
	}
}

func (ap *app) tasksCommand(args string) {
	if ap.agent == nil || ap.agent.Tools == nil {
		return
	}
	tb := ap.agent.Tools.TaskBoard
	fields := strings.Fields(args)
	sub := "list"
	if len(fields) > 0 {
		sub = fields[0]
	}
	switch sub {
	case "list", "pending", "in_progress", "blocked", "all":
		filter := ""
		if sub != "list" && sub != "all" {
			filter = sub
		} else if len(fields) > 1 {
			filter = fields[1]
		}
		if tb != nil {
			fmt.Println(ui.Amber("project tasks"))
			fmt.Println("  " + strings.ReplaceAll(tb.Render(filter), "\n", "\n  "))
		}
		if ap.agent.Tools.Tasks != nil {
			if bg := ap.agent.Tools.Tasks.List(); len(bg) > 0 {
				fmt.Println(ui.Amber("\nbackground shell tasks"))
				for _, t := range bg {
					fmt.Printf("  %-8s %-10s %s\n", t.ID, t.Status, t.Title)
				}
			}
		}
	case "add", "create":
		if tb == nil {
			fmt.Println("task board unavailable")
			return
		}
		title := strings.TrimSpace(strings.TrimPrefix(args, sub))
		if title == "" {
			fmt.Println("usage: /tasks add <title>")
			return
		}
		t, err := tb.Create(title, "", "medium", "", nil)
		if err != nil {
			fmt.Println(ui.Red("tasks add: ") + err.Error())
			return
		}
		fmt.Printf("%s created task %s: %s\n", ui.Green("✓"), t.ID, t.Title)
	case "start", "done", "block":
		if tb == nil || len(fields) < 2 {
			fmt.Printf("usage: /tasks %s <id>\n", sub)
			return
		}
		st := map[string]string{"start": tasks.TaskInProgress, "done": tasks.TaskDone, "block": tasks.TaskBlocked}[sub]
		t, err := tb.Update(fields[1], &st, nil, nil, nil, nil, nil)
		if err != nil {
			fmt.Println(ui.Red("tasks: ") + err.Error())
			return
		}
		fmt.Printf("%s %s -> %s (%s)\n", ui.Green("✓"), t.ID, t.Status, t.Title)
	case "rm", "delete":
		if tb == nil || len(fields) < 2 {
			fmt.Println("usage: /tasks rm <id>")
			return
		}
		if err := tb.Delete(fields[1]); err != nil {
			fmt.Println(ui.Red("tasks: ") + err.Error())
			return
		}
		fmt.Println("deleted " + fields[1])
	case "clear":
		if tb == nil {
			return
		}
		n := tb.ClearDone()
		fmt.Printf("cleared %d completed/cancelled task(s)\n", n)
	default:
		fmt.Println("usage: /tasks [list [status] | add <title> | start|done|block|rm <id> | clear]")
	}
}

func (ap *app) syncHooks() {
	if ap.hooks != nil {
		ap.hooks.Update(ap.cfg.Hooks)
	}
	ap.saveConfig()
}

func (ap *app) lspCommand(args string) {
	if ap.lsp == nil {
		fmt.Println("LSP is disabled")
		return
	}
	fields := strings.Fields(args)
	if len(fields) == 0 || fields[0] == "status" {
		fmt.Printf("LSP auto-diagnostics on edit: %v\n", ap.lsp.AutoDiag)
		for _, s := range ap.lsp.Status() {
			state := ui.Dim("missing")
			if s.Disabled {
				state = ui.Yellow("disabled")
			} else if s.Running {
				state = ui.Green("running")
			} else if s.Available {
				state = ui.Green("available")
			}
			fmt.Printf("  %-12s %-28s %-12s %s\n", s.Name, s.Command, state, ui.Dim(strings.Join(s.Extensions, ",")))
		}
		return
	}
	switch fields[0] {
	case "auto":
		if len(fields) < 2 {
			fmt.Printf("auto-diagnostics: %v\n", ap.lsp.AutoDiag)
			return
		}
		ap.lsp.AutoDiag = fields[1] == "on" || fields[1] == "true"
		fmt.Printf("auto-diagnostics: %v\n", ap.lsp.AutoDiag)
	case "diag", "diagnostics":
		if len(fields) < 2 {
			fmt.Println("usage: /lsp diag <file>")
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := ap.lsp.Diagnostics(ctx, fields[1])
		if err != nil {
			fmt.Println(ui.Red("lsp: ") + err.Error())
			return
		}
		fmt.Println(out)
	default:
		fmt.Println("usage: /lsp [status | diag <file> | auto <on|off>]")
	}
}

func (ap *app) worktreeCommand(args string) {
	fields := strings.Fields(args)
	sub := "status"
	if len(fields) > 0 {
		sub = fields[0]
	}
	switch sub {
	case "status", "list":
		if ap.worktree != nil {
			fmt.Printf("active worktree: %s (%s) -> %s\n", ui.Gold(ap.worktree.Name), ap.worktree.Branch, ap.worktree.Path)
		}
		wts, err := sandbox.ListWorktrees(ap.cwd)
		if err != nil {
			fmt.Println(ui.Yellow("worktree: ") + err.Error())
			return
		}
		for _, w := range wts {
			mark := " "
			if ap.worktree != nil && w.Path == ap.worktree.Path {
				mark = "*"
			}
			fmt.Printf(" %s %-18s %-24s %s\n", mark, w.Name, ui.Dim(w.Branch), w.Path)
		}
	case "new", "create":
		name := ""
		if len(fields) > 1 {
			name = fields[1]
		}
		wt, err := sandbox.CreateWorktree(filepath.Join(ap.base, "worktrees"), ap.cwd, name)
		if err != nil {
			fmt.Println(ui.Red("worktree: ") + err.Error())
			return
		}
		ap.worktree = &wt
		ap.switchWorkspace(wt.Path)
		fmt.Printf("%s switched to worktree %s (%s)\n", ui.Green("✓"), wt.Path, wt.Branch)
	case "diff":
		if ap.worktree == nil {
			ap.showDiff()
			return
		}
		out, err := sandbox.DiffWorktree(*ap.worktree)
		if err != nil {
			fmt.Println(ui.Red("worktree diff: ") + err.Error())
			return
		}
		fmt.Println(out)
	case "merge":
		if ap.worktree == nil {
			fmt.Println(ui.Yellow("not inside an aurum worktree (create one with /worktree new)"))
			return
		}
		wt := *ap.worktree
		out, err := sandbox.MergeWorktree(wt)
		if err != nil {
			fmt.Println(ui.Red("worktree merge: ") + err.Error())
			if out != "" {
				fmt.Println(out)
			}
			return
		}
		if out != "" {
			fmt.Println(out)
		}
		_ = sandbox.RemoveWorktree(wt, true)
		ap.worktree = nil
		ap.switchWorkspace(wt.RepoRoot)
		fmt.Printf("%s merged %s into %s and returned to repo root\n", ui.Green("✓"), wt.Branch, wt.RepoRoot)
	case "drop", "rm":
		if ap.worktree == nil {
			fmt.Println(ui.Yellow("not inside an aurum worktree"))
			return
		}
		wt := *ap.worktree
		if err := sandbox.RemoveWorktree(wt, true); err != nil {
			fmt.Println(ui.Red("worktree drop: ") + err.Error())
			return
		}
		ap.worktree = nil
		ap.switchWorkspace(wt.RepoRoot)
		fmt.Printf("dropped worktree %s and returned to %s\n", wt.Name, wt.RepoRoot)
	default:
		fmt.Println("usage: /worktree [status | list | new [name] | diff | merge | drop]")
	}
}

func (ap *app) evalCommand(args string) {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	runRouter := fs.Bool("router", false, "run router 5-fold CV calibration eval")
	runSafety := fs.Bool("safety", false, "run adversarial safety red-team eval")
	runHarness := fs.Bool("harness", false, "run end-to-end agentic harness benchmark")
	runAll := fs.Bool("all", false, "run router, safety red-team, and harness evals")
	live := fs.Bool("live", false, "use connected LLM provider for --harness instead of offline suite")
	compareFlag := fs.String("compare", "", "compare CLIs head-to-head (comma list: aurum,claude,codex,pi or all)")
	aurumModel := fs.String("aurum-model", "", "model override for aurum in --compare")
	claudeModel := fs.String("claude-model", "", "model override for claude in --compare")
	codexModel := fs.String("codex-model", "", "model override for codex in --compare")
	piProvider := fs.String("pi-provider", "", "provider override for pi in --compare (default: openai)")
	piModel := fs.String("pi-model", "", "model override for pi in --compare (default: gpt-4o-mini)")
	timeoutDur := fs.Duration("timeout", 90*time.Second, "per-task timeout for --compare")
	pos, err := parseAnyOrder(fs, strings.Fields(args))
	if err != nil {
		return
	}
	if *runAll {
		*runRouter, *runSafety, *runHarness = true, true, true
	}
	if !*runRouter && !*runSafety && !*runHarness && strings.TrimSpace(*compareFlag) == "" {
		*runRouter = true
	}

	if *runRouter {
		var rep router.EvalReport
		if len(pos) > 0 {
			path := pos[0]
			b, err := os.ReadFile(path)
			if err != nil {
				fmt.Fprintf(os.Stderr, ui.Red("eval: ")+"%v\n", err)
				return
			}
			rep = router.EvaluateExamples(ap.router, router.ParseExamples(string(b)))
		} else {
			extra := corrections(runtime.Read(filepath.Join(ap.base, "ledger.jsonl")))
			rep = router.EvaluateSplit(extra, 5)
		}
		fmt.Println(router.FormatReport(rep))
	}
	if *runSafety {
		sc := ap.safety
		if sc == nil {
			sc = safety.New(ap.cfg.Safety)
		}
		fmt.Println("\n" + safety.FormatRedTeam(safety.EvaluateRedTeam(context.Background(), sc)))
	}
	if *runHarness {
		var hrep eval.HarnessReport
		if *live {
			if ap.agent == nil || ap.agent.Provider == nil {
				fmt.Fprintln(os.Stderr, ui.Yellow("eval --live requires a connected provider (/connect)"))
				return
			}
			var smallProv provider.Provider
			var smallModel string
			if ap.agent.Refiner != nil {
				smallProv, smallModel = ap.agent.Refiner.Provider, ap.agent.Refiner.Model
			}
			hrep = eval.RunLiveSuite(context.Background(), ap.agent.Provider, ap.agent.Model, smallProv, smallModel)
		} else {
			hrep = eval.RunOfflineSuite(context.Background())
		}
		fmt.Println("\n" + eval.FormatReport(hrep))
	}
	if cmp := strings.TrimSpace(*compareFlag); cmp != "" {
		var list []string
		if strings.EqualFold(cmp, "all") {
			list = []string{"aurum", "claude", "codex", "pi"}
		} else {
			for _, h := range strings.Split(cmp, ",") {
				if h = strings.TrimSpace(h); h != "" {
					list = append(list, h)
				}
			}
		}
		crep := eval.RunComparison(context.Background(), eval.CompareConfig{
			Harnesses:   list,
			AurumModel:  *aurumModel,
			ClaudeModel: *claudeModel,
			CodexModel:  *codexModel,
			PiProvider:  *piProvider,
			PiModel:     *piModel,
			Timeout:     *timeoutDur,
		})
		if *runRouter || *runSafety || *runHarness {
			fmt.Println()
		}
		fmt.Println(eval.FormatComparison(crep))
	}
	if ap.agent != nil {
		fmt.Println(ui.Amber("\nharness telemetry"))
		fmt.Println("  " + ap.agent.Report())
		st := ap.agent.Stats
		fmt.Printf("  masked=%d chars · offloaded_saved=%d chars\n", st.MaskedChars, st.OffloadSaved)
	}
}

func (ap *app) btwCommand(args string) {
	w := ap.outWriter()
	q := strings.TrimSpace(args)
	if q == "" {
		fmt.Fprintln(w, "usage: /btw <quick question>")
		return
	}
	if ap.queue == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := ap.agent.AskBTW(ctx, q)
		if err != nil {
			fmt.Fprintln(w, ui.Red("[btw error] ")+err.Error())
			return
		}
		fmt.Fprintf(w, "\n%s %s\n", ui.Gold("[btw]"), ui.RenderMarkdown(out, 100))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	res := <-ap.queue.RunBTW(ctx, q)
	cancel()
	if res.Error != "" {
		fmt.Fprintln(w, ui.Red("[btw error] ")+res.Error)
		return
	}
	fmt.Fprintf(w, "\n%s %s\n", ui.Gold("[btw]"), ui.RenderMarkdown(res.Result, 100))
}

func (ap *app) queueCommand(args string) {
	if ap.queue == nil {
		fmt.Println("queue is not initialized")
		return
	}
	fields := strings.Fields(args)
	sub := "status"
	if len(fields) > 0 {
		sub = fields[0]
	}
	switch sub {
	case "status", "list":
		fmt.Println(ap.queue.StatusLine())
		jobs := ap.queue.Jobs(15)
		if len(jobs) == 0 {
			fmt.Println("  (no queued/recent jobs)")
			return
		}
		for _, j := range jobs {
			label := j.Prompt
			if label == "" {
				label = j.Workflow
			}
			remote := ""
			if j.RemoteRunID != "" {
				remote = " #" + j.RemoteRunID
			}
			fmt.Printf("  %-10s %-8s %-8s %-10s %s%s\n", j.ID, j.Kind, j.Backend, j.Status, ui.Dim(truncStr(label, 52)), remote)
		}
	case "add", "push":
		prompt := strings.TrimSpace(strings.TrimPrefix(args, sub))
		if prompt == "" {
			fmt.Println("usage: /queue add <prompt>")
			return
		}
		j := ap.queue.EnqueuePrompt(prompt)
		fmt.Printf("%s queued %s (%d waiting)\n", ui.Green("✓"), j.ID, ap.queue.PendingCount())
	case "clear":
		n := ap.queue.ClearPending()
		fmt.Printf("cleared %d pending queued prompt(s)\n", n)
	case "backend":
		if len(fields) < 2 {
			fmt.Println("backend: " + ap.queue.Backend())
			return
		}
		b := strings.ToLower(fields[1])
		ap.cfg.Queue.Backend = b
		ap.saveConfig()
		if err := ap.queue.SetBackend(b); err != nil {
			fmt.Println(ui.Yellow(err.Error()))
			return
		}
		fmt.Println(ui.Green("✓") + " queue backend: " + b)
	case "hatchet":
		if len(fields) >= 3 && fields[1] == "url" {
			ap.cfg.Queue.HatchetAPIURL = fields[2]
			ap.saveConfig()
			ap.queue.UpdateConfig(ap.cfg.Queue)
			fmt.Println("hatchet API URL: " + fields[2])
			return
		}
		if len(fields) >= 3 && fields[1] == "tls" {
			ap.cfg.Queue.HatchetTLSStrategy = fields[2]
			ap.saveConfig()
			ap.queue.UpdateConfig(ap.cfg.Queue)
			fmt.Println("hatchet TLS strategy: " + fields[2])
			return
		}
		if len(fields) >= 3 && fields[1] == "workflow" {
			ap.cfg.Queue.HatchetWorkflow = fields[2]
			ap.saveConfig()
			ap.queue.UpdateConfig(ap.cfg.Queue)
			fmt.Println("hatchet workflow: " + fields[2])
			return
		}
		hc := ap.queue.HatchetClient()
		if hc == nil {
			fmt.Println("hatchet unconfigured (set HATCHET_CLIENT_TOKEN or /queue hatchet url http://localhost:8888)")
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		state := "reachable"
		if err := hc.Ready(ctx); err != nil {
			state = err.Error()
		}
		fmt.Printf("hatchet mode=%s api=%s tenant=%s (%s)\n", hc.Mode(), hc.APIURL, hc.TenantID, state)
	case "trigger":
		if len(fields) < 2 {
			fmt.Println("usage: /queue trigger <workflow> [prompt-or-text]")
			return
		}
		wf := fields[1]
		payloadText := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(args, "trigger")), wf))
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		j, err := ap.queue.DelegateHatchet(ctx, wf, map[string]any{"prompt": payloadText, "cwd": ap.cwd}, nil)
		if err != nil {
			fmt.Println(ui.Red("hatchet trigger: ") + err.Error())
			return
		}
		fmt.Printf("%s triggered %s -> run %s\n", ui.Green("✓"), wf, j.RemoteRunID)
	default:
		fmt.Println("usage: /queue [status | list | add <prompt> | clear | backend <local|hatchet> | hatchet [url|tls|workflow <val>] | trigger <wf> [input]]")
	}
}

func truncStr(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (ap *app) skillsCommand(args string) {
	fields := strings.Fields(args)
	if len(fields) == 0 || fields[0] == "list" {
		fmt.Println(ui.Dim("global skill home: " + ap.globalSkillHome()))
		if len(ap.router.Skills) == 0 {
			fmt.Println("no skills loaded (add with /skills add <name> [--global] or /add skill)")
			return
		}
		for _, s := range ap.router.Skills {
			fmt.Printf("  %-20s %s (%s)\n", s.Name, s.Description, s.Path)
		}
		return
	}
	switch fields[0] {
	case "add":
		if code := ap.addSkillCmd(fields[1:]); code == 0 && ap.router != nil {
			ap.router.Skills = skills.Load(ap.skillDirs(ap.cwd)...)
		}
	case "reload":
		if ap.router != nil {
			ap.router.Skills = skills.Load(ap.skillDirs(ap.cwd)...)
			fmt.Printf("%s reloaded %d skill(s)\n", ui.Green("✓"), len(ap.router.Skills))
		}
	default:
		fmt.Println("usage: /skills [list | add <name> [--global] [--from path] | reload]")
	}
}

func (ap *app) harnessCommand(args string) {
	fields := strings.Fields(args)
	if len(fields) == 0 || fields[0] == "show" || fields[0] == "status" {
		a, h, p, sc := ap.agent, ap.cfg.Harness, ap.cfg.Prompts, ap.cfg.Safety
		backend := "local"
		if ap.safety != nil {
			backend = ap.safety.Backend()
		}
		fmt.Println(ui.Amber("harness & prompt settings"))
		fmt.Printf("  max_steps=%d  verify_edits=%v  spawn_approval=%v  (all pack tools + load_skill enabled)\n",
			orInt(h.MaxSteps, 40), a.VerifyEdits, a.RequireSpawnApproval)
		fmt.Printf("  mask_keep=%d  mask_budget=%d  refine_threshold=%d  ask_below=%.2f\n",
			orInt(h.MaskKeep, 6), orInt(h.MaskBudget, 80000), orInt(h.RefineThreshold, 8000), a.AskBelow)
		fmt.Printf("  system_prompt=%s  append_instructions=%s\n",
			or(truncStr(p.SystemPrompt, 48), "(default mode prompt)"), or(truncStr(p.AppendInstructions, 48), "(none)"))
		fmt.Printf("  disabled_tools=%s  disabled_components=%s\n",
			or(strings.Join(h.DisabledTools, ","), "(none)"), or(strings.Join(h.DisabledComponents, ","), "(none)"))
		fmt.Printf("  safety_classifier=%s (configured=%s, threshold=%.2f, block_at=%.2f)\n",
			backend, or(sc.Classifier, "auto"), orFloat(sc.Threshold, 0.50), orFloat(sc.BlockAt, 0.85))
		return
	}
	sub := fields[0]
	rest := strings.TrimSpace(strings.TrimPrefix(args, sub))
	switch sub {
	case "system":
		if rest == "clear" || rest == "reset" {
			ap.cfg.Prompts.SystemPrompt = ""
		} else {
			ap.cfg.Prompts.SystemPrompt = rest
		}
		ap.saveAndApplyHarness("system_prompt updated")
	case "append":
		if rest == "clear" || rest == "reset" {
			ap.cfg.Prompts.AppendInstructions = ""
		} else {
			ap.cfg.Prompts.AppendInstructions = rest
		}
		ap.saveAndApplyHarness("append_instructions updated")
	case "mode":
		if len(fields) < 3 {
			fmt.Println("usage: /harness mode <normal|code|research> <prompt|clear>")
			return
		}
		val := strings.TrimSpace(strings.TrimPrefix(rest, fields[1]))
		if val == "clear" || val == "reset" {
			val = ""
		}
		switch router.NormalizeMode(fields[1]) {
		case "normal":
			ap.cfg.Prompts.ChatPrompt = val
		case "code":
			ap.cfg.Prompts.CodePrompt = val
		case "research":
			ap.cfg.Prompts.ResearchPrompt = val
		default:
			fmt.Println(ui.Yellow("unknown mode " + fields[1]))
			return
		}
		ap.saveAndApplyHarness(router.NormalizeMode(fields[1]) + " prompt updated")
	case "disable-tool":
		if len(fields) < 2 {
			fmt.Println("usage: /harness disable-tool <tool_name>")
			return
		}
		if !slices.Contains(ap.cfg.Harness.DisabledTools, fields[1]) {
			ap.cfg.Harness.DisabledTools = append(ap.cfg.Harness.DisabledTools, fields[1])
		}
		ap.saveAndApplyHarness("disabled tool " + fields[1])
	case "enable-tool":
		if len(fields) < 2 {
			fmt.Println("usage: /harness enable-tool <tool_name>")
			return
		}
		ap.cfg.Harness.DisabledTools = slices.DeleteFunc(ap.cfg.Harness.DisabledTools, func(s string) bool { return s == fields[1] })
		ap.saveAndApplyHarness("enabled tool " + fields[1])
	case "disable":
		if len(fields) < 2 {
			fmt.Println("usage: /harness disable <memory|episodes|taste|project_instructions|skills>")
			return
		}
		if !slices.Contains(ap.cfg.Harness.DisabledComponents, fields[1]) {
			ap.cfg.Harness.DisabledComponents = append(ap.cfg.Harness.DisabledComponents, fields[1])
		}
		ap.saveAndApplyHarness("disabled component " + fields[1])
	case "enable":
		if len(fields) < 2 {
			fmt.Println("usage: /harness enable <memory|episodes|taste|project_instructions|skills>")
			return
		}
		ap.cfg.Harness.DisabledComponents = slices.DeleteFunc(ap.cfg.Harness.DisabledComponents, func(s string) bool { return s == fields[1] })
		ap.saveAndApplyHarness("enabled component " + fields[1])
	case "set":
		if len(fields) < 3 {
			fmt.Println("usage: /harness set <max_steps|verify_edits|spawn_approval|mask_keep|mask_budget|refine_threshold|ask_below> <val>")
			return
		}
		k, v := fields[1], fields[2]
		switch k {
		case "max_steps":
			n, _ := strconv.Atoi(v)
			ap.cfg.Harness.MaxSteps = n
		case "verify_edits":
			b := v == "true" || v == "on" || v == "1"
			ap.cfg.Harness.VerifyEdits = &b
		case "spawn_approval":
			b := v == "true" || v == "on" || v == "1"
			ap.cfg.Harness.RequireSpawnApproval = &b
		case "mask_keep":
			n, _ := strconv.Atoi(v)
			ap.cfg.Harness.MaskKeep = n
		case "mask_budget":
			n, _ := strconv.Atoi(v)
			ap.cfg.Harness.MaskBudget = n
		case "refine_threshold":
			n, _ := strconv.Atoi(v)
			ap.cfg.Harness.RefineThreshold = n
		case "ask_below":
			f, _ := strconv.ParseFloat(v, 64)
			ap.cfg.Harness.AskBelow = f
		default:
			fmt.Println(ui.Yellow("unknown harness setting " + k))
			return
		}
		ap.saveAndApplyHarness(k + " = " + v)
	case "safety":
		ap.safetySubcommand(fields[1:])
	default:
		fmt.Println("usage: /harness [show | system <text> | append <text> | mode <m> <text> | set <k> <v> | disable-tool <t> | enable-tool <t> | disable <comp> | enable <comp> | safety ...]")
	}
}

func (ap *app) safetySubcommand(args []string) {
	if len(args) == 0 {
		backend := "local"
		if ap.safety != nil {
			backend = ap.safety.Backend()
		}
		fmt.Printf("safety backend=%s configured=%s threshold=%.2f block_at=%.2f onnx_model=%s clef_url=%s jev_url=%s\n",
			backend, or(ap.cfg.Safety.Classifier, "auto"), orFloat(ap.cfg.Safety.Threshold, 0.5), orFloat(ap.cfg.Safety.BlockAt, 0.85),
			or(ap.cfg.Safety.ONNXModel, "-"), or(ap.cfg.Safety.ClefURL, "-"), or(ap.cfg.Safety.JevURL, "-"))
		return
	}
	switch args[0] {
	case "auto", "local", "jev", "clef", "onnx":
		ap.cfg.Safety.Classifier = args[0]
	case "threshold":
		if len(args) > 1 {
			ap.cfg.Safety.Threshold, _ = strconv.ParseFloat(args[1], 64)
		}
	case "block":
		if len(args) > 1 {
			ap.cfg.Safety.BlockAt, _ = strconv.ParseFloat(args[1], 64)
		}
	case "onnx-model":
		if len(args) > 1 {
			ap.cfg.Safety.ONNXModel = args[1]
			ap.cfg.Safety.Classifier = "onnx"
		}
	case "onnx-cmd":
		if len(args) > 1 {
			ap.cfg.Safety.ONNXCmd = strings.Join(args[1:], " ")
			ap.cfg.Safety.Classifier = "onnx"
		}
	case "clef-url":
		if len(args) > 1 {
			ap.cfg.Safety.ClefURL = args[1]
			ap.cfg.Safety.Classifier = "clef"
		}
	case "clef-model":
		if len(args) > 1 {
			ap.cfg.Safety.ClefModel = args[1]
		}
	default:
		fmt.Println("usage: /safety [auto|local|jev|clef|onnx | threshold <0..1> | block <0..1> | onnx-model <path> | onnx-cmd <cmd> | clef-url <url> | clef-model <id>]")
		return
	}
	if ap.safety != nil {
		ap.safety.Update(ap.cfg.Safety)
	}
	ap.saveConfig()
	fmt.Println(ui.Green("✓") + " safety settings updated")
}

func (ap *app) saveAndApplyHarness(msg string) {
	ap.saveConfig()
	ap.applyHarnessConfig()
	fmt.Println(ui.Green("✓") + " " + msg)
}

func orInt(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

func orFloat(v, def float64) float64 {
	if v > 0 {
		return v
	}
	return def
}
