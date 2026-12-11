package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodeTreeGoASTAndGeneric(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "pkg"), 0o755)
	os.WriteFile(filepath.Join(dir, "pkg", "sample.go"), []byte(`package pkg

type Engine struct {
	Name string
}

func (e *Engine) RunTask(id int) error {
	return nil
}
`), 0o644)
	os.WriteFile(filepath.Join(dir, "pkg", "app.ts"), []byte(`export interface User { id: string }
export async function fetchUser(id: string) {
  return id
}
`), 0o644)

	tc := &Context{Cwd: dir}
	in, _ := json.Marshal(map[string]any{"path": "pkg"})
	out, err := codeTreeTool.Run(context.Background(), tc, in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "struct Engine [L3-L5]") || !strings.Contains(out, "func (e *Engine) RunTask(id int) error [L7-L9]") {
		t.Fatalf("missing Go AST symbols: %s", out)
	}
	if !strings.Contains(out, "export interface User") || !strings.Contains(out, "export async function fetchUser") {
		t.Fatalf("missing TS outline symbols: %s", out)
	}
}

func TestBM25SearchRanksRelevantChunk(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "auth.go"), []byte("package main\nfunc verifyJwtToken(tok string) bool { return tok != \"\" }\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "math.go"), []byte("package main\nfunc addNumbers(a, b int) int { return a + b }\n"), 0o644)

	out := SearchBM25(dir, dir, "verify jwt token", "", 5)
	if !strings.Contains(out, "auth.go:1-") || strings.Index(out, "auth.go") > 20 {
		t.Fatalf("expected auth.go ranked first, got:\n%s", out)
	}
}

func TestReadDeduplicationAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	os.WriteFile(p, []byte("line1\nline2\n"), 0o644)

	tc := &Context{Cwd: dir}
	in, _ := json.Marshal(map[string]any{"path": "f.txt"})
	first, err := readTool.Run(context.Background(), tc, in)
	if err != nil || !strings.Contains(first, "line1") {
		t.Fatalf("first read: %q %v", first, err)
	}
	second, err := readTool.Run(context.Background(), tc, in)
	if err != nil || !strings.Contains(second, "[unchanged:") {
		t.Fatalf("second read should deduplicate, got: %q %v", second, err)
	}
	win, _ := json.Marshal(map[string]any{"path": "f.txt", "content": "line1-updated\n"})
	if _, err := writeTool.Run(context.Background(), tc, win); err != nil {
		t.Fatal(err)
	}
	third, err := readTool.Run(context.Background(), tc, in)
	if err != nil || !strings.Contains(third, "line1-updated") {
		t.Fatalf("read after write should see updated content, got: %q %v", third, err)
	}
}

func TestRenderDiffPreview(t *testing.T) {
	d := RenderDiff("a.go", "line1\nold\nline3\n", "line1\nnew\nline3\n", 20)
	if !strings.Contains(d, "--- a/a.go") || !strings.Contains(d, "- old") || !strings.Contains(d, "+ new") {
		t.Fatalf("unexpected diff: %q", d)
	}
}

type fakeLSP struct{}

func (fakeLSP) Diagnostics(_ context.Context, path string) (string, error) {
	return "1 diagnostic(s) for " + filepath.Base(path) + ":\n  " + filepath.Base(path) + ":2:1 [error] boom", nil
}
func (fakeLSP) Definition(_ context.Context, path string, line, col int) (string, error) {
	return filepath.Base(path) + ":1:1", nil
}
func (fakeLSP) References(_ context.Context, path string, line, col int) (string, error) {
	return filepath.Base(path) + ":3:2", nil
}
func (fakeLSP) Hover(_ context.Context, path string, line, col int) (string, error) {
	return "func foo()", nil
}
func (fakeLSP) Symbols(_ context.Context, path string) (string, error) {
	return "foo (func) L1-4", nil
}

func TestLSPToolActions(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc foo() {}\n"), 0o644)
	tc := &Context{Cwd: dir, LSP: fakeLSP{}}

	diagIn, _ := json.Marshal(map[string]any{"action": "diagnostics", "path": "main.go"})
	out, err := lspTool.Run(context.Background(), tc, diagIn)
	if err != nil || !strings.Contains(out, "[error] boom") {
		t.Fatalf("lsp diagnostics: %q %v", out, err)
	}

	defIn, _ := json.Marshal(map[string]any{"action": "definition", "path": "main.go", "line": 2, "col": 6})
	out, err = lspTool.Run(context.Background(), tc, defIn)
	if err != nil || out != "main.go:1:1" {
		t.Fatalf("lsp definition: %q %v", out, err)
	}

	hoverIn, _ := json.Marshal(map[string]any{"action": "hover", "path": "main.go", "line": 2, "col": 6})
	out, err = lspTool.Run(context.Background(), tc, hoverIn)
	if err != nil || out != "func foo()" {
		t.Fatalf("lsp hover: %q %v", out, err)
	}
}
