package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/bhavik/aurum/internal/agent"
	"github.com/bhavik/aurum/internal/hooks"
	"github.com/bhavik/aurum/internal/lsp"
	"github.com/bhavik/aurum/internal/mcp"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/tasks"
	"github.com/bhavik/aurum/internal/tools"
	"github.com/bhavik/aurum/internal/ui"
)

// Version is set at build time via -ldflags "-X github.com/bhavik/aurum/internal/app.Version=...".
var Version = "0.1.0"

var releaseLatestURL = "https://api.github.com/repos/imnotdev25/aurum/releases/latest"

// --- Export (HTML / Markdown / JSONL) ---

func (ap *app) runExportCmd(args []string) int {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	format := fs.String("format", "", "export format: html, markdown, or jsonl")
	outPath := fs.String("o", "", "output file path (or '-' for stdout)")
	pos, err := parseAnyOrder(fs, args)
	if err != nil {
		return 2
	}
	target := "last"
	if len(pos) > 0 {
		target = pos[0]
	}
	sessions := ap.allSessions()
	if len(sessions) == 0 {
		fmt.Fprintln(os.Stderr, "no saved sessions found")
		return 1
	}
	chosen := sessions[0]
	if target != "" && target != "last" {
		found := false
		for _, s := range sessions {
			if s.ID == target || strings.HasPrefix(s.ID, target) || strings.EqualFold(s.Title, target) {
				chosen, found = s, true
				break
			}
		}
		if !found {
			fmt.Fprintf(os.Stderr, "session %q not found\n", target)
			return 1
		}
	}
	fmtName := inferExportFormat(*format, *outPath)
	body, err := agent.ExportSession(chosen, ap.res.Model, provider.Usage{}, fmtName)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *outPath == "-" {
		fmt.Print(body)
		return 0
	}
	dest, err := agent.WriteExport(*outPath, filepath.Join(ap.cwd, ".aurum"), chosen.ID, fmtName, body)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("%s exported %s → %s\n", ui.Green("✓"), fmtName, dest)
	return 0
}

func (ap *app) exportCommand(args string) {
	fields := strings.Fields(args)
	fmtName := ""
	outPath := ""
	switch len(fields) {
	case 0:
		fmtName = "markdown"
	case 1:
		switch strings.ToLower(fields[0]) {
		case "html", "htm", "md", "markdown", "jsonl":
			fmtName = fields[0]
		default:
			outPath = fields[0]
			fmtName = inferExportFormat("", outPath)
		}
	default:
		fmtName = fields[0]
		outPath = strings.Join(fields[1:], " ")
	}
	body, err := ap.agent.Export(fmtName)
	if err != nil {
		fmt.Println(ui.Yellow(err.Error()))
		return
	}
	dest, err := agent.WriteExport(outPath, filepath.Join(ap.cwd, ".aurum"), ap.agent.Session, fmtName, body)
	if err != nil {
		fmt.Println(ui.Red("export: ") + err.Error())
		return
	}
	fmt.Printf("%s exported %s → %s\n", ui.Green("✓"), or(fmtName, "markdown"), dest)
}

func inferExportFormat(explicit, outPath string) string {
	if explicit != "" {
		return explicit
	}
	switch strings.ToLower(filepath.Ext(outPath)) {
	case ".html", ".htm":
		return "html"
	case ".jsonl":
		return "jsonl"
	default:
		return "markdown"
	}
}

// --- Expose Aurum Built-in Tools as MCP Server ---

