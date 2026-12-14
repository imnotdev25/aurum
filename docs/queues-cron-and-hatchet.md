# Queues, `/btw` & Hatchet

`aurum` includes a local FIFO queue system with optional delegation to **Hatchet** (hosted **Hatchet Cloud** or **self-hosted Hatchet**).

## Direct vs. Queued Prompts During Active Runs

- **When idle**: messages go directly to `Agent.Turn`.
- **While an agent run is active**:
  - Typing a new message and pressing Enter queues it cleanly in FIFO order (`~/.aurum/queue.json`), running automatically once the active turn finishes (without colliding with `y/N` confirmation prompts).
  - `/queue add <prompt>`, `/queue list`, `/queue clear` manage queued items explicitly.

## Non-Interrupting Side Questions (`/btw`)

Ask quick side questions at any time — including while a turn is running — via `/btw <question>`:

```text
/btw what port does the health check endpoint listen on?
```

`/btw` executes in its own parallel queue lane using a thread-safe read-only snapshot of recent conversation context (`HistorySnapshot`), zero tools, and never interrupts or mutates the running agent's history.

## Local vs. Hatchet Queue & Cron Backends

Configure via `/queue backend local|hatchet`, CLI `aurum queue`, or `config.toml` under `[queue]`:

### Hosted Hatchet Cloud

```bash
export HATCHET_CLIENT_TOKEN="<cloud-tenant-jwt>"
```

### Self-Hosted Hatchet (`hatchet-lite` / Docker Compose)

```bash
export HATCHET_CLIENT_TOKEN="<self-hosted-jwt>"
export HATCHET_CLIENT_API_URL="http://localhost:8888"      # or HATCHET_CLIENT_SERVER_URL
export HATCHET_CLIENT_TLS_STRATEGY="none"
```

Verify connectivity with `/queue hatchet`, trigger workflows via `/queue trigger <workflow> [prompt]`, and delegate scheduled crons:

```text
/cron add --hatchet "every 30m" check CI and summarize failing tests
/cron add "0 9 * * 1-5" review yesterday's diff
```

When `[queue].backend = "hatchet"`, `/cron add` delegates to Hatchet (`POST /api/v1/tenants/{tenant}/workflows/{workflow}/crons`) automatically; otherwise crons run locally via `~/.aurum/cron.json` and `aurum cron`.
