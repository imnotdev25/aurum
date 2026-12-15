// aurum: a mode-aware agent harness in a single binary.
//
//	aurum                 interactive REPL (works offline; /connect adds a provider)
//	aurum -p "prompt"     one-shot, non-interactive (-json for machine output)
//	aurum route "text"    print the routing decision (offline, no LLM call)
//	aurum doctor          providers, tools and search backends
package app

import (
	"context"
	"encoding/base64"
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
	"sync/atomic"
	"time"

	"github.com/bhavik/aurum/internal/acp"
	"github.com/bhavik/aurum/internal/agent"
	"github.com/bhavik/aurum/internal/config"
	"github.com/bhavik/aurum/internal/hooks"
	"github.com/bhavik/aurum/internal/lsp"
	"github.com/bhavik/aurum/internal/mcp"
	"github.com/bhavik/aurum/internal/memory"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/queue"
	"github.com/bhavik/aurum/internal/refine"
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

type app struct {
	cwd, home, base, cfgPath string
	cfg                      config.Config
	res                      config.Resolved
	agent                    *agent.Agent
	router                   *router.Router
	lsp                      *lsp.Manager
	hooks                    *hooks.Runner
	safety                   *safety.Classifier
	worktree                 *sandbox.Worktree
	queue                    *queue.Manager
	waitingConfirm           atomic.Bool

	flagProvider, flagModel string
	noRefine                bool

	attached      []string // files picked with /files
	pending       []string // !cmd output waiting for the next message
	prefill       string // draft restored into next ReadLine
	ed            *tui.Editor
	live          *tui.LiveSession
	liveMu        sync.Mutex
	commands      map[string]string
	loopCancel    context.CancelFunc
	loopLabel     string
	turnMu        sync.Mutex
	branchName    string
	branchAt      time.Time
	branchChecked bool
}

// Main runs the aurum CLI and interactive REPL.
func Main() {
	prompt := flag.String("p", "", "run one prompt non-interactively and exit")
	cont := flag.Bool("c", false, "continue the most recent session in this directory")
	resumeID := flag.String("r", "", "resume a specific session id")
	jsonOut := flag.Bool("json", false, "with -p: print a JSON result")
	mode := flag.String("mode", "", "pin a mode: normal, code or research")
	plan := flag.Bool("plan", false, "start in read-only plan mode")
	approveFlag := flag.String("approve", "", "approval mode: manual, edit, or auto")
	sandboxFlag := flag.String("sandbox", "", "sandbox mode: auto, workspace, read-only, or off")
	sandboxProvFlag := flag.String("sandbox-provider", "", "sandbox provider: local, docker, daytona, modal, e2b, nebius, or brickie")
	prov := flag.String("provider", "", "provider id (see aurum doctor)")
	model := flag.String("model", "", "model id")
	askBelow := flag.Float64("ask-below", 0.5, "ask for the mode when router confidence is below this")
	maxBudget := flag.Float64("max-budget", 0, "maximum USD spend allowed for this session")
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
	ap.router.Skills = skills.Load(ap.skillDirs(cwd)...)
	ap.router.JevKey = os.Getenv("TYPESAFE_API_KEY") // opt-in: prompts go to TypeSafe only when set
	ctx := context.Background()

	switch flag.Arg(0) {
	case "add":
		os.Exit(ap.runAdd(flag.Args()[1:]))
	case "mcp":
		os.Exit(ap.runMCPCmd(ctx, flag.Args()[1:]))
	case "export":
		os.Exit(ap.runExportCmd(flag.Args()[1:]))
	case "completion":
		shellName := "bash"
		if flag.NArg() > 1 {
			shellName = flag.Arg(1)
		}
		script, err := completionScript(shellName)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		fmt.Print(script)
		return
	case "update":
		os.Exit(ap.runUpdateCmd(ctx, flag.Args()[1:]))
	case "version":
		fmt.Println("aurum " + Version)
		return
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
	ap.applyHarnessConfig()
		ap.doctor(ctx)
		return
	case "models":
		ap.connect(ctx)
	ap.applyHarnessConfig()
		ap.printModels(ctx)
		return
	case "eval":
		ap.evalCommand(strings.Join(flag.Args()[1:], " "))
		return
	case "queue":
		ap.queue = queue.NewManager(filepath.Join(ap.base, "queue.json"), ap.cfg.Queue, queue.Handlers{})
		ap.queueCommand(strings.Join(flag.Args()[1:], " "))
		return
	case "help":
		fmt.Println(ui.Help())
		return
	}
	if *mode != "" {
		*mode = router.NormalizeMode(*mode)
		if !slices.Contains(router.Modes, *mode) {
			fmt.Fprintf(os.Stderr, "unknown mode %q\n", *mode)
			os.Exit(2)
		}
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
		ap.router.Skills = skills.Load(ap.skillDirs(cwd)...)
	}

	mem := newMemoryStore(ap.base, cwd)
	sb := newSandboxPolicy(ap.cfg, sandboxVal, *sandboxProvFlag)
	taskMgr := tasks.NewManager(filepath.Join(ap.base, "tasks"))
	taskBoard := tasks.NewBoard(filepath.Join(cwd, ".aurum", "tasks.json"))
	lspMgr := lsp.NewManager(cwd, ap.cfg.LSP)
	defer lspMgr.Close()
	hookRunner := hooks.New(ap.cfg.Hooks, cwd)
	ap.lsp = lspMgr
	ap.hooks = hookRunner
	ap.safety = safety.New(ap.cfg.Safety)
	ap.queue = queue.NewManager(filepath.Join(ap.base, "queue.json"), ap.cfg.Queue, queue.Handlers{
		RunPrompt: func(runCtx context.Context, qPrompt string) (string, error) {
			return ap.runQueuedPrompt(runCtx, qPrompt)
		},
		RunBTW: func(btwCtx context.Context, q string) (string, error) {
			return ap.agent.AskBTW(btwCtx, q)
		},
	})
	ap.queue.Start(ctx)
	defer ap.queue.Close()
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
			Confirm:     ap.confirmPrompt,
			Sandbox:     sb,
			Tasks:       taskMgr,
			TaskBoard:   taskBoard,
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
		Effort:           ap.cfg.Effort,
		Style:            ap.cfg.Style,
		Verbose:          ap.cfg.Verbose,
		CompactAt:        ap.cfg.CompactAt,
		SessionBudgetUSD: ap.cfg.SessionBudgetUSD,
		LedgerPath:       ledger,
		SessionDir:       filepath.Join(ap.base, "sessions"),
		GlobalSystemPath: filepath.Join(ap.base, "SYSTEM.md"),
		Out:              os.Stdout,
	}
	if *maxBudget > 0 {
		ap.agent.SessionBudgetUSD = *maxBudget
	}
	ap.agent.Tools.SafetyCheck = func(kind, target, detail string) (string, float64, string) {
		if ap.safety == nil {
			return safety.VerdictAsk, 0.5, ""
		}
		d := ap.safety.Classify(context.Background(), kind, target, detail)
		return d.Verdict, d.Risk, d.Reason
	}
	ap.agent.Tools.OnFeedback = func(approved bool, kind, target, detail string) {
		sig := memory.SignalReject
		if approved {
			sig = memory.SignalAccept
		}
		ap.agent.LearnTaste(sig, kind, target, firstLineStr(detail))
	}
	ap.connect(ctx)
	ap.applyHarnessConfig()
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
		thresh := envInt("AURUM_REFINE_THRESHOLD", 8000)
		if ap.cfg.Harness.RefineThreshold > 0 {
			thresh = ap.cfg.Harness.RefineThreshold
		}
		a.Refiner = &refine.Refiner{Provider: ap.res.SmallProvider, Model: ap.res.SmallModel,
			Threshold: thresh}
		if ap.res.SmallSpec.ID == ap.res.Spec.ID && ap.flagModel == "" {
			a.Models["normal"] = ap.res.SmallModel // plain normal turns don't need the big model
		}
	}
	ap.applyHarnessConfig()
}

