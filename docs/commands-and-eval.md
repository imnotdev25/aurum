# Commands & Router Evaluation

## Interactive Controls & TUI

- **Arrow keys (`Up` / `Down`)**: navigate `~/.aurum/history.jsonl`.
- **`Ctrl-R`**: incremental fuzzy history search.
- **Mouse click**: place the cursor directly inside the input box to edit text.
- **`PgUp` / Mouse Wheel Up / `/scroll`**: open interactive Scroll Mode with a fixed bottom input box (`Enter` to type/submit, `Esc` to return to scrolling).
- **Non-blocking streaming input**: keep typing in the bottom box while `✦ Aurum` streams above; submitting queues follow-up messages automatically (or use `/btw` for parallel side questions).
- **Selection, copy & large pastes**: select inside the box with `Shift+Arrow` or mouse drag, press `Alt-C` / `Ctrl-Y` to copy and `Ctrl-V` to paste, and press `F2` or `Alt-M` to toggle mouse capture for native terminal text selection. Pastes over the threshold save into `<repo>/.aurum/pastes/` and expand via `<pasted_text ...>` context references.
- **`Shift-Tab`**: cycle mode (`auto` -> `normal` -> `code` -> `research`).
- **`Ctrl-O`**: toggle verbose tool & thinking output.
- **`Esc Esc`**: rewind history to edit a previous turn (optionally reverting file changes).
- **`!` / `!cmd`**: run shell commands (`!` output attaches to next prompt).
- **`@file` / `@image.png` / `/files`**: attach workspace files cleanly, or attach PNG/JPEG/GIF/WebP images (or paste clipboard images via `Ctrl-V`) as vision blocks for Anthropic and OpenAI models.

## Slash Commands Reference

| Command | Description |
|---|---|
| `/mode`, `/plan`, `/approve` | Mode routing, read-only plan toggle, `manual`/`edit`/`auto` approval |
| `/harness`, `/prompt`, `/safety` | Customize system prompts, enabled components, disabled tools, and auto safety classifier |
| `/model`, `/connect`, `/style`, `/effort` | Switch models/providers, output styles (`concise`/`explanatory`/`learning`), and reasoning effort |
| `/config`, `/statusline`, `/budget` | Inspect/update `config.toml`, toggle status widgets, and set per-session USD spend caps |
| `/tasks`, `/todo` | Persistent project task board & ephemeral turn checklist |
| `/hooks`, `/agenthooks` | Shell hooks, `protected_paths`, and prompt-driven post-turn agent hooks |
| `/lsp` | Language server status, auto-diagnostics toggle, manual diagnostics |
| `/worktree` | Create, diff, merge, or drop isolated git worktrees |
| `/btw`, `/queue`, `/cron`, `/loop`, `/goal` | Non-interrupting side questions, FIFO/Hatchet queues, scheduled/autonomous runs |
| `/agents`, `/mcp`, `/skills`, `/add` | Sub-agent workflows, MCP servers, skills, interactive resource setup |
| `/memory`, `/taste`, `/pin`, `/context`, `/compact` | Memory/taste inspection, pinned invariants, editing/removing context turns, compaction |
| `/resume`, `/sessions`, `/search`, `/fork`, `/export`, `/edit`, `/diff`, `/undo`, `/clear` | Resume titled sessions, full-text search transcripts, fork branches, export HTML/Markdown/JSONL, rewind/edit prompts, inspect/revert edits |
| `/cost`, `/eval`, `/doctor`, `/update`, `/help`, `/quit` | Spend & savings telemetry, router ECE eval, diagnostics, self-update |

## Router Calibration & Harness Telemetry (`aurum eval` / `/eval`)

`aurum eval` runs 5-fold out-of-fold evaluation across the router seed dataset (`internal/router/seed.txt`) plus ledger corrections (or any custom dataset file):

- Reports **mode accuracy**, **Expected Calibration Error (ECE)**, **risk F1**, **per-pack F1**, and **10 confidence reliability bins**.
- In the REPL, `/eval` and `/cost` also report session telemetry: tool call/error counts, `Refinery` byte reduction, observation masking characters saved, offload savings, prompt cache hits, cost, and tokens/sec.
