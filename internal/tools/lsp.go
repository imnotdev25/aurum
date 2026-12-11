package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// LSP provides code intelligence actions backed by language servers.
type LSP interface {
	Diagnostics(ctx context.Context, path string) (string, error)
	Definition(ctx context.Context, path string, line, col int) (string, error)
	References(ctx context.Context, path string, line, col int) (string, error)
	Hover(ctx context.Context, path string, line, col int) (string, error)
	Symbols(ctx context.Context, path string) (string, error)
}

var lspTool = Tool{
	Name: "lsp", Pack: "search", Refine: "select",
	Description: "Query a language server (gopls, typescript-language-server, pyright, rust-analyzer, clangd) for compiler diagnostics, definition, references, hover, or symbols.",
	Schema: obj([]string{"action", "path"}, map[string]any{
		"action": map[string]any{"type": "string", "enum": []string{"diagnostics", "definition", "references", "hover", "symbols"}},
		"path":   str("File path relative to the workspace"),
		"line":   intp("1-based line number (for definition, references, hover)"),
		"col":    intp("1-based column number (for definition, references, hover)"),
	}),
	Run: func(ctx context.Context, tc *Context, raw json.RawMessage) (string, error) {
		if tc == nil || tc.LSP == nil {
			return "", fmt.Errorf("LSP is unavailable")
		}
		var in struct {
			Action string
			Path   string
			Line   int
			Col    int
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		p, err := tc.resolveRead(in.Path)
		if err != nil {
			return "", err
		}
		switch strings.ToLower(strings.TrimSpace(in.Action)) {
		case "diagnostics", "diag":
			return tc.LSP.Diagnostics(ctx, p)
		case "definition", "def":
			if in.Line <= 0 || in.Col <= 0 {
				return "", fmt.Errorf("definition requires 1-based line and col")
			}
			return tc.LSP.Definition(ctx, p, in.Line, in.Col)
		case "references", "refs":
			if in.Line <= 0 || in.Col <= 0 {
				return "", fmt.Errorf("references requires 1-based line and col")
			}
			return tc.LSP.References(ctx, p, in.Line, in.Col)
		case "hover":
			if in.Line <= 0 || in.Col <= 0 {
				return "", fmt.Errorf("hover requires 1-based line and col")
			}
			return tc.LSP.Hover(ctx, p, in.Line, in.Col)
		case "symbols", "outline":
			return tc.LSP.Symbols(ctx, p)
		default:
			return "", fmt.Errorf("unknown lsp action %q (use diagnostics, definition, references, hover, symbols)", in.Action)
		}
	},
}
