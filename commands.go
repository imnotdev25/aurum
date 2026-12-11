package main

import (
	"bytes"
	"context"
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
	"github.com/bhavik/aurum/internal/hooks"
	"github.com/bhavik/aurum/internal/lsp"
	"github.com/bhavik/aurum/internal/memory"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/router"
	"github.com/bhavik/aurum/internal/runtime"
	"github.com/bhavik/aurum/internal/sandbox"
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
	case "lsp":
		ap.lspCommand(args)
	case "worktree", "wt":
		ap.worktreeCommand(args)
	case "eval":
		ap.evalCommand(args)
	case "skills":
		if len(ap.router.Skills) == 0 {
			fmt.Println("no skills loaded (add one with /add skill)")
		} else {
			for _, s := range ap.router.Skills {
				fmt.Printf("  %-20s %s (%s)\n", s.Name, s.Description, s.Path)
			}
		}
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
	case "sessions", "resume":
		ap.pickSession(args)
	case "agents":
		ap.agentsCommand(args)
	case "connect", "login":
		ap.connectFlow()
	case "models", "model":
		ap.pickModel(args)
	case "cost", "usage":
		fmt.Println(a.Report())
	case "scroll":
		tui.Pager("Responses", ui.RenderMarkdown(a.TranscriptText(), 100))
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
		pick, err := tools.Pick("approval mode", []string{"manual", "edit"}, false)
		if err != nil {
			fmt.Printf("approval mode: %s\n", ap.agent.Tools.Approve)
			return
		}
		args = pick
	}
	m, ok := tools.ParseApprovalMode(args)
	if !ok {
		fmt.Println(ui.Yellow(fmt.Sprintf("%q is reserved for a future release; keeping %s", args, ap.agent.Tools.Approve)))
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
		pick, err := tools.Pick("sandbox", []string{"workspace", "read-only", "off", "provider: local", "provider: docker", "provider: daytona", "provider: modal", "provider: e2b", "provider: nebius"}, false)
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
		jobs := c.Load()
		if len(jobs) == 0 {
			fmt.Println("no cron jobs (use: /cron add <schedule> <prompt>)")
			return
		}
		for _, j := range jobs {
			fmt.Printf("  %-10s %-18s next=%s  %s\n", j.ID, j.Schedule, j.NextRun.Format("15:04"), j.Prompt)
		}
		return
	}
	switch fields[0] {
	case "add":
		if len(fields) < 3 {
			fmt.Println(`usage: /cron add "every 30m" <prompt> (or 5-field cron / @daily)`)
			return
		}
		sched := fields[1]
		rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(args, "add")), sched))
		if strings.HasPrefix(sched, `"`) {
			if end := strings.Index(args, `"`); end >= 0 {
				after := args[end+1:]
				if end2 := strings.Index(after, `"`); end2 >= 0 {
					sched = after[:end2]
					rest = strings.TrimSpace(after[end2+1:])
				}
			}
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
		return
	}
	switch fields[0] {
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
		fmt.Println("usage: /hooks [list | protect <glob> | unprotect <glob> | add <event> <match> <cmd> | rm <event> <n>]")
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
	path := strings.TrimSpace(args)
	var rep router.EvalReport
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, ui.Red("eval: ")+"%v\n", err)
			return
		}
		exs := router.ParseExamples(string(b))
		rep = router.EvaluateExamples(ap.router, exs)
	} else {
		extra := corrections(runtime.Read(filepath.Join(ap.base, "ledger.jsonl")))
		rep = router.EvaluateSplit(extra, 5)
	}
	fmt.Println(router.FormatReport(rep))
	if ap.agent != nil {
		fmt.Println(ui.Amber("\nharness telemetry"))
		fmt.Println("  " + ap.agent.Report())
		st := ap.agent.Stats
		fmt.Printf("  masked=%d chars · offloaded_saved=%d chars\n", st.MaskedChars, st.OffloadSaved)
	}
}
