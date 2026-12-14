package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestOpenAIStreamingSniffingFallbacksAndErrors(t *testing.T) {
	// 1. Sniffs SSE even when proxy omits Content-Type: text/event-stream, verifies Accept header & BaseURL /v1 normalization,
	//    and retries HTTP 400 rejecting prompt_cache_key + reasoning_effort + max_tokens.
	attempts := 0
	var gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("expected normalized /v1/chat/completions, got %s", r.URL.Path)
		}
		gotAccept = r.Header.Get("accept")
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		attempts++
		if _, has := body["prompt_cache_key"]; has {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"unknown parameter: prompt_cache_key"}`)
			return
		}
		if _, has := body["reasoning_effort"]; has {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"reasoning_effort is not supported"}`)
			return
		}
		if _, has := body["max_tokens"]; has {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"Unsupported parameter: 'max_tokens'. Use 'max_completion_tokens'."}`)
			return
		}
		// Non-standard Content-Type header, still SSE payload:
		w.Header().Set("content-type", "text/plain")
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"hello "}}]}`+"\n\n")
		io.WriteString(w, `data: {"choices":[{"delta":{"content":[{"type":"text","text":"stream"}]}}]}`+"\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	var streamed string
	o := &OpenAI{Key: "k", BaseURL: srv.URL} // no /v1 suffix
	res, err := o.Complete(context.Background(), Request{
		Model:     "gpt-4o",
		MaxTokens: 100,
		Effort:    "high",
		OnText:    func(d string) { streamed += d },
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if streamed != "hello stream" || gotAccept != "text/event-stream" || attempts != 3 || len(res.Content) != 1 || res.Content[0].Text != "hello stream" {
		t.Fatalf("unexpected result: streamed=%q accept=%q attempts=%d res=%+v", streamed, gotAccept, attempts, res)
	}

	// 2. Falls back to non-streaming when org rejects stream=true with 400.
	nonStreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		if s, _ := body["stream"].(bool); s {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"Your organization must be verified to stream this model."}}`)
			return
		}
		w.Header().Set("content-type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"fallback ok"},"finish_reason":"stop"}]}`)
	}))
	defer nonStreamSrv.Close()

	streamed = ""
	o2 := &OpenAI{Key: "k", BaseURL: nonStreamSrv.URL + "/v1", MaxTokensKey: "max_completion_tokens"}
	res2, err := o2.Complete(context.Background(), Request{
		Model:    "gpt-5",
		CacheKey: "sess1",
		OnText:   func(d string) { streamed += d },
	})
	if err != nil || streamed != "fallback ok" || len(res2.Content) != 1 || res2.Content[0].Text != "fallback ok" {
		t.Fatalf("stream fallback failed: streamed=%q res=%+v err=%v", streamed, res2, err)
	}

	// 3. Mid-stream SSE error object returns an error instead of silent empty response.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		io.WriteString(w, `data: {"error":{"message":"rate limit exceeded"}}`+"\n\n")
	}))
	defer errSrv.Close()
	o3 := &OpenAI{Key: "k", BaseURL: errSrv.URL + "/v1"}
	if _, err := o3.Complete(context.Background(), Request{Model: "gpt-4o", OnText: func(string) {}}); err == nil || !strings.Contains(err.Error(), "rate limit exceeded") {
		t.Fatalf("expected mid-stream SSE error, got %v", err)
	}
}

func TestOpenAIResponsesAndVisionBlocks(t *testing.T) {
	// 1. Responses API streaming + tool calls + vision input_image + auto-fallback from 404 /chat/completions.
	var sawResponsesReq map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"message":"This model is only supported in v1/responses."}}`)
			return
		}
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var reqBody map[string]any
		_ = json.Unmarshal(raw, &reqBody)
		sawResponsesReq = reqBody

		if stream, _ := reqBody["stream"].(bool); stream {
			w.Header().Set("content-type", "text/event-stream")
			io.WriteString(w, `data: {"type":"response.reasoning_summary_text.delta","delta":"thinking step"}`+"\n\n")
			io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"saw "}`+"\n\n")
			io.WriteString(w, `data: {"type":"response.output_text.delta","delta":"image"}`+"\n\n")
			io.WriteString(w, `data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"call_1","name":"read_file"}}`+"\n\n")
			io.WriteString(w, `data: {"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"path\":\"a.go\"}"}`+"\n\n")
			io.WriteString(w, `data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":120,"output_tokens":30,"input_tokens_details":{"cached_tokens":40}}}}`+"\n\n")
			return
		}
		w.Header().Set("content-type", "application/json")
		io.WriteString(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"json ok"}]}],"usage":{"input_tokens":10,"output_tokens":5}}`)
	}))
	defer srv.Close()

	var streamed string
	o := &OpenAI{Key: "k", BaseURL: srv.URL + "/v1", MaxTokensKey: "max_completion_tokens"}
	res, err := o.Complete(context.Background(), Request{
		Model:     "gpt-5-codex",
		MaxTokens: 1024,
		System:    "be concise",
		Effort:    "medium",
		OnText:    func(d string) { streamed += d },
		Messages: []Message{{
			Role: "user",
			Content: []Block{
				{Type: "text", Text: "describe"},
				{Type: "image", Source: &ImageSource{Type: "base64", MediaType: "image/png", Data: "iVBORw0KGgo="}},
			},
		}},
	})
	if err != nil {
		t.Fatalf("responses fallback failed: %v", err)
	}
	if streamed != "saw image" || res.StopReason != "tool_calls" || res.Usage.InputTokens != 120 || res.Usage.CacheReadInputTokens != 40 {
		t.Fatalf("unexpected responses stream result: streamed=%q res=%+v", streamed, res)
	}
	// Verify input_image was encoded cleanly in /v1/responses input.
	rawReq, _ := json.Marshal(sawResponsesReq)
	if !strings.Contains(string(rawReq), `"input_image"`) || !strings.Contains(string(rawReq), `data:image/png;base64,iVBORw0KGgo=`) {
		t.Fatalf("expected input_image in /v1/responses payload: %s", rawReq)
	}

	// Non-streaming direct UseResponses=true
	oDirect := &OpenAI{Key: "k", BaseURL: srv.URL + "/v1", UseResponses: true}
	resJSON, err := oDirect.Complete(context.Background(), Request{
		Model:     "gpt-5",
		MaxTokens: 256,
		Messages:  []Message{{Role: "user", Content: []Block{{Type: "text", Text: "hi"}}}},
	})
	if err != nil || len(resJSON.Content) != 1 || resJSON.Content[0].Text != "json ok" {
		t.Fatalf("direct responses JSON failed: res=%+v err=%v", resJSON, err)
	}

	// 2. Chat Completions multimodal image_url encoding.
	var chatPayload string
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		chatPayload = string(b)
		w.Header().Set("content-type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"vision ok"},"finish_reason":"stop"}]}`)
	}))
	defer chatSrv.Close()
	oChat := &OpenAI{Key: "k", BaseURL: chatSrv.URL + "/v1"}
	if _, err := oChat.Complete(context.Background(), Request{
		Model: "gpt-4o",
		Messages: []Message{{
			Role: "user",
			Content: []Block{
				{Type: "text", Text: "check screenshot"},
				{Type: "image", Source: &ImageSource{Type: "base64", MediaType: "image/jpeg", Data: "/9j/4AAQ"}},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(chatPayload, `"image_url"`) || !strings.Contains(chatPayload, `data:image/jpeg;base64,/9j/4AAQ`) {
		t.Fatalf("expected image_url part in chat completions payload: %s", chatPayload)
	}
}