func (ap *app) runMCPCmd(ctx context.Context, args []string) int {
	if len(args) == 0 || args[0] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: aurum mcp serve [--cwd dir] [--read-only] [--packs search,fs,git,shell,web,core] [--transport stdio|http] [--addr :8080] [--auth-token tok]")
		return 2
	}
	fs := flag.NewFlagSet("mcp serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	cwdFlag := fs.String("cwd", ap.cwd, "workspace root directory")
	readOnly := fs.Bool("read-only", false, "disable file-write and shell tools")
	packsFlag := fs.String("packs", "", "comma-separated tool packs to expose (default: all built-ins)")
	transport := fs.String("transport", "stdio", "MCP server transport: stdio or http")
	addrFlag := fs.String("addr", ":8080", "listen address when --transport=http")
	authToken := fs.String("auth-token", "", "optional Bearer token for --transport=http (or AURUM_MCP_TOKEN)")
	if _, err := parseAnyOrder(fs, args[1:]); err != nil {
		return 2
	}

	absCwd, err := filepath.Abs(*cwdFlag)
	if err == nil {
		*cwdFlag = absCwd
	}
	mem := newMemoryStore(ap.base, *cwdFlag)
	lspMgr := lsp.NewManager(*cwdFlag, ap.cfg.LSP)
	defer lspMgr.Close()
	hookRunner := hooks.New(ap.cfg.Hooks, *cwdFlag)

	tc := &tools.Context{
		Cwd:         *cwdFlag,
		ScratchDir:  filepath.Join(ap.base, "scratch"),
		Interactive: false,
		Approve:     tools.ApproveEdit,
		Sandbox:     newSandboxPolicy(ap.cfg, ap.cfg.Sandbox, ""),
		Tasks:       tasks.NewManager(filepath.Join(ap.base, "tasks")),
		TaskBoard:   tasks.NewBoard(filepath.Join(*cwdFlag, ".aurum", "tasks.json")),
		Memory:      mem,
		LSP:         lspMgr,
	}
	var allowedPacks []string
	if strings.TrimSpace(*packsFlag) != "" {
		for _, p := range strings.Split(*packsFlag, ",") {
			if p = strings.TrimSpace(p); p != "" {
				allowedPacks = append(allowedPacks, p)
			}
		}
	}
	exported := buildMCPExportedTools(tc, hookRunner, *readOnly, allowedPacks)
	switch strings.ToLower(strings.TrimSpace(*transport)) {
	case "", "stdio":
		if err := mcp.ServeStdio(ctx, Version, exported); err != nil {
			fmt.Fprintf(os.Stderr, "aurum mcp serve: %v\n", err)
			return 1
		}
	case "http", "streamable-http":
		tok := strings.TrimSpace(*authToken)
		if tok == "" {
			tok = strings.TrimSpace(os.Getenv("AURUM_MCP_TOKEN"))
		}
		fmt.Fprintf(os.Stderr, "aurum mcp http server listening on %s (%d tools)\n", *addrFlag, len(exported))
		if err := mcp.ServeHTTP(ctx, *addrFlag, Version, exported, tok); err != nil {
			fmt.Fprintf(os.Stderr, "aurum mcp serve: %v\n", err)
			return 1
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown --transport %q (want stdio or http)\n", *transport)
		return 2
	}
	return 0
}

func buildMCPExportedTools(tc *tools.Context, hookRunner *hooks.Runner, readOnly bool, packs []string) []mcp.ExportedTool {
	list := tools.All()
	if len(packs) > 0 {
		list = tools.ForPacks(packs)
	}
	var out []mcp.ExportedTool
	for _, t := range list {
		// ask_user reads interactive stdin which would conflict with MCP stdio JSON-RPC.
		if t.Name == "ask_user" {
			continue
		}
		if readOnly && (t.Name == "write_file" || t.Name == "edit_file" || t.Name == "bash" || t.Name == "task_kill") {
			continue
		}
		toolCopy := t
		out = append(out, mcp.ExportedTool{
			Name:        toolCopy.Name,
			Description: toolCopy.Description,
			InputSchema: toolCopy.Schema,
			Call: func(ctx context.Context, args json.RawMessage) (string, error) {
				if hookRunner != nil {
					if pre := hookRunner.Run(ctx, hooks.EventPreTool, hooks.Info{Tool: toolCopy.Name, Input: args}); pre.Blocked {
						return "", fmt.Errorf("%s", pre.Reason)
					}
				}
				return toolCopy.Run(ctx, tc, args)
			},
		})
	}
	return out
}

// --- Session Budget / Context / Style / Config / Edit ---

func (ap *app) budgetCommand(args string) {
	a := ap.agent
	arg := strings.TrimSpace(strings.ToLower(args))
	switch arg {
	case "", "status":
		if a.SessionBudgetUSD <= 0 {
			fmt.Printf("session budget: unlimited (spent ~$%.4f)\n", a.SessionCost())
			return
		}
		fmt.Printf("session budget: $%.4f / $%.2f (remaining $%.4f)\n",
			a.SessionCost(), a.SessionBudgetUSD, max(0, a.SessionBudgetUSD-a.SessionCost()))
	case "off", "clear", "none", "0":
		a.SessionBudgetUSD = 0
		ap.cfg.SessionBudgetUSD = 0
		ap.saveConfig()
		fmt.Println("session budget: unlimited")
	default:
		arg = strings.TrimPrefix(arg, "$")
		v, err := strconv.ParseFloat(arg, 64)
		if err != nil || v <= 0 {
			fmt.Println("usage: /budget <usd|off|status>  (e.g. /budget 2.50)")
			return
		}
		a.SessionBudgetUSD = v
		ap.cfg.SessionBudgetUSD = v
		ap.saveConfig()
		fmt.Printf("session budget: $%.2f (spent ~$%.4f)\n", v, a.SessionCost())
	}
}

func (ap *app) contextCommand(args string) {
	a := ap.agent
	fields := strings.Fields(args)
	if len(fields) == 0 {
		ci := a.Context()
		pct := 0
		if ci.Window > 0 {
			pct = min(100, ci.Used()*100/ci.Window)
		}
		fmt.Printf("%s %dk / %dk tok (%d%% · system %d · tools %d · messages %d)\n",
			ui.Amber("context:"), ci.Used()/1000, ci.Window/1000, pct, ci.System, ci.Tools, ci.Messages)
		for _, it := range ci.Items {
			fmt.Printf("  #%d %-9s %-14s %4d tok  %s\n", it.Index, it.Role, it.Kind, it.Tokens, ui.Dim(it.Preview))
		}
		if len(ci.Items) > 0 {
			fmt.Println(ui.Dim("  /context rm <idx...> | /context edit <idx> <text>"))
		}
		return
	}
	switch fields[0] {
	case "rm", "remove", "del":
		var idxs []int
		for _, f := range fields[1:] {
			if lo, hi, ok := strings.Cut(f, "-"); ok {
				aIdx, err1 := strconv.Atoi(lo)
				bIdx, err2 := strconv.Atoi(hi)
				if err1 == nil && err2 == nil && aIdx <= bIdx {
					for i := aIdx; i <= bIdx; i++ {
						idxs = append(idxs, i)
					}
				}
				continue
			}
			if idx, err := strconv.Atoi(f); err == nil {
				idxs = append(idxs, idx)
			}
		}
		removed := a.RemoveMessages(idxs)
		fmt.Printf("removed %d message(s)\n", removed)
	case "edit":
		if len(fields) < 3 {
			fmt.Println("usage: /context edit <idx> <new text>")
			return
		}
		idx, err := strconv.Atoi(fields[1])
		if err != nil {
			fmt.Println(ui.Yellow("invalid message index"))
			return
		}
		newText := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(args, fields[0])), fields[1]))
		if err := a.EditMessage(idx, newText); err != nil {
			fmt.Println(ui.Red(err.Error()))
			return
		}
		fmt.Printf("updated message #%d\n", idx)
	default:
		fmt.Println("usage: /context [rm <idx...> | edit <idx> <text>]")
	}
}

