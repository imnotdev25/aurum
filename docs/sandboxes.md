# Sandboxes & Brickie

Shell commands execute inside the active sandbox policy (`internal/sandbox`). Switch modes or providers anytime via `/sandbox` or `-sandbox` / `-sandbox-provider`.

## Supported Backends

| Provider | Kind | Requirements / Configuration |
|---|---|---|
| `local` | Native OS | macOS `sandbox-exec` (Seatbelt) or Linux `bwrap` |
| `docker` | Container | Local `docker` daemon (`--network=none` supported) |
| `daytona` | Cloud | `DAYTONA_API_KEY` or `daytona` CLI |
| `modal` | Cloud | `MODAL_TOKEN_SECRET` + endpoint URL, or `modal` CLI |
| `e2b` | Cloud | `E2B_API_KEY` or `e2b` CLI |
| `nebius` | Cloud | `NEBIUS_API_KEY` or `nebius` CLI |
| `brickie` | Self-Hosted / Durable | [Brickie](https://github.com/hatchet-dev/brickie) running on Hatchet (`HATCHET_CLIENT_TOKEN`) |

## Using Self-Hosted Brickie Sandboxes

1. Start Hatchet (`hatchet-lite` or Cloud) and run `./brickie worker`.
2. Configure `aurum`:
   ```bash
   export HATCHET_CLIENT_TOKEN="<tenant-token>"
   aurum add sandbox brickie --type brickie --base-url http://localhost:8888 --image alpine:3 --default
   ```
   Or switch inside REPL: `/sandbox provider brickie`.

`aurum` speaks Brickie's `brickie-sandbox` wire contract (`$create`, `$connect`, `$command`, `$destroy`), preserving immutable workspace snapshots in Brickie's object store while masking `aurum` secret environment variables.
