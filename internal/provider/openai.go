package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// OpenAI speaks the OpenAI-compatible chat completions API, which local
// servers (Ollama, llama.cpp, vLLM, LM Studio) also expose. Used for running
// the small model locally.
type OpenAI struct {
	Key     string
	BaseURL string // e.g. http://localhost:11434/v1
	Client  *http.Client
	// MaxTokensKey is "max_tokens" by default; OpenAI's own API wants "max_completion_tokens".
	MaxTokensKey string
	// UseResponses switches transport from /chat/completions to OpenAI /v1/responses.
	UseResponses bool
}

type oaCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (o *OpenAI) Complete(ctx context.Context, r Request) (Response, error) {
	if o.UseResponses {
		return o.completeResponses(ctx, r)
	}
	var msgs []map[string]any
	if r.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": r.System})
	}
	for _, m := range r.Messages {
		var text strings.Builder
		var images []*ImageSource
		var calls []oaCall
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				text.WriteString(b.Text)
			case "image":
				if b.Source != nil && b.Source.Data != "" {
					images = append(images, b.Source)
				}
			case "tool_use":
				c := oaCall{ID: b.ID, Type: "function"}
				c.Function.Name, c.Function.Arguments = b.Name, string(b.Input)
				calls = append(calls, c)
			case "tool_result":
				// Tool messages must directly follow the assistant turn that called them.
				msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": b.ToolUseID, "content": b.Content})
			}
		}
		if text.Len() > 0 || len(images) > 0 || len(calls) > 0 {
			var content any = text.String()
			if len(images) > 0 {
				var parts []map[string]any
				if text.Len() > 0 {
					parts = append(parts, map[string]any{"type": "text", "text": text.String()})
				}
				for _, img := range images {
					parts = append(parts, map[string]any{
						"type": "image_url",
						"image_url": map[string]any{
							"url": "data:" + img.MediaType + ";base64," + img.Data,
						},
					})
				}
				content = parts
			}
			msg := map[string]any{"role": m.Role, "content": content}
			if len(calls) > 0 {
				msg["tool_calls"] = calls
			}
			msgs = append(msgs, msg)
		}
	}
	key := o.MaxTokensKey
	if key == "" {
		key = "max_tokens"
	}
	body := map[string]any{"model": r.Model, "messages": msgs, key: r.MaxTokens}
	switch r.Effort {
	case "low", "medium", "high":
		body["reasoning_effort"] = r.Effort
	case "max":
		body["reasoning_effort"] = "high"
	}
	if len(r.Tools) > 0 {
		var tools []map[string]any
		for _, t := range r.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": t.InputSchema,
			}})
		}
		body["tools"] = tools
	}
	if r.CacheKey != "" && o.MaxTokensKey == "max_completion_tokens" {
		body["prompt_cache_key"] = r.CacheKey
	}
	if r.OnText != nil {
		body["stream"] = true
		body["stream_options"] = map[string]any{"include_usage": true}
	}

	base := normalizeOpenAIBaseURL(o.BaseURL)
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}

	var res *http.Response
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		res, err = o.doChat(ctx, client, base, body)
		if err != nil {
			return Response{}, err
		}
		if res.StatusCode != 400 {
			break
		}
		data, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if !relaxOpenAI400(body, string(data)) {
			if isResponsesRequiredError(res.StatusCode, string(data)) {
				return o.completeResponses(ctx, r)
			}
			return Response{}, fmt.Errorf("openai-compatible %d: %.300s", res.StatusCode, data)
		}
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		data, _ := io.ReadAll(res.Body)
		if isResponsesRequiredError(res.StatusCode, string(data)) {
			return o.completeResponses(ctx, r)
		}
		return Response{}, fmt.Errorf("openai-compatible %d: %.300s", res.StatusCode, data)
	}
	ct := strings.ToLower(res.Header.Get("content-type"))
	br := bufio.NewReaderSize(res.Body, 64<<10)
	if r.OnText != nil && isSSEStream(ct, br) {
		return readOpenAISSE(br, r.OnText)
	}
	data, err := io.ReadAll(br)
	if err != nil {
		return Response{}, err
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content   string   `json:"content"`
				Reasoning string   `json:"reasoning_content"`
				ToolCalls []oaCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int `json:"prompt_tokens"`
			CompletionTokens    int `json:"completion_tokens"`
			PromptTokensDetails *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return Response{}, err
	}
	if len(out.Choices) == 0 {
		return Response{}, fmt.Errorf("openai-compatible: no choices in response")
	}
	ch := out.Choices[0]
	var resp Response
	if ch.Message.Reasoning != "" {
		resp.Content = append(resp.Content, Block{Type: "thinking", Thinking: ch.Message.Reasoning})
	}
	if ch.Message.Content != "" {
		if r.OnText != nil {
			r.OnText(ch.Message.Content)
		}
		resp.Content = append(resp.Content, Block{Type: "text", Text: ch.Message.Content})
	}
	for _, c := range ch.Message.ToolCalls {
		args := json.RawMessage(c.Function.Arguments)
		if !json.Valid(args) {
			args = json.RawMessage("{}")
		}
		resp.Content = append(resp.Content, Block{Type: "tool_use", ID: c.ID, Name: c.Function.Name, Input: args})
	}
	resp.StopReason = ch.FinishReason
	resp.Usage.InputTokens, resp.Usage.OutputTokens = out.Usage.PromptTokens, out.Usage.CompletionTokens
	if out.Usage.PromptTokensDetails != nil {
		resp.Usage.CacheReadInputTokens = out.Usage.PromptTokensDetails.CachedTokens
	}
	return resp, nil
}

