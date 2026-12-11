// aurum: a mode-aware agent harness in a single binary.
//
//	aurum                 interactive REPL (works offline; /connect adds a provider)
//	aurum -p "prompt"     one-shot, non-interactive (-json for machine output)
//	aurum route "text"    print the routing decision (offline, no LLM call)
//	aurum doctor          providers, tools and search backends
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bhavik/aurum/internal/acp"
	"github.com/bhavik/aurum/internal/agent"
	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/hooks"
	"github.com/bhavik/aurum/internal/lsp"
	"github.com/bhavik/aurum/internal/mcp"
	"github.com/bhavik/aurum/internal/memory"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/refine"
	"github.com/bhavik/aurum/internal/router"
	"github.com/bhavik/aurum/internal/runtime"
	"github.com/bhavik/aurum/internal/sandbox"
	"github.com/bhavik/aurum/internal/skills"
	"github.com/bhavik/aurum/internal/tasks"
	"github.com/bhavik/aurum/internal/tools"
	"github.com/bhavik/aurum/internal/tui"
	"github.com/bhavik/aurum/internal/ui"
)

type app struct {
	cwd, home, base, cfgPath string
	cfg                      config.Config
	res                      config.Resolved
	agent                    *agent.Agent
	router                   *router.Router
	lsp                      *lsp.Manager
	hooks                    *hooks.Runner
	worktree                 *sandbox.Worktree

	flagProvider, flagModel string
	noRefine                bool

	attached      []string // files picked with /files
	pending       []string // !cmd output waiting for the next message
	commands      map[string]string
	loopCancel    context.CancelFunc
	loopLabel     string
	turnMu        sync.Mutex
	branchName    string
	branchAt      time.Time
	branchChecked bool
}

