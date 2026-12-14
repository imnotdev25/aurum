package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Spec describes a provider aurum knows how to reach. Kind "anthropic" uses
// the Messages API; everything else speaks the OpenAI-compatible API.
// Model is left empty where aurum shouldn't guess: the user picks one from
// the provider's live model list (/models).
type Spec struct {
	ID, Name, Kind, API, BaseURL, KeyEnv string
	Model, SmallModel                    string
	Local                                bool
	Context                              int
}

var Specs = []Spec{
	{ID: "anthropic", Name: "Anthropic", Kind: "anthropic", BaseURL: "https://api.anthropic.com", KeyEnv: "ANTHROPIC_API_KEY",
		Model: "claude-sonnet-5-5", SmallModel: "claude-haiku-5-5", Context: 200_000},
	{ID: "openai", Name: "OpenAI", Kind: "openai", BaseURL: "https://api.openai.com/v1", KeyEnv: "OPENAI_API_KEY", Context: 128_000},
	{ID: "openrouter", Name: "OpenRouter", Kind: "openai", BaseURL: "https://openrouter.ai/api/v1", KeyEnv: "OPENROUTER_API_KEY", Context: 128_000},
	{ID: "gemini", Name: "Google Gemini", Kind: "openai", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", KeyEnv: "GEMINI_API_KEY", Context: 1_000_000},
	{ID: "groq", Name: "Groq", Kind: "openai", BaseURL: "https://api.groq.com/openai/v1", KeyEnv: "GROQ_API_KEY", Context: 128_000},
	{ID: "deepseek", Name: "DeepSeek", Kind: "openai", BaseURL: "https://api.deepseek.com/v1", KeyEnv: "DEEPSEEK_API_KEY", Context: 128_000},
	{ID: "mistral", Name: "Mistral", Kind: "openai", BaseURL: "https://api.mistral.ai/v1", KeyEnv: "MISTRAL_API_KEY", Context: 128_000},
	{ID: "xai", Name: "xAI", Kind: "openai", BaseURL: "https://api.x.ai/v1", KeyEnv: "XAI_API_KEY", Context: 128_000},
	{ID: "together", Name: "Together AI", Kind: "openai", BaseURL: "https://api.together.xyz/v1", KeyEnv: "TOGETHER_API_KEY", Context: 128_000},
	{ID: "ollama", Name: "Ollama (local)", Kind: "openai", BaseURL: "http://127.0.0.1:11434/v1", Local: true, Context: 32_000},
	{ID: "lmstudio", Name: "LM Studio (local)", Kind: "openai", BaseURL: "http://127.0.0.1:1234/v1", Local: true, Context: 32_000},
}

func SpecByID(id string) (Spec, bool) {
	i := slices.IndexFunc(Specs, func(s Spec) bool { return s.ID == id })
	if i < 0 {
		return Spec{}, false
	}
	return Specs[i], true
}

// NormalizeKind maps user-facing provider types ("anthropic-compatible",
// "openai-compatible", etc.) to wire protocol kind ("anthropic" or "openai").
func NormalizeKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "anthropic", "anthropic-compatible":
		return "anthropic"
	default:
		return "openai"
	}
}

// ContextForModel estimates a model's context window from its ID when no
// explicit override is configured, falling back to providerDefault.
func ContextForModel(model string, providerDefault int) int {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "gemini-1.5"), strings.Contains(m, "gemini-2"), strings.Contains(m, "gemini-3"), strings.Contains(m, "gemini-4"):
		return 1_000_000
	case strings.Contains(m, "gpt-4.1"):
		return 1_000_000
	case strings.Contains(m, "gpt-5"):
		return 400_000
	case strings.Contains(m, "claude-"):
		return 200_000
	case strings.Contains(m, "o1"), strings.Contains(m, "o3"), strings.Contains(m, "o4"):
		return 200_000
	case strings.Contains(m, "gpt-4o"), strings.Contains(m, "deepseek"), strings.Contains(m, "mistral"), strings.Contains(m, "grok"):
		return 128_000
	}
	if providerDefault > 0 {
		return providerDefault
	}
	return 128_000
}

// New builds a client for the spec.
func New(s Spec, key, baseURL string) Provider {
	if baseURL == "" {
		baseURL = s.BaseURL
	}
	if NormalizeKind(s.Kind) == "anthropic" {
		return &Anthropic{Key: key, BaseURL: baseURL}
	}
	o := &OpenAI{
		Key:          key,
		BaseURL:      baseURL,
		UseResponses: strings.EqualFold(s.API, "responses"),
	}
	if s.ID == "openai" {
		o.MaxTokensKey = "max_completion_tokens"
	}
	return o
}

