package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClientInitializeDiagnosticsAndNavigation(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "main.go")
	if err := os.WriteFile(file, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	// Simulated stdio LSP server.
	go func() {
		defer s2cW.Close()
		br := bufio.NewReader(c2sR)
		writeMsg := func(v any) {
			b, _ := json.Marshal(v)
			_, _ = io.WriteString(s2cW, "Content-Length: ")
			_, _ = io.WriteString(s2cW, jsonInt(len(b)))
			_, _ = io.WriteString(s2cW, "\r\n\r\n")
			_, _ = s2cW.Write(b)
		}
		for {
			frame, err := readFrame(br)
			if err != nil {
				return
			}
			var msg rpcMessage
			if json.Unmarshal(frame, &msg) != nil {
				continue
			}
			switch msg.Method {
			case "initialize":
				writeMsg(map[string]any{
					"jsonrpc": "2.0", "id": msg.ID,
					"result": map[string]any{"capabilities": map[string]any{"hoverProvider": true}},
				})
			case "textDocument/didOpen":
				writeMsg(map[string]any{
					"jsonrpc": "2.0",
					"method":  "textDocument/publishDiagnostics",
					"params": map[string]any{
						"uri": pathToURI(file),
						"diagnostics": []Diagnostic{{
							Severity: 1,
							Message:  "undefined: brokenSym",
							Range:    Range{Start: Position{Line: 1, Character: 4}},
						}},
					},
				})
			case "textDocument/definition":
				writeMsg(map[string]any{
					"jsonrpc": "2.0", "id": msg.ID,
					"result": []Location{{URI: pathToURI(file), Range: Range{Start: Position{Line: 1, Character: 5}}}},
				})
			case "textDocument/hover":
				writeMsg(map[string]any{
					"jsonrpc": "2.0", "id": msg.ID,
					"result": map[string]any{"contents": map[string]any{"value": "func main()"}},
				})
			case "shutdown":
				writeMsg(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": nil})
			case "exit":
				return
			}
		}
	}()

	c := NewClient(dir, c2sW, s2cR, nil)
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Initialize(ctx); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	diags, err := c.Diagnostics(ctx, file, "go")
	if err != nil {
		t.Fatalf("Diagnostics: %v", err)
	}
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "brokenSym") {
		t.Fatalf("unexpected diagnostics: %+v", diags)
	}
	locs, err := c.Locations(ctx, "textDocument/definition", file, "go", 2, 6)
	if err != nil || len(locs) != 1 || locs[0].Range.Start.Line != 1 {
		t.Fatalf("Locations: %+v, %v", locs, err)
	}
	hover, err := c.Hover(ctx, file, "go", 2, 6)
	if err != nil || hover != "func main()" {
		t.Fatalf("Hover: %q, %v", hover, err)
	}
}

func jsonInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
