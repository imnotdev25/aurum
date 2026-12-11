// Package lsp provides a lightweight JSON-RPC 2.0 stdio Language Server Protocol
// client for diagnostics and symbol navigation (definition, references, hover,
// document symbols) across Go, TypeScript/JS, Python, Rust, C/C++, and custom
// servers configured in config.toml.
package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bhavik/aurum/internal/config"
)

// ServerSpec describes a language server binary and supported file extensions.
type ServerSpec struct {
	Name       string
	Command    string
	Args       []string
	Extensions []string
	Markers    []string
	LanguageID string
	Disabled   bool
}

// ServerStatus reports availability and runtime state for /lsp and doctor.
type ServerStatus struct {
	Name       string
	Command    string
	Available  bool
	Running    bool
	Disabled   bool
	Extensions []string
}

var defaultSpecs = []ServerSpec{
	{Name: "go", Command: "gopls", Extensions: []string{".go"}, Markers: []string{"go.mod"}, LanguageID: "go"},
	{Name: "typescript", Command: "typescript-language-server", Args: []string{"--stdio"}, Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"}, Markers: []string{"package.json", "tsconfig.json"}, LanguageID: "typescript"},
	{Name: "python", Command: "pyright-langserver", Args: []string{"--stdio"}, Extensions: []string{".py", ".pyi"}, Markers: []string{"pyproject.toml", "setup.py", "requirements.txt"}, LanguageID: "python"},
	{Name: "rust", Command: "rust-analyzer", Extensions: []string{".rs"}, Markers: []string{"Cargo.toml"}, LanguageID: "rust"},
	{Name: "c", Command: "clangd", Extensions: []string{".c", ".cc", ".cpp", ".h", ".hpp"}, Markers: []string{"compile_commands.json", "CMakeLists.txt"}, LanguageID: "cpp"},
}

// Manager lazily starts and manages stdio LSP clients per language.
type Manager struct {
	cwd      string
	specs    []ServerSpec
	AutoDiag bool

	mu      sync.Mutex
	clients map[string]*Client
}

// NewManager configures language servers for cwd with optional config overrides.
func NewManager(cwd string, overrides map[string]config.LSPConfig) *Manager {
	specs := make([]ServerSpec, len(defaultSpecs))
	copy(specs, defaultSpecs)
	byName := map[string]int{}
	for i, s := range specs {
		byName[s.Name] = i
	}
	for name, cfg := range overrides {
		lang := strings.ToLower(strings.TrimSpace(name))
		if idx, ok := byName[lang]; ok {
			if cfg.Command != "" {
				specs[idx].Command = cfg.Command
				specs[idx].Args = cfg.Args
			}
			if len(cfg.Extensions) > 0 {
				specs[idx].Extensions = normalizeExts(cfg.Extensions)
			}
			specs[idx].Disabled = cfg.Disabled
			continue
		}
		specs = append(specs, ServerSpec{
			Name:       lang,
			Command:    cfg.Command,
			Args:       cfg.Args,
			Extensions: normalizeExts(cfg.Extensions),
			LanguageID: lang,
			Disabled:   cfg.Disabled,
		})
	}
	return &Manager{
		cwd:      cwd,
		specs:    specs,
		AutoDiag: true,
		clients:  map[string]*Client{},
	}
}

// Status reports every configured/known server and whether it is installed or active.
func (m *Manager) Status() []ServerStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ServerStatus, 0, len(m.specs))
	for _, s := range m.specs {
		_, availErr := exec.LookPath(s.Command)
		_, running := m.clients[s.Name]
		out = append(out, ServerStatus{
			Name:       s.Name,
			Command:    s.Command,
			Available:  s.Command != "" && availErr == nil && !s.Disabled,
			Running:    running,
			Disabled:   s.Disabled,
			Extensions: s.Extensions,
		})
	}
	return out
}

