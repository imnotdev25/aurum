package mcp

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	gosdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// ServerConfig follows the Claude Code / .mcp.json shape so configs can be shared.
type ServerConfig struct {
	Type    string            `json:"type,omitempty"` // stdio | http | sse (inferred when empty)
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	OAuth   *struct {
		ClientID string `json:"client_id,omitempty"`
	} `json:"oauth,omitempty"`
	Disabled bool `json:"disabled,omitempty"`
}

func (c ServerConfig) Kind() string {
	switch {
	case c.Type != "":
		return c.Type
	case c.Command != "":
		return "stdio"
	case strings.HasSuffix(strings.TrimSuffix(c.URL, "/"), "/sse"):
		return "sse"
	}
	return "http"
}

type FileConfig struct {
	Servers map[string]ServerConfig `json:"mcpServers"`
}

var envRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

func expand(s string) string {
	return envRe.ReplaceAllStringFunc(s, func(m string) string {
		p := envRe.FindStringSubmatch(m)
		if v := os.Getenv(p[1]); v != "" {
			return v
		}
		return p[2]
	})
}

// LoadConfig merges server configs; later files win. ${VAR} and ${VAR:-default} are expanded.
func LoadConfig(paths ...string) map[string]ServerConfig {
	out := map[string]ServerConfig{}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var fc FileConfig
		if json.Unmarshal(b, &fc) != nil {
			continue
		}
		for name, c := range fc.Servers {
			c.Command, c.URL = expand(c.Command), expand(c.URL)
			for i := range c.Args {
				c.Args[i] = expand(c.Args[i])
			}
			for k, v := range c.Env {
				c.Env[k] = expand(v)
			}
			for k, v := range c.Headers {
				c.Headers[k] = expand(v)
			}
			out[name] = c
		}
	}
	return out
}

// SaveServer adds or replaces one server in a config file.
func SaveServer(path, name string, c *ServerConfig) error {
	var fc FileConfig
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &fc)
	}
	if fc.Servers == nil {
		fc.Servers = map[string]ServerConfig{}
	}
	if c == nil {
		delete(fc.Servers, name)
	} else {
		fc.Servers[name] = *c
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(fc, "", "  ")
	return os.WriteFile(path, b, 0o600)
}

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type Server struct {
	Name         string
	Config       ServerConfig
	Status       string // connecting | connected | needs-login | error | disabled
	Err          string
	Tools        []Tool
	Instructions string

	session *gosdk.ClientSession
	wwwAuth string
}

type Manager struct {
	Tokens *TokenStore
	LogDir string
	Cwd    string
	Client *http.Client

	mu      sync.Mutex
	servers map[string]*Server
}

func NewManager(cfg map[string]ServerConfig, tokens *TokenStore, logDir, cwd string) *Manager {
	m := &Manager{Tokens: tokens, LogDir: logDir, Cwd: cwd, Client: &http.Client{Timeout: 2 * time.Minute}, servers: map[string]*Server{}}
	for name, c := range cfg {
		m.servers[name] = &Server{Name: name, Config: c, Status: "disabled"}
	}
	return m
}

// StartAll connects every enabled server concurrently and returns at once.
// The returned channel closes when all attempts have finished.
func (m *Manager) StartAll() <-chan struct{} {
	done := make(chan struct{})
	var wg sync.WaitGroup
	for _, name := range m.Names() {
		s := m.get(name)
		if s.Config.Disabled {
			continue
		}
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = m.Connect(ctx, name)
		}(name)
	}
	go func() { wg.Wait(); close(done) }()
	return done
}

func (m *Manager) get(name string) *Server {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.servers[name]
}

func (m *Manager) set(name string, f func(*Server)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.servers[name]; s != nil {
		f(s)
	}
}

