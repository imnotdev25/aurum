# Getting Started

## Installation & Build

Requires Go `1.27+` when building from source (optional `rg`, `fd`, `fzf`, `bat`, `git` binaries enhance UX; pure-Go fallbacks and an interactive TUI picker are built in).

Quick install (precompiled release + shell completions, or build from source):

```bash
curl -fsSL https://raw.githubusercontent.com/imnotdev25/aurum/master/install.sh | bash
# or build locally:
make build          # builds ./aurum
make install        # installs aurum to ~/.local/bin
make release        # cross-compiles static binaries into dist/
```

Only `main.go` lives in the repository root; application wiring sits under `internal/app` and subsystems live under `internal/`. Keep binaries current with SHA-256 verified `aurum update` (plus `aurum update --rollback` or `/update` in the REPL) and install shell completion via `aurum completion bash|zsh|fish`.

## Connecting a Model

`aurum` starts offline with zero configuration and automatically detects running local **Ollama** or **LM Studio** instances.

To configure Anthropic, OpenAI, or custom compatible providers:

- Interactive setup: run `/connect` inside the REPL.
- CLI setup:
  ```bash
  aurum add provider myproxy \
    --type openai-compatible \
    --base-url https://api.example.com/v1 \
    --model qwen-coder \
    --key-env MY_PROXY_KEY
  ```
- Switch models live anytime with `/model` or `/model small <id>`.

## CLI Modes & Flags

| Usage | Behavior |
|---|---|
| `aurum` | Start interactive REPL with streaming Markdown and status line |
| `aurum -p "prompt"` | Single non-interactive turn (`-json` for machine output) |
| `aurum -c` | Resume the most recent session for this directory |
| `aurum -r <id>` | Resume a specific session ID or prefix |
| `aurum -mode <normal\|code\|research>` | Pin routing mode |
| `aurum -plan` | Read-only plan mode (blocks writes and shell execution) |
| `aurum -approve <manual\|edit>` | Approval policy (`manual` prompts all writes/shell/MCP; `edit` auto-approves workspace edits) |
| `aurum -sandbox <auto\|workspace\|read-only\|off>` | Shell sandbox mode |
| `aurum -sandbox-provider <name>` | `local`, `docker`, `daytona`, `modal`, `e2b`, `nebius`, or `brickie` |
| `aurum -worktree <name\|auto>` | Isolate the session in a new git worktree branch |
| `aurum -max-budget <usd>` | Maximum USD spend allowed for the session |
| `aurum export [id\|last] [-format html\|markdown\|jsonl] [-o path\|-]` | Export a saved session transcript |
| `aurum mcp serve [--cwd dir] [--read-only] [--packs ...] [--transport stdio\|http] [--addr :8080] [--auth-token tok]` | Expose aurum's built-in tools over stdio or Streamable HTTP MCP |
| `aurum goal "objective"` | Autonomous plan/act/verify/judge loop |
| `aurum eval [dataset.txt]` | Evaluate router out-of-fold accuracy and ECE calibration |
| `aurum route "prompt"` | Offline routing inspection without calling an LLM |
| `aurum completion <bash\|zsh\|fish>` | Print shell completion script |
| `aurum update [--check\|--source\|--rollback]` | Check, SHA-256 verify & self-update from GitHub Releases, or roll back |
| `aurum doctor` | Check providers, tools, sandbox, LSP, and search backends |