func normalizeOpenAIBaseURL(raw string) string {
	base := strings.TrimSuffix(strings.TrimSpace(raw), "/")
	if base == "" {
		return "http://localhost:11434/v1"
	}
	if u, err := url.Parse(base); err == nil && (u.Path == "" || u.Path == "/") {
		return base + "/v1"
	}
	return base
}

func relaxOpenAI400(body map[string]any, errText string) bool {
	lower := strings.ToLower(errText)
	if _, has := body["stream_options"]; has && (strings.Contains(lower, "stream_options") || strings.Contains(lower, "include_usage")) {
		delete(body, "stream_options")
		return true
	}
	if maxTok, has := body["max_tokens"]; has && strings.Contains(lower, "max_tokens") && strings.Contains(lower, "max_completion_tokens") {
		delete(body, "max_tokens")
		body["max_completion_tokens"] = maxTok
		return true
	}
	if _, has := body["prompt_cache_key"]; has && strings.Contains(lower, "prompt_cache_key") {
		delete(body, "prompt_cache_key")
		return true
	}
	if _, has := body["reasoning_effort"]; has && strings.Contains(lower, "reasoning_effort") {
		delete(body, "reasoning_effort")
		return true
	}
	if streaming, _ := body["stream"].(bool); streaming && strings.Contains(lower, "stream") {
		delete(body, "stream")
		delete(body, "stream_options")
		return true
	}
	return false
}

func isSSEStream(contentType string, br *bufio.Reader) bool {
	if strings.Contains(contentType, "text/event-stream") {
		return true
	}
	if strings.Contains(contentType, "application/json") {
		return false
	}
	// Sniff first few bytes when proxies omit or alter SSE Content-Type headers.
	peek, _ := br.Peek(64)
	trimmed := strings.TrimSpace(string(peek))
	return strings.HasPrefix(trimmed, "data:") || strings.HasPrefix(trimmed, "event:") || strings.HasPrefix(trimmed, ":")
}

func (o *OpenAI) doChat(ctx context.Context, client *http.Client, base string, body map[string]any) (*http.Response, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	if streaming, _ := body["stream"].(bool); streaming {
		req.Header.Set("accept", "text/event-stream")
	}
	if o.Key != "" {
		req.Header.Set("authorization", "Bearer "+o.Key)
	}
	return client.Do(req)
}

func readOpenAISSE(r io.Reader, onText func(string)) (Response, error) {
	var resp Response
	var text, reasoning strings.Builder
	type callPart struct {
		id   string
		name string
		args strings.Builder
	}
	calls := map[int]*callPart{}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Error *struct {
				Message string `json:"message"`
				Type    string `json:"type"`
			} `json:"error"`
			Choices []struct {
				Delta struct {
					Content          json.RawMessage `json:"content"`
					ReasoningContent string          `json:"reasoning_content"`
					Reasoning        string          `json:"reasoning"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens        int `json:"prompt_tokens"`
				CompletionTokens    int `json:"completion_tokens"`
				PromptTokensDetails *struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		if chunk.Error != nil && chunk.Error.Message != "" {
			return Response{}, fmt.Errorf("openai stream error: %s", chunk.Error.Message)
		}
		if chunk.Usage != nil {
			resp.Usage.InputTokens = chunk.Usage.PromptTokens
			resp.Usage.OutputTokens = chunk.Usage.CompletionTokens
			if chunk.Usage.PromptTokensDetails != nil {
				resp.Usage.CacheReadInputTokens = chunk.Usage.PromptTokensDetails.CachedTokens
			}
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		ch := chunk.Choices[0]
		if ch.FinishReason != "" {
			resp.StopReason = ch.FinishReason
		}
		if rc := ch.Delta.ReasoningContent + ch.Delta.Reasoning; rc != "" {
			reasoning.WriteString(rc)
		}
		if dc := decodeDeltaContent(ch.Delta.Content); dc != "" {
			text.WriteString(dc)
			if onText != nil {
				onText(dc)
			}
		}
		for _, tc := range ch.Delta.ToolCalls {
			p := calls[tc.Index]
			if p == nil {
				p = &callPart{}
				calls[tc.Index] = p
			}
			if tc.ID != "" {
				p.id = tc.ID
			}
			if tc.Function.Name != "" {
				p.name += tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				p.args.WriteString(tc.Function.Arguments)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return Response{}, err
	}
	if reasoning.Len() > 0 {
		resp.Content = append(resp.Content, Block{Type: "thinking", Thinking: reasoning.String()})
	}
	if text.Len() > 0 {
		resp.Content = append(resp.Content, Block{Type: "text", Text: text.String()})
	}
	if len(calls) > 0 {
		idxs := make([]int, 0, len(calls))
		for i := range calls {
			idxs = append(idxs, i)
		}
		sort.Ints(idxs)
		for _, i := range idxs {
			p := calls[i]
			args := json.RawMessage(strings.TrimSpace(p.args.String()))
			if !json.Valid(args) {
				args = json.RawMessage("{}")
			}
			resp.Content = append(resp.Content, Block{Type: "tool_use", ID: p.id, Name: p.name, Input: args})
		}
	}
	return resp, nil
}

func decodeDeltaContent(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}
