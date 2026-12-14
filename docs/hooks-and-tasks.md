# Hooks, Agent Hooks & Tasks

`aurum` provides three complementary mechanisms to automate guardrails, post-edit triggers, and project work tracking:

## 1. Shell Lifecycle Hooks & Protected Paths

Configured in `~/.aurum/config.toml` or via `/hooks`:

- **`protected_paths`**: globs/paths blocked from `write_file` and `edit_file` (e.g. `.env`, `.env.*`, `secrets/*`).
- **`pre_tool`**: runs before tool execution; non-zero exit blocks the tool call.
- **`post_edit`**: runs after successful `write_file` / `edit_file` (e.g. `gofmt -w "$AURUM_FILE"`).
- **`post_tool`**: runs after tool calls (`bash`, `git`, etc.).
- **`pre_exit`**: runs when `aurum` exits.

```text
/hooks protect .env
/hooks add post_edit file:*.go gofmt -w "$AURUM_FILE"
/hooks add pre_tool bash:rm\ -rf echo "blocked" >&2 && exit 2
```

Environment variables provided to shell hooks: `AURUM_EVENT`, `AURUM_TOOL`, `AURUM_FILE`, `AURUM_COMMAND`, `AURUM_CWD`, and `AURUM_IS_ERROR`.

## 2. Prompt-Driven Agent Hooks (`/hooks agent` / `/agenthooks`)

**Agent Hooks** automatically execute a follow-up agent prompt **after the main task finishes** whenever files changed during the turn match specified folders, globs, or extensions.

For example, in a FastAPI project where changes in `app/` should update pytest cases:

```text
/hooks agent add fastapi-tests --paths app/,.py Any changes in app/ should update matching FastAPI test cases in tests/ and run pytest.
```

Manage hooks per project (stored in `.aurum/agent-hooks.json`, merged with global `[[hooks.agent_hooks]]` from `config.toml`):

```text
/hooks agent list
/hooks agent disable fastapi-tests
/hooks agent enable fastapi-tests
/hooks agent rm fastapi-tests
```

Disabled hooks stay saved in `.aurum/agent-hooks.json` and do not run until re-enabled.

## 3. Inbuilt Persistent Task Manager (`/tasks` & `task_manager`)

Unlike session-only `todo_write`, `task_manager` stores durable project tasks in `<repo>/.aurum/tasks.json` (`id`, `title`, `description`, `status`, `priority`, `assignee`, `depends_on`, `notes`):

- **Agent tool (`task_manager`)**: `create`, `list`, `get`, `update`, `complete`, `delete`. Open tasks are injected into `<project_tasks>` across sessions.
- **Slash command (`/tasks`)**:
  ```text
  /tasks list [pending|in_progress|blocked|done]
  /tasks add Add integration tests for /queue
  /tasks start t1
  /tasks done t1
  /tasks block t2
  /tasks clear
  ```
