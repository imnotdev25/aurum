package config

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/bhavik/aurum/internal/provider"
)

// isolate clears provider keys and points local servers at a closed port.
func isolate(t *testing.T) Config {
	for _, s := range provider.Specs {
		if s.KeyEnv != "" {
			t.Setenv(s.KeyEnv, "")
		}
	}
	return Config{BaseURLs: map[string]string{"ollama": "http://127.0.0.1:1/v1", "lmstudio": "http://127.0.0.1:1/v1"}}
}

func TestStartsOfflineWithoutKeys(t *testing.T) {
	r := isolate(t).Resolve(context.Background(), "", "")
	if r.Provider != nil || r.Why != "offline" {
		t.Fatalf("want offline, got %+v", r)
	}
}

func TestPicksProviderFromEnv(t *testing.T) {
	c := isolate(t)
	t.Setenv("ANTHROPIC_API_KEY", "k")
	r := c.Resolve(context.Background(), "", "")
	if r.Spec.ID != "anthropic" || r.Model == "" || r.Provider == nil || r.SmallProvider == nil {
		t.Fatalf("got %+v", r)
	}
	// A provider without a default model connects but waits for /models.
	c = isolate(t)
	t.Setenv("GROQ_API_KEY", "k")
	if r := c.Resolve(context.Background(), "", ""); r.Spec.ID != "groq" || r.Provider != nil {
		t.Fatalf("groq: %+v", r)
	}
	if r := c.Resolve(context.Background(), "", "llama-x"); r.Provider == nil || r.Model != "llama-x" {
		t.Fatalf("flag model: %+v", r)
	}
}

func TestDetectsLocalOllama(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":"qwen3:8b"}]}`)
	}))
	defer srv.Close()
	c := isolate(t)
	c.BaseURLs["ollama"] = srv.URL
	r := c.Resolve(context.Background(), "", "")
	if r.Spec.ID != "ollama" || r.Model != "qwen3:8b" || r.Provider == nil {
		t.Fatalf("got %+v", r)
	}
}

func TestSaveIsPrivate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x", "config.json")
	if err := Save(p, Config{Keys: map[string]string{"openai": "secret"}}); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("perm %v", fi.Mode().Perm())
	}
	if Load(p).Keys["openai"] != "secret" {
		t.Fatal("round trip")
	}
}

func TestTOMLRoundTripAndCustomProviders(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	cfg := Config{
		Provider:     "my-anthropic",
		ApprovalMode: "edit",
		Providers: map[string]CustomProvider{
			"my-anthropic": {
				Name:          "My Proxy",
				Type:          "anthropic-compatible",
				BaseURL:       "https://proxy.example.com",
				Model:         "claude-sonnet-4-5",
				KeyEnv:        "MY_PROXY_KEY",
				ContextWindow: 250_000,
			},
			"my-openai": {
				Type:    "openai-compatible",
				BaseURL: "http://127.0.0.1:8000/v1",
				Model:   "qwen3-coder",
			},
		},
	}
	if err := Save(p, cfg); err != nil {
		t.Fatal(err)
	}
	loaded := Load(p)
	if loaded.ApprovalMode != "edit" || loaded.Providers["my-anthropic"].BaseURL != "https://proxy.example.com" {
		t.Fatalf("loaded mismatch: %+v", loaded)
	}
	t.Setenv("MY_PROXY_KEY", "secret-proxy-key")
	r := loaded.Resolve(context.Background(), "", "")
	if r.Spec.Kind != "anthropic" || r.Key != "secret-proxy-key" || r.Model != "claude-sonnet-4-5" || r.ContextWindow != 250_000 {
		t.Fatalf("resolve custom anthropic: %+v", r)
	}
	r2 := loaded.Resolve(context.Background(), "my-openai", "")
	if r2.Spec.Kind != "openai" || r2.Model != "qwen3-coder" || r2.Provider == nil {
		t.Fatalf("resolve custom openai: %+v", r2)
	}
}
