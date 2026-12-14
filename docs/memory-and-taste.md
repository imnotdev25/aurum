# Memory, Episodes & User Taste

`aurum` layers four memory systems so context persists without bloating prompts:

## 1. Project Instructions

Automatically reads `AURUM.md`, `AGENTS.md`, or `CLAUDE.md` from the workspace root (`/init` generates `AGENTS.md`).

## 2. Long-Term Facts (Global + Per-Project)

- Stored as Markdown files in `~/.aurum/memory/` (user-wide) and `~/.aurum/projects/<slug>/memory/` (repo-specific).
- The agent saves durable conventions with `remember` and searches them with `recall` or semantic lexical cosine scoring.
- Inspect via `/memory [query]`.

## 3. Episodic Memory & Instant Exit

- Session summaries are stored in `~/.aurum/episodes.jsonl` and `~/.aurum/projects/<slug>/episodes.jsonl`.
- Exiting (`Ctrl-D`, `/quit`) is **instant** — `aurum` does **not** block waiting for an exit LLM call.
- Instead:
  - Right after startup (`startMemorySync`), `aurum` asynchronously backfills summaries for recent unsummarized `.jsonl` sessions in the background.
  - Long sessions and `/clear` snapshot episodes asynchronously in the background, deduplicated by session ID (`Store.Episodes` keeps the newest summary per session).

## 4. Learned User Taste (`TASTE.md`)

Every user signal feeds into `~/.aurum/TASTE.md` (global) and `<repo>/.aurum/TASTE.md` (project):
- **Accept / Reject**: tool and sub-agent approval outcomes.
- **Correction**: direct user pushback (`no, ...`, `instead of ...`, `Esc Esc` rewind).
- **Cancel**: `Ctrl-C` turn cancellations.
- **Reassign**: `/model`, `/mode`, `/approve` switches.

Signals are appended to taste logs and periodically distilled into concise `<user_taste>` rules (`/taste show`, `/taste distill`, `/taste add [global] <rule>`).
