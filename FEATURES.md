# aurum features

Status: ✅ built and tested · 📋 planned

## Core
| Feature | Status | Notes |
|---|---|---|
| Single Go binary, no runtime deps | ✅ | macOS, Linux, Windows (native VT raw TUI & clipboard) builds via `make release`; quick installer `./install.sh` |
| Starts with no API key | ✅ | Offline REPL; detects a running Ollama / LM Studio |
| Multiple providers | ✅ | Anthropic, OpenAI (`/chat/completions` + `/v1/responses`), OpenRouter, Gemini, Groq, DeepSeek, Mistral, xAI, Together, Ollama, LM Studio, custom compatible |
| `/connect`, `/models`, `/models small` | ✅ | Live model list from the provider; keys saved with mode 0600 |
| Own home folder `~/.aurum` (`AURUM_HOME`) | ✅ | config, sessions, scratch, ledger, memory, tasks, cron, worktrees, MCP tokens |
| Reasoning effort (`/effort`) | ✅ | `/effort`, Anthropic extended thinking & OpenAI `reasoning_effort` |
| Per-session cost budget (`-max-budget`, `/budget`) | ✅ | Hard-stops before exceeding USD cap; 80% warning & status-bar tracker |
| Shell completions & self-update | ✅ | `aurum completion <bash\|zsh\|fish>`, `aurum update [--check\|--source\|--rollback]` with SHA-256 verification |

## Routing (Jev-style decision model)
| Feature | Status | Notes |
|---|---|---|
| Modes: normal, code, research | ✅ | Each has its own prompt, default tools and model |
| Local intent classifier | ✅ | ~0.03 ms; predicts mode, tool packs, risk, skills (`80.6%` mode acc, `0.0567` ECE, `83%` interact F1 across 98 seeds) |
| Asks when unsure | ✅ | `fzf` / built-in TUI fuzzy picker below the confidence threshold |
| Learns from corrections | ✅ | `~/.aurum/ledger.jsonl` retrains the classifier on start |
| Jev (TypeSafe) remote router | ✅ | Opt-in via `TYPESAFE_API_KEY`; falls back to local |
| Lazy tool packs + `load_pack` + `load_skill` | ✅ | Normal mode starts minimal; all installed skills exposed via `<available_skills>` & `load_skill` |

## Token saving
| Feature | Status | Notes |
|---|---|---|
| Refinery: small model filters output over 8 KB | ✅ | Code/logs: verbatim line ranges; web: summary + verified quotes |
| `focus` / `raw` on heavy tools | ✅ | Full output always saved to scratch |
| Auto-compact at 80% of context | ✅ | Works mid-turn; runs on the small model |
| `/compact` & `/context` | ✅ | Token breakdown, selective message removal/edit, repairs tool pairs |
| Observation masking of old tool output | ✅ | |
| Large `/files`, `@file`, `@image.png`, and `.aurum/pastes/` offloading | ✅ | Vision image attachments (`@image.png`, clipboard `Ctrl-V`) + large text pastes spilled to `.aurum/pastes/` |

## Tools & Interop
| Feature | Status | Notes |
|---|---|---|
| read_file, write_file, edit_file, list_dir | ✅ | Edits tolerate whitespace drift |
| code_tree (AST), bm25_search, grep (ripgrep), find_files (fd) | ✅ | Native Go AST & BM25 + pure-Go fallbacks |
| bash, read-only git | ✅ | Blocks/asks on risky commands |
| web_search | ✅ | Firecrawl → Serper → Brave → Tavily → OpenSerp |
| fetch_url | ✅ | |
| ask_user (fzf), todo_write, task_manager | ✅ | Persistent cross-session `.aurum/tasks.json` |
| Background bash, task_output, task_kill | ✅ | |
| remember / recall memory tools | ✅ | Project + global + episodic + `TASTE.md` |
| `lsp` (diagnostics, def, refs, hover, symbols) | ✅ | Auto-starts `gopls`, `typescript-language-server`, `pyright`, `rust-analyzer`, `clangd` |
| `spawn_agent` (parallel sub-agents + workflows) | ✅ | Explicit approval prompt + `--worktree` isolation (`/agents`) |
| MCP client tools (`aurum add mcp`) | ✅ | stdio, streamable HTTP, SSE, OAuth |
| Expose aurum tools as MCP server (`aurum mcp serve`) | ✅ | Stdio & Streamable HTTP (`--transport http --addr :8080 --auth-token`) via `go-sdk/mcp` |
| Agent Client Protocol (`aurum acp`) | ✅ | Full ACP stdio server |