func main() {
	prompt := flag.String("p", "", "run one prompt non-interactively and exit")
	cont := flag.Bool("c", false, "continue the most recent session in this directory")
	resumeID := flag.String("r", "", "resume a specific session id")
	jsonOut := flag.Bool("json", false, "with -p: print a JSON result")
	mode := flag.String("mode", "", "pin a mode: chat, code or research")
	plan := flag.Bool("plan", false, "start in read-only plan mode")
	approveFlag := flag.String("approve", "", "approval mode: manual or edit")
	sandboxFlag := flag.String("sandbox", "", "sandbox mode: auto, workspace, read-only, or off")
	sandboxProvFlag := flag.String("sandbox-provider", "", "sandbox provider: local, docker, daytona, modal, e2b, or nebius")
	prov := flag.String("provider", "", "provider id (see aurum doctor)")
	model := flag.String("model", "", "model id")
	askBelow := flag.Float64("ask-below", 0.5, "ask for the mode when router confidence is below this")
	noRefine := flag.Bool("no-refine", false, "disable the small-model refinery and scout")
	worktreeFlag := flag.String("worktree", "", "run session inside an isolated git worktree (name or 'auto')")
	flag.Usage = func() { fmt.Fprintln(os.Stderr, "aurum · refined agent harness\n\n"+ui.Help()) }
	flag.Parse()

	cwd, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	ap := &app{cwd: cwd, home: home, base: config.Home(), cfgPath: config.Path(),
		flagProvider: *prov, flagModel: *model, noRefine: *noRefine}
	ap.cfg = config.Load(ap.cfgPath)
	ledger := filepath.Join(ap.base, "ledger.jsonl")
	ap.router = router.New(corrections(runtime.Read(ledger)))
	ap.router.Skills = skills.Load(agent.SkillDirs(cwd, home, ap.base)...)
	ap.router.JevKey = os.Getenv("TYPESAFE_API_KEY") // opt-in: prompts go to TypeSafe only when set
	ctx := context.Background()

	switch flag.Arg(0) {
	case "add":
		os.Exit(ap.runAdd(flag.Args()[1:]))
	case "acp":
		if err := ap.serveACP(ctx, *mode, *plan, *approveFlag, *sandboxFlag); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	case "route":
		d := ap.router.Route(ctx, strings.Join(flag.Args()[1:], " "))
		b, _ := json.MarshalIndent(d, "", "  ")
		fmt.Println(string(b))
		return
	case "doctor":
		ap.connect(ctx)
		ap.doctor(ctx)
		return
	case "models":
		ap.connect(ctx)
		ap.printModels(ctx)
		return
	case "eval":
		ap.evalCommand(strings.Join(flag.Args()[1:], " "))
		return
	case "help":
		fmt.Println(ui.Help())
		return
	}
	if *mode != "" && !slices.Contains(router.Modes, *mode) {
		fmt.Fprintf(os.Stderr, "unknown mode %q\n", *mode)
		os.Exit(2)
	}

	approveVal := ap.cfg.ApprovalMode
	if *approveFlag != "" {
		approveVal = *approveFlag
	}
	approveMode, ok := tools.ParseApprovalMode(approveVal)
	if !ok && approveVal != "" {
		fmt.Fprintf(os.Stderr, "note: approval mode %q is reserved/unsupported; using %s\n", approveVal, approveMode)
	}
	sandboxVal := ap.cfg.Sandbox
	if *sandboxFlag != "" {
		sandboxVal = *sandboxFlag
	}

	stdinTTY := ui.IsTTY(os.Stdin)
	if !stdinTTY { // piped input: `aurum < task.md` or `git diff | aurum -p "review"`
		if b, _ := io.ReadAll(os.Stdin); len(b) > 0 {
			if *prompt == "" {
				*prompt = strings.TrimSpace(string(b))
			} else {
				*prompt += "\n\n<stdin>\n" + string(b) + "\n</stdin>"
			}
		}
	}

	if *worktreeFlag != "" {
		wtName := *worktreeFlag
		if wtName == "auto" {
			wtName = ""
		}
		wt, err := sandbox.CreateWorktree(filepath.Join(ap.base, "worktrees"), cwd, wtName)
		if err != nil {
			fmt.Fprintf(os.Stderr, "worktree: %v\n", err)
			os.Exit(1)
		}
		ap.worktree = &wt
		cwd = wt.Path
		ap.cwd = wt.Path
		ap.router.Skills = skills.Load(agent.SkillDirs(cwd, home, ap.base)...)
	}

	mem := newMemoryStore(ap.base, cwd)
	sb := newSandboxPolicy(ap.cfg, sandboxVal, *sandboxProvFlag)
	taskMgr := tasks.NewManager(filepath.Join(ap.base, "tasks"))
	lspMgr := lsp.NewManager(cwd, ap.cfg.LSP)
	defer lspMgr.Close()
	hookRunner := hooks.New(ap.cfg.Hooks, cwd)
	ap.lsp = lspMgr
	ap.hooks = hookRunner
	mcpCfg := mcp.LoadConfig(
		filepath.Join(ap.base, "mcp.json"),
		filepath.Join(home, ".claude", "mcp.json"),
		filepath.Join(cwd, ".mcp.json"),
		filepath.Join(cwd, ".aurum", "mcp.json"),
	)
	mcpMgr := mcp.NewManager(mcpCfg, &mcp.TokenStore{Path: filepath.Join(ap.base, "mcp-tokens.json")}, filepath.Join(ap.base, "logs"), cwd)
	if len(mcpCfg) > 0 {
		mcpMgr.StartAll()
		defer mcpMgr.Close()
	}

	ap.agent = &agent.Agent{
		Router: ap.router,
		Tools: &tools.Context{
			Cwd:         cwd,
			ScratchDir:  filepath.Join(ap.base, "scratch"),
			Interactive: *prompt == "" && stdinTTY,
			Approve:     approveMode,
			Confirm:     confirm,
			Sandbox:     sb,
			Tasks:       taskMgr,
			Memory:      mem,
			LSP:         lspMgr,
		},
		Memory:               mem,
		MCP:                  mcpMgr,
		Hooks:                hookRunner,
		AgentDefs:            agent.LoadAgentDefs(filepath.Join(cwd, ".aurum", "agents"), filepath.Join(cwd, ".claude", "agents"), filepath.Join(ap.base, "agents")),
		WorktreeBase:         filepath.Join(ap.base, "worktrees"),
		VerifyEdits:          true,
		RequireSpawnApproval: true,
		AskBelow:             *askBelow,
		Pinned:      *mode,
		ReadOnly:    *plan,
		Effort:      ap.cfg.Effort,
		Verbose:     ap.cfg.Verbose,
		CompactAt:   ap.cfg.CompactAt,
		LedgerPath:  ledger,
		SessionDir:           filepath.Join(ap.base, "sessions"),
		Out:                  os.Stdout,
	}
	ap.agent.Tools.OnFeedback = func(approved bool, kind, target, detail string) {
		sig := memory.SignalReject
		if approved {
			sig = memory.SignalAccept
		}
		ap.agent.LearnTaste(sig, kind, target, firstLineStr(detail))
	}
	ap.connect(ctx)
	if flag.Arg(0) == "goal" {
		obj := strings.TrimSpace(strings.Join(flag.Args()[1:], " "))
		if obj == "" {
			fmt.Fprintln(os.Stderr, "usage: aurum goal \"objective\"")
			os.Exit(2)
		}
		ap.runGoal(ctx, obj)
		return
	}
	if flag.Arg(0) == "cron" {
		ap.runDueCron(ctx)
		return
	}
	saved := ap.allSessions()
	if *resumeID != "" {
		for _, s := range saved {
			if s.ID == *resumeID || strings.HasPrefix(s.ID, *resumeID) {
				ap.agent.Resume(s)
				break
			}
		}
	} else if *cont && len(saved) > 0 {
		ap.agent.Resume(saved[0])
	}
	if *prompt != "" {
		ap.oneShot(*prompt, *jsonOut)
		ap.runPreExit()
		return
	}
	ap.startMemorySync(saved)
	ap.repl()
	ap.runPreExit()
}