// Close shuts down all running LSP server processes.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	clients := make([]*Client, 0, len(m.clients))
	for _, c := range m.clients {
		clients = append(clients, c)
	}
	m.clients = map[string]*Client{}
	m.mu.Unlock()
	for _, c := range clients {
		c.Close()
	}
}

func (m *Manager) specForFile(path string) (ServerSpec, bool) {
	ext := strings.ToLower(filepath.Ext(path))
	for _, s := range m.specs {
		if s.Disabled || s.Command == "" {
			continue
		}
		for _, e := range s.Extensions {
			if e == ext {
				return s, true
			}
		}
	}
	return ServerSpec{}, false
}

func (m *Manager) shouldAutoDiag(s ServerSpec) bool {
	if !m.AutoDiag {
		return false
	}
	m.mu.Lock()
	_, warm := m.clients[s.Name]
	m.mu.Unlock()
	if warm {
		return true
	}
	for _, marker := range s.Markers {
		if _, err := os.Stat(filepath.Join(m.cwd, marker)); err == nil {
			return true
		}
	}
	// Custom overrides without markers: check if binary exists on PATH.
	if len(s.Markers) == 0 {
		_, err := exec.LookPath(s.Command)
		return err == nil
	}
	return false
}

// AutoDiagnostics runs diagnostics right after an edit if a project marker exists
// or a server is already running; otherwise returns "" without failing.
func (m *Manager) AutoDiagnostics(ctx context.Context, path string) string {
	if m == nil || !m.AutoDiag {
		return ""
	}
	spec, ok := m.specForFile(path)
	if !ok || !m.shouldAutoDiag(spec) {
		return ""
	}
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := m.Diagnostics(dctx, path)
	if err != nil {
		return ""
	}
	if strings.HasPrefix(out, "0 diagnostics") {
		return ""
	}
	return out
}

// Diagnostics opens/syncs path with its language server and returns formatted diagnostics.
func (m *Manager) Diagnostics(ctx context.Context, path string) (string, error) {
	c, spec, abs, err := m.clientFor(ctx, path)
	if err != nil {
		return "", err
	}
	diags, err := c.Diagnostics(ctx, abs, spec.LanguageID)
	if err != nil {
		return "", err
	}
	return formatDiagnostics(m.cwd, abs, diags), nil
}

// Definition returns go-to-definition locations for a 1-based line and column.
func (m *Manager) Definition(ctx context.Context, path string, line, col int) (string, error) {
	c, spec, abs, err := m.clientFor(ctx, path)
	if err != nil {
		return "", err
	}
	locs, err := c.Locations(ctx, "textDocument/definition", abs, spec.LanguageID, line, col)
	if err != nil {
		return "", err
	}
	return formatLocations(m.cwd, "definition", locs), nil
}

// References returns reference locations for a 1-based line and column.
func (m *Manager) References(ctx context.Context, path string, line, col int) (string, error) {
	c, spec, abs, err := m.clientFor(ctx, path)
	if err != nil {
		return "", err
	}
	locs, err := c.Locations(ctx, "textDocument/references", abs, spec.LanguageID, line, col)
	if err != nil {
		return "", err
	}
	return formatLocations(m.cwd, "references", locs), nil
}

// Hover returns type/doc hover text at a 1-based line and column.
func (m *Manager) Hover(ctx context.Context, path string, line, col int) (string, error) {
	c, spec, abs, err := m.clientFor(ctx, path)
	if err != nil {
		return "", err
	}
	return c.Hover(ctx, abs, spec.LanguageID, line, col)
}

// Symbols returns document symbols for path.
func (m *Manager) Symbols(ctx context.Context, path string) (string, error) {
	c, spec, abs, err := m.clientFor(ctx, path)
	if err != nil {
		return "", err
	}
	return c.DocumentSymbols(ctx, abs, spec.LanguageID)
}

