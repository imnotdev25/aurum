// Package config stores provider/model choices, settings and keys in
// $AURUM_HOME/config.toml (mode 0600) and resolves which provider to use.
// Environment variables win over stored keys. aurum starts without any key:
// it falls back to a local Ollama/LM Studio if one is running, otherwise it
// starts offline.
package config

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/bhavik/aurum/internal/provider"
)

// CustomProvider defines an Anthropic-compatible or OpenAI-compatible provider
// configured in config.toml under [providers.<name>].
type CustomProvider struct {
	Name          string `toml:"name,omitempty" json:"name,omitempty"`
	Type          string `toml:"type" json:"type"` // anthropic | anthropic-compatible | openai | openai-compatible
	BaseURL       string `toml:"base_url" json:"base_url"`
	Model         string `toml:"model" json:"model"`
	SmallModel    string `toml:"small_model,omitempty" json:"small_model,omitempty"`
	Key           string `toml:"api_key,omitempty" json:"api_key,omitempty"`
	KeyEnv        string `toml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	ContextWindow int    `toml:"context_window,omitempty" json:"context_window,omitempty"`
}

func (p CustomProvider) Spec(id string) provider.Spec {
	name := p.Name
	if name == "" {
		name = id
	}
	ctx := p.ContextWindow
	if ctx <= 0 {
		ctx = provider.ContextForModel(p.Model, 128_000)
	}
	local := p.Key == "" && p.KeyEnv == "" && isLocalEndpoint(p.BaseURL)
	return provider.Spec{
		ID:         id,
		Name:       name,
		Kind:       provider.NormalizeKind(p.Type),
		BaseURL:    p.BaseURL,
		KeyEnv:     p.KeyEnv,
		Model:      p.Model,
		SmallModel: p.SmallModel,
		Local:      local,
		Context:    ctx,
	}
}

func isLocalEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "localhost" || h == "127.0.0.1" || h == "::1" || h == "0.0.0.0"
}

type Config struct {
	Provider      string                    `toml:"provider,omitempty" json:"provider,omitempty"`
	Model         string                    `toml:"model,omitempty" json:"model,omitempty"`
	SmallProvider string                    `toml:"small_provider,omitempty" json:"small_provider,omitempty"`
	SmallModel    string                    `toml:"small_model,omitempty" json:"small_model,omitempty"`
	Keys          map[string]string         `toml:"keys,omitempty" json:"keys,omitempty"`
	BaseURLs      map[string]string         `toml:"base_urls,omitempty" json:"base_urls,omitempty"`
	Providers     map[string]CustomProvider `toml:"providers,omitempty" json:"providers,omitempty"`
	// ContextWindow overrides the provider/model default (tokens); used for auto-compact.
	ContextWindow int     `toml:"context_window,omitempty" json:"context_window,omitempty"`
	CompactAt     float64 `toml:"compact_at,omitempty" json:"compact_at,omitempty"`

	// ApprovalMode controls tool confirmations: manual | edit (auto reserved).
	ApprovalMode string `toml:"approval_mode,omitempty" json:"approval_mode,omitempty"`
	Effort       string `toml:"effort,omitempty" json:"effort,omitempty"`   // off | low | medium | high | max
	Style        string `toml:"style,omitempty" json:"style,omitempty"`     // output style name
	Verbose         bool                     `toml:"verbose,omitempty" json:"verbose,omitempty"` // show tool output, routing and thinking
	Sandbox         string                   `toml:"sandbox,omitempty" json:"sandbox,omitempty"` // auto | off | workspace | read-only
	SandboxProvider string                   `toml:"sandbox_provider,omitempty" json:"sandbox_provider,omitempty"`
	SandboxConfigs  map[string]SandboxConfig `toml:"sandbox_providers,omitempty" json:"sandbox_providers,omitempty"`
	StatusLine      []string                 `toml:"status_line,omitempty" json:"status_line,omitempty"`
	Hooks           HooksConfig              `toml:"hooks,omitempty" json:"hooks,omitempty"`
	LSP             map[string]LSPConfig     `toml:"lsp,omitempty" json:"lsp,omitempty"`
	// SandboxNoNetwork blocks network access for sandboxed commands.
	SandboxNoNetwork bool `toml:"sandbox_no_network,omitempty" json:"sandbox_no_network,omitempty"`
}

// HookRule defines one lifecycle shell hook in config.toml.
type HookRule struct {
	Match      string `toml:"match,omitempty" json:"match,omitempty"`
	Command    string `toml:"command" json:"command"`
	TimeoutSec int    `toml:"timeout_sec,omitempty" json:"timeout_sec,omitempty"`
}

// HooksConfig configures lifecycle hooks and protected file patterns.
type HooksConfig struct {
	ProtectedPaths []string   `toml:"protected_paths,omitempty" json:"protected_paths,omitempty"`
	PreTool        []HookRule `toml:"pre_tool,omitempty" json:"pre_tool,omitempty"`
	PostEdit       []HookRule `toml:"post_edit,omitempty" json:"post_edit,omitempty"`
	PostTool       []HookRule `toml:"post_tool,omitempty" json:"post_tool,omitempty"`
	PreExit        []HookRule `toml:"pre_exit,omitempty" json:"pre_exit,omitempty"`
}

// LSPConfig configures a custom language server in config.toml under [lsp.<lang>].
type LSPConfig struct {
	Command    string   `toml:"command" json:"command"`
	Args       []string `toml:"args,omitempty" json:"args,omitempty"`
	Extensions []string `toml:"extensions,omitempty" json:"extensions,omitempty"`
	Disabled   bool     `toml:"disabled,omitempty" json:"disabled,omitempty"`
}

// DefaultStatusLine returns the default ordered status-line fields.
func DefaultStatusLine() []string {
	return []string{"model", "effort", "context", "cost", "tps", "time", "mode", "approve", "sandbox", "branch", "cwd"}
}

// SandboxConfig stores remote/container sandbox provider settings in config.toml.
type SandboxConfig struct {
	Type      string `toml:"type,omitempty" json:"type,omitempty"`
	BaseURL   string `toml:"base_url,omitempty" json:"base_url,omitempty"`
	APIKey    string `toml:"api_key,omitempty" json:"api_key,omitempty"`
	APIKeyEnv string `toml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	Image     string `toml:"image,omitempty" json:"image,omitempty"`
	SandboxID string `toml:"sandbox_id,omitempty" json:"sandbox_id,omitempty"`
}