func (ap *app) styleCommand(args string) {
	val := strings.TrimSpace(args)
	if val == "" {
		fmt.Println("style: " + or(ap.agent.Style, "default") + ui.Dim("  (/style concise | explanatory | learning | off | <custom>)"))
		return
	}
	switch strings.ToLower(val) {
	case "off", "clear", "default":
		ap.agent.Style = ""
	case "concise":
		ap.agent.Style = "Keep answers ultra-concise and direct."
	case "explanatory":
		ap.agent.Style = "Explain the reasoning, trade-offs, and mental model clearly."
	case "learning":
		ap.agent.Style = "Teach step-by-step and highlight concepts for learning."
	default:
		ap.agent.Style = val
	}
	ap.cfg.Style = ap.agent.Style
	ap.saveConfig()
	fmt.Println("style: " + or(ap.agent.Style, "default"))
}

func (ap *app) configCommand(args string) {
	fields := strings.Fields(args)
	if len(fields) == 0 || fields[0] == "show" || fields[0] == "path" {
		fmt.Println("config path: " + ap.cfgPath)
		if data, err := os.ReadFile(ap.cfgPath); err == nil {
			fmt.Println(string(data))
		}
		return
	}
	if fields[0] == "set" && len(fields) >= 3 {
		k := strings.ToLower(fields[1])
		v := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(args, fields[0])), fields[1]))
		switch k {
		case "effort":
			ap.setEffort(v)
		case "approve", "approval_mode":
			ap.setApprove(v)
		case "sandbox":
			ap.setSandbox(v)
		case "style":
			ap.styleCommand(v)
		case "budget", "session_budget_usd":
			ap.budgetCommand(v)
		case "compact_at":
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 && f <= 1 {
				ap.cfg.CompactAt = f
				ap.agent.CompactAt = f
				ap.saveConfig()
				fmt.Printf("compact_at: %.2f\n", f)
			}
		default:
			fmt.Println(ui.Yellow("unsupported key " + k))
		}
		return
	}
	fmt.Println("usage: /config [show | path | set <effort|approve|sandbox|style|budget|compact_at> <value>]")
}