// connect resolves provider/model from flags, config and environment, and
// rewires the agent. Called at start and after /connect or /models.
func (ap *app) connect(ctx context.Context) {
	ap.res = ap.cfg.Resolve(ctx, ap.flagProvider, ap.flagModel)
	a := ap.agent
	if a == nil {
		return
	}
	a.Provider, a.Model, a.ContextWindow = ap.res.Provider, ap.res.Model, ap.res.ContextWindow
	if ap.cfg.ContextWindow == 0 && ap.res.Provider != nil && ap.res.Model != "" {
		if p, ok := ap.cfg.Providers[ap.res.Spec.ID]; !ok || p.ContextWindow == 0 {
			a.ContextWindow = provider.FetchModelContext(ctx, ap.res.Spec, ap.res.Key, ap.res.BaseURL, ap.res.Model, 1200*time.Millisecond)
		}
	}
	a.Models, a.Refiner = map[string]string{}, nil
	if ap.res.SmallProvider != nil && !ap.noRefine {
		a.Refiner = &refine.Refiner{Provider: ap.res.SmallProvider, Model: ap.res.SmallModel,
			Threshold: envInt("AURUM_REFINE_THRESHOLD", 8000)}
		if ap.res.SmallSpec.ID == ap.res.Spec.ID && ap.flagModel == "" {
			a.Models["chat"] = ap.res.SmallModel // plain chat doesn't need the big model
		}
	}
}

func (ap *app) oneShot(prompt string, asJSON bool) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if asJSON {
		ap.agent.Out = io.Discard
	}
	text, err := ap.agent.Turn(ctx, prompt)
	if asJSON {
		out := map[string]any{"text": text, "session": ap.agent.Session,
			"usage": map[string]int{"input_tokens": ap.agent.Usage.In, "output_tokens": ap.agent.Usage.Out}}
		if err != nil {
			out["error"] = err.Error()
		}
		_ = json.NewEncoder(os.Stdout).Encode(out)
	} else if err != nil {
		fmt.Fprintln(os.Stderr, ui.Red("error: ")+err.Error())
	}
	if err != nil {
		os.Exit(1)
	}
}