// Home is aurum's own folder: config, sessions, memory, tasks, MCP tokens.
func Home() string {
	if h := os.Getenv("AURUM_HOME"); h != "" {
		return h
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".aurum")
}

func Path() string { return filepath.Join(Home(), "config.toml") }

// ProjectDir holds per-project data (memory, sessions) inside Home, keyed by path.
func ProjectDir(cwd string) string {
	slug := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' {
			return r
		}
		return '-'
	}, cwd)
	return filepath.Join(Home(), "projects", strings.Trim(slug, "-"))
}

// Load reads config.toml (falling back to legacy config.json in the same directory).
func Load(path string) Config {
	var c Config
	if b, err := os.ReadFile(path); err == nil {
		if strings.HasSuffix(path, ".json") {
			_ = json.Unmarshal(b, &c)
		} else {
			_ = toml.Unmarshal(b, &c)
		}
		return c
	}
	if !strings.HasSuffix(path, ".json") {
		legacy := filepath.Join(filepath.Dir(path), "config.json")
		if b, err := os.ReadFile(legacy); err == nil {
			_ = json.Unmarshal(b, &c)
		}
	}
	return c
}

func Save(path string, c Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var data []byte
	if strings.HasSuffix(path, ".json") {
		data, _ = json.MarshalIndent(c, "", "  ")
	} else {
		var buf bytes.Buffer
		if err := toml.NewEncoder(&buf).Encode(c); err != nil {
			return err
		}
		data = buf.Bytes()
	}
	return os.WriteFile(path, data, 0o600) // holds API keys
}

// LookupSpec returns a custom provider spec first, then a built-in spec.
func (c Config) LookupSpec(id string) (provider.Spec, bool) {
	if p, ok := c.Providers[id]; ok {
		return p.Spec(id), true
	}
	return provider.SpecByID(id)
}

// AllSpecs returns built-in specs followed by sorted custom providers.
func (c Config) AllSpecs() []provider.Spec {
	out := append([]provider.Spec(nil), provider.Specs...)
	ids := make([]string, 0, len(c.Providers))
	for id := range c.Providers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s := c.Providers[id].Spec(id)
		replaced := false
		for i := range out {
			if out[i].ID == id {
				out[i] = s
				replaced = true
				break
			}
		}
		if !replaced {
			out = append(out, s)
		}
	}
	return out
}

