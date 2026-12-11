package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenAITranslation(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("authorization") != "Bearer k" {
			t.Errorf("bad request %s %q", r.URL.Path, r.Header.Get("authorization"))
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		io.WriteString(w, `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c2","type":"function","function":{"name":"grep","arguments":"{\"pattern\":\"x\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`)
	}))
	defer srv.Close()

	o := &OpenAI{Key: "k", BaseURL: srv.URL + "/v1"}
	res, err := o.Complete(context.Background(), Request{
		Model: "m", System: "sys",
		Messages: []Message{
			{Role: "user", Content: []Block{{Type: "text", Text: "hi"}}},
			{Role: "assistant", Content: []Block{{Type: "tool_use", ID: "c1", Name: "read_file", Input: json.RawMessage(`{"path":"a"}`)}}},
			{Role: "user", Content: []Block{{Type: "tool_result", ToolUseID: "c1", Content: "data"}}},
		},
		Tools: []ToolSpec{{Name: "grep", Description: "d", InputSchema: map[string]any{"type": "object"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs := got["messages"].([]any)
	roles := []string{}
	for _, m := range msgs {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	if len(roles) != 4 || roles[0] != "system" || roles[2] != "assistant" || roles[3] != "tool" {
		t.Fatalf("roles: %v", roles)
	}
	if len(res.Content) != 1 || res.Content[0].Name != "grep" || string(res.Content[0].Input) != `{"pattern":"x"}` {
		t.Fatalf("response: %+v", res.Content)
	}
	if res.Usage.InputTokens != 7 || res.Usage.OutputTokens != 3 {
		t.Fatalf("usage: %+v", res.Usage)
	}
}

func TestListModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":"llama3"},{"id":"qwen"}]}`)
	}))
	defer srv.Close()
	ids, err := ListModels(context.Background(), Spec{ID: "ollama", Kind: "openai"}, "", srv.URL, 0)
	if err == nil && len(ids) == 0 {
		t.Fatal("no models")
	}
	ids, err = ListModels(context.Background(), Spec{ID: "ollama", Kind: "openai"}, "", srv.URL, 1e9)
	if err != nil || len(ids) != 2 || ids[0] != "llama3" {
		t.Fatalf("got %v %v", ids, err)
	}
}

func TestFetchModelContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":"qwen3-coder","context_length":262144}]}`)
	}))
	defer srv.Close()
	ctxLen := FetchModelContext(context.Background(), Spec{ID: "openrouter", Kind: "openai"}, "k", srv.URL, "qwen3-coder", 2e9)
	if ctxLen != 262144 {
		t.Fatalf("expected detected context 262144, got %d", ctxLen)
	}
}

func TestAnthropicAndOpenAISSEStreamingAndPromptCache(t *testing.T) {
	var anthGot map[string]any
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &anthGot)
		w.Header().Set("content-type", "text/event-stream")
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":90}}}\n\n")
		io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hel\"}}\n\n")
		io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"lo\"}}\n\n")
		io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
	}))
	defer anthSrv.Close()

	var streamed string
	a := &Anthropic{Key: "k", BaseURL: anthSrv.URL}
	res, err := a.Complete(context.Background(), Request{
		Model:     "claude-sonnet-5-5",
		MaxTokens: 1024,
		System:    string(make([]byte, 1200)), // triggers cache_control on system
		Messages:  []Message{{Role: "user", Content: []Block{{Type: "text", Text: "hi"}}}},
		Tools:     []ToolSpec{{Name: "read_file", InputSchema: map[string]any{"type": "object"}}},
		OnText:    func(d string) { streamed += d },
	})
	if err != nil || streamed != "hello" || res.Usage.InputTokens != 100 || res.Usage.CacheReadInputTokens != 90 {
		t.Fatalf("anthropic stream: streamed=%q res=%+v err=%v", streamed, res, err)
	}
	if _, ok := anthGot["system"].([]any); !ok {
		t.Fatalf("expected cached system block array, got %T", anthGot["system"])
	}

	oaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		if _, has := body["stream_options"]; has {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"unsupported field stream_options"}`)
			return
		}
		w.Header().Set("content-type", "text/event-stream")
		io.WriteString(w, `data: {"choices":[{"delta":{"reasoning_content":"think ","content":"hi "}}]}`+"\n\n")
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"world","tool_calls":[{"index":0,"id":"t1","function":{"name":"grep","arguments":"{\"pattern\":"}}]}}]}`+"\n\n")
		io.WriteString(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":8}}}`+"\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer oaSrv.Close()

	streamed = ""
	o := &OpenAI{Key: "k", BaseURL: oaSrv.URL + "/v1"}
	ores, err := o.Complete(context.Background(), Request{
		Model:  "gpt-4o",
		OnText: func(d string) { streamed += d },
	})
	if err != nil || streamed != "hi world" || len(ores.Content) != 3 || ores.Content[0].Type != "thinking" || ores.Content[2].Name != "grep" || ores.Usage.InputTokens != 12 || ores.Usage.CacheReadInputTokens != 8 {
		t.Fatalf("openai stream: streamed=%q ores=%+v err=%v", streamed, ores, err)
	}
}
