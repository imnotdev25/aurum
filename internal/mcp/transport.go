// Package mcp is a Model Context Protocol client backed by the official Go MCP SDK
// (github.com/modelcontextprotocol/go-sdk/mcp): stdio, streamable HTTP, legacy SSE,
// Bearer header auth, and OAuth 2.1 (discovery, dynamic registration, PKCE).
package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
)

const ProtocolVersion = "2025-06-18"

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("mcp error %d: %s", e.Code, e.Message) }

// AuthError means the server wants OAuth; WWWAuth carries its challenge.
type AuthError struct{ WWWAuth string }

func (e *AuthError) Error() string { return "server requires authorization (run /mcp login)" }

// authRoundTripper attaches configured headers and OAuth bearer tokens,
// translating HTTP 401 challenges into *AuthError.
type authRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
	auth    func() string
}

func (rt *authRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for k, v := range rt.headers {
		clone.Header.Set(k, v)
	}
	if clone.Header.Get("Authorization") == "" && rt.auth != nil {
		if tok := rt.auth(); tok != "" {
			clone.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}
	res, err := base.RoundTrip(clone)
	if err != nil {
		return nil, err
	}
	if res.StatusCode == http.StatusUnauthorized {
		www := res.Header.Get("www-authenticate")
		res.Body.Close()
		return nil, &AuthError{WWWAuth: www}
	}
	return res, nil
}
