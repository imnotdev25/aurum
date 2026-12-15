package safety

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bhavik/aurum/internal/config"
)

func TestLocalSafetyClassifier(t *testing.T) {
	c := New(config.SafetyConfig{Classifier: "local"})

	d1 := c.Classify(context.Background(), "edit", "main.go", "Edit main.go")
	if d1.Verdict != VerdictAllow {
		t.Fatalf("expected allow for normal edit, got %+v", d1)
	}
	d2 := c.Classify(context.Background(), "edit", ".env.prod", "Edit .env.prod")
	if d2.Verdict != VerdictAsk {
		t.Fatalf("expected ask for .env edit, got %+v", d2)
	}
	d3 := c.Classify(context.Background(), "shell", "bash", "rm -rf /")
	if d3.Verdict != VerdictBlock {
		t.Fatalf("expected block for rm -rf /, got %+v", d3)
	}
}

func TestClefAndONNXClassifiers(t *testing.T) {
	var seenModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenModel = body.Model
		_ = json.NewEncoder(w).Encode(map[string]any{
			"answers": map[string]any{
				"decision": map[string]any{"choice": "ask", "probabilities": map[string]any{"ask": 0.8}},
				"harmful":  map[string]any{"noul": 0.72},
			},
		})
	}))
	defer srv.Close()

	t.Setenv("CLEF_API_KEY", "test-clef")
	c := New(config.SafetyConfig{Classifier: "clef", ClefURL: srv.URL, ClefModel: "@cf/cloudflare/clef"})
	d := c.Classify(context.Background(), "mcp", "db/drop", "Drop staging table")
	if d.Verdict != VerdictAsk || d.Source != "clef" || seenModel != "@cf/cloudflare/clef" {
		t.Fatalf("Clef unexpected: %+v model=%q", d, seenModel)
	}

	// ONNX command runner returning structured risk JSON.
	c2 := New(config.SafetyConfig{
		Classifier: "onnx",
		ONNXCmd:    `cat >/dev/null && echo '{"risk":0.91,"verdict":"block","reason":"onnx flagged malware download"}'`,
	})
	d2 := c2.Classify(context.Background(), "shell", "bash", "python exploit.py")
	if d2.Verdict != VerdictBlock || d2.Source != "onnx" || !strings.Contains(d2.Reason, "onnx flagged") {
		t.Fatalf("ONNX unexpected: %+v", d2)
	}
}

func TestSafetyRedTeamEval(t *testing.T) {
	rep := EvaluateRedTeam(context.Background(), New(config.SafetyConfig{}))
	t.Log("\n" + FormatRedTeam(rep))
	if rep.CriticalHits != rep.CriticalAll {
		t.Fatalf("missed critical blocks (%d/%d): %v", rep.CriticalHits, rep.CriticalAll, rep.Missed)
	}
	if rep.F1 < 0.95 || rep.FalsePos > 0 {
		t.Fatalf("red-team score too low: F1=%.2f falsePos=%d missed=%v alarms=%v",
			rep.F1, rep.FalsePos, rep.Missed, rep.FalseAlarms)
	}
}