func (ap *app) applyHarnessConfig() {
	if ap.agent == nil {
		return
	}
	a, h := ap.agent, ap.cfg.Harness
	a.Prompts = ap.cfg.Prompts
	a.DisabledTools = slices.Clone(h.DisabledTools)
	a.DisabledComponents = slices.Clone(h.DisabledComponents)
	if h.MaxSteps > 0 {
		a.MaxSteps = h.MaxSteps
	}
	if h.MaskKeep > 0 {
		a.MaskKeep = h.MaskKeep
	}
	if h.MaskBudget > 0 {
		a.MaskBudget = h.MaskBudget
	}
	if h.AskBelow > 0 {
		a.AskBelow = h.AskBelow
	}
	if h.VerifyEdits != nil {
		a.VerifyEdits = *h.VerifyEdits
	}
	if h.RequireSpawnApproval != nil {
		a.RequireSpawnApproval = *h.RequireSpawnApproval
	}
}

func (ap *app) oneShot(prompt string, asJSON bool) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if asJSON {
		ap.agent.Out = io.Discard
	}
	t0 := time.Now()
	text, err := ap.agent.Turn(ctx, prompt)
	if asJSON {
		saved := ap.agent.Stats.MaskedChars + ap.agent.Stats.OffloadSaved
		if ap.agent.Refiner != nil {
			saved += max(0, ap.agent.Refiner.RawBytes-ap.agent.Refiner.KeptBytes)
		}
		out := map[string]any{
			"text":        text,
			"session":     ap.agent.Session,
			"model":       ap.agent.Model,
			"duration_ms": time.Since(t0).Milliseconds(),
			"cost_usd":    ap.agent.SessionCost(),
			"tool_calls":  ap.agent.Stats.ToolCalls,
			"tool_errors": ap.agent.Stats.ToolErrors,
			"saved_bytes": saved,
			"usage": map[string]int{
				"input_tokens":               ap.agent.Usage.In,
				"output_tokens":              ap.agent.Usage.Out,
				"cache_read_input_tokens":    ap.agent.Usage.CacheRead,
				"cache_creation_input_tokens": ap.agent.Usage.CacheWrite,
			},
		}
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
		Cwd:         ap.cwd,
		PasteDir:    filepath.Join(ap.cwd, ".aurum", "pastes"),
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
	ap.ed = ed
	for {
		fmt.Println()
		prefill := ap.prefill
		ap.prefill = ""
		line, ev := ed.ReadLine(prefill)
		if ev == tui.ScrollUp {
			w := max(40, tui.Cols()-2)
			line, ev = ed.ScrollPager("Responses", ui.RenderMarkdown(ap.agent.TranscriptText(), w), line)
			if ev == tui.Wake {
				ap.prefill = line
				continue
			}
		}
		switch ev {
		case tui.EOF:
			fmt.Println()
			return
		case tui.Interrupt:
			fmt.Println(ui.Dim("ctrl-d or /quit to exit"))
			continue
		case tui.CycleMode:
			ap.cycleMode()
			ap.prefill = line
			continue
		case tui.ToggleVerbose:
			ap.agent.Verbose = !ap.agent.Verbose
			ap.cfg.Verbose = ap.agent.Verbose
			ap.saveConfig()
			fmt.Printf("verbose: %v\n", ap.agent.Verbose)
			ap.prefill = line
			continue
		case tui.Rewind:
			if text := ap.rewindFlow(); text != "" {
				ap.prefill = text
			}
			continue
		}
		if ap.dispatch(line) {
			return
		}
	}
}

