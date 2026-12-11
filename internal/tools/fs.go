package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var readTool = Tool{
	Name: "read_file", Pack: "fs", Refine: "select",
	Description: "Read a file slice with line numbers (default 200 lines). Use code_tree/bm25_search first to target offset/limit.",
	Schema: obj([]string{"path"}, map[string]any{
		"path":   str("File path relative to the workspace"),
		"offset": intp("1-based line to start at (default 1)"),
		"limit":  intp("Max lines to return (default 200)"),
		"force":  boolp("Re-read even if already read unchanged"),
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct {
			Path          string
			Offset, Limit int
			Force         bool
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		p, err := tc.resolveRead(in.Path)
		if err != nil {
			return "", err
		}
		start := max(in.Offset, 1)
		limit := in.Limit
		if limit <= 0 {
			limit = 200
		}
		cacheKey := fmt.Sprintf("%s|%d|%d", p, start, limit)
		if !in.Force && tc.CheckReadCache(cacheKey) {
			return fmt.Sprintf("[unchanged: %s lines %d-%d already in context; pass force=true if needed]", in.Path, start, start+limit-1), nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		lines := strings.Split(string(data), "\n")
		var b strings.Builder
		end := min(len(lines), start-1+limit)
		for i := start - 1; i < end; i++ {
			fmt.Fprintf(&b, "%6d\t%s\n", i+1, lines[i])
		}
		if end < len(lines) {
			fmt.Fprintf(&b, "... %d more lines (use offset=%d)\n", len(lines)-end, end+1)
		}
		return b.String(), nil
	},
}

var writeTool = Tool{
	Name: "write_file", Pack: "fs",
	Description: "Create or overwrite a file with the given content.",
	Schema: obj([]string{"path", "content"}, map[string]any{
		"path":    str("File path relative to the workspace"),
		"content": str("Full file content"),
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct{ Path, Content string }
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		p, err := resolve(tc.Cwd, in.Path)
		if err != nil {
			return "", err
		}
		prevBytes, _ := os.ReadFile(p)
		detail := fmt.Sprintf("Write file %s (%d bytes)", in.Path, len(in.Content))
		if diff := RenderDiff(in.Path, string(prevBytes), in.Content, 36); diff != "" {
			detail = diff + "\n" + detail
		}
		if err := tc.Authorize("edit", in.Path, detail); err != nil {
			return "", err
		}
		if tc.Snapshot != nil {
			tc.Snapshot(p)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, []byte(in.Content), 0o644); err != nil {
			return "", err
		}
		tc.InvalidateRead(p)
		return fmt.Sprintf("wrote %d bytes to %s", len(in.Content), in.Path), nil
	},
}

var editTool = Tool{
	Name: "edit_file", Pack: "fs",
	Description: "Replace old_string with new_string in a file. Tolerates indentation/whitespace drift in old_string.",
	Schema: obj([]string{"path", "old_string", "new_string"}, map[string]any{
		"path":        str("File path relative to the workspace"),
		"old_string":  str("Text to replace; include enough context to be unique"),
		"new_string":  str("Replacement text"),
		"replace_all": boolp("Replace every occurrence (exact matches only)"),
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct {
			Path       string
			OldString  string `json:"old_string"`
			NewString  string `json:"new_string"`
			ReplaceAll bool   `json:"replace_all"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		p, err := resolve(tc.Cwd, in.Path)
		if err != nil {
			return "", err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		out, how, err := Replace(string(data), in.OldString, in.NewString, in.ReplaceAll)
		if err != nil {
			return "", err
		}
		detail := fmt.Sprintf("Edit file %s (%s match)", in.Path, how)
		if diff := RenderDiff(in.Path, string(data), out, 36); diff != "" {
			detail = diff + "\n" + detail
		}
		if err := tc.Authorize("edit", in.Path, detail); err != nil {
			return "", err
		}
		if tc.Snapshot != nil {
			tc.Snapshot(p)
		}
		if err := os.WriteFile(p, []byte(out), 0o644); err != nil {
			return "", err
		}
		tc.InvalidateRead(p)
		return fmt.Sprintf("edited %s (%s match)", in.Path, how), nil
	},
}

// Replace applies an edit using a chain of matchers: exact first, then a
// line-by-line match that ignores leading/trailing whitespace. Edit failures
// from drifted indentation are one of the most common wasted agent turns.
func Replace(content, old, new string, all bool) (string, string, error) {
	if old == "" {
		return "", "", fmt.Errorf("old_string is empty")
	}
	switch n := strings.Count(content, old); {
	case n == 1 || (n > 1 && all):
		return strings.ReplaceAll(content, old, new), "exact", nil
	case n > 1:
		return "", "", fmt.Errorf("old_string matches %d times; add context or set replace_all", n)
	}

	lines := strings.Split(content, "\n")
	want := strings.Split(strings.Trim(old, "\n"), "\n")
	var hits []int
	for i := 0; i+len(want) <= len(lines); i++ {
		ok := true
		for j, w := range want {
			if strings.TrimSpace(lines[i+j]) != strings.TrimSpace(w) {
				ok = false
				break
			}
		}
		if ok {
			hits = append(hits, i)
		}
	}
	switch len(hits) {
	case 0:
		return "", "", fmt.Errorf("old_string not found; re-read the file and retry with exact text")
	case 1:
		i := hits[0]
		repl := strings.Split(strings.Trim(new, "\n"), "\n")
		if strings.Trim(new, "\n") == "" {
			repl = nil
		}
		out := append(append(append([]string{}, lines[:i]...), repl...), lines[i+len(want):]...)
		return strings.Join(out, "\n"), "whitespace-tolerant", nil
	default:
		return "", "", fmt.Errorf("old_string matches %d places after whitespace normalisation; add context", len(hits))
	}
}
