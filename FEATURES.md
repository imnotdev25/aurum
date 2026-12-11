# aurum features

Status: ✅ built and tested · 🚧 in progress · 📋 planned

## Core
| Feature | Status | Notes |
|---|---|---|
| Single Go binary, no runtime deps | ✅ | ~7 MB; macOS, Linux, Windows builds via `make release` |
| Starts with no API key | ✅ | Offline REPL; detects a running Ollama / LM Studio |
| Multiple providers | ✅ | Anthropic, OpenAI, OpenRouter, Gemini, Groq, DeepSeek, Mistral, xAI, Together, Ollama, LM Studio |
| `/connect`, `/models`, `/models small` | ✅ | Live model list from the provider; keys saved with mode 0600 |
| Own home folder `~/.aurum` (`AURUM_HOME`) | ✅ | config, sessions, scratch, ledger, memory, tasks, cron, worktrees, MCP tokens |
| Reasoning effort (`/effort`) | ✅ | `/effort`, Anthropic extended thinking & OpenAI `reasoning_effort` |

## Routing (Jev-style decision model)
| Feature | Status | Notes |
|---|---|---|
| Modes: chat, code, research | ✅ | Each has its own prompt, default tools and model |
| Local intent classifier | ✅ | ~0.03 ms; predicts mode, tool packs, risk, skills |
| Asks when unsure | ✅ | fzf picker below the confidence threshold |
| Learns from corrections | ✅ | `~/.aurum/ledger.jsonl` retrains the classifier on start |
| Jev (TypeSafe) remote router | ✅ | Opt-in via `TYPESAFE_API_KEY`; falls back to local |
| Lazy tool packs + `load_pack` | ✅ | Chat starts with zero tools |

## Token saving
| Feature | Status | Notes |
|---|---|---|
| Refinery: small model filters output over 8 KB | ✅ | Code/logs: verbatim line ranges; web: summary + verified quotes |
| `focus` / `raw` on heavy tools | ✅ | Full output always saved to scratch |
| Auto-compact at 80% of context | ✅ | Works mid-turn; runs on the small model |
| `/compact` | ✅ | |
| Observation masking of old tool output | ✅ | |
| Large `/files` and `@file` attachments filtered | ✅ | |

## Tools
| Feature | Status | Notes |
|---|---|---|
| read_file, write_file, edit_file, list_dir | ✅ | Edits tolerate whitespace drift |
| grep (ripgrep), find_files (fd) | ✅ | Pure-Go fallbacks |
| bash, read-only git | ✅ | Blocks/asks on risky commands |
| web_search | ✅ | Firecrawl → Serper → Brave → Tavily → OpenSerp (default) |
| fetch_url | ✅ | |
| ask_user (fzf), todo_write | ✅ | |
| Background bash, task_output, task_kill | ✅ | |
| remember / recall memory tools | ✅ | Project + global + episodic + `TASTE.md` |
| `lsp` (diagnostics, def, refs, hover, symbols) | ✅ | Auto-starts `gopls`, `typescript-language-server`, `pyright`, `rust-analyzer`, `clangd` |
| `spawn_agent` (parallel sub-agents + workflows) | ✅ | Explicit approval prompt + `--worktree` isolation (`/agents`) |
| MCP tools | ✅ | stdio, streamable HTTP, SSE, OAuth |

## Safety
| Feature | Status | Notes |
|---|---|---|
| Workspace path jail for file tools | ✅ | |
| Shell guard (block / ask) | ✅ | |
| Lifecycle hooks + `protected_paths` (`/hooks`) | ✅ | `pre_tool`, `post_edit`, `post_tool`, `pre_exit` |
| Git worktree isolation (`--worktree`, `/worktree`) | ✅ | Isolated sessions, `/goal --worktree`, and sub-agents |
| Doom-loop detection | ✅ | Warns at 3 repeats, stops at 5 |
| Plan mode (`/plan`, `-plan`) | ✅ | No edits or shell |
| OS sandbox (`/sandbox`) | ✅ | macOS `sandbox-exec`, Linux `bwrap`, Docker, Daytona, Modal, E2B, Nebius |

## Sessions & history
| Feature | Status | Notes |
|---|---|---|
| Sessions saved per directory | ✅ | |
| `-c`, `/sessions` | ✅ | 🚧 `/resume [last]`, `-r <id>` |
| `/undo` | ✅ | Reverts write/edit; shell side effects not tracked |
| `/clear` | ✅ | |
| `/edit` (esc-esc): edit a past message and rerun | 🚧 | Optionally reverts file changes after it |
| `/context`: token breakdown, remove/edit messages | 🚧 | Repairs tool call/result pairs after edits |

## Memory
| Feature | Status | Notes |
|---|---|---|
| Project instructions (AURUM.md / AGENTS.md / CLAUDE.md) | ✅ | |
| `/init` writes AGENTS.md | ✅ | |
| Skills (`.aurum/skills`, `.claude/skills`) | ✅ | 🚧 `/skills`, `/skills new`, `/skill <name>` |
| Long-term facts (user + project) | 🚧 | `/memory`, `/remember`, `# note` |
| Episodic memory | 🚧 | Session summaries recalled when relevant |

## Automation
| Feature | Status | Notes |
|---|---|---|
| Headless `-p`, `-json`, piped stdin | ✅ | |
| Custom commands (`.aurum/commands/*.md`) | ✅ | `$ARGUMENTS` |
| `/bg` background agents, `/tasks` | 🚧 | Notifies when a task finishes |
| `/cron` scheduled prompts, `aurum cron` daemon | 🚧 | 5-field cron, `every 2h`, `@daily` |
| `/loop <interval> <prompt>` | 🚧 | |
| `/goal` goal mode | 🚧 | Runs until `goal_done` or a skeptical check passes |
| Custom sub-agents (`.aurum/agents/*.md`) | 🚧 | |

## Terminal UI
| Feature | Status | Notes |
|---|---|---|
| Animated gold banner, shimmer spinner | ✅ | `NO_COLOR` respected |
| `/help`, `!cmd`, `@file`, `/files`, multi-line `\` | ✅ | |
| Input box with autocomplete for commands and args | 🚧 | Arrow-key highlight shows descriptions |
| `@file` fuzzy completion | 🚧 | |
| Bottom status bar | 🚧 | dir, branch, mode, context %, model, effort, tasks |
| Shortcuts | 🚧 | shift-tab mode, ctrl-o verbose, esc-esc edit, ctrl-c/ctrl-d, ctrl-l |
| Shell mode (`!` on empty line) | 🚧 | `!cmd` one-liners ✅ |
| Verbose mode (`/verbose`, `-v`) | 🚧 | |
| Output styles (`/style`) | 🚧 | concise, explanatory, learning, custom |
| `/config [set\|edit]` | 🚧 | |

## Planned
| Feature | Status | Notes |
|---|---|---|
| Streaming responses | ✅ | Anthropic + OpenAI SSE streaming |
| On-the-fly Markdown rendering | ✅ | Incremental TTY streaming parser |
| Prompt caching + cost/TPS telemetry | ✅ | Live `$cost`, TPS, elapsed time, and harness savings |
| Router calibration & ECE eval (`aurum eval`) | ✅ | Out-of-fold ECE + per-pack F1 + `/eval` |
| Embedded rg/fzf for fully self-contained releases | 📋 | |