func (m *Manager) clientFor(ctx context.Context, path string) (*Client, ServerSpec, string, error) {
	if m == nil {
		return nil, ServerSpec{}, "", fmt.Errorf("LSP is disabled")
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(m.cwd, path)
	}
	abs = filepath.Clean(abs)
	spec, ok := m.specForFile(abs)
	if !ok {
		return nil, ServerSpec{}, "", fmt.Errorf("no LSP server configured for %s", filepath.Base(abs))
	}
	m.mu.Lock()
	if c, ok := m.clients[spec.Name]; ok && !c.closed.Load() {
		m.mu.Unlock()
		return c, spec, abs, nil
	}
	m.mu.Unlock()

	if _, err := exec.LookPath(spec.Command); err != nil {
		return nil, ServerSpec{}, "", fmt.Errorf("LSP binary %q not found on PATH", spec.Command)
	}
	cmd := exec.Command(spec.Command, spec.Args...)
	cmd.Dir = m.cwd
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, ServerSpec{}, "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, ServerSpec{}, "", err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, ServerSpec{}, "", fmt.Errorf("start %s: %w", spec.Command, err)
	}
	c := NewClient(m.cwd, stdin, stdout, func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	if err := c.Initialize(ctx); err != nil {
		c.Close()
		return nil, ServerSpec{}, "", fmt.Errorf("initialize %s: %w", spec.Command, err)
	}
	m.mu.Lock()
	if existing, ok := m.clients[spec.Name]; ok && !existing.closed.Load() {
		m.mu.Unlock()
		c.Close()
		return existing, spec, abs, nil
	}
	m.clients[spec.Name] = c
	m.mu.Unlock()
	return c, spec, abs, nil
}

// Client speaks LSP JSON-RPC 2.0 over a pair of byte streams.
type Client struct {
	root    string
	w       io.WriteCloser
	r       *bufio.Reader
	cleanup func()

	writeMu sync.Mutex
	nextID  atomic.Int64
	closed  atomic.Bool

	mu      sync.Mutex
	pending map[int64]chan rpcMessage
	docs    map[string]int
	diags   map[string][]Diagnostic
	diagSeq map[string]int
	diagSub map[string][]chan struct{}
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Diagnostic represents an LSP diagnostic item.
type Diagnostic struct {
	Range    Range  `json:"range"`
	Severity int    `json:"severity"` // 1=Error, 2=Warning, 3=Info, 4=Hint
	Source   string `json:"source,omitempty"`
	Message  string `json:"message"`
}

type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

// NewClient wraps an LSP stdio pipe pair and starts the read loop.
func NewClient(root string, w io.WriteCloser, r io.Reader, cleanup func()) *Client {
	c := &Client{
		root:    root,
		w:       w,
		r:       bufio.NewReaderSize(r, 64*1024),
		cleanup: cleanup,
		pending: map[int64]chan rpcMessage{},
		docs:    map[string]int{},
		diags:   map[string][]Diagnostic{},
		diagSeq: map[string]int{},
		diagSub: map[string][]chan struct{}{},
	}
	go c.readLoop()
	return c
}

// Initialize performs the LSP initialize/initialized handshake.
func (c *Client) Initialize(ctx context.Context) error {
	params := map[string]any{
		"processId": os.Getpid(),
		"rootUri":   pathToURI(c.root),
		"capabilities": map[string]any{
			"textDocument": map[string]any{
				"publishDiagnostics": map[string]any{},
				"hover":              map[string]any{"contentFormat": []string{"plaintext", "markdown"}},
				"documentSymbol":     map[string]any{"hierarchicalDocumentSymbolSupport": true},
			},
		},
	}
	if _, err := c.call(ctx, "initialize", params); err != nil {
		return err
	}
	return c.notify("initialized", map[string]any{})
}

// Close shuts down the client and releases process resources.
func (c *Client) Close() {
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	_, _ = c.call(ctx, "shutdown", nil)
	cancel()
	_ = c.notify("exit", nil)
	_ = c.w.Close()
	if c.cleanup != nil {
		c.cleanup()
	}
}

// Diagnostics syncs path to the server and waits briefly for publishDiagnostics.
func (c *Client) Diagnostics(ctx context.Context, absPath, langID string) ([]Diagnostic, error) {
	uri := pathToURI(absPath)
	c.mu.Lock()
	beforeSeq := c.diagSeq[uri]
	ch := make(chan struct{}, 1)
	c.diagSub[uri] = append(c.diagSub[uri], ch)
	c.mu.Unlock()
	defer c.unsubDiag(uri, ch)

	if err := c.syncFile(absPath, langID); err != nil {
		return nil, err
	}
	wait := 700 * time.Millisecond
	if dl, ok := ctx.Deadline(); ok {
		if d := time.Until(dl); d < wait {
			wait = d
		}
	}
	c.mu.Lock()
	updated := c.diagSeq[uri] > beforeSeq
	c.mu.Unlock()
	if !updated && wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-ch:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		}
		timer.Stop()
	}
	c.mu.Lock()
	out := append([]Diagnostic(nil), c.diags[uri]...)
	c.mu.Unlock()
	return out, nil
}