// Connect (re)connects one server via the official Go MCP SDK: initialize, then list tools.
func (m *Manager) Connect(ctx context.Context, name string) error {
	s := m.get(name)
	if s == nil {
		return fmt.Errorf("no MCP server %q", name)
	}
	if s.session != nil {
		_ = s.session.Close()
	}
	m.set(name, func(s *Server) { s.Status, s.Err, s.session = "connecting", "", nil })

	client := gosdk.NewClient(&gosdk.Implementation{Name: "aurum", Version: "0.1.0"}, nil)
	tr, logFile, err := m.sdkTransport(name, s.Config)
	var session *gosdk.ClientSession
	var tools []Tool
	var instr string
	if err == nil {
		session, err = client.Connect(ctx, tr, nil)
		if err != nil && s.Config.Kind() == "http" && s.Config.Type == "" {
			var ae *AuthError
			if !errors.As(err, &ae) {
				// Fall back to legacy SSE if Streamable HTTP fails with non-auth error.
				sseTr := &gosdk.SSEClientTransport{Endpoint: s.Config.URL, HTTPClient: m.httpClient(s.Config)}
				if ss, sseErr := client.Connect(ctx, sseTr, nil); sseErr == nil {
					session, err = ss, nil
				}
			}
		}
		if err == nil {
			if ir := session.InitializeResult(); ir != nil {
				instr = ir.Instructions
			}
			tools, err = listSDKTools(ctx, session)
		}
		if err != nil && session != nil {
			_ = session.Close()
			session = nil
		}
	}
	if err != nil && logFile != nil {
		_ = logFile.Close()
	}
	m.set(name, func(s *Server) {
		var ae *AuthError
		switch {
		case err == nil:
			s.Status, s.session, s.Tools, s.Instructions = "connected", session, tools, instr
		case errors.As(err, &ae):
			s.Status, s.Err, s.wwwAuth = "needs-login", ae.Error(), ae.WWWAuth
		default:
			s.Status, s.Err = "error", err.Error()
		}
	})
	return err
}

func (m *Manager) httpClient(c ServerConfig) *http.Client {
	var base http.RoundTripper
	timeout := 2 * time.Minute
	if m.Client != nil {
		base = m.Client.Transport
		if m.Client.Timeout > 0 {
			timeout = m.Client.Timeout
		}
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &authRoundTripper{
			base:    base,
			headers: c.Headers,
			auth:    m.authFunc(c.URL),
		},
	}
}

func (m *Manager) sdkTransport(name string, c ServerConfig) (gosdk.Transport, *os.File, error) {
	switch c.Kind() {
	case "stdio":
		cmd := exec.Command(c.Command, c.Args...)
		cmd.Dir = m.Cwd
		if len(c.Env) > 0 {
			cmd.Env = os.Environ()
			for k, v := range c.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
		var logFile *os.File
		if m.LogDir != "" {
			_ = os.MkdirAll(m.LogDir, 0o700)
			if f, err := os.Create(filepath.Join(m.LogDir, "mcp-"+name+".log")); err == nil {
				cmd.Stderr = f
				logFile = f
			}
		}
		return &gosdk.CommandTransport{Command: cmd}, logFile, nil
	case "sse":
		return &gosdk.SSEClientTransport{Endpoint: c.URL, HTTPClient: m.httpClient(c)}, nil, nil
	default:
		return &gosdk.StreamableClientTransport{Endpoint: c.URL, HTTPClient: m.httpClient(c)}, nil, nil
	}
}

// authFunc returns the stored token for a server, refreshing it when expired.
func (m *Manager) authFunc(serverURL string) func() string {
	return func() string {
		if m.Tokens == nil {
			return ""
		}
		t, ok := m.Tokens.Get(serverURL)
		if !ok {
			return ""
		}
		if !t.Expiry.IsZero() && time.Now().After(t.Expiry) && t.RefreshToken != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if nt, err := Refresh(ctx, m.Client, t); err == nil {
				_ = m.Tokens.Put(serverURL, nt)
				t = nt
			}
		}
		return t.AccessToken
	}
}

// Login runs OAuth for an HTTP/SSE server and reconnects it.
func (m *Manager) Login(ctx context.Context, name string, open func(string) error) error {
	s := m.get(name)
	if s == nil {
		return fmt.Errorf("no MCP server %q", name)
	}
	if s.Config.Kind() == "stdio" {
		return fmt.Errorf("%s is a stdio server; set credentials in its env instead", name)
	}
	clientID := ""
	if s.Config.OAuth != nil {
		clientID = s.Config.OAuth.ClientID
	}
	tok, err := Login(ctx, m.Client, s.Config.URL, s.wwwAuth, clientID, open)
	if err != nil {
		return err
	}
	if err := m.Tokens.Put(s.Config.URL, tok); err != nil {
		return err
	}
	return m.Connect(ctx, name)
}

func (m *Manager) Logout(name string) error {
	s := m.get(name)
	if s == nil {
		return fmt.Errorf("no MCP server %q", name)
	}
	return m.Tokens.Delete(s.Config.URL)
}

func (m *Manager) Names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for n := range m.servers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Servers returns a snapshot of every server.
func (m *Manager) Servers() []Server {
	var out []Server
	for _, n := range m.Names() {
		m.mu.Lock()
		s := *m.servers[n]
		m.mu.Unlock()
		s.session = nil
		out = append(out, s)
	}
	return out
}