// ListModels asks the provider which models it serves.
func ListModels(ctx context.Context, s Spec, key, baseURL string, timeout time.Duration) ([]string, error) {
	if baseURL == "" {
		baseURL = s.BaseURL
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	trimmed := strings.TrimRight(baseURL, "/")
	u := trimmed + "/models"
	if NormalizeKind(s.Kind) == "anthropic" {
		if strings.HasSuffix(trimmed, "/v1") {
			u = trimmed + "/models?limit=100"
		} else {
			u = trimmed + "/v1/models?limit=100"
		}
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	if s.Kind == "anthropic" {
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if key != "" {
		req.Header.Set("authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("%s %d: %.200s", s.ID, res.StatusCode, data)
	}
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range out.Data {
		ids = append(ids, m.ID)
	}
	return ids, nil
}

// FetchModelContext queries the provider's model metadata endpoint (when available)
// to auto-detect context window length, falling back to ContextForModel.
func FetchModelContext(ctx context.Context, s Spec, key, baseURL, model string, timeout time.Duration) int {
	fallback := ContextForModel(model, s.Context)
	if model == "" || (baseURL == "" && s.BaseURL == "") {
		return fallback
	}
	if baseURL == "" {
		baseURL = s.BaseURL
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	trimmed := strings.TrimRight(baseURL, "/")
	if s.ID == "ollama" {
		showURL := strings.TrimSuffix(trimmed, "/v1") + "/api/show"
		if req, err := http.NewRequestWithContext(ctx, "POST", showURL, strings.NewReader(fmt.Sprintf(`{"name":%q}`, model))); err == nil {
			req.Header.Set("content-type", "application/json")
			if res, err := http.DefaultClient.Do(req); err == nil {
				defer res.Body.Close()
				if res.StatusCode == 200 {
					var info struct {
						ModelInfo map[string]any `json:"model_info"`
					}
					if data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20)); json.Unmarshal(data, &info) == nil {
						for k, v := range info.ModelInfo {
							if strings.HasSuffix(k, ".context_length") {
								if n, ok := v.(float64); ok && n > 0 {
									return int(n)
								}
							}
						}
					}
				}
			}
		}
	}

	u := trimmed + "/models"
	if NormalizeKind(s.Kind) == "anthropic" {
		if strings.HasSuffix(trimmed, "/v1") {
			u = trimmed + "/models?limit=100"
		} else {
			u = trimmed + "/v1/models?limit=100"
		}
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return fallback
	}
	if NormalizeKind(s.Kind) == "anthropic" {
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if key != "" {
		req.Header.Set("authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return fallback
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fallback
	}
	data, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	var out struct {
		Data []struct {
			ID               string `json:"id"`
			ContextLength    int    `json:"context_length"`
			ContextWindow    int    `json:"context_window"`
			MaxInputTokens   int    `json:"max_input_tokens"`
			InputTokenLimit  int    `json:"input_token_limit"`
			MaxContextLength int    `json:"max_context_length"`
		} `json:"data"`
	}
	if json.Unmarshal(data, &out) != nil {
		return fallback
	}
	for _, m := range out.Data {
		if m.ID == model {
			for _, v := range []int{m.ContextLength, m.ContextWindow, m.MaxInputTokens, m.InputTokenLimit, m.MaxContextLength} {
				if v > 0 {
					return v
				}
			}
		}
	}
	return fallback
}

// EstimateCost estimates USD spend from token counts (per 1M tokens).
// Local or unknown models return 0 if rates aren't matched.
func EstimateCost(model string, u Usage) float64 {
	m := strings.ToLower(model)
	var inPerM, outPerM float64
	switch {
	case strings.Contains(m, "opus"):
		inPerM, outPerM = 15.0, 75.0
	case strings.Contains(m, "haiku"):
		inPerM, outPerM = 0.80, 4.0
	case strings.Contains(m, "claude"):
		inPerM, outPerM = 3.0, 15.0
	case strings.Contains(m, "gpt-4o-mini"), strings.Contains(m, "gpt-4.1-mini"), strings.Contains(m, "o4-mini"):
		inPerM, outPerM = 0.15, 0.60
	case strings.Contains(m, "gpt-5"), strings.Contains(m, "gpt-4"):
		inPerM, outPerM = 2.50, 10.0
	case strings.Contains(m, "gemini-2.5-flash"), strings.Contains(m, "flash"):
		inPerM, outPerM = 0.15, 0.60
	case strings.Contains(m, "gemini"):
		inPerM, outPerM = 1.25, 5.0
	case strings.Contains(m, "deepseek"):
		inPerM, outPerM = 0.27, 1.10
	default:
		return 0
	}
	uncachedIn := max(0, u.In-u.CacheRead-u.CacheWrite)
	cost := (float64(uncachedIn)*inPerM +
		float64(u.CacheRead)*inPerM*0.10 +
		float64(u.CacheWrite)*inPerM*1.25 +
		float64(u.Out)*outPerM) / 1_000_000.0
	return cost
}
