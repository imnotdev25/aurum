package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gosdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// handle answers the three methods aurum uses.
func handle(method string, params json.RawMessage) any {
	switch method {
	case "initialize":
		return map[string]any{"protocolVersion": ProtocolVersion, "instructions": "be nice", "capabilities": map[string]any{}}
	case "tools/list":
		return map[string]any{"tools": []map[string]any{{"name": "echo", "description": "echo text",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}}}}
	case "tools/call":
		var p struct {
			Arguments map[string]any `json:"arguments"`
		}
		json.Unmarshal(params, &p)
		if _, leaked := p.Arguments["focus"]; leaked {
			return map[string]any{"content": []map[string]any{{"type": "text", "text": "focus leaked"}}, "isError": true}
		}
		return map[string]any{"content": []map[string]any{{"type": "text", "text": fmt.Sprint("echo: ", p.Arguments["text"])}}}
	}
	return nil
}

func rpcServer(t *testing.T, sse bool, token string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" && r.Header.Get("authorization") != "Bearer "+token {
			w.Header().Set("www-authenticate", `Bearer resource_metadata="`+"http://"+r.Host+`/.well-known/oauth-protected-resource"`)
			w.WriteHeader(401)
			return
		}
		var m rpcMsg
		json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("mcp-session-id", "s1")
		if len(m.ID) == 0 {
			w.WriteHeader(202)
			return
		}
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": handle(m.Method, m.Params)})
		if sse {
			w.Header().Set("content-type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\ndata: %s\n\n", resp)
			return
		}
		w.Header().Set("content-type", "application/json")
		w.Write(resp)
	}))
}

func connectOne(t *testing.T, c ServerConfig, tokens *TokenStore) *Manager {
	m := NewManager(map[string]ServerConfig{"demo": c}, tokens, t.TempDir(), t.TempDir())
	<-m.StartAll()
	return m
}

func checkEcho(t *testing.T, m *Manager) {
	t.Helper()
	s := m.Servers()[0]
	if s.Status != "connected" || len(s.Tools) != 1 || s.Instructions != "be nice" {
		t.Fatalf("server: %+v", s)
	}
	out, isErr, err := m.Call(context.Background(), "demo", "echo", json.RawMessage(`{"text":"hi","focus":"x"}`))
	if err != nil || isErr || out != "echo: hi" {
		t.Fatalf("call: %q %v %v", out, isErr, err)
	}
}

func TestStreamableHTTPJSONAndSSE(t *testing.T) {
	for _, sse := range []bool{false, true} {
		srv := rpcServer(t, sse, "")
		m := connectOne(t, ServerConfig{URL: srv.URL + "/mcp"}, nil)
		checkEcho(t, m)
		m.Close()
		srv.Close()
	}
}

func TestStdio(t *testing.T) {
	exe, _ := os.Executable()
	m := connectOne(t, ServerConfig{Command: exe, Args: []string{"-test.run=TestHelperStdioServer"}, Env: map[string]string{"AURUM_MCP_HELPER": "1"}}, nil)
	defer m.Close()
	checkEcho(t, m)
}

// TestHelperStdioServer is re-executed as a stdio MCP server by TestStdio.
func TestHelperStdioServer(t *testing.T) {
	if os.Getenv("AURUM_MCP_HELPER") != "1" {
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var m rpcMsg
		if json.Unmarshal(sc.Bytes(), &m) != nil || len(m.ID) == 0 {
			continue
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": handle(m.Method, m.Params)})
		fmt.Println(string(b))
	}
	os.Exit(0)
}

func TestLegacySSE(t *testing.T) {
	msgs := make(chan []byte, 8)
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		fmt.Fprint(w, "event: endpoint\ndata: /messages?session=1\n\n")
		w.(http.Flusher).Flush()
		for {
			select {
			case b := <-msgs:
				fmt.Fprintf(w, "event: message\ndata: %s\n\n", b)
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/messages", func(w http.ResponseWriter, r *http.Request) {
		var m rpcMsg
		json.NewDecoder(r.Body).Decode(&m)
		w.WriteHeader(202)
		if len(m.ID) > 0 {
			b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": handle(m.Method, m.Params)})
			msgs <- b
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	m := connectOne(t, ServerConfig{URL: srv.URL + "/sse"}, nil)
	defer m.Close()
	checkEcho(t, m)
}

func TestOAuthLoginFlow(t *testing.T) {
	var issuer string
	auth := http.NewServeMux()
	auth.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize",
			"token_endpoint": issuer + "/token", "registration_endpoint": issuer + "/register"})
	})
	auth.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		io.WriteString(w, `{"client_id":"cid"}`)
	})
	auth.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("code") != "the-code" || r.Form.Get("code_verifier") == "" || r.Form.Get("client_id") != "cid" {
			w.WriteHeader(400)
			return
		}
		io.WriteString(w, `{"access_token":"tok","refresh_token":"ref","expires_in":3600}`)
	})
	as := httptest.NewServer(auth)
	defer as.Close()
	issuer = as.URL

	mcpSrv := rpcServer(t, false, "tok")
	defer mcpSrv.Close()
	// Protected resource metadata lives on the MCP server's origin.
	prm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer prm.Close()

	tokens := &TokenStore{Path: filepath.Join(t.TempDir(), "tokens.json")}
	cfg := ServerConfig{URL: mcpSrv.URL + "/mcp"}
	m := connectOne(t, cfg, tokens)
	if s := m.Servers()[0]; s.Status != "needs-login" {
		t.Fatalf("want needs-login, got %s %s", s.Status, s.Err)
	}

	// The fake MCP server has no PRM endpoint, so point discovery at the auth
	// server through the challenge, then play the browser.
	m.set("demo", func(s *Server) { s.wwwAuth = `Bearer resource_metadata="` + as.URL + `/prm"` })
	auth.HandleFunc("/prm", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"resource": cfg.URL, "authorization_servers": []string{issuer}})
	})
	browser := func(u string) error {
		go func() {
			p, _ := url.Parse(u)
			q := p.Query()
			if q.Get("code_challenge_method") != "S256" || q.Get("resource") != cfg.URL {
				return
			}
			cb := q.Get("redirect_uri") + "?code=the-code&state=" + url.QueryEscape(q.Get("state"))
			if res, err := http.Get(cb); err == nil {
				res.Body.Close()
			}
		}()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.Login(ctx, "demo", browser); err != nil {
		t.Fatal(err)
	}
	checkEcho(t, m)
	if tok, ok := tokens.Get(cfg.URL); !ok || tok.RefreshToken != "ref" || tok.ClientID != "cid" {
		t.Fatalf("token: %+v", tok)
	}
	fi, _ := os.Stat(tokens.Path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file perm %v", fi.Mode().Perm())
	}
}