// Locations requests definition or references for a 1-based line and column.
func (c *Client) Locations(ctx context.Context, method, absPath, langID string, line, col int) ([]Location, error) {
	if err := c.syncFile(absPath, langID); err != nil {
		return nil, err
	}
	params := map[string]any{
		"textDocument": map[string]any{"uri": pathToURI(absPath)},
		"position":     Position{Line: max(0, line-1), Character: max(0, col-1)},
	}
	if method == "textDocument/references" {
		params["context"] = map[string]any{"includeDeclaration": true}
	}
	raw, err := c.call(ctx, method, params)
	if err != nil {
		return nil, err
	}
	return parseLocations(raw), nil
}

// Hover returns hover information at a 1-based line and column.
func (c *Client) Hover(ctx context.Context, absPath, langID string, line, col int) (string, error) {
	if err := c.syncFile(absPath, langID); err != nil {
		return "", err
	}
	params := map[string]any{
		"textDocument": map[string]any{"uri": pathToURI(absPath)},
		"position":     Position{Line: max(0, line-1), Character: max(0, col-1)},
	}
	raw, err := c.call(ctx, "textDocument/hover", params)
	if err != nil {
		return "", err
	}
	var resp struct {
		Contents json.RawMessage `json:"contents"`
	}
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &resp) != nil || len(resp.Contents) == 0 {
		return "(no hover info)", nil
	}
	var s string
	if json.Unmarshal(resp.Contents, &s) == nil {
		return strings.TrimSpace(s), nil
	}
	var mc struct {
		Value string `json:"value"`
	}
	if json.Unmarshal(resp.Contents, &mc) == nil && mc.Value != "" {
		return strings.TrimSpace(mc.Value), nil
	}
	var arr []json.RawMessage
	if json.Unmarshal(resp.Contents, &arr) == nil {
		var parts []string
		for _, item := range arr {
			var str string
			if json.Unmarshal(item, &str) == nil && str != "" {
				parts = append(parts, str)
				continue
			}
			var obj struct{ Value string }
			if json.Unmarshal(item, &obj) == nil && obj.Value != "" {
				parts = append(parts, obj.Value)
			}
		}
		if len(parts) > 0 {
			return strings.TrimSpace(strings.Join(parts, "\n\n")), nil
		}
	}
	return strings.TrimSpace(string(resp.Contents)), nil
}