func (m *Manager) Connected() []string {
	var out []string
	for _, s := range m.Servers() {
		if s.Status == "connected" {
			out = append(out, s.Name)
		}
	}
	return out
}

// Catalog is a one-line-per-server summary for the system prompt.
func (m *Manager) Catalog() string {
	var b strings.Builder
	for _, s := range m.Servers() {
		if s.Status != "connected" {
			continue
		}
		names := make([]string, 0, len(s.Tools))
		for _, t := range s.Tools {
			names = append(names, t.Name)
		}
		line := strings.Join(names, ", ")
		if len(line) > 200 {
			line = line[:200] + "…"
		}
		fmt.Fprintf(&b, "- mcp:%s (%d tools: %s)\n", s.Name, len(s.Tools), line)
	}
	return b.String()
}

// ToolName is the model-facing name: mcp__<server>__<tool>, at most 64 chars.
func ToolName(server, tool string) string {
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
				return r
			}
			return '_'
		}, s)
	}
	n := "mcp__" + clean(server) + "__" + clean(tool)
	if len(n) > 64 {
		sum := sha1.Sum([]byte(n))
		n = n[:55] + "_" + hex.EncodeToString(sum[:4])
	}
	return n
}

// Call runs a tool. Arguments the harness added (focus, raw) are stripped
// unless the server's schema declares them.
func (m *Manager) Call(ctx context.Context, server, tool string, args json.RawMessage) (string, bool, error) {
	s := m.get(server)
	if s == nil || s.Status != "connected" || s.session == nil {
		return "", false, fmt.Errorf("MCP server %s is not connected", server)
	}
	var declared struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	for _, t := range s.Tools {
		if t.Name == tool {
			_ = json.Unmarshal(t.InputSchema, &declared)
		}
	}
	var a map[string]any
	_ = json.Unmarshal(args, &a)
	for _, k := range []string{"focus", "raw"} {
		if _, ok := declared.Properties[k]; !ok {
			delete(a, k)
		}
	}
	if a == nil {
		a = map[string]any{}
	}
	res, err := s.session.CallTool(ctx, &gosdk.CallToolParams{Name: tool, Arguments: a})
	if err != nil {
		if err2 := m.Connect(ctx, server); err2 == nil {
			if cur := m.get(server); cur != nil && cur.session != nil {
				res, err = cur.session.CallTool(ctx, &gosdk.CallToolParams{Name: tool, Arguments: a})
			}
		}
	}
	if err != nil {
		return "", false, err
	}
	return renderSDKResult(res), res.IsError, nil
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.servers {
		if s.session != nil {
			_ = s.session.Close()
			s.session = nil
		}
	}
}

// Add registers a server in memory (callers persist it with SaveServer).
func (m *Manager) Add(name string, c ServerConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.servers[name] = &Server{Name: name, Config: c, Status: "disabled"}
}

func (m *Manager) Remove(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.servers[name]; s != nil && s.session != nil {
		_ = s.session.Close()
	}
	delete(m.servers, name)
}

func listSDKTools(ctx context.Context, session *gosdk.ClientSession) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for page := 0; page < 50; page++ {
		var params *gosdk.ListToolsParams
		if cursor != "" {
			params = &gosdk.ListToolsParams{Cursor: cursor}
		}
		res, err := session.ListTools(ctx, params)
		if err != nil {
			return nil, err
		}
		for _, t := range res.Tools {
			rawSchema, _ := json.Marshal(t.InputSchema)
			all = append(all, Tool{
				Name:        t.Name,
				Description: t.Description,
				InputSchema: rawSchema,
			})
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	slices.SortFunc(all, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	return all, nil
}

func renderSDKResult(res *gosdk.CallToolResult) string {
	if res == nil {
		return ""
	}
	var parts []string
	for _, c := range res.Content {
		switch v := c.(type) {
		case *gosdk.TextContent:
			parts = append(parts, v.Text)
		case *gosdk.EmbeddedResource:
			if v.Resource != nil {
				parts = append(parts, fmt.Sprintf("[resource %s]\n%s", v.Resource.URI, v.Resource.Text))
			}
		case *gosdk.ResourceLink:
			parts = append(parts, "[resource link] "+v.URI)
		default:
			if b, err := json.Marshal(v); err == nil {
				parts = append(parts, string(b))
			}
		}
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		if b, err := json.Marshal(res.StructuredContent); err == nil {
			parts = append(parts, string(b))
		}
	}
	return strings.Join(parts, "\n")
}
