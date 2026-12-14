# Agents, Workflows & Worktrees

## Sub-Agent Types

`aurum` includes four built-in sub-agents and loads custom Markdown definitions from `.aurum/agents/*.md`, `.claude/agents/*.md`, and `~/.aurum/agents/*.md`:

| Agent | Model | Scope & Behavior |
|---|---|---|
| `explore` | Small model | Read-only codebase discovery returning concise `path:line` briefs (`<=250` words) |
| `review` | Small model | Read-only diff and file review focused on bugs, edge cases, and missing tests |
| `general` | Main model | Full implementation worker for isolated subtasks + verification |
| `research` | Small model | Parallel web search and cited source synthesis |

### Prompting & Handoff Principles

Sub-agent prompts and `spawn_agent` orchestration apply Anthropic's agent engineering guidelines:
1. **Zero prior context**: sub-agents do not inherit parent conversation history, so every delegation must specify objective, file scope, verification checks, and expected output format.
2. **Parallel wide-to-narrow execution**: start wide with parallel read/search tool calls before reading specific slices.
3. **Avoid the "game of telephone"**: worker sub-agents edit files directly on disk and return compact verified summaries rather than pasting raw diffs or full logs.
4. **Explicit user approval**: `spawn_agent` always prompts the user before spawning sub-agents unless explicitly approved.

## Sub-Agent Workflows (`/agents`)

Run single agents or sequential stage pipelines passing each stage's output into the next:

```text
/agents list
/agents run explore locate authentication middleware
/agents workflow explore:find session save code -> review:check edge cases in session persistence
```

## Git Worktree Isolation

Isolate concurrent edits or autonomous `/goal` runs in separate git worktree branches (`aurum/<name>` under `~/.aurum/worktrees/`):

- CLI: `aurum -worktree fix-auth`
- REPL:
  - `/worktree new [name]` — create and switch workspace into an isolated worktree
  - `/worktree diff` — inspect uncommitted + committed changes against the base branch
  - `/worktree merge` — commit dirty changes, merge cleanly back into the main repo branch, and remove the worktree
  - `/worktree drop` — discard the worktree and return to repo root
- Sub-agents & goals:
  - `spawn_agent(..., worktree: true)` runs an approved sub-agent in its own isolated worktree.
  - `/goal --worktree <objective>` runs an autonomous `/goal` loop inside a worktree.
