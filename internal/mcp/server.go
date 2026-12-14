package mcp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	gosdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ExportedTool defines a tool exposed by `aurum mcp serve` over MCP.
type ExportedTool struct {
	Name        string
	Description string
	InputSchema map[string]any
	Call        func(ctx context.Context, args json.RawMessage) (string, error)
}

// NewToolServer builds an MCP server exposing all given aurum tools.
func NewToolServer(version string, exported []ExportedTool) *gosdk.Server {
	if version == "" {
		version = "0.1.0"
	}
	srv := gosdk.NewServer(&gosdk.Implementation{Name: "aurum", Version: version}, nil)
	for _, item := range exported {
		t := item
		schema := t.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		srv.AddTool(&gosdk.Tool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: schema,
		}, func(ctx context.Context, req *gosdk.CallToolRequest) (*gosdk.CallToolResult, error) {
			raw := req.Params.Arguments
			if len(raw) == 0 {
				raw = json.RawMessage(`{}`)
			}
			out, err := t.Call(ctx, raw)
			if err != nil {
				return &gosdk.CallToolResult{
					IsError: true,
					Content: []gosdk.Content{&gosdk.TextContent{Text: err.Error()}},
				}, nil
			}
			return &gosdk.CallToolResult{
				Content: []gosdk.Content{&gosdk.TextContent{Text: out}},
			}, nil
		})
	}
	return srv
}

// ServeStdio runs the aurum MCP tool server over standard input/output.
func ServeStdio(ctx context.Context, version string, exported []ExportedTool) error {
	return NewToolServer(version, exported).Run(ctx, &gosdk.StdioTransport{})
}

// HTTPHandler returns an HTTP handler serving aurum's exported tools via MCP
// Streamable HTTP, enforcing Bearer auth when bearerToken is non-empty.
func HTTPHandler(version string, exported []ExportedTool, bearerToken string) http.Handler {
	srv := NewToolServer(version, exported)
	h := gosdk.NewStreamableHTTPHandler(func(*http.Request) *gosdk.Server { return srv }, nil)
	if bearerToken == "" {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if len(auth) <= len(prefix) || !strings.EqualFold(auth[:len(prefix)], prefix) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		tok := strings.TrimSpace(auth[len(prefix):])
		if subtle.ConstantTimeCompare([]byte(tok), []byte(bearerToken)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// ServeHTTP runs the aurum MCP tool server over Streamable HTTP until ctx is cancelled.
func ServeHTTP(ctx context.Context, addr, version string, exported []ExportedTool, bearerToken string) error {
	if addr == "" {
		addr = ":8080"
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           HTTPHandler(version, exported, bearerToken),
		ReadHeaderTimeout: 15 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