// --- Shell Completions ---

func completionScript(shell string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(shell)) {
	case "bash":
		return bashCompletionScript, nil
	case "zsh":
		return zshCompletionScript, nil
	case "fish":
		return fishCompletionScript, nil
	default:
		return "", fmt.Errorf("unsupported shell %q (use bash, zsh, or fish)", shell)
	}
}

const bashCompletionScript = `# aurum bash completion
_aurum_complete() {
  local cur prev
  cur="${COMP_WORDS[COMP_CWORD]}"
  prev="${COMP_WORDS[COMP_CWORD-1]}"
  local cmds="add mcp export acp goal cron route doctor models eval queue completion update version help"
  local flags="-p -c -r -json -mode -plan -approve -sandbox -sandbox-provider -provider -model -ask-below -max-budget -no-refine -worktree"
  if [[ ${COMP_CWORD} -eq 1 ]]; then
    COMPREPLY=( $(compgen -W "${cmds} ${flags}" -- "${cur}") )
    return 0
  fi
  case "${COMP_WORDS[1]}" in
    add) COMPREPLY=( $(compgen -W "mcp provider skill sandbox" -- "${cur}") );;
    mcp) COMPREPLY=( $(compgen -W "serve --cwd --read-only --packs --transport --addr --auth-token" -- "${cur}") );;
    export) COMPREPLY=( $(compgen -W "last --format -o" -- "${cur}") );;
    completion) COMPREPLY=( $(compgen -W "bash zsh fish" -- "${cur}") );;
    update) COMPREPLY=( $(compgen -W "--check --source --rollback --no-verify" -- "${cur}") );;
    eval) COMPREPLY=( $(compgen -W "--router --safety --harness --live --all --compare --timeout" -- "${cur}") );;
    queue) COMPREPLY=( $(compgen -W "status backend trigger" -- "${cur}") );;
    *)
      case "${prev}" in
        -mode) COMPREPLY=( $(compgen -W "normal code research" -- "${cur}") );;
        -approve) COMPREPLY=( $(compgen -W "manual edit auto" -- "${cur}") );;
        -sandbox) COMPREPLY=( $(compgen -W "auto workspace read-only off" -- "${cur}") );;
        -sandbox-provider) COMPREPLY=( $(compgen -W "local docker daytona modal e2b nebius brickie" -- "${cur}") );;
        --format) COMPREPLY=( $(compgen -W "html markdown jsonl" -- "${cur}") );;
        *) COMPREPLY=( $(compgen -W "${flags}" -- "${cur}") );;
      esac
      ;;
  esac
}
complete -F _aurum_complete aurum
`

