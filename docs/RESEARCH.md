# aurum: harness research and design

aurum (Latin for gold) is a single-binary agent harness. It decides what each turn needs before the LLM sees it.

## Problems in today's harnesses

| # | Problem | Seen in | aurum mitigation |
|---|---------|---------|------------------|
| 1 | Tool/MCP schema bloat: every tool loads at startup (100 MCP tools ≈ 20k tokens; one report says 40% of the context is gone before the first message) | Claude Code, OpenCode, most MCP setups | Intent router loads only the tool packs a turn needs; `load_pack` lets the model widen its own toolset |
| 2 | One-size-fits-all loop: chat, coding and research share one prompt and toolset | Most CLIs (OpenCode only has plan/build) | Three modes (`chat`, `code`, `research`), each with its own prompt, core packs and model |
| 3 | Mode/model chosen by the user, or by an opaque LLM call | All | Local calibrated classifier (~0.03 ms); asks via fzf when confidence is low |
| 4 | Context rot: large tool outputs flood the window | All | Outputs over 8 KB go to a scratch file (head and tail stay in context); old tool results are masked |
| 5 | Instruction fade on long runs (30+ tool calls) | All | Goal reminder re-injected every 10 tool calls at maximum recency |
| 6 | Doom loops: same call repeated | All | SHA-1 fingerprint window: warning at 3 repeats, hard stop at 5 |
| 7 | Edit failures from whitespace drift ("old_string not found") | Claude Code, Codex, Aider | Exact match first, then a whitespace-tolerant line match; rejects ambiguous matches |
| 8 | Weak default safety (permissive bash) | OpenCode, Aider | Block list + ask list for shell; read-only `git` tool; workspace path jail; risky turns force approval for every command |
| 9 | Model lock-in | Claude Code (Anthropic only), Codex (OpenAI-leaning) | `Provider` interface; models chosen per mode (cheap model for chat) |
| 10 | Cost: every turn on the big model | All | Per-mode model map; the router itself is local and free |
| 11 | Static routing that never learns | All | Decision ledger (`~/.aurum/ledger.jsonl`); user corrections retrain the classifier at startup |
| 12 | Heavy runtimes (Node/Python installs) | Claude Code, OpenCode, Aider | One ~10 MB Go binary; rg/fd/fzf/bat used when present, pure-Go fallbacks otherwise |
| 13 | Multi-agent context multiplication (3–5×) | Claude Code agent teams | Only one sub-agent: `scout`, read-only, on the small model, returns a ~200-word brief |
| 14 | Heavy tool output (file reads, search, web pages) billed at main-model rates | All | Refinery: a small model filters large output first (see below) |
| 15 | Needs an API key before it starts | Claude Code, Codex | Starts offline; finds a running Ollama / LM Studio automatically; `/connect` adds a provider later |

## Refinery (small models for heavy output)

When a tool's output is over 8 KB (`AURUM_REFINE_THRESHOLD`), a small model handles it before the main model sees it:

- select (read_file, grep, find_files, list_dir, bash, git): the small model only returns line ranges, and aurum copies those lines verbatim. Code and errors are never paraphrased, so edits stay exact.
- summarize (fetch_url): a summary plus quotes. Each quote is checked against the page and dropped if it can't be found.
- Heavy tools take `focus` (defaults to the user's message) and `raw=true` to skip filtering. The full output is saved to `~/.aurum/scratch`.
- If the small model fails or returns bad JSON, aurum falls back to head/tail trimming. Identical requests are cached.
- `scout`: the main model hands repo exploration to a read-only sub-agent on the small model.
- Auto-compact also runs on the small model.

## Feature baseline (Claude Code / OpenCode / Codex parity)

| Feature | aurum |
|---|---|
| Providers | Anthropic, OpenAI, OpenRouter, Gemini, Groq, DeepSeek, Mistral, xAI, Together, Ollama, LM Studio |
| Built-in tools | read_file, write_file, edit_file, list_dir, grep (rg), find_files (fd), bash, git (read-only), web_search, fetch_url, ask_user (fzf), todo_write |
| Web search | Firecrawl → Serper → Brave → Tavily (when keys are set) → OpenSerp (self-hosted, always last); `AURUM_SEARCH` picks one first |
| Slash commands | /help /mode /plan /files /compact /undo /clear /sessions /connect /models (/models small) /cost /init /todo /doctor, plus custom `.aurum/commands/*.md` and `.claude/commands/*.md` |
| Input | `@file` mentions, `!cmd` shell (output attached to the next message), `\` for multi-line, piped stdin |
| Sessions | Saved per directory; `-c` resumes the last one; `/sessions` picker |
| Undo | Per-turn checkpoints of write/edit (shell side effects are not tracked) |
| Auto-compact | At 80% of the context window, also mid-turn |
| Headless | `-p`, `-json`, `git diff \| aurum -p "review"` |
| UI | Gold gradient banner animation, shimmer spinner, `NO_COLOR` respected |

## The decision model (Jev-style, local)

Jev (TypeSafe's "System One") returns typed decisions with calibrated probabilities (`choice`, `noul`, `score`) in 70–500 ms instead of generating text. aurum asks the same kinds of questions on every turn:

- `mode`: choice over chat / code / research
- `pack_*`: one yes/no per tool pack
- `risk`: yes/no on whether the turn is destructive
- `skill_*`: yes/no per skill (local: keyword/name match)

Local model: hashed unigrams + bigrams + concept cues → multinomial logistic regression (mode) and binary logistic regressions (packs, risk). It trains in milliseconds at startup on `internal/router/seed.txt` plus ledger corrections, has no dependencies, and runs fully offline. If `TYPESAFE_API_KEY` is set, Jev is used instead (opt-in, because prompts leave the machine), with automatic fallback to the local model. The Jev request/response shape follows public examples; it hasn't been tested against the live API.

What makes it different: routing happens per turn with calibrated uncertainty, low confidence becomes a question to the user instead of a guess, and the model's corrections feed back into the router.

## Sources

- Building AI Coding Agents for the Terminal (arXiv 2603.05344): compaction stages, doom-loop detector, fuzzy edits, lazy MCP
- Cursor, Dynamic context discovery: 46.9% token reduction from lazy MCP tools
- Anthropic, Code execution with MCP
- Addy Osmani, Agent Harness Engineering
- LangChain, Building a harness with Jev; Victor Dibia, How Jev works
- alongside.team / arcbjorn.com 2026 harness comparisons (sandboxing, lock-in, cost)

## Next steps

- Real OS sandbox (macOS `sandbox-exec`, Linux landlock/bwrap) instead of pattern guards alone
- More seed data and a held-out eval set with a calibration report (ECE)
- Streaming responses (currently a spinner while the model works)
- MCP client with lazy, folder-per-server tool discovery
- Markdown rendering for model output
- Embed rg/fzf for fully self-contained releases (license-compatible: MIT/Unlicense)