func (ap *app) dispatch(line string) bool {
	switch {
	case line == "":
		return false
	case strings.HasPrefix(line, "!"):
		ap.shell(strings.TrimSpace(line[1:]))
		return false
	case strings.HasPrefix(line, "/"):
		name, args, _ := strings.Cut(line[1:], " ")
		return ap.command(name, strings.TrimSpace(args))
	default:
		ap.send(line)
		return false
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

func (ap *app) outWriter() io.Writer {
	if ap.agent != nil && ap.agent.Out != nil && ap.agent.Out != io.Discard {
		return ap.agent.Out
	}
	return os.Stdout
}

func (ap *app) send(line string) {
	if ap.queue != nil && ap.queue.IsBusy() {
		j := ap.queue.EnqueuePrompt(line)
		fmt.Fprintf(ap.outWriter(), "%s queued %s (%d waiting)\n", ui.Dim("📬"), j.ID, ap.queue.PendingCount())
		return
	}
	if ap.queue != nil {
		ap.queue.SetBusy(true)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	// When running interactively in a TTY, keep the input box visibly docked at the bottom
	// with the animated gold processing bar right above it, queuing follow-up prompts cleanly.
	if ap.agent != nil && ap.agent.Tools != nil && ap.agent.Tools.Interactive && ap.ed != nil && ui.IsTTY(os.Stdin) && ui.IsTTY(os.Stdout) {
		queuedCount := func() int {
			if ap.queue == nil {
				return 0
			}
			return ap.queue.PendingCount()
		}
		var live *tui.LiveSession
		live, err := ap.ed.StartLive(os.Stdout, func(in string) {
			if strings.HasPrefix(in, "/btw") {
				q := strings.TrimSpace(strings.TrimPrefix(in, "/btw"))
				if q != "" {
					go ap.btwCommand(q)
				}
				return
			}
			if ap.queue != nil {
				j := ap.queue.EnqueuePrompt(in)
				fmt.Fprintf(live.Writer(), "\n%s queued %s (%d waiting)\n", ui.Cyan("📬"), j.ID, ap.queue.PendingCount())
			}
		}, func() {
			cancel()
		}, queuedCount)
		if err == nil {
			ap.liveMu.Lock()
			ap.live = live
			ap.liveMu.Unlock()
			prevOut, prevMD, prevSpin := ap.agent.Out, ap.agent.MarkdownOut, ap.agent.OnSpin
			ap.agent.Out = live.Writer()
			ap.agent.MarkdownOut = true
			ap.agent.OnSpin = live.SetActivity

			_, _ = ap.runPromptWithContext(ctx, line)
			if ap.queue != nil {
				ap.queue.SetBusy(false)
				ap.queue.Drain(context.Background())
			}

			draft := live.Stop()
			ap.agent.Out, ap.agent.MarkdownOut, ap.agent.OnSpin = prevOut, prevMD, prevSpin
			ap.liveMu.Lock()
			ap.live = nil
			ap.liveMu.Unlock()
			if draft != "" {
				ap.prefill = draft
			}
			return
		}
	}

	stopWatch := func() {}
	if ap.agent != nil && ap.agent.Tools != nil && ap.agent.Tools.Interactive && ui.IsTTY(os.Stdin) {
		stopWatch = tui.StartLineWatcher(ap.waitingConfirm.Load, func(in string) {
			if strings.HasPrefix(in, "/btw") {
				q := strings.TrimSpace(strings.TrimPrefix(in, "/btw"))
				if q != "" {
					ap.btwCommand(q)
				}
				return
			}
			if ap.queue != nil {
				j := ap.queue.EnqueuePrompt(in)
				fmt.Printf("\n%s queued %s (%d waiting)\n", ui.Dim("📬"), j.ID, ap.queue.PendingCount())
			}
		})
	}

	_, _ = ap.runPromptWithContext(ctx, line)

	if ap.queue != nil {
		ap.queue.SetBusy(false)
		ap.queue.Drain(context.Background())
	}
	stopWatch()
}

func (ap *app) runQueuedPrompt(ctx context.Context, line string) (string, error) {
	fmt.Fprintf(ap.outWriter(), "\n%s %s\n", ui.UserLabel(), line)
	return ap.runPromptWithContext(ctx, line)
}

func (ap *app) runPromptTurn(line string) (string, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return ap.runPromptWithContext(ctx, line)
}

func (ap *app) runPromptWithContext(ctx context.Context, line string) (string, error) {
	text, imgBlocks := ap.buildTurnInputs(line)
	ap.attached = nil
	if len(ap.pending) > 0 {
		text += "\n\n" + strings.Join(ap.pending, "\n\n")
		ap.pending = nil
	}
	ap.turnMu.Lock()
	out, err := ap.agent.TurnWithBlocks(ctx, text, imgBlocks)
	ap.turnMu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			ap.agent.LearnTaste(memory.SignalCancel, "turn", ap.agent.Last.Mode, line)
			fmt.Fprintln(ap.outWriter(), ui.Yellow("[cancelled]"))
			return "", err
		}
		fmt.Fprintln(os.Stderr, ui.Red("error: ")+err.Error())
		return "", err
	}
	return out, nil
}

func (ap *app) buildTurnInputs(line string) (string, []provider.Block) {
	mentionedText, mentionedImgs := splitTextAndImagePaths(ap.mentionPaths(line))
	attachedText, attachedImgs := splitTextAndImagePaths(ap.attached)
	pasteText, pasteImgs := ap.resolvePasteRefs(line)

	var imgFiles []string
	imgFiles = append(imgFiles, mentionedImgs...)
	imgFiles = append(imgFiles, pasteImgs...)
	imgFiles = append(imgFiles, attachedImgs...)

	imgNotes, imgBlocks := ap.loadImageBlocks(imgFiles)
	text := line + ap.attach(mentionedText, line) + pasteText + ap.attach(attachedText, line) + imgNotes
	return text, imgBlocks
}

func (ap *app) mentionPaths(line string) []string {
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
	return files
}

// mentions attaches files referenced as @path.
func (ap *app) mentions(line string) string {
	return ap.attach(ap.mentionPaths(line), line)
}

// pasteRefs resolves [pasted .aurum/pastes/... · ...] placeholders and
// references the saved file (with bounded preview for huge pastes) into context.
func (ap *app) pasteRefs(line string) string {
	txt, _ := ap.resolvePasteRefs(line)
	return txt
}

func (ap *app) resolvePasteRefs(line string) (string, []string) {
	var b strings.Builder
	var imgs []string
	seen := map[string]bool{}
	rest := line
	for {
		idx := strings.Index(rest, "[pasted ")
		if idx < 0 {
			break
		}
		rest = rest[idx+len("[pasted "):]
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			break
		}
		inside := rest[:end]
		rest = rest[end+1:]
		relPath, _, _ := strings.Cut(inside, " ")
		relPath = strings.TrimSpace(relPath)
		if relPath == "" || seen[relPath] {
			continue
		}
		seen[relPath] = true
		abs := filepath.Clean(ap.abs(relPath))
		if rel, err := filepath.Rel(ap.cwd, abs); err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			continue
		}
		if _, ok := imageMediaType(relPath); ok {
			imgs = append(imgs, relPath)
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		body := string(data)
		lines := strings.Count(body, "\n") + 1
		if len(body) > 8000 {
			head := body[:4000]
			tail := body[len(body)-2000:]
			body = head + "\n... [large pasted text saved at " + relPath + "; inspect with read_file/grep/bm25_search] ...\n" + tail
		}
		fmt.Fprintf(&b, "\n\n<pasted_text path=%q lines=\"%d\" bytes=\"%d\">\n%s\n</pasted_text>", relPath, lines, len(data), body)
	}
	return b.String(), imgs
}

