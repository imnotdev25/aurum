package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

// Todo is one item in the agent's visible task list.
type Todo struct {
	Content string `json:"content"`
	Status  string `json:"status"` // pending | in_progress | done
}

var todoTool = Tool{
	Name: "todo_write", Pack: "core",
	Description: "Replace the task list shown to the user. Use for work with 3+ steps; keep exactly one item in_progress and mark items done as you finish them.",
	Schema: obj([]string{"todos"}, map[string]any{
		"todos": map[string]any{"type": "array", "items": map[string]any{
			"type": "object", "required": []string{"content", "status"},
			"properties": map[string]any{
				"content": str("Task, imperative form"),
				"status":  map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "done"}},
			},
		}},
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct{ Todos []Todo }
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		tc.Todos = in.Todos
		if tc.OnTodos != nil {
			tc.OnTodos(in.Todos)
		}
		return RenderTodos(in.Todos), nil
	},
}

func RenderTodos(ts []Todo) string {
	if len(ts) == 0 {
		return "(no tasks)"
	}
	var b strings.Builder
	for _, t := range ts {
		mark := "[ ]"
		switch t.Status {
		case "in_progress":
			mark = "[~]"
		case "done":
			mark = "[x]"
		}
		fmt.Fprintf(&b, "%s %s\n", mark, t.Content)
	}
	return b.String()
}

var rememberTool = Tool{
	Name: "remember", Pack: "core",
	Description: "Save a durable fact to long-term memory: user preferences, project conventions, decisions. Not for things the repo or git already records.",
	Schema: obj([]string{"name", "body"}, map[string]any{
		"name":        str("Short kebab-case name"),
		"description": str("One line, used to decide relevance later"),
		"body":        str("The fact, with why it matters"),
		"scope":       map[string]any{"type": "string", "enum": []string{"user", "project"}, "description": "user = all projects (default), project = this repo"},
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct{ Name, Description, Body, Scope string }
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		if tc.Memory == nil {
			return "", fmt.Errorf("memory is disabled")
		}
		return tc.Memory.Remember(in.Scope, in.Name, in.Description, in.Body)
	},
}

var recallTool = Tool{
	Name: "recall", Pack: "core",
	Description: "Search long-term memory and summaries of past sessions.",
	Schema:      obj([]string{"query"}, map[string]any{"query": str("What to look for")}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct{ Query string }
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		if tc.Memory == nil {
			return "", fmt.Errorf("memory is disabled")
		}
		return tc.Memory.RecallText(in.Query), nil
	},
}

var listTool = Tool{
	Name: "list_dir", Pack: "core", Refine: "select",
	Description: "List a directory (one level): names, '/' for directories, sizes for files.",
	Schema: obj(nil, map[string]any{
		"path": str("Directory relative to the workspace (default .)"),
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct{ Path string }
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		p, err := tc.resolveRead(or(in.Path, "."))
		if err != nil {
			return "", err
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return "", err
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].IsDir() != entries[j].IsDir() {
				return entries[i].IsDir()
			}
			return entries[i].Name() < entries[j].Name()
		})
		var b strings.Builder
		for _, e := range entries {
			if e.IsDir() {
				fmt.Fprintf(&b, "%s/\n", e.Name())
				continue
			}
			size := int64(0)
			if info, err := e.Info(); err == nil {
				size = info.Size()
			}
			fmt.Fprintf(&b, "%s  %d\n", e.Name(), size)
		}
		return or(b.String(), "(empty)"), nil
	},
}
