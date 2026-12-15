package eval

import (
	"strings"
	"testing"
)

func TestCompareOutputParsers(t *testing.T) {
	aOut := parseAurumJSON([]byte(`{"session":"s1","model":"claude-sonnet-5-5","text":"OK","duration_ms":1250,"cost_usd":0.012,"tool_calls":3,"usage":{"input_tokens":4200,"output_tokens":95,"cache_read_input_tokens":1000}}`))
	if aOut.Err != "" || aOut.Text != "OK" || aOut.InputTokens != 4200 || aOut.CachedTokens != 1000 || aOut.ToolCalls != 3 {
		t.Fatalf("parseAurumJSON unexpected: %+v", aOut)
	}

	cOut := parseClaudeJSON([]byte("[claude-code:unrecognized_model] {\"model\":\"glm-5.3\"}\n" +
		`{"type":"result","result":"OK","is_error":false,"duration_ms":1676,"total_cost_usd":0.03795,"num_turns":2,"usage":{"input_tokens":7575,"cache_read_input_tokens":100,"output_tokens":3},"modelUsage":{"glm-5.3":{"inputTokens":7575}}}`))
	if cOut.Err != "" || cOut.Model != "glm-5.3" || cOut.ToolCalls != 1 || cOut.CostUSD != 0.03795 {
		t.Fatalf("parseClaudeJSON unexpected: %+v", cOut)
	}

	cdOut := parseCodexJSONL([]byte("{\"type\":\"item.completed\",\"item\":{\"type\":\"command_execution\",\"text\":\"\"}}\n" +
		"{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"TLS_CERT_PATH\"}}\n" +
		"{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":21439,\"cached_input_tokens\":500,\"output_tokens\":12}}"))
	if cdOut.Text != "TLS_CERT_PATH" || cdOut.ToolCalls != 1 || cdOut.InputTokens != 21439 || cdOut.CachedTokens != 500 {
		t.Fatalf("parseCodexJSONL unexpected: %+v", cdOut)
	}

	pOut := parsePiJSONL([]byte(`{"type":"message_end","message":{"role":"assistant","model":"gpt-4o-mini","durationMs":2033,"content":[{"type":"toolCall","text":""},{"type":"text","text":"OK"}],"usage":{"input":1035,"output":3,"cacheRead":0,"cost":{"total":0.00015705}}}}`))
	if pOut.Err != "" || pOut.Model != "gpt-4o-mini" || pOut.ToolCalls != 1 || pOut.InputTokens != 1035 || pOut.Text != "OK" {
		t.Fatalf("parsePiJSONL unexpected: %+v", pOut)
	}

	formatted := FormatComparison(ComparisonReport{
		Summaries: []HarnessSummary{{Harness: "aurum", Model: "sonnet", Passed: 3, Total: 3, InputTokens: 5000}},
	})
	if !strings.Contains(formatted, "aurum") || !strings.Contains(formatted, "3/3") {
		t.Fatalf("unexpected comparison formatting:\n%s", formatted)
	}
}