func (ap *app) repl() {
	ap.commands = loadCommands(ap.cwd, ap.home)
	ap.banner()
	if hist := ap.agent.RenderHistory(12); hist != "" {
		fmt.Println(hist)
	}
	ed := &tui.Editor{
		Placeholder: "ask anything · / for commands · @file · !shell · shift-tab mode",
		HistoryPath: filepath.Join(ap.base, "history.jsonl"),
		Status:      ap.renderStatusLine,
		Complete:    ap.completeInput,
		Fallback:    readInput,
		Prompt: func(shell bool) string {
			if shell {
				return "! "
			}
			if ap.agent.ReadOnly {
				return "plan › "
			}
			return "› "
		},
	}
	prefill := ""
	for {
		fmt.Println()
		line, ev := ed.ReadLine(prefill)
		prefill = ""
		switch ev {
		case tui.EOF:
			fmt.Println()
			return
		case tui.Interrupt:
			fmt.Println(ui.Dim("ctrl-d or /quit to exit"))
			continue
		case tui.CycleMode:
			ap.cycleMode()
			continue
		case tui.ToggleVerbose:
			ap.agent.Verbose = !ap.agent.Verbose
			ap.cfg.Verbose = ap.agent.Verbose
			ap.saveConfig()
			fmt.Printf("verbose: %v\n", ap.agent.Verbose)
			continue
		case tui.Rewind:
			if text := ap.rewindFlow(); text != "" {
				prefill = text
			}
			continue
		case tui.ScrollUp:
			tui.Pager("Responses", ui.RenderMarkdown(ap.agent.TranscriptText(), 100))
			continue
		}
		switch {
		case line == "":
		case strings.HasPrefix(line, "!"):
			ap.shell(strings.TrimSpace(line[1:]))
		case strings.HasPrefix(line, "/"):
			name, args, _ := strings.Cut(line[1:], " ")
			if ap.command(name, strings.TrimSpace(args)) {
				return
			}
		default:
			ap.send(line)
		}
	}
}