// DocumentSymbols returns a compact outline of symbols from textDocument/documentSymbol.
func (c *Client) DocumentSymbols(ctx context.Context, absPath, langID string) (string, error) {
	if err := c.syncFile(absPath, langID); err != nil {
		return "", err
	}
	raw, err := c.call(ctx, "textDocument/documentSymbol", map[string]any{
		"textDocument": map[string]any{"uri": pathToURI(absPath)},
	})
	if err != nil {
		return "", err
	}
	type docSym struct {
		Name     string   `json:"name"`
		Kind     int      `json:"kind"`
		Range    Range    `json:"range"`
		Children []docSym `json:"children"`
		Location Location `json:"location"`
	}
	var items []docSym
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &items) != nil || len(items) == 0 {
		return "(no symbols)", nil
	}
	var b strings.Builder
	var walk func(s docSym, indent string)
	walk = func(s docSym, indent string) {
		r := s.Range
		if r.Start.Line == 0 && r.End.Line == 0 && s.Location.URI != "" {
			r = s.Location.Range
		}
		fmt.Fprintf(&b, "%s%s (%s) L%d-%d\n", indent, s.Name, symbolKind(s.Kind), r.Start.Line+1, r.End.Line+1)
		for _, ch := range s.Children {
			walk(ch, indent+"  ")
		}
	}
	for _, it := range items {
		walk(it, "")
	}
	return strings.TrimSpace(b.String()), nil
}

func (c *Client) syncFile(absPath, langID string) error {
	b, err := os.ReadFile(absPath)
	if err != nil {
		return err
	}
	uri := pathToURI(absPath)
	c.mu.Lock()
	ver := c.docs[uri]
	c.docs[uri] = ver + 1
	c.mu.Unlock()
	if ver == 0 {
		return c.notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": langID,
				"version":    1,
				"text":       string(b),
			},
		})
	}
	return c.notify("textDocument/didChange", map[string]any{
		"textDocument":   map[string]any{"uri": uri, "version": ver + 1},
		"contentChanges": []map[string]any{{"text": string(b)}},
	})
}

func (c *Client) unsubDiag(uri string, ch chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	subs := c.diagSub[uri]
	for i, s := range subs {
		if s == ch {
			c.diagSub[uri] = append(subs[:i], subs[i+1:]...)
			break
		}
	}
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan rpcMessage, 1)
	c.mu.Lock()
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case msg, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("LSP connection closed")
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("LSP %s (%d): %s", method, msg.Error.Code, msg.Error.Message)
		}
		return msg.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *Client) notify(method string, params any) error {
	return c.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *Client) send(msg any) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	hdr := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := io.WriteString(c.w, hdr); err != nil {
		return err
	}
	_, err = c.w.Write(body)
	return err
}

func (c *Client) readLoop() {
	defer func() {
		c.closed.Store(true)
		c.mu.Lock()
		for _, ch := range c.pending {
			close(ch)
		}
		c.pending = map[int64]chan rpcMessage{}
		c.mu.Unlock()
	}()
	for {
		body, err := readFrame(c.r)
		if err != nil {
			return
		}
		var msg rpcMessage
		if json.Unmarshal(body, &msg) != nil {
			continue
		}
		// Notification from server.
		if msg.Method != "" && len(msg.ID) == 0 {
			c.handleNotification(msg)
			continue
		}
		// Request from server: reply minimally so servers never stall.
		if msg.Method != "" && len(msg.ID) > 0 {
			c.handleServerRequest(msg)
			continue
		}
		// Response to our request.
		if len(msg.ID) > 0 {
			if id, err := strconv.ParseInt(strings.TrimSpace(string(msg.ID)), 10, 64); err == nil {
				c.mu.Lock()
				ch := c.pending[id]
				c.mu.Unlock()
				if ch != nil {
					ch <- msg
				}
			}
		}
	}
}

