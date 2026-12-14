# Tools, AST, LSP & MCP

## Built-in Tool Packs

`aurum` loads all tools from the mode's packs without small-model pruning, exposes all installed skills (`~/.agents/skills`, `.aurum/skills`, `.claude/skills`) via `<available_skills>` + `load_skill`, and lets the agent load extra packs anytime via `load_pack`:

| Pack | Tools | Purpose |
|---|---|---|
| `core` | `list_dir`, `todo_write`, `task_manager`, `remember`, `recall` | Navigation, checklists, persistent tasks, memory |
| `search` | `code_tree`, `bm25_search`, `lsp`, `grep`, `find_files` | Token-saving structural discovery and diagnostics |
| `fs` | `read_file`, `write_file`, `edit_file` | Line-sliced reads (deduped in context) & whitespace-tolerant edits |
| `shell` | `bash`, `task_output`, `task_kill` | Guarded/sandboxed commands + background bash |
| `git` | `git` | Read-only repository inspection |
| `web` | `web_search`, `fetch_url` | Web search cascade + page fetching |
| `interact` | `ask_user` | Interactive clarification |

## Code Intelligence

- **`code_tree`**: Native Go AST (`go/parser`) plus regex outlines for TypeScript/JS, Python, Rust, and Markdown — returns symbol signatures and exact line ranges before reading files.
- **`bm25_search`**: Indexes workspace chunks with camelCase splitting and TF-IDF BM25 ranking.
- **`lsp` (`internal/lsp`)**: JSON-RPC 2.0 stdio LSP manager supporting `diagnostics`, `definition`, `references`, `hover`, and `symbols` across `gopls`, `typescript-language-server`, `pyright-langserver`, `rust-analyzer`, and `clangd`.
  - Automatically injects `<lsp_diagnostics>` after file edits in active projects (`/lsp auto off` to disable).
  - Customize servers under `[lsp.<lang>]` in `config.toml`.
- **Refinery & Prompt Caching**: Outputs above `AURUM_REFINE_THRESHOLD` (8 KB default) are saved to scratch and filtered by the small model; Anthropic requests attach `cache_control` breakpoints and both Anthropic and OpenAI providers stream via SSE.

## MCP Integration

Add stdio, streamable HTTP, SSE, or OAuth MCP servers via CLI or REPL:

```bash
aurum add mcp github --url https://api.githubcopilot.com/mcp --auth-bearer-env GITHUB_TOKEN
aurum add mcp fs-server --command npx --args "-y,@modelcontextprotocol/server-filesystem,."
```

Manage connections with `/mcp list`, `/mcp login <name>`, `/mcp logout <name>`, and `/mcp reconnect <name>`.

## Exposing Aurum as an MCP Server

Any external MCP client (such as Claude Code, Cursor, or Codex) can use aurum's AST, BM25, LSP, search, file, and git tools over stdio or Streamable HTTP:

```bash
aurum mcp serve --cwd . --packs search,fs,git
# read-only stdio:
aurum mcp serve --read-only --packs search,fs,git
# Streamable HTTP with Bearer auth:
aurum mcp serve --transport http --addr :8080 --auth-token "$AURUM_MCP_TOKEN"
```