// readInput reads one message; a trailing backslash continues onto the next line.
func readInput() (string, bool) {
	var parts []string
	for {
		line, err := tools.Stdin.ReadString('\n')
		if err != nil && line == "" {
			return strings.Join(parts, "\n"), len(parts) > 0
		}
		line = strings.TrimRight(line, "\r\n")
		if cont, ok := strings.CutSuffix(line, `\`); ok {
			parts = append(parts, cont)
			fmt.Print(ui.Dim("… "))
			continue
		}
		parts = append(parts, line)
		return strings.TrimSpace(strings.Join(parts, "\n")), true
	}
}

func (ap *app) send(line string) {
	text := line + ap.mentions(line) + ap.attach(ap.attached, line)
	ap.attached = nil
	if len(ap.pending) > 0 {
		text += "\n\n" + strings.Join(ap.pending, "\n\n")
		ap.pending = nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ap.turnMu.Lock()
	_, err := ap.agent.Turn(ctx, text)
	ap.turnMu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			ap.agent.LearnTaste(memory.SignalCancel, "turn", ap.agent.Last.Mode, line)
			fmt.Println(ui.Yellow("[cancelled]"))
			return
		}
		fmt.Fprintln(os.Stderr, ui.Red("error: ")+err.Error())
	}
}

// mentions attaches files referenced as @path.
func (ap *app) mentions(line string) string {
	var files []string
	for _, f := range strings.Fields(line) {
		p, ok := strings.CutPrefix(f, "@")
		if !ok || p == "" {
			continue
		}
		p = strings.TrimRight(p, ".,;:!?)")
		if fi, err := os.Stat(ap.abs(p)); err == nil && !fi.IsDir() {
			files = append(files, p)
		}
	}
	return ap.attach(files, line)
}

// attach inlines files; ones over 50 KB are filtered by the refinery (or cut).
func (ap *app) attach(files []string, focus string) string {
	var b strings.Builder
	for _, f := range files {
		data, err := os.ReadFile(ap.abs(f))
		if err != nil {
			continue
		}
		body := string(data)
		if len(body) > 50_000 {
			refined := ""
			if r := ap.agent.Refiner; r != nil {
				stop := ui.Spin(os.Stdout, "refining "+f)
				refined, err = r.Refine(context.Background(), "select", focus, body)
				stop()
				if err != nil {
					refined = ""
				}
			}
			if refined != "" {
				body = fmt.Sprintf("[large file filtered to your message by the small model; read_file %s for the rest]\n%s", f, refined)
			} else {
				body = body[:50_000] + "\n... [truncated]"
			}
		}
		fmt.Fprintf(&b, "\n\n<file path=%q>\n%s\n</file>", f, body)
	}
	return b.String()
}

func (ap *app) abs(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(ap.cwd, p)
}

func corrections(entries []runtime.Entry) []router.Example {
	var out []router.Example
	for _, e := range entries {
		if e.UserChose && e.Text != "" {
			out = append(out, router.Example{Mode: e.Chosen, Text: e.Text, ModeOnly: true})
		}
	}
	return out
}

func confirm(q string) bool {
	if i := strings.LastIndexByte(q, '\n'); i >= 0 {
		fmt.Fprintln(os.Stderr, q[:i])
		q = q[i+1:]
	}
	fmt.Fprintf(os.Stderr, "%s [y/N] ", ui.Red(q))
	line, _ := tools.Stdin.ReadString('\n')
	return strings.EqualFold(strings.TrimSpace(line), "y")
}

func envInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func newMemoryStore(base, cwd string) *memory.Store {
	proj := config.ProjectDir(cwd)
	return &memory.Store{
		UserDir:             filepath.Join(base, "memory"),
		ProjectDir:          filepath.Join(proj, "memory"),
		EpisodesPath:        filepath.Join(base, "episodes.jsonl"),
		ProjectEpisodesPath: filepath.Join(proj, "episodes.jsonl"),
		UserTastePath:       filepath.Join(base, "TASTE.md"),
		ProjectTastePath:    filepath.Join(cwd, ".aurum", "TASTE.md"),
		UserTasteLog:        filepath.Join(base, "taste.jsonl"),
		ProjectTasteLog:     filepath.Join(proj, "taste.jsonl"),
		Cwd:                 cwd,
	}
}

func (ap *app) startMemorySync(sessions []agent.Session) {
	if ap.agent == nil || ap.agent.Provider == nil || ap.agent.Memory == nil {
		return
	}
	ag := ap.agent
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = ag.BackfillEpisodes(ctx, sessions, 3)
		if tasteNeedsDistill(ag.Memory) {
			_ = ag.DistillTaste(ctx)
		}
	}()
}

func tasteNeedsDistill(m *memory.Store) bool {
	if m == nil {
		return false
	}
	for _, p := range [][2]string{
		{m.ProjectTasteLog, m.ProjectTastePath},
		{m.UserTasteLog, m.UserTastePath},
	} {
		if p[0] == "" || p[1] == "" {
			continue
		}
		logInfo, err := os.Stat(p[0])
		if err != nil {
			continue
		}
		mdInfo, err := os.Stat(p[1])
		if err != nil || logInfo.ModTime().After(mdInfo.ModTime()) {
			return true
		}
	}
	return false
}

func firstLineStr(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if len(l) > 120 {
		return l[:120]
	}
	return l
}

func newSandboxPolicy(cfg config.Config, modeFlag, provFlag string) *sandbox.Policy {
	prov := cfg.SandboxProvider
	if provFlag != "" {
		prov = provFlag
	}
	p := &sandbox.Policy{
		Mode:    sandbox.Parse(modeFlag),
		Network: !cfg.SandboxNoNetwork,
	}
	if prov != "" && prov != "local" {
		sc := cfg.SandboxConfigs[prov]
		kind := sc.Type
		if kind == "" {
			kind = prov
		}
		p.Remote = &sandbox.RemoteConfig{
			Provider:  kind,
			BaseURL:   sc.BaseURL,
			APIKey:    sc.APIKey,
			APIKeyEnv: sc.APIKeyEnv,
			Image:     sc.Image,
			SandboxID: sc.SandboxID,
		}
	}
	return p
}

func (ap *app) serveACP(ctx context.Context, pinned string, readOnly bool, approveFlag, sandboxFlag string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	approveVal := ap.cfg.ApprovalMode
	if approveFlag != "" {
		approveVal = approveFlag
	}
	approveMode, _ := tools.ParseApprovalMode(approveVal)
	sandboxVal := ap.cfg.Sandbox
	if sandboxFlag != "" {
		sandboxVal = sandboxFlag
	}
	return acp.Serve(ctx, os.Stdout, os.Stdin, acp.Options{
		Version:    "0.1.0",
		DefaultCwd: ap.cwd,
		NewAgent: func(cwd string, extraMCP map[string]mcp.ServerConfig) (*agent.Agent, func()) {
			if cwd == "" {
				cwd = ap.cwd
			}
			res := ap.cfg.Resolve(ctx, ap.flagProvider, ap.flagModel)
			mem := newMemoryStore(ap.base, cwd)
			sb := newSandboxPolicy(ap.cfg, sandboxVal, "")
			taskMgr := tasks.NewManager(filepath.Join(ap.base, "tasks"))
			acpLSP := lsp.NewManager(cwd, ap.cfg.LSP)
			acpHooks := hooks.New(ap.cfg.Hooks, cwd)
			mcpCfg := mcp.LoadConfig(
				filepath.Join(ap.base, "mcp.json"),
				filepath.Join(ap.home, ".claude", "mcp.json"),
				filepath.Join(cwd, ".mcp.json"),
				filepath.Join(cwd, ".aurum", "mcp.json"),
			)
			for k, v := range extraMCP {
				mcpCfg[k] = v
			}
			mcpMgr := mcp.NewManager(mcpCfg, &mcp.TokenStore{Path: filepath.Join(ap.base, "mcp-tokens.json")}, filepath.Join(ap.base, "logs"), cwd)
			if len(mcpCfg) > 0 {
				mcpMgr.StartAll()
			}
			ag := &agent.Agent{
				Provider:      res.Provider,
				Model:         res.Model,
				ContextWindow: res.ContextWindow,
				Models:        map[string]string{},
				Router:        ap.router,
				Memory:               mem,
				MCP:                  mcpMgr,
				Hooks:                acpHooks,
				AgentDefs:            agent.LoadAgentDefs(filepath.Join(cwd, ".aurum", "agents"), filepath.Join(cwd, ".claude", "agents"), filepath.Join(ap.base, "agents")),
				WorktreeBase:         filepath.Join(ap.base, "worktrees"),
				VerifyEdits:          true,
				RequireSpawnApproval: true,
				Pinned:               pinned,
				ReadOnly:      readOnly,
				CompactAt:     ap.cfg.CompactAt,
				LedgerPath:    filepath.Join(ap.base, "ledger.jsonl"),
				SessionDir:    filepath.Join(ap.base, "sessions"),
				Out:           io.Discard,
				Tools: &tools.Context{
					Cwd:        cwd,
					ScratchDir: filepath.Join(ap.base, "scratch"),
					Approve:    approveMode,
					Sandbox:    sb,
					Tasks:      taskMgr,
					Memory:     mem,
					LSP:        acpLSP,
				},
			}
			ag.Tools.OnFeedback = func(approved bool, kind, target, detail string) {
				sig := memory.SignalReject
				if approved {
					sig = memory.SignalAccept
				}
				ag.LearnTaste(sig, kind, target, firstLineStr(detail))
			}
			if res.SmallProvider != nil && !ap.noRefine {
				ag.Refiner = &refine.Refiner{
					Provider:  res.SmallProvider,
					Model:     res.SmallModel,
					Threshold: envInt("AURUM_REFINE_THRESHOLD", 8000),
				}
				if res.SmallSpec.ID == res.Spec.ID && ap.flagModel == "" {
					ag.Models["chat"] = res.SmallModel
				}
			}
			return ag, func() {
				acpLSP.Close()
				mcpMgr.Close()
			}
		},
	})
}
