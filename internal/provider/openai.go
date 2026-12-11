package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
	var msgs []map[string]any
	if r.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": r.System})
	}
	for _, m := range r.Messages {
		var text strings.Builder
		var calls []oaCall
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				text.WriteString(b.Text)
			case "tool_use":
				c := oaCall{ID: b.ID, Type: "function"}
				c.Function.Name, c.Function.Arguments = b.Name, string(b.Input)
				calls = append(calls, c)
			case "tool_result":
				// Tool messages must directly follow the assistant turn that called them.
				msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": b.ToolUseID, "content": b.Content})
			}
		}
		if text.Len() > 0 || len(calls) > 0 {
			msg := map[string]any{"role": m.Role, "content": text.String()}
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

	base := strings.TrimSuffix(o.BaseURL, "/")
	if base == "" {
		base = "http://localhost:11434/v1"
	}
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	res, err := o.doChat(ctx, client, base, body)
	if err != nil {
		return Response{}, err
	}
	if res.StatusCode == 400 && r.OnText != nil {
		data, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if strings.Contains(string(data), "stream_options") {
			delete(body, "stream_options")
			res, err = o.doChat(ctx, client, base, body)
			if err != nil {
				return Response{}, err
			}
		} else {
			return Response{}, fmt.Errorf("openai-compatible %d: %.300s", res.StatusCode, data)
		}
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		data, _ := io.ReadAll(res.Body)
		return Response{}, fmt.Errorf("openai-compatible %d: %.300s", res.StatusCode, data)
	}
	if r.OnText != nil && strings.Contains(strings.ToLower(res.Header.Get("content-type")), "text/event-stream") {
		return readOpenAISSE(res.Body, r.OnText)
	}
	data, _ := io.ReadAll(res.Body)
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

func (o *OpenAI) doChat(ctx context.Context, client *http.Client, base string, body map[string]any) (*http.Response, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", base+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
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
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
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
		if ch.Delta.Content != "" {
			text.WriteString(ch.Delta.Content)
			if onText != nil {
				onText(ch.Delta.Content)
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
