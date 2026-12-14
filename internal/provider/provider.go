// Package provider talks to the LLM. Messages use Anthropic's content-block
// shape internally; other providers can translate at the edge.
package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type ImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Source    *ImageSource    `json:"source,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	// Extended thinking blocks must be sent back unmodified.
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

type Message struct {
	Role    string  `json:"role"`
	Content []Block `json:"content"`
}

type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

type Request struct {
	Model     string     `json:"model"`
	MaxTokens int        `json:"max_tokens"`
	System    string     `json:"system,omitempty"`
	Messages  []Message  `json:"messages"`
	Tools     []ToolSpec `json:"tools,omitempty"`
	// Effort is off|low|medium|high|max; each provider maps it to its own knob.
	Effort string `json:"-"`
	// CacheKey optionally hints prompt cache routing (e.g. session ID).
	CacheKey string `json:"-"`
	// OnText, when non-nil, enables SSE streaming and receives incremental text deltas.
	OnText func(delta string) `json:"-"`
}

// thinkingBudget maps effort to Anthropic extended-thinking budget tokens.
func thinkingBudget(effort string) int {
	switch effort {
	case "low":
		return 4096
	case "medium":
		return 12288
	case "high":
		return 24576
	case "max":
		return 48000
	}
	return 0
}

type Response struct {
	Content    []Block `json:"content"`
	StopReason string  `json:"stop_reason"`
	Usage      struct {
		InputTokens              int `json:"input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
		OutputTokens             int `json:"output_tokens"`
	} `json:"usage"`
}

type Provider interface {
	Complete(ctx context.Context, req Request) (Response, error)
}

// Usage accumulates token counts across calls.
type Usage struct {
	In, Out               int
	CacheRead, CacheWrite int
}

func (u *Usage) Add(r Response) {
	u.In += r.Usage.InputTokens
	u.Out += r.Usage.OutputTokens
	u.CacheRead += r.Usage.CacheReadInputTokens
	u.CacheWrite += r.Usage.CacheCreationInputTokens
}

type Anthropic struct {
	Key     string
	BaseURL string
	Client  *http.Client
}

type cacheCtrl struct {
	Type string `json:"type"`
}

func (a *Anthropic) Complete(ctx context.Context, r Request) (Response, error) {
	type thinking struct {
		Type         string `json:"type"`
		BudgetTokens int    `json:"budget_tokens"`
	}
	type wireBlock struct {
		Block
		CacheControl *cacheCtrl `json:"cache_control,omitempty"`
	}
	type wireMessage struct {
		Role    string      `json:"role"`
		Content []wireBlock `json:"content"`
	}
	type wireTool struct {
		ToolSpec
		CacheControl *cacheCtrl `json:"cache_control,omitempty"`
	}
	type sysBlock struct {
		Type         string     `json:"type"`
		Text         string     `json:"text"`
		CacheControl *cacheCtrl `json:"cache_control,omitempty"`
	}

	wire := map[string]any{
		"model":      r.Model,
		"max_tokens": r.MaxTokens,
	}
	if r.System != "" {
		if len(r.System) > 1000 {
			wire["system"] = []sysBlock{{Type: "text", Text: r.System, CacheControl: &cacheCtrl{Type: "ephemeral"}}}
		} else {
			wire["system"] = r.System
		}
	}
	msgs := make([]wireMessage, len(r.Messages))
	for i, m := range r.Messages {
		bs := make([]wireBlock, len(m.Content))
		for j, blk := range m.Content {
			bs[j] = wireBlock{Block: blk}
		}
		// Cache the conversation prefix right before the latest message.
		if i == len(r.Messages)-2 && len(bs) > 0 {
			bs[len(bs)-1].CacheControl = &cacheCtrl{Type: "ephemeral"}
		}
		msgs[i] = wireMessage{Role: m.Role, Content: bs}
	}
	wire["messages"] = msgs

	if len(r.Tools) > 0 {
		ts := make([]wireTool, len(r.Tools))
		for i, t := range r.Tools {
			ts[i] = wireTool{ToolSpec: t}
		}
		ts[len(ts)-1].CacheControl = &cacheCtrl{Type: "ephemeral"}
		wire["tools"] = ts
	}
	if b := thinkingBudget(r.Effort); b > 0 {
		wire["thinking"] = &thinking{Type: "enabled", BudgetTokens: b}
		wire["max_tokens"] = max(r.MaxTokens, min(b+8192, 64000))
	}
	if r.OnText != nil {
		wire["stream"] = true
	}

	body, _ := json.Marshal(wire)
	base := strings.TrimRight(a.BaseURL, "/")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	client := a.Client
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		req, _ := http.NewRequestWithContext(ctx, "POST", base+"/messages", bytes.NewReader(body))
		req.Header.Set("content-type", "application/json")
		req.Header.Set("x-api-key", a.Key)
		req.Header.Set("anthropic-version", "2023-06-01")
		res, err := client.Do(req)
		if err != nil {
			return Response{}, err
		}
		if res.StatusCode == 429 || res.StatusCode >= 500 {
			raw, _ := io.ReadAll(res.Body)
			res.Body.Close()
			lastErr = fmt.Errorf("anthropic %d: %.300s", res.StatusCode, raw)
			time.Sleep(time.Duration(1<<attempt) * time.Second)
			continue
		}
		if res.StatusCode != 200 {
			raw, _ := io.ReadAll(res.Body)
			res.Body.Close()
			return Response{}, fmt.Errorf("anthropic %d: %.300s", res.StatusCode, raw)
		}
		if r.OnText != nil && strings.Contains(strings.ToLower(res.Header.Get("content-type")), "text/event-stream") {
			out, err := readAnthropicSSE(res.Body, r.OnText)
			res.Body.Close()
			if err != nil {
				return Response{}, err
			}
			out.Usage.InputTokens += out.Usage.CacheCreationInputTokens + out.Usage.CacheReadInputTokens
			return out, nil
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		var out Response
		if err := json.Unmarshal(raw, &out); err != nil {
			return Response{}, err
		}
		if r.OnText != nil {
			for _, blk := range out.Content {
				if blk.Type == "text" && blk.Text != "" {
					r.OnText(blk.Text)
				}
			}
		}
		out.Usage.InputTokens += out.Usage.CacheCreationInputTokens + out.Usage.CacheReadInputTokens
		return out, nil
	}
	return Response{}, lastErr
}