const zshCompletionScript = `#compdef aurum

_aurum() {
  local -a cmds
  cmds=(
    'add:configure MCP, provider, skill, or sandbox'
    'mcp:expose built-in tools as an MCP server (aurum mcp serve)'
    'export:render saved session as html, markdown, or jsonl'
    'acp:run as an Agent Client Protocol stdio server'
    'goal:run autonomous verify-and-judge goal loop'
    'cron:run due scheduled cron prompts'
    'route:print routing decision offline'
    'doctor:check providers, tools, sandbox, and search backends'
    'models:list models for active provider'
    'eval:evaluate router accuracy and ECE'
    'queue:manage local or Hatchet queue jobs'
    'completion:generate shell completion script (bash|zsh|fish)'
    'update:update aurum binary from latest release or source'
    'version:print aurum version'
    'help:show CLI and slash-command help'
  )
  _arguments -C \
    '-p[one-shot prompt]:prompt:' \
    '-c[continue most recent session]' \
    '-r[resume specific session id]:id:' \
    '-json[JSON output for -p]' \
    '-mode[pin mode]:mode:(normal code research)' \
    '-plan[start in read-only plan mode]' \
    '-approve[approval mode]:approve:(manual edit auto)' \
    '-sandbox[sandbox mode]:sandbox:(auto workspace read-only off)' \
    '-sandbox-provider[sandbox provider]:prov:(local docker daytona modal e2b nebius brickie)' \
    '-provider[provider id]:id:' \
    '-model[model id]:model:' \
    '-max-budget[maximum session cost budget in USD]:usd:' \
    '-no-refine[disable small-model refiner]' \
    '-worktree[run session inside git worktree]:name:' \
    '1:command:->cmd' \
    '*::arg:->args'

  case "$state" in
    cmd) _describe 'command' cmds ;;
    args)
      case "$line[1]" in
        add) _values 'resource' mcp provider skill sandbox ;;
        mcp) _values 'action' serve ;;
        export) _values 'format' html markdown jsonl last ;;
        completion) _values 'shell' bash zsh fish ;;
        update) _values 'flags' --check --source --rollback --no-verify ;;
        eval) _values 'flags' --router --safety --harness --live --all --compare --timeout ;;
      esac
      ;;
  esac
}
_aurum "$@"
`

const fishCompletionScript = `# aurum fish completion
complete -c aurum -f -n '__fish_use_subcommand' -a 'add mcp export acp goal cron route doctor models eval queue completion update version help'
complete -c aurum -f -n '__fish_seen_subcommand_from add' -a 'mcp provider skill sandbox'
complete -c aurum -f -n '__fish_seen_subcommand_from mcp' -a 'serve'
complete -c aurum -f -n '__fish_seen_subcommand_from completion' -a 'bash zsh fish'
complete -c aurum -f -n '__fish_seen_subcommand_from export' -a 'last'
complete -c aurum -l format -n '__fish_seen_subcommand_from export' -a 'html markdown jsonl'
complete -c aurum -l check -n '__fish_seen_subcommand_from update' -d 'Check for updates only'
complete -c aurum -l source -n '__fish_seen_subcommand_from update' -d 'Pull and rebuild from git source'
complete -c aurum -l rollback -n '__fish_seen_subcommand_from update' -d 'Restore previous aurum binary backup'
complete -c aurum -s p -d 'One-shot prompt'
complete -c aurum -s c -d 'Continue last session'
complete -c aurum -s r -d 'Resume session ID'
complete -c aurum -o mode -a 'normal code research'
complete -c aurum -o approve -a 'manual edit auto'
complete -c aurum -o sandbox -a 'auto workspace read-only off'
complete -c aurum -o sandbox-provider -a 'local docker daytona modal e2b nebius brickie'
complete -c aurum -o max-budget -d 'Session USD cost budget'
`