func TestConfigExpansionAndNames(t *testing.T) {
	t.Setenv("GH_TOKEN", "secret")
	p := filepath.Join(t.TempDir(), "mcp.json")
	os.WriteFile(p, []byte(`{"mcpServers":{"gh":{"url":"https://x/mcp","headers":{"Authorization":"Bearer ${GH_TOKEN}"}},"fs":{"command":"npx","args":["-y","${MISSING:-pkg}"]}}}`), 0o600)
	c := LoadConfig(p)
	if c["gh"].Headers["Authorization"] != "Bearer secret" || c["fs"].Args[1] != "pkg" || c["fs"].Kind() != "stdio" || c["gh"].Kind() != "http" {
		t.Fatalf("config: %+v", c)
	}
	if n := ToolName("my server", strings.Repeat("x", 80)); len(n) > 64 || !strings.HasPrefix(n, "mcp__my_server__") {
		t.Fatalf("name %q", n)
	}
}

func TestAurumMCPServerExposesTools(t *testing.T) {
	srv := NewToolServer("test", []ExportedTool{
		{
			Name:        "hello_aurum",
			Description: "Say hello",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name": map[string]any{"type": "string"},
				},
			},
			Call: func(_ context.Context, args json.RawMessage) (string, error) {
				var in struct{ Name string }
				_ = json.Unmarshal(args, &in)
				return "hello " + in.Name, nil
			},
		},
	})
	t1, t2 := gosdk.NewInMemoryTransports()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go func() { _ = srv.Run(ctx, t1) }()

	client := gosdk.NewClient(&gosdk.Implementation{Name: "test-client", Version: "0.1.0"}, nil)
	cs, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	list, err := cs.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 1 || list.Tools[0].Name != "hello_aurum" {
		t.Fatalf("unexpected tools list: %+v err=%v", list, err)
	}
	res, err := cs.CallTool(ctx, &gosdk.CallToolParams{
		Name:      "hello_aurum",
		Arguments: map[string]any{"name": "world"},
	})
	if err != nil || res.IsError || len(res.Content) == 0 {
		t.Fatalf("call tool failed: res=%+v err=%v", res, err)
	}
	tc, ok := res.Content[0].(*gosdk.TextContent)
	if !ok || tc.Text != "hello world" {
		t.Fatalf("unexpected text content: %+v", res.Content[0])
	}
}

type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (b *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(clone)
}

func TestAurumMCPHTTPHandlerAuthAndTools(t *testing.T) {
	h := HTTPHandler("1.2.3", []ExportedTool{
		{
			Name:        "ping_tool",
			Description: "Return pong",
			InputSchema: map[string]any{"type": "object"},
			Call: func(_ context.Context, _ json.RawMessage) (string, error) {
				return "pong", nil
			},
		},
	}, "secret-tok")

	srv := httptest.NewServer(h)
	defer srv.Close()

	// Unauthenticated request returns 401 with WWW-Authenticate: Bearer.
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("expected 401 Bearer challenge, got status=%d www=%q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}

	// Authenticated MCP client connects over Streamable HTTP and calls ping_tool.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := gosdk.NewClient(&gosdk.Implementation{Name: "http-client", Version: "0.1.0"}, nil)
	cs, err := client.Connect(ctx, &gosdk.StreamableClientTransport{
		Endpoint:   srv.URL,
		HTTPClient: &http.Client{Transport: &bearerTransport{token: "secret-tok", base: http.DefaultTransport}},
	}, nil)
	if err != nil {
		t.Fatalf("streamable HTTP connect failed: %v", err)
	}
	defer cs.Close()

	res, err := cs.CallTool(ctx, &gosdk.CallToolParams{Name: "ping_tool"})
	if err != nil || res.IsError || len(res.Content) == 0 {
		t.Fatalf("HTTP CallTool failed: res=%+v err=%v", res, err)
	}
	if tc, ok := res.Content[0].(*gosdk.TextContent); !ok || tc.Text != "pong" {
		t.Fatalf("unexpected HTTP tool output: %+v", res.Content[0])
	}
}