func readAnthropicSSE(r io.Reader, onText func(string)) (Response, error) {
	var resp Response
	type part struct {
		blk      Block
		jsonArgs strings.Builder
	}
	parts := map[int]*part{}
	var order []int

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
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message *struct {
				Usage struct {
					InputTokens              int `json:"input_tokens"`
					CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
					CacheReadInputTokens     int `json:"cache_read_input_tokens"`
					OutputTokens             int `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
			ContentBlock *Block `json:"content_block"`
			Delta        *struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				Signature   string `json:"signature"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Usage *struct {
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				resp.Usage.InputTokens = ev.Message.Usage.InputTokens
				resp.Usage.CacheCreationInputTokens = ev.Message.Usage.CacheCreationInputTokens
				resp.Usage.CacheReadInputTokens = ev.Message.Usage.CacheReadInputTokens
				resp.Usage.OutputTokens = ev.Message.Usage.OutputTokens
			}
		case "content_block_start":
			if ev.ContentBlock != nil {
				p := &part{blk: *ev.ContentBlock}
				parts[ev.Index] = p
				order = append(order, ev.Index)
			}
		case "content_block_delta":
			p := parts[ev.Index]
			if p == nil || ev.Delta == nil {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				p.blk.Text += ev.Delta.Text
				if ev.Delta.Text != "" && onText != nil {
					onText(ev.Delta.Text)
				}
			case "thinking_delta":
				p.blk.Thinking += ev.Delta.Thinking
			case "signature_delta":
				p.blk.Signature += ev.Delta.Signature
			case "input_json_delta":
				p.jsonArgs.WriteString(ev.Delta.PartialJSON)
			}
		case "message_delta":
			if ev.Delta != nil && ev.Delta.StopReason != "" {
				resp.StopReason = ev.Delta.StopReason
			}
			if ev.Usage != nil && ev.Usage.OutputTokens > 0 {
				resp.Usage.OutputTokens = ev.Usage.OutputTokens
			}
		}
	}
	if err := sc.Err(); err != nil {
		return Response{}, err
	}
	for _, idx := range order {
		p := parts[idx]
		if p.blk.Type == "tool_use" {
			raw := strings.TrimSpace(p.jsonArgs.String())
			if raw == "" {
				raw = "{}"
			}
			p.blk.Input = json.RawMessage(raw)
		}
		resp.Content = append(resp.Content, p.blk)
	}
	return resp, nil
}

// MaskOld replaces tool results outside the most recent keep messages with a
// short stub once history exceeds budget characters (observation masking).
func MaskOld(history []Message, keep, budget int) {
	_ = MaskOldSaved(history, keep, budget)
}

// MaskOldSaved performs MaskOld and returns the number of characters elided.
func MaskOldSaved(history []Message, keep, budget int) int {
	size := 0
	for _, m := range history {
		for _, b := range m.Content {
			size += len(b.Text) + len(b.Content) + len(b.Input)
		}
	}
	if size <= budget {
		return 0
	}
	saved := 0
	for i := 0; i < len(history)-keep; i++ {
		for j, b := range history[i].Content {
			if b.Type == "tool_result" && len(b.Content) > 200 && !strings.HasPrefix(b.Content, "[elided") {
				stub := fmt.Sprintf("[elided %d chars of old tool output; re-run the tool if needed]", len(b.Content))
				saved += max(0, len(b.Content)-len(stub))
				history[i].Content[j].Content = stub
			}
		}
	}
	return saved
}