// --- Self-Update Command ---

type ghRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

func (ap *app) runUpdateCmd(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	checkOnly := fs.Bool("check", false, "only check whether a newer release is available")
	fromSource := fs.Bool("source", false, "pull git origin and rebuild with Go")
	rollback := fs.Bool("rollback", false, "restore the previous binary saved before the last update")
	noVerify := fs.Bool("no-verify", false, "skip SHA-256 verification if release has no checksums.txt")
	if _, err := parseAnyOrder(fs, args); err != nil {
		return 2
	}
	if *rollback {
		exe, err := resolveExePath()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		bak, err := rollbackBinary(exe, ap.base)
		if err != nil {
			fmt.Fprintf(os.Stderr, "rollback failed: %v\n", err)
			return 1
		}
		fmt.Printf("%s restored %s from %s\n", ui.Green("✓"), exe, bak)
		return 0
	}
	if *fromSource {
		return ap.updateFromSource(ctx)
	}
	rel, err := fetchLatestRelease(ctx)
	if err != nil {
		fmt.Printf("current version: %s (release lookup failed: %v)\n", Version, err)
		if _, gerr := os.Stat(filepath.Join(ap.cwd, ".git")); gerr == nil {
			fmt.Println("inside source repo: run `aurum update --source` or `git pull && make build`")
		}
		return 1
	}
	latest := strings.TrimPrefix(rel.TagName, "v")
	curr := strings.TrimPrefix(Version, "v")
	if latest == "" || latest == curr {
		fmt.Printf("%s aurum %s is already up to date\n", ui.Green("✓"), Version)
		return 0
	}
	fmt.Printf("update available: %s → %s\n", curr, latest)
	if *checkOnly {
		return 0
	}
	assetName := releaseBinaryName(runtime.GOOS, runtime.GOARCH)
	dlURL := ""
	checksumsURL := ""
	for _, a := range rel.Assets {
		switch a.Name {
		case assetName:
			dlURL = a.BrowserDownloadURL
		case "checksums.txt":
			checksumsURL = a.BrowserDownloadURL
		}
	}
	if dlURL == "" {
		fmt.Fprintf(os.Stderr, "no prebuilt binary %q in release %s; run `aurum update --source`\n", assetName, rel.TagName)
		return 1
	}
	expectedSHA := ""
	if checksumsURL != "" {
		sum, err := fetchAssetSHA256(ctx, checksumsURL, assetName)
		if err != nil {
			fmt.Fprintf(os.Stderr, "checksum lookup failed: %v\n", err)
			return 1
		}
		expectedSHA = sum
	} else if !*noVerify {
		fmt.Fprintln(os.Stderr, "release is missing checksums.txt (re-run with --no-verify to override)")
		return 1
	}
	exe, err := resolveExePath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	bak, actualSHA, err := downloadVerifyAndReplace(ctx, dlURL, expectedSHA, exe, ap.base)
	if err != nil {
		fmt.Fprintf(os.Stderr, "update failed: %v\n", err)
		return 1
	}
	shaNote := actualSHA
	if len(shaNote) > 12 {
		shaNote = shaNote[:12]
	}
	if bak != "" {
		fmt.Printf("%s updated %s to %s (sha256 %s, backup %s)\n", ui.Green("✓"), exe, rel.TagName, shaNote, bak)
	} else {
		fmt.Printf("%s updated %s to %s (sha256 %s)\n", ui.Green("✓"), exe, rel.TagName, shaNote)
	}
	return 0
}

func resolveExePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe, nil
}

func (ap *app) updateFromSource(ctx context.Context) int {
	for _, step := range [][]string{{"git", "pull", "--ff-only"}, {"make", "build"}} {
		cmd := exec.CommandContext(ctx, step[0], step[1:]...)
		cmd.Dir = ap.cwd
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "update --source (%s): %v\n", strings.Join(step, " "), err)
			return 1
		}
	}
	fmt.Printf("%s rebuilt aurum from source\n", ui.Green("✓"))
	return 0
}

