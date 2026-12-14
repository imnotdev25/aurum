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

func isResponsesRequiredError(status int, body string) bool {
	if status != 400 && status != 404 {
		return false
	}
	low := strings.ToLower(body)
	return strings.Contains(low, "v1/responses") || strings.Contains(low, "responses api")
}

func (o *OpenAI) completeResponses(ctx context.Context, r Request) (Response, error) {
	body := buildResponsesBody(r, o.MaxTokensKey)
	base := normalizeOpenAIBaseURL(o.BaseURL)
	client := o.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}

	var res *http.Response
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		res, err = o.doEndpoint(ctx, client, base+"/responses", body)
		if err != nil {
			return Response{}, err
		}
		if res.StatusCode != 400 {
			break
		}
		data, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if !relaxResponses400(body, string(data)) {
			return Response{}, fmt.Errorf("openai responses %d: %.300s", res.StatusCode, data)
		}
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		data, _ := io.ReadAll(res.Body)
		return Response{}, fmt.Errorf("openai responses %d: %.300s", res.StatusCode, data)
	}

	ct := strings.ToLower(res.Header.Get("content-type"))
	br := bufio.NewReaderSize(res.Body, 64<<10)
	if r.OnText != nil && isSSEStream(ct, br) {
		return readResponsesSSE(br, r.OnText)
	}
	data, err := io.ReadAll(br)
	if err != nil {
		return Response{}, err
	}
	return parseResponsesJSON(data, r.OnText)
}

func buildResponsesBody(r Request, maxTokensKey string) map[string]any {
	var input []map[string]any
	for _, m := range r.Messages {
		var parts []map[string]any
		textType := "input_text"
		if m.Role == "assistant" {
			textType = "output_text"
		}
		flushParts := func() {
			if len(parts) > 0 {
				input = append(input, map[string]any{
					"type":    "message",
					"role":    m.Role,
					"content": parts,
				})
				parts = nil
			}
		}
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				if b.Text != "" {
					parts = append(parts, map[string]any{"type": textType, "text": b.Text})
				}
			case "image":
				if b.Source != nil && b.Source.Data != "" {
					parts = append(parts, map[string]any{
						"type":      "input_image",
						"image_url": "data:" + b.Source.MediaType + ";base64," + b.Source.Data,
					})
				}
			case "tool_use":
				flushParts()
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   b.ID,
					"name":      b.Name,
					"arguments": string(b.Input),
				})
			case "tool_result":
				flushParts()
				input = append(input, map[string]any{
					"type":    "function_call_output",
					"call_id": b.ToolUseID,
					"output":  b.Content,
				})
			}
		}
		flushParts()
	}

	body := map[string]any{
		"model":             r.Model,
		"input":             input,
		"max_output_tokens": r.MaxTokens,
	}
	if r.System != "" {
		body["instructions"] = r.System
	}
	switch r.Effort {
	case "low", "medium", "high":
		body["reasoning"] = map[string]any{"effort": r.Effort}
	case "max":
		body["reasoning"] = map[string]any{"effort": "high"}
	}
	if len(r.Tools) > 0 {
		var tools []map[string]any
		for _, t := range r.Tools {
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        t.Name,
				"description": t.Description,
				"parameters":  t.InputSchema,
			})
		}
		body["tools"] = tools
	}
	if r.CacheKey != "" && maxTokensKey == "max_completion_tokens" {
		body["prompt_cache_key"] = r.CacheKey
	}
	if r.OnText != nil {
		body["stream"] = true
	}
	return body
}

func (o *OpenAI) doEndpoint(ctx context.Context, client *http.Client, endpoint string, body map[string]any) (*http.Response, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(raw))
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

func relaxResponses400(body map[string]any, errText string) bool {
	lower := strings.ToLower(errText)
	if _, has := body["prompt_cache_key"]; has && strings.Contains(lower, "prompt_cache_key") {
		delete(body, "prompt_cache_key")
		return true
	}
	if _, has := body["reasoning"]; has && strings.Contains(lower, "reasoning") {
		delete(body, "reasoning")
		return true
	}
	if streaming, _ := body["stream"].(bool); streaming && strings.Contains(lower, "stream") {
		delete(body, "stream")
		return true
	}
	return false
}