func (c *Client) handleNotification(msg rpcMessage) {
	if msg.Method != "textDocument/publishDiagnostics" {
		return
	}
	var p struct {
		URI         string       `json:"uri"`
		Diagnostics []Diagnostic `json:"diagnostics"`
	}
	if json.Unmarshal(msg.Params, &p) != nil {
		return
	}
	c.mu.Lock()
	c.diags[p.URI] = p.Diagnostics
	c.diagSeq[p.URI]++
	subs := append([]chan struct{}(nil), c.diagSub[p.URI]...)
	c.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (c *Client) handleServerRequest(msg rpcMessage) {
	var result any
	if msg.Method == "workspace/configuration" {
		var p struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		arr := make([]map[string]any, len(p.Items))
		for i := range arr {
			arr[i] = map[string]any{}
		}
		result = arr
	}
	_ = c.send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
}

func readFrame(r *bufio.Reader) ([]byte, error) {
	length := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err == nil {
				length = n
			}
		}
	}
	if length < 0 {
		return nil, fmt.Errorf("missing Content-Length header")
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func parseLocations(raw json.RawMessage) []Location {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var one Location
	if json.Unmarshal(raw, &one) == nil && one.URI != "" {
		return []Location{one}
	}
	var many []Location
	if json.Unmarshal(raw, &many) == nil && len(many) > 0 && many[0].URI != "" {
		return many
	}
	var links []struct {
		TargetURI   string `json:"targetUri"`
		TargetRange Range  `json:"targetSelectionRange"`
	}
	if json.Unmarshal(raw, &links) == nil && len(links) > 0 {
		out := make([]Location, 0, len(links))
		for _, l := range links {
			if l.TargetURI != "" {
				out = append(out, Location{URI: l.TargetURI, Range: l.TargetRange})
			}
		}
		return out
	}
	return nil
}

func formatDiagnostics(cwd, absPath string, diags []Diagnostic) string {
	rel := relPath(cwd, absPath)
	if len(diags) == 0 {
		return fmt.Sprintf("0 diagnostics for %s", rel)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d diagnostic(s) for %s:\n", len(diags), rel)
	for i, d := range diags {
		if i >= 25 {
			fmt.Fprintf(&b, "... (%d more)\n", len(diags)-25)
			break
		}
		fmt.Fprintf(&b, "  %s:%d:%d [%s] %s\n", rel, d.Range.Start.Line+1, d.Range.Start.Character+1, severityName(d.Severity), strings.TrimSpace(d.Message))
	}
	return strings.TrimSpace(b.String())
}

func formatLocations(cwd, label string, locs []Location) string {
	if len(locs) == 0 {
		return fmt.Sprintf("(no %s found)", label)
	}
	var b strings.Builder
	for i, l := range locs {
		if i >= 40 {
			fmt.Fprintf(&b, "... (%d more)\n", len(locs)-40)
			break
		}
		p := relPath(cwd, uriToPath(l.URI))
		fmt.Fprintf(&b, "%s:%d:%d\n", p, l.Range.Start.Line+1, l.Range.Start.Character+1)
	}
	return strings.TrimSpace(b.String())
}

func severityName(s int) string {
	switch s {
	case 1:
		return "error"
	case 2:
		return "warning"
	case 3:
		return "info"
	case 4:
		return "hint"
	default:
		return "diag"
	}
}

func symbolKind(k int) string {
	switch k {
	case 5:
		return "class"
	case 6:
		return "method"
	case 11:
		return "interface"
	case 12:
		return "func"
	case 13:
		return "var"
	case 14:
		return "const"
	case 23:
		return "struct"
	default:
		return "sym"
	}
}

func pathToURI(p string) string {
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(p)}
	return u.String()
}

func uriToPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" {
		return raw
	}
	return filepath.FromSlash(u.Path)
}

func relPath(cwd, p string) string {
	if cwd == "" {
		return p
	}
	if r, err := filepath.Rel(cwd, p); err == nil {
		return r
	}
	return p
}

func normalizeExts(exts []string) []string {
	out := make([]string, 0, len(exts))
	for _, e := range exts {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		out = append(out, e)
	}
	return out
}