func fetchLatestRelease(ctx context.Context) (ghRelease, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", releaseLatestURL, nil)
	if err != nil {
		return ghRelease{}, err
	}
	req.Header.Set("accept", "application/vnd.github+json")
	req.Header.Set("user-agent", "aurum-cli")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return ghRelease{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != 200 {
		return ghRelease{}, fmt.Errorf("github api %d: %.200s", res.StatusCode, raw)
	}
	var rel ghRelease
	if err := json.Unmarshal(raw, &rel); err != nil {
		return ghRelease{}, err
	}
	return rel, nil
}

func releaseBinaryName(goos, goarch string) string {
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	return fmt.Sprintf("aurum-%s-%s%s", goos, goarch, ext)
}

func fetchAssetSHA256(ctx context.Context, urlStr, assetName string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", urlStr, nil)
	if err != nil {
		return "", err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("download %s: HTTP %d", urlStr, res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", err
	}
	sum, ok := parseSHA256Checksums(string(raw), assetName)
	if !ok {
		return "", fmt.Errorf("no sha256 entry for %s in checksums.txt", assetName)
	}
	return sum, nil
}

func parseSHA256Checksums(body, assetName string) (string, bool) {
	for _, line := range strings.Split(body, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		name = filepath.Base(name)
		if name == assetName && len(sum) == 64 {
			return sum, true
		}
	}
	return "", false
}

func downloadVerifyAndReplace(ctx context.Context, urlStr, expectedSHA256, targetPath, backupDir string) (backupPath, actualSHA string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", urlStr, nil)
	if err != nil {
		return "", "", err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", "", fmt.Errorf("download %s: HTTP %d", urlStr, res.StatusCode)
	}
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".aurum-update-*")
	if err != nil {
		return "", "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), res.Body); err != nil {
		_ = tmp.Close()
		return "", "", err
	}
	if err := tmp.Close(); err != nil {
		return "", "", err
	}
	actualSHA = hex.EncodeToString(h.Sum(nil))
	if expectedSHA256 != "" && !strings.EqualFold(actualSHA, strings.TrimSpace(expectedSHA256)) {
		return "", "", fmt.Errorf("sha256 mismatch: got %s, want %s", actualSHA, expectedSHA256)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return "", "", err
	}
	backupPath = backupBinary(targetPath, backupDir)
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return "", "", err
	}
	cleanup = false
	return backupPath, actualSHA, nil
}

func backupCandidates(targetPath, backupDir string) []string {
	cands := []string{targetPath + ".bak"}
	if backupDir != "" {
		cands = append(cands, filepath.Join(backupDir, "aurum.bak"))
	}
	return cands
}

func backupBinary(targetPath, backupDir string) string {
	data, err := os.ReadFile(targetPath)
	if err != nil {
		return ""
	}
	for _, cand := range backupCandidates(targetPath, backupDir) {
		if err := os.MkdirAll(filepath.Dir(cand), 0o755); err != nil {
			continue
		}
		if err := os.WriteFile(cand, data, 0o755); err == nil {
			return cand
		}
	}
	return ""
}

func rollbackBinary(targetPath, backupDir string) (string, error) {
	for _, cand := range backupCandidates(targetPath, backupDir) {
		data, err := os.ReadFile(cand)
		if err != nil {
			continue
		}
		tmp, err := os.CreateTemp(filepath.Dir(targetPath), ".aurum-rollback-*")
		if err != nil {
			return "", err
		}
		tmpPath := tmp.Name()
		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
			return "", err
		}
		_ = tmp.Close()
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			_ = os.Remove(tmpPath)
			return "", err
		}
		if err := os.Rename(tmpPath, targetPath); err != nil {
			_ = os.Remove(tmpPath)
			return "", err
		}
		return cand, nil
	}
	return "", fmt.Errorf("no backup binary found to rollback")
}
