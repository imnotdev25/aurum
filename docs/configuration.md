# Configuration & Providers

All user settings, credentials, sessions, scratch files, memory, queues, and worktrees live under `~/.aurum` (or `$AURUM_HOME`).

## Directory Layout

| Path | Purpose |
|---|---|
| `~/.aurum/config.toml` | Providers, models, approval mode, sandbox, status line, hooks, LSP, queue (`0600`) |
| `~/.aurum/sessions/<adj>_<noun>_YYYYMMDD_HHMMSS.jsonl` | Saved conversations with session titles |
| `~/.aurum/memory/` & `~/.aurum/episodes.jsonl` | Global long-term facts and episodic summaries |
| `~/.aurum/TASTE.md` & `<repo>/.aurum/TASTE.md` | Learned global and per-project user preferences |
| `<repo>/.aurum/tasks.json` | Persistent project task manager |
| `<repo>/.aurum/agent-hooks.json` | Project prompt-driven post-turn agent hooks |
| `~/.aurum/queue.json` & `~/.aurum/cron.json` | Local queue log and local cron jobs |
| `~/.aurum/worktrees/` | Managed isolated git worktrees |
| `<repo>/.aurum/pastes/` | Large pasted snippets saved cleanly out of inline input |
| `<repo>/.aurum/exports/` | Default output directory for HTML, Markdown, and JSONL exports |
| `~/.agents/skills/` | Global Skill Home (loaded across all projects alongside `.aurum/skills`) |
| `~/.aurum/SYSTEM.md` | Optional global system prompt instructions appended to every turn |

## Full Harness & Prompt Customizability

Customize prompts, components, and `auto` safety classification via `config.toml` or `/harness`:

```toml
skills_home = "~/.agents/skills"

[prompts]
system_prompt = ""           # override default mode system prompt
append_instructions = "Keep functions small and write tests."
code_prompt = ""             # override only code mode prompt

[harness]
max_steps = 40
verify_edits = true
require_spawn_approval = true
disabled_tools = []
disabled_components = []     # memory | episodes | taste | project_instructions | skills
mask_keep = 6
mask_budget = 80000

[safety]
classifier = "auto"          # auto | local | onnx | clef | jev
threshold = 0.50             # ask user at or above risk 0.50
block_at = 0.85              # hard-block at or above risk 0.85
# onnx_model = "~/.aurum/safety.onnx"
# clef_model = "@cf/cloudflare/clef"
```

## Example `config.toml`

```toml
provider = "anthropic"
model = "claude-sonnet-5-5"
small_provider = "anthropic"
small_model = "claude-haiku-4-5"
approval_mode = "manual"
effort = "medium"
sandbox = "workspace"
sandbox_provider = "local"
session_budget_usd = 5.0
status_line = ["model", "effort", "context", "cost", "budget", "tps", "time", "mode", "approve", "sandbox", "branch", "cwd"]

[providers.custom-openai]
name = "My OpenAI Proxy"
type = "openai-compatible" # or "openai-responses"
api = "chat"               # or "responses" for /v1/responses
base_url = "https://proxy.example.com/v1"
model = "gpt-4.1"
api_key_env = "PROXY_API_KEY"
context_window = 128000

[queue]
backend = "local" # or "hatchet"
hatchet_api_url = "http://localhost:8888"
hatchet_tls_strategy = "none"
hatchet_workflow = "aurum-task"
hatchet_cron_workflow = "aurum-cron"
```

## Status Line, Context Detection & Effort

- **Auto context detection**: `connect()` queries `/models` metadata (`context_length`, `context_window`, `max_input_tokens`) or Ollama `/api/show`, falling back to `ContextForModel` defaults.
- **Status line widgets** (`/statusline`): `model`, `provider`, `effort`, `context`, `cost`, `budget`, `tps`, `time`, `mode`, `approve`, `sandbox`, `worktree`, `queue`, `branch`, `cwd`, `mcp`, `tasks`.
- **Budget & Config updates** (`/budget`, `/config`): Enforce a per-session USD spend cap (`session_budget_usd` or `-max-budget`), or inspect/update settings live with `/config set <effort|approve|sandbox|style|budget|compact_at> <value>`.
- **Reasoning effort** (`/effort off|low|medium|high|max`): configures Anthropic extended thinking budgets or OpenAI `reasoning_effort`.
- **Pinned compaction rules** (`/pin <note>`): preserved across manual `/compact` and automatic 80% compaction.