// Key returns the key for a provider: environment first, then config.
func (c Config) Key(s provider.Spec) string {
	if s.KeyEnv != "" {
		if v := os.Getenv(s.KeyEnv); v != "" {
			return v
		}
	}
	if k := c.Keys[s.ID]; k != "" {
		return k
	}
	if p, ok := c.Providers[s.ID]; ok {
		return p.Key
	}
	return ""
}

func (c Config) BaseURL(s provider.Spec) string {
	if u := c.BaseURLs[s.ID]; u != "" {
		return u
	}
	return s.BaseURL
}

// Usable reports whether a provider can be called without asking for a key.
func (c Config) Usable(s provider.Spec) bool {
	if s.Local || c.Key(s) != "" {
		return true
	}
	if p, ok := c.Providers[s.ID]; ok && p.BaseURL != "" && p.KeyEnv == "" && p.Key == "" {
		return true // custom endpoint explicitly configured without auth
	}
	return false
}

type Resolved struct {
	Spec     provider.Spec
	Key      string
	BaseURL  string
	Model    string
	Provider provider.Provider // nil when offline

	SmallSpec     provider.Spec
	SmallModel    string
	SmallProvider provider.Provider // nil when no small model is known
	ContextWindow int
	Why           string // human-readable reason for the choice
}

// Resolve picks provider and model: flags, then config, then the first
// provider with a key in the environment, then a custom provider, then a running local server.
func (c Config) Resolve(ctx context.Context, flagProvider, flagModel string) Resolved {
	var r Resolved
	pick := func(s provider.Spec, why string) {
		r.Spec, r.Key, r.BaseURL, r.Why = s, c.Key(s), c.BaseURL(s), why
	}
	switch {
	case flagProvider != "":
		if s, ok := c.LookupSpec(flagProvider); ok {
			pick(s, "flag")
		}
	case c.Provider != "":
		if s, ok := c.LookupSpec(c.Provider); ok {
			pick(s, "config")
		}
	}
	if r.Spec.ID == "" {
		for _, s := range c.AllSpecs() {
			if !s.Local && c.Key(s) != "" {
				why := "config"
				if s.KeyEnv != "" && os.Getenv(s.KeyEnv) != "" {
					why = "$" + s.KeyEnv
				}
				pick(s, why)
				break
			}
		}
	}
	if r.Spec.ID == "" {
		for _, s := range provider.Specs {
			if !s.Local {
				continue
			}
			if models, err := provider.ListModels(ctx, s, "", c.BaseURL(s), 400*time.Millisecond); err == nil && len(models) > 0 {
				pick(s, "detected locally")
				r.Model = models[0]
				break
			}
		}
	}
	if r.Spec.ID == "" || !c.Usable(r.Spec) {
		r.Why = "offline"
		return r
	}

	switch {
	case flagModel != "":
		r.Model = flagModel
	case c.Model != "" && (c.Provider == "" || c.Provider == r.Spec.ID):
		r.Model = c.Model
	case r.Model == "":
		r.Model = r.Spec.Model
	}
	if r.Model == "" && r.Spec.Local {
		if models, err := provider.ListModels(ctx, r.Spec, "", r.BaseURL, time.Second); err == nil && len(models) > 0 {
			r.Model = models[0]
		}
	}
	if r.Model != "" {
		r.Provider = provider.New(r.Spec, r.Key, r.BaseURL)
	}
	r.ContextWindow = provider.ContextForModel(r.Model, r.Spec.Context)
	if p, ok := c.Providers[r.Spec.ID]; ok && p.ContextWindow > 0 {
		r.ContextWindow = p.ContextWindow
	}
	if c.ContextWindow > 0 {
		r.ContextWindow = c.ContextWindow
	}

	// Small model: explicit config, else the same provider's small tier.
	r.SmallSpec, r.SmallModel = r.Spec, r.Spec.SmallModel
	if c.SmallProvider != "" {
		if s, ok := c.LookupSpec(c.SmallProvider); ok && c.Usable(s) {
			r.SmallSpec = s
			r.SmallModel = s.SmallModel
		}
	}
	if c.SmallModel != "" {
		r.SmallModel = c.SmallModel
	}
	if r.SmallModel != "" && c.Usable(r.SmallSpec) {
		r.SmallProvider = provider.New(r.SmallSpec, c.Key(r.SmallSpec), c.BaseURL(r.SmallSpec))
	}
	return r
}
