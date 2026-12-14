package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bhavik/aurum/internal/tasks"
)

var taskManagerTool = Tool{
	Name: "task_manager", Pack: "core",
	Description: "Persistent project task manager (.aurum/tasks.json). Track multi-step tasks, priorities, dependencies, assignees, and completion across turns.",
	Schema: obj([]string{"action"}, map[string]any{
		"action":      map[string]any{"type": "string", "enum": []string{"create", "list", "get", "update", "complete", "delete"}},
		"id":          str("Task ID (e.g. t1) for get, update, complete, delete"),
		"title":       str("Task title (for create/update)"),
		"description": str("Optional task details"),
		"status":      map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "blocked", "done", "cancelled"}},
		"priority":    map[string]any{"type": "string", "enum": []string{"low", "medium", "high"}},
		"assignee":    str("Owner role or sub-agent type (e.g. general, review)"),
		"depends_on":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Prerequisite task IDs"},
		"notes":       str("Progress or verification note"),
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		if tc == nil || tc.TaskBoard == nil {
			return "", fmt.Errorf("project task board is disabled")
		}
		var in struct {
			Action      string   `json:"action"`
			ID          string   `json:"id"`
			Title       string   `json:"title"`
			Description string   `json:"description"`
			Status      string   `json:"status"`
			Priority    string   `json:"priority"`
			Assignee    string   `json:"assignee"`
			DependsOn   []string `json:"depends_on"`
			Notes       string   `json:"notes"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		switch strings.ToLower(strings.TrimSpace(in.Action)) {
		case "create":
			t, err := tc.TaskBoard.Create(in.Title, in.Description, in.Priority, in.Assignee, in.DependsOn)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("created %s (%s): %s", t.ID, t.Priority, t.Title), nil
		case "list":
			return tc.TaskBoard.Render(in.Status), nil
		case "get":
			t, ok := tc.TaskBoard.Get(in.ID)
			if !ok {
				return "", fmt.Errorf("task %q not found", in.ID)
			}
			b, _ := json.MarshalIndent(t, "", "  ")
			return string(b), nil
		case "update":
			var st, ti, desc, prio, asg, notes *string
			if in.Status != "" {
				st = &in.Status
			}
			if in.Title != "" {
				ti = &in.Title
			}
			if in.Description != "" {
				desc = &in.Description
			}
			if in.Priority != "" {
				prio = &in.Priority
			}
			if in.Assignee != "" {
				asg = &in.Assignee
			}
			if in.Notes != "" {
				notes = &in.Notes
			}
			t, err := tc.TaskBoard.Update(in.ID, st, ti, desc, prio, asg, notes)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("updated %s [%s]: %s", t.ID, t.Status, t.Title), nil
		case "complete":
			done := tasks.TaskDone
			var notes *string
			if in.Notes != "" {
				notes = &in.Notes
			}
			t, err := tc.TaskBoard.Update(in.ID, &done, nil, nil, nil, nil, notes)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("completed %s: %s", t.ID, t.Title), nil
		case "delete":
			if err := tc.TaskBoard.Delete(in.ID); err != nil {
				return "", err
			}
			return "deleted " + in.ID, nil
		default:
			return "", fmt.Errorf("unknown action %q (use create, list, get, update, complete, delete)", in.Action)
		}
	},
}