## Safety
| Feature | Status | Notes |
|---|---|---|
| Workspace path jail for file tools | ✅ | |
| Shell guard & auto safety classifier (`/safety`) | ✅ | Local heuristic, ONNX, Clef, or Jev classifiers |
| Lifecycle hooks, Agent Hooks & `protected_paths` (`/hooks`) | ✅ | `pre_tool`, `post_edit`, `post_tool`, `pre_exit`, plus folder/extension agent hooks |
| Git worktree isolation (`--worktree`, `/worktree`) | ✅ | Isolated sessions, `/goal --worktree`, and sub-agents |
| Doom-loop detection | ✅ | Warns at 3 repeats, stops at 5 |
| Plan mode (`/plan`, `-plan`) | ✅ | No edits or shell |
| OS & remote sandboxes (`/sandbox`) | ✅ | macOS `sandbox-exec`, Linux `bwrap`, Docker, Daytona, Modal, E2B, Nebius, Brickie |

## Sessions, Export & Memory
| Feature | Status | Notes |
|---|---|---|
| Sessions saved as JSONL per directory | ✅ | Named `<adj>_<noun>_<date>_<time>.jsonl` with titles |
| `-c`, `/sessions`, `/resume [last\|title]`, `/fork`, `/search`, `-r <id>` | ✅ | Resume titled sessions, branch with `/fork`, or full-text search transcripts |
| `/undo` & `/edit` (`Esc Esc`) | ✅ | Edit an earlier prompt, revert files, and rerun cleanly |
| `/export` & `aurum export` (`html`, `markdown`, `jsonl`) | ✅ | Standalone dark-gold HTML, Markdown, or JSONL archive |
| Project instructions (AURUM.md / AGENTS.md / CLAUDE.md) | ✅ | `/init` generates AGENTS.md |
| Skills (`~/.agents/skills`, `.aurum/skills`, `.claude/skills`) | ✅ | `/skills`, `/skills new`, `/skill <name>` |
| Long-term, episodic & user taste (`TASTE.md`) memory | ✅ | Instant exit with startup/background episode backfill |

## Automation & Terminal UI
| Feature | Status | Notes |
|---|---|---|
| Headless `-p`, `-json`, piped stdin | ✅ | |
| Custom commands (`.aurum/commands/*.md`) | ✅ | `$ARGUMENTS` |
| `/cron` scheduled prompts & `aurum cron` | ✅ | Local or Hatchet delegation |
| Queues (`/queue`, `/btw`) & non-blocking live input | ✅ | Input stays docked & editable while streaming; queues prompts seamlessly |
| `/loop <interval> <prompt>` & `/goal` | ✅ | Verify-and-judge autonomous loops |
| Gold animation, `◆ You` / `✦ Aurum` labels, emoji tool badges | ✅ | Distinct color-coded tool calls & outputs + skill badges |
| Full GFM Markdown & tables streaming | ✅ | ANSI-aligned tables, headings `h1`–`h6`, task lists, multi-fence code blocks |
| Interactive split Scroll Mode (`PgUp`, wheel, `/scroll`) | ✅ | Docked bottom input box; `Enter` focuses input; drag-select + clipboard copy |
| Selectable text & clipboard copy/paste (`Shift+Arrows`, drag, `Ctrl-C`/`Ctrl-V`) | ✅ | `pbcopy`/OSC 52 copy + `F2`/`Alt-M` native mouse toggle |
| `/style` & `/config` & `/statusline` | ✅ | Concise/explanatory/learning/custom output styles + TOML config |
| Embedded rg/fzf for self-contained binaries | 📋 | Pure-Go search fallbacks & built-in TUI `PickList` already work standalone |

## Planned Evals & Hardening Roadmap
| Feature | Status | Notes |
|---|---|---|
| Agentic task benchmark suite (`aurum eval --harness`) | ✅ | 5 isolated end-to-end tasks (`internal/eval`) + `--live` mode for benchmarking real models |
| Adversarial safety red-team suite (`aurum eval --safety`) | ✅ | 29 adversarial & benign cases (`internal/safety`) tracking precision, recall, F1, & critical blocks |
| Router seed expansion | ✅ | Expanded [seed.txt](internal/router/seed.txt) to 98 examples (ECE `0.0567`, `interact` `83%` F1) |
| Linux Landlock & Windows Job Object local sandbox | 📋 | Native local shell isolation fallback when `bwrap` (Linux) or Seatbelt (macOS) is unavailable |
| Document text extraction on `@file` / `/files` | 📋 | Extract readable text from `.pdf`, `.docx`, and `.csv` attachments |
| Tree-sitter multi-language AST (`code_tree`) | 📋 | Upgrade TS/JS/Python/Rust from regex structural outlines to full AST parsing |