type responsesEnvelope struct {
	Status string `json:"status"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
	Output []struct {
		Type    string `json:"type"`
		CallID  string `json:"call_id"`
		ID      string `json:"id"`
		Name    string `json:"name"`
		Args    string `json:"arguments"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Summary []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"summary"`
	} `json:"output"`
	Usage *struct {
		InputTokens        int `json:"input_tokens"`
		OutputTokens       int `json:"output_tokens"`
		InputTokensDetails *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	} `json:"usage"`
}

func parseResponsesJSON(data []byte, onText func(string)) (Response, error) {
	var out responsesEnvelope
	if err := json.Unmarshal(data, &out); err != nil {
		return Response{}, err
	}
	if out.Error != nil && out.Error.Message != "" {
		return Response{}, fmt.Errorf("openai responses: %s", out.Error.Message)
	}
	var resp Response
	hasToolCall := false
	for _, item := range out.Output {
		switch item.Type {
		case "reasoning":
			var sb strings.Builder
			for _, s := range item.Summary {
				sb.WriteString(s.Text)
			}
			if sb.Len() > 0 {
				resp.Content = append(resp.Content, Block{Type: "thinking", Thinking: sb.String()})
			}
		case "message":
			var sb strings.Builder
			for _, c := range item.Content {
				if c.Text != "" {
					sb.WriteString(c.Text)
				}
			}
			if txt := sb.String(); txt != "" {
				if onText != nil {
					onText(txt)
				}
				resp.Content = append(resp.Content, Block{Type: "text", Text: txt})
			}
		case "function_call":
			hasToolCall = true
			id := item.CallID
			if id == "" {
				id = item.ID
			}
			args := json.RawMessage(strings.TrimSpace(item.Args))
			if !json.Valid(args) {
				args = json.RawMessage("{}")
			}
			resp.Content = append(resp.Content, Block{Type: "tool_use", ID: id, Name: item.Name, Input: args})
		}
	}
	applyResponsesMeta(&resp, out.Status, hasToolCall, out.Usage)
	return resp, nil
}

func applyResponsesMeta(resp *Response, status string, hasToolCall bool, u *struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}) {
	switch {
	case hasToolCall:
		resp.StopReason = "tool_calls"
	case status == "incomplete":
		resp.StopReason = "max_tokens"
	default:
		resp.StopReason = "stop"
	}
	if u != nil {
		resp.Usage.InputTokens = u.InputTokens
		resp.Usage.OutputTokens = u.OutputTokens
		if u.InputTokensDetails != nil {
			resp.Usage.CacheReadInputTokens = u.InputTokensDetails.CachedTokens
		}
	}
}

func readResponsesSSE(r io.Reader, onText func(string)) (Response, error) {
	var resp Response
	var text, reasoning strings.Builder
	type callPart struct {
		id   string
		name string
		args strings.Builder
		done bool
	}
	calls := map[int]*callPart{}
	var finalStatus string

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
		var ev struct {
			Type        string             `json:"type"`
			OutputIndex int                `json:"output_index"`
			Delta       string             `json:"delta"`
			Arguments   string             `json:"arguments"`
			Response    *responsesEnvelope `json:"response"`
			Error       *struct {
				Message string `json:"message"`
			} `json:"error"`
			Item *struct {
				Type   string `json:"type"`
				CallID string `json:"call_id"`
				ID     string `json:"id"`
				Name   string `json:"name"`
			} `json:"item"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "error":
			if ev.Error != nil && ev.Error.Message != "" {
				return Response{}, fmt.Errorf("openai responses stream error: %s", ev.Error.Message)
			}
		case "response.failed":
			if ev.Response != nil && ev.Response.Error != nil && ev.Response.Error.Message != "" {
				return Response{}, fmt.Errorf("openai responses failed: %s", ev.Response.Error.Message)
			}
			return Response{}, fmt.Errorf("openai responses failed")
		case "response.output_text.delta":
			if ev.Delta != "" {
				text.WriteString(ev.Delta)
				if onText != nil {
					onText(ev.Delta)
				}
			}
		case "response.reasoning_summary_text.delta":
			if ev.Delta != "" {
				reasoning.WriteString(ev.Delta)
			}
		case "response.output_item.added":
			if ev.Item != nil && ev.Item.Type == "function_call" {
				id := ev.Item.CallID
				if id == "" {
					id = ev.Item.ID
				}
				calls[ev.OutputIndex] = &callPart{id: id, name: ev.Item.Name}
			}
		case "response.function_call_arguments.delta":
			if p := calls[ev.OutputIndex]; p != nil && !p.done {
				p.args.WriteString(ev.Delta)
			}
		case "response.function_call_arguments.done":
			if p := calls[ev.OutputIndex]; p != nil && ev.Arguments != "" {
				p.args.Reset()
				p.args.WriteString(ev.Arguments)
				p.done = true
			}
		case "response.completed":
			if ev.Response != nil {
				finalStatus = ev.Response.Status
				if ev.Response.Usage != nil {
					resp.Usage.InputTokens = ev.Response.Usage.InputTokens
					resp.Usage.OutputTokens = ev.Response.Usage.OutputTokens
					if ev.Response.Usage.InputTokensDetails != nil {
						resp.Usage.CacheReadInputTokens = ev.Response.Usage.InputTokensDetails.CachedTokens
					}
				}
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
	applyResponsesMeta(&resp, finalStatus, len(calls) > 0, nil)
	return resp, nil
}
