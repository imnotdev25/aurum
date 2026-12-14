# aurum

**aurum** (Latin for *gold*) is a single-binary Go coding agent harness designed to minimize token bloat, keep turns predictable, and stay extensible across local machines, teams, and self-hosted clusters.

## Core Design

- **Per-turn intent router**: Classifies `normal`, `code`, and `research` locally in microseconds so `normal` starts with zero tool schemas and `code` mode loads only needed tool packs.
- **Token-saving code intelligence**: Native Go/multi-language AST outlines (`code_tree`), ranked chunk search (`bm25_search`), stdio LSP diagnostics (`lsp`), small-model `Refinery` output filtering, read deduplication, and observation masking.
- **Composable safety & isolation**: `manual` and `edit` approval modes, colored diff previews, shell command guard, OS/cloud sandboxes (`Seatbelt`, `bwrap`, Docker, Daytona, Modal, E2B, Nebius, Brickie), and git worktree isolation.
- **Hooks & Persistent Tasks**: Deterministic shell hooks (`pre_tool`, `post_edit`, `post_tool`, `pre_exit`), `protected_paths`, prompt-driven post-turn **Agent Hooks** per folder/extension, and a persistent `.aurum/tasks.json` task manager.
- **Queues, Cron & Side Questions**: Keep typing while `✦ Aurum` streams to queue follow-ups automatically, ask non-interrupting `/btw` side questions in parallel, enforce per-session USD budgets (`/budget`), export HTML/Markdown/JSONL transcripts (`/export`), and expose aurum's tools over MCP (`aurum mcp serve`).
- **Self-improving memory**: Global and per-project facts, instant exit with startup/background episodic backfill, and `TASTE.md` learned from accepts, rejects, corrections, cancellations, and reassignments.

## Quick Start

```bash
make build
./aurum
```

Or run non-interactively:

```bash
./aurum -p "summarize internal/agent architecture"
```

## Publishing This Docs Site

`docs/` is a self-contained static Docsify site (`docs/index.html`, `docs/_sidebar.md`, and `docs/.nojekyll`):

- **GitHub Pages**: Configured via [`.github/workflows/pages.yml`](../.github/workflows/pages.yml) (Settings -> Pages -> Source: GitHub Actions, or branch `main`, folder `/docs`).
- **Local preview**:
  ```bash
  python3 -m http.server -d docs 4000
  ```
  Then open `http://localhost:4000`.
