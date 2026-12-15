```text
   ◇    aurum · agentic harness
  ╱│╲   minimal tokens · AST + BM25 · MCP + ACP
 ◇─┴─◇  normal · code · research · autonomous loops
```

# aurum

[![CI](https://github.com/imnotdev25/aurum/actions/workflows/ci.yml/badge.svg)](https://github.com/imnotdev25/aurum/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/imnotdev25/aurum?color=f5c451&label=release)](https://github.com/imnotdev25/aurum/releases)
[![Go Version](https://img.shields.io/badge/Go-1.27+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Docs](https://img.shields.io/badge/docs-aurum--docs--njb.pages.dev-f5c451)](https://aurum-docs-njb.pages.dev)
[![MCP & ACP](https://img.shields.io/badge/MCP%20%2B%20ACP-supported-56d4dd)](https://aurum-docs-njb.pages.dev/#/tools-and-code-intel)
[![Single Binary](https://img.shields.io/badge/binary-zero--deps-69db7c)](Makefile)

![aurum terminal demo](docs/demo.gif)

**aurum** (Latin for *gold*) is a fast, single-binary AI coding agent written in Go. It is built around one simple goal: **give the agent only the context and tools it needs for each turn**, instead of dumping giant schemas and raw terminal logs into every LLM call.

It starts offline with zero configuration, connects to local or cloud models, streams live Markdown, isolates risky shell work, and learns your workflow over time.

---

## Why aurum?

Most coding agents load dozens of tool definitions up front, blow through context windows with raw file/grep dumps, and force every message onto your most expensive model. `aurum` trims that waste at every layer:

- **Per-turn intent router**: Predicts `normal`, `code`, or `research` locally in `~0.03 ms` so normal turns carry minimal schemas, while `code` turns keep all relevant pack tools active with no small-model pruning bottleneck.
- **Full agent skill control**: All installed skills (`~/.agents/skills`, `.aurum/skills`, `.claude/skills`) are advertised via `<available_skills>` and loaded on demand via `load_skill`.
- **Smart code intelligence**: Built-in Go AST / multi-language structural outlines (`code_tree`), ranked chunk search (`bm25_search`), and stdio LSP diagnostics (`lsp`) let the agent find exact line ranges before reading files.
- **Refinery & observation masking**: Heavy tool outputs over 8 KB are saved to scratch files and filtered verbatim by your small model, while older tool outputs and large pastes (`.aurum/pastes/`) are compacted automatically.

---

## Quick Start

### 1. Install or Build

Install via the quick-install script (downloads the latest binary or falls back to building from source and installs shell completions):

```bash
curl -fsSL https://raw.githubusercontent.com/imnotdev25/aurum/master/install.sh | bash
```

Or build locally with **Go 1.27+**:

```bash
make build
make install   # installs to ~/.local/bin/aurum
```

Update anytime with SHA-256 verified `aurum update` (or `aurum update --source` / `aurum update --rollback`), and generate completions for your shell (`bash`, `zsh`, `fish`):

```bash
aurum completion zsh > "${fpath[1]}/_aurum"
aurum completion bash > /etc/bash_completion.d/aurum
aurum completion fish > ~/.config/fish/completions/aurum.fish
```

### 2. Connect a Model

`aurum` automatically detects running **Ollama** or **LM Studio** instances with no API key. Or connect any cloud/custom provider:

- Inside the REPL: run `/connect` or `/model <provider/model>`
- Via CLI:
  ```bash
  ./aurum add provider myproxy \
    --type openai-compatible \
    --base-url https://api.example.com/v1 \
    --model qwen-coder \
    --key-env MY_PROXY_KEY
  ```

### 3. Run

```bash
./aurum                          # interactive terminal UI
./aurum -p "explain main.go"     # one-shot headless prompt
./aurum -c                       # resume latest session in this directory
./aurum -max-budget 2.50         # cap per-session USD spend
./aurum export --format html     # export session to HTML, Markdown, or JSONL
./aurum mcp serve                # expose aurum built-in tools over MCP (stdio or --transport http)
./aurum -worktree fix-auth       # start isolated inside a new git worktree
./aurum acp                      # run as an ACP stdio server
./aurum eval --all                # run router CV, safety red-team & agentic harness evals
```

---

## Key Features

### Interactive Terminal & Streaming
- **On-the-fly streaming Markdown & vision**: Headings, GFM tables, syntax-colored code blocks, inline code, lists, and blockquotes stream cleanly across Anthropic & OpenAI (`/chat/completions` + `/v1/responses`) with prompt caching, `@image.png` / clipboard PNG vision attachments, and `aurum mcp serve --transport http`.
- **Cross-platform responsive TUI**: Native raw VT + clipboard support across macOS, Linux, and Windows (`F2`/`Alt-M` native text select, built-in `PickList` fuzzy selector, `Ctrl-R` fuzzy history search, click-anywhere cursor positioning, `PgUp` / wheel `/scroll` split pager, live non-blocking queue input while streaming, `Shift-Tab` mode cycling, `Esc Esc` rewind/edit, `/fork`, `/search`, and customizable `/statusline`).
- **Instant exit**: Session summaries backfill asynchronously in the background after startup so `Ctrl-D` and `/quit` return immediately.

### Approval Modes & Safety (`auto`, `edit`, `manual`)
Choose how tool calls, edits, shell commands, and MCP calls are approved (`/approve` or `-approve`):
- **`manual`**: Prompts with colored unified diff previews on every write, shell command, and MCP call.
- **`edit`**: Auto-approves workspace file edits; asks before risky shell/MCP actions.
- **`auto`**: Runs a harmful-action classifier (`internal/safety`) backed by **ONNX**, **Cloudflare Clef**, **TypeSafe Jev**, or a calibrated local safety scorer (`allow`, `ask`, or `block`). Configure with `/safety`.

### Sandboxes & Git Worktree Isolation
- **OS & Container Sandboxes** (`/sandbox`): macOS `sandbox-exec` (Seatbelt), Linux `bwrap`, and **Docker**.
- **Remote & Self-Hosted Cloud Sandboxes**: **Daytona**, **Modal**, **E2B**, **Nebius**, and **Brickie** (`brickie-sandbox` durable snapshots over Hatchet).
- **Git Worktrees** (`/worktree`): Spin up isolated branches (`new`), inspect changes (`diff`), merge back cleanly (`merge`), or discard (`drop`) for sessions, `/goal --worktree`, or parallel sub-agents.

### Built-in Tools, LSP & MCP
- **Code & Search**: `code_tree` (AST outlines), `bm25_search`, `lsp` (`gopls`, `typescript-language-server`, `pyright`, `rust-analyzer`, `clangd` + auto post-edit diagnostics), `grep`, `find_files`, `read_file`, `write_file`, `edit_file` (whitespace-tolerant).
- **Execution & Tracking**: `bash` (with foreground & background tasks), `git` (read-only), `web_search` / `fetch_url`, `todo_write`, and persistent `task_manager` (`.aurum/tasks.json`).
- **MCP**: Stdio, Streamable HTTP, SSE, and OAuth MCP servers (`aurum add mcp ...` / `/mcp`).

### Hooks, Agent Hooks & Task Manager
- **Shell Lifecycle Hooks** (`/hooks`): `pre_tool`, `post_edit` (e.g., auto `gofmt`), `post_tool`, `pre_exit`, plus `protected_paths` (like `.env` or `secrets/*`).
- **Prompt-Driven Agent Hooks** (`/agenthooks` / `/hooks agent`): Automatically run a follow-up agent prompt after a task finishes whenever modified files match a folder or extension:
  ```text
  /hooks agent add fastapi-tests --paths app/,.py Any changes in app/ should update FastAPI pytest cases and run pytest.
  /hooks agent disable fastapi-tests
  /hooks agent enable fastapi-tests
  ```
- **Inbuilt Task Manager** (`/tasks` & `task_manager` tool): Tracks tasks (`pending`, `in_progress`, `blocked`, `done`) with priorities and dependencies across sessions.

### Queues, `/btw`, Crons & Hatchet
- **Message Queueing While Busy**: Normal messages run immediately when idle; messages typed while the agent is mid-turn queue FIFO (`~/.aurum/queue.json`) and run right after the active turn finishes.
- **Non-Interrupting Side Questions (`/btw`)**: Ask `/btw <question>` anytime—even mid-turn—and get a quick read-only answer in parallel without interrupting the agent or modifying session history.
- **Local or Hatchet Delegation** (`/queue`, `/cron`): Run scheduled jobs locally or delegate workflows and crons (`/cron add --hatchet ...`) to **Hatchet Cloud** or **self-hosted Hatchet** (`hatchet-lite`).

### Multi-Layer Memory, User Taste & Skills
- **Memory**: Global facts (`~/.aurum/memory/`), per-project facts, and episodic session summaries (`/memory`).
- **Self-Improving Taste (`TASTE.md`)**: Learns automatically from every accept, reject, correction, cancellation, and reassignment (`/taste`).
- **Global & Project Skills**: Loads skills from `.aurum/skills`, `.agents/skills`, `.claude/skills`, and your Global Skill Home (`~/.agents/skills`), or install with `aurum add skill <name> --global`.

### Sub-Agents, Loops & Autonomous Goals
- **Sub-Agents (`/agents`)**: `explore`, `review`, `general`, and `research` plus custom `.aurum/agents/*.md` files. Spawning sub-agents always asks for explicit user approval unless triggered directly via `/agents`.
- **Loops & Goals**: Run recurring prompts (`/loop 5m check tests`) or autonomous plan-act-verify-judge goals (`/goal "add auth tests"`).

### Full Harness Customizability & Evaluation
- Override global/per-mode system prompts in `config.toml` (`[prompts]`), `~/.aurum/SYSTEM.md`, `<repo>/.aurum/SYSTEM.md`, or `/harness`.
- Toggle harness tools, components, token-masking budgets, output styles (`/style`), live TOML settings (`/config`), and session cost budgets (`/budget 2.50`) anytime (`/harness show`, `/harness set ...`).
- Export full conversations cleanly to standalone HTML, Markdown, or JSONL via `/export <html|md|jsonl>` or `aurum export`, and branch/search sessions via `/fork` and `/search <query>`.
- Expose aurum's AST, BM25, LSP, git, fs, shell, and web tools to any other MCP client (`Claude Code`, `Cursor`, `Codex`, etc.) over stdio or Streamable HTTP using `aurum mcp serve`.
- Run router calibration, adversarial safety red-team, and end-to-end agentic harness benchmarks via `aurum eval --all` (or `/eval --harness --live` against your connected model).

---

## Project Structure

Only `main.go` sits at the root; everything else lives cleanly in focused internal packages:

```text
main.go                  Minimal CLI entrypoint
internal/
  app/                   REPL, slash commands, resource setup (`aurum add`), status line
  agent/                 Tool loop, compaction, sub-agents, workflows, skill loader, session fork/search/export
  config/                config.toml schema, custom providers, harness & safety settings
  hatchet/               REST client for Hatchet Cloud & self-hosted Hatchet
  hooks/                 Shell lifecycle hooks, protected_paths, prompt-driven Agent Hooks
  lsp/                   JSON-RPC 2.0 stdio LSP manager & diagnostics client
  mcp/                   MCP stdio, Streamable HTTP, SSE & OAuth integration
  memory/                Global/project facts, episodic summaries, TASTE.md learner
  provider/              Anthropic & OpenAI-compatible SSE streaming, caching, cost estimation
  queue/                 Local FIFO queue, parallel /btw lane & Hatchet delegation
  refine/                Small-model output refinery & verbatim line selection
  router/                Microsecond local classifier, Jev router, and ECE evaluator
  runtime/               Scratch offload, doom-loop detector, decision ledger
  safety/                auto-mode action classifier (ONNX, Clef, Jev, local)
  sandbox/               OS Seatbelt/bwrap, Docker, Daytona, Modal, E2B, Nebius, Brickie, git worktrees
  skills/                SKILL.md loader & keyword/mode matcher
  tasks/                 Background shell runner, local crons, and persistent task board
  tools/                 Built-in tools (AST code_tree, bm25_search, lsp, fs, shell, web, git, task_manager)
  tui/                   Raw-mode line editor, Ctrl-R search, mouse click, pager, stdin watcher
  ui/                    Gold theme, spinner, streaming Markdown renderer, help text
docs/                    Publishable Docsify documentation site
```

---

## Documentation

Live docs site: **[aurum-docs-njb.pages.dev](https://aurum-docs-njb.pages.dev)** ([`FEATURES.md`](FEATURES.md) tracks built-in status):

- [Getting Started](https://aurum-docs-njb.pages.dev/#/getting-started) — Setup, providers, and CLI flags
- [Configuration & Providers](https://aurum-docs-njb.pages.dev/#/configuration) — `config.toml`, status line, and harness customization
- [Tools, AST, LSP & MCP](https://aurum-docs-njb.pages.dev/#/tools-and-code-intel) — AST `code_tree`, BM25, LSP, Refinery, and MCP
- [Agents, Workflows & Worktrees](https://aurum-docs-njb.pages.dev/#/agents-and-workflows) — Sub-agents, pipelines, and git worktrees
- [Hooks, Agent Hooks & Tasks](https://aurum-docs-njb.pages.dev/#/hooks-and-tasks) — Shell hooks, Agent Hooks, and inbuilt Task Manager
- [Queues, /btw & Hatchet](https://aurum-docs-njb.pages.dev/#/queues-cron-and-hatchet) — Local FIFO queue, `/btw`, and Hatchet Cloud / self-hosted
- [Sandboxes & Brickie](https://aurum-docs-njb.pages.dev/#/sandboxes) — Local OS, Docker, Cloud, and Brickie sandboxes
- [Memory, Episodes & Taste](https://aurum-docs-njb.pages.dev/#/memory-and-taste) — Memory layers, instant exit, and `TASTE.md`
- [Commands & Router Eval](https://aurum-docs-njb.pages.dev/#/commands-and-eval) — Commands, shortcuts, and router ECE evaluation