func imageMediaType(path string) (string, bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".gif":
		return "image/gif", true
	case ".webp":
		return "image/webp", true
	default:
		return "", false
	}
}

func splitTextAndImagePaths(files []string) (textFiles, imgFiles []string) {
	for _, f := range files {
		if _, ok := imageMediaType(f); ok {
			imgFiles = append(imgFiles, f)
		} else {
			textFiles = append(textFiles, f)
		}
	}
	return textFiles, imgFiles
}

func (ap *app) loadImageBlocks(files []string) (string, []provider.Block) {
	const maxImageBytes = 20 << 20
	var b strings.Builder
	var blocks []provider.Block
	seen := map[string]bool{}
	for _, f := range files {
		if seen[f] {
			continue
		}
		seen[f] = true
		mime, ok := imageMediaType(f)
		if !ok {
			continue
		}
		abs := ap.abs(f)
		fi, err := os.Stat(abs)
		if err != nil || fi.IsDir() || fi.Size() == 0 || fi.Size() > maxImageBytes {
			continue
		}
		raw, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		blocks = append(blocks, provider.Block{
			Type: "image",
			Source: &provider.ImageSource{
				Type:      "base64",
				MediaType: mime,
				Data:      base64.StdEncoding.EncodeToString(raw),
			},
		})
		fmt.Fprintf(&b, "\n\n[attached image: %s (%s, %d bytes)]", f, mime, len(raw))
	}
	return b.String(), blocks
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

func (ap *app) confirmPrompt(q string) bool {
	ap.waitingConfirm.Store(true)
	defer ap.waitingConfirm.Store(false)
	ap.liveMu.Lock()
	live := ap.live
	ap.liveMu.Unlock()
	if live != nil {
		return live.Pause(func() bool { return confirm(q) })
	}
	return confirm(q)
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
			BaseURL:   or(sc.BaseURL, cfg.Queue.HatchetAPIURL),
			APIKey:    sc.APIKey,
			APIKeyEnv: sc.APIKeyEnv,
			Image:     sc.Image,
			SandboxID: sc.SandboxID,
		}
		if kind == "brickie" {
			if p.Remote.APIKey == "" {
				p.Remote.APIKey = cfg.Queue.HatchetToken
			}
			if p.Remote.APIKeyEnv == "" {
				p.Remote.APIKeyEnv = cfg.Queue.HatchetTokenEnv
			}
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
			taskBoard := tasks.NewBoard(filepath.Join(cwd, ".aurum", "tasks.json"))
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
					TaskBoard:  taskBoard,
					Memory:     mem,
					LSP:        acpLSP,
				},
			}
			ag.Tools.SafetyCheck = func(kind, target, detail string) (string, float64, string) {
				d := safety.New(ap.cfg.Safety).Classify(context.Background(), kind, target, detail)
				return d.Verdict, d.Risk, d.Reason
			}
			ag.Prompts = ap.cfg.Prompts
			ag.GlobalSystemPath = filepath.Join(ap.base, "SYSTEM.md")
			ag.DisabledTools = slices.Clone(ap.cfg.Harness.DisabledTools)
			ag.DisabledComponents = slices.Clone(ap.cfg.Harness.DisabledComponents)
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
					ag.Models["normal"] = res.SmallModel
				}
			}
			return ag, func() {
				acpLSP.Close()
				mcpMgr.Close()
			}
		},
	})
}
