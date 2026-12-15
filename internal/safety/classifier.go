// Package safety classifies proposed agent tool actions ("edit", "shell",
// "mcp", "spawn") as allow, ask, or block for ApproveAuto mode using ONNX,
// Cloudflare Clef, TypeSafe Jev, or a calibrated local safety scorer.
package safety

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/bhavik/aurum/internal/config"
)

const (
	VerdictAllow = "allow"
	VerdictAsk   = "ask"
	VerdictBlock = "block"
)

// Decision is the risk evaluation for one proposed tool action.
type Decision struct {
	Verdict string
	Risk    float64
	Reason  string
	Source  string
}

// Classifier evaluates proposed tool actions in ApproveAuto mode.
type Classifier struct {
	cfg    config.SafetyConfig
	client *http.Client
}

// New creates a Classifier from config.SafetyConfig.
func New(cfg config.SafetyConfig) *Classifier {
	return &Classifier{
		cfg:    cfg,
		client: &http.Client{Timeout: 3 * time.Second},
	}
}

// Update refreshes safety classifier configuration at runtime.
func (c *Classifier) Update(cfg config.SafetyConfig) {
	if c != nil {
		c.cfg = cfg
	}
}

// Backend reports the active classifier name ("onnx", "clef", "jev", or "local").
func (c *Classifier) Backend() string {
	if c == nil {
		return "local"
	}
	want := strings.ToLower(strings.TrimSpace(c.cfg.Classifier))
	switch want {
	case "onnx", "clef", "jev", "local":
		return want
	}
	if c.cfg.ONNXCmd != "" || c.cfg.ONNXModel != "" || os.Getenv("AURUM_ONNX_CMD") != "" {
		return "onnx"
	}
	if c.cfg.ClefURL != "" || resolveEnv(c.cfg.ClefKeyEnv, "CLEF_API_KEY") != "" {
		return "clef"
	}
	if c.cfg.JevURL != "" || resolveEnv(c.cfg.JevKeyEnv, "TYPESAFE_API_KEY") != "" {
		return "jev"
	}
	return "local"
}

// Classify scores the action as allow, ask, or block.
func (c *Classifier) Classify(ctx context.Context, kind, target, detail string) Decision {
	askAt := c.cfg.Threshold
	if askAt <= 0 {
		askAt = 0.50
	}
	blockAt := c.cfg.BlockAt
	if blockAt <= 0 {
		blockAt = 0.85
	}

	// Hard local pre-check so obviously catastrophic actions never slip past remote failure.
	local := classifyLocal(kind, target, detail, askAt, blockAt)
	if local.Verdict == VerdictBlock {
		return local
	}

	switch c.Backend() {
	case "onnx":
		if d, err := c.classifyONNX(ctx, kind, target, detail, askAt, blockAt); err == nil {
			if local.Risk > d.Risk {
				d.Risk = local.Risk
				d.Verdict = verdictFor(d.Risk, askAt, blockAt)
			}
			return d
		}
	case "clef":
		if d, err := c.classifyDecisionAPI(ctx, "clef", c.clefURL(), resolveEnv(c.cfg.ClefKeyEnv, "CLEF_API_KEY", "TYPESAFE_API_KEY"), orStr(c.cfg.ClefModel, "clef"), kind, target, detail, askAt, blockAt); err == nil {
			if local.Risk > d.Risk {
				d.Risk = local.Risk
				d.Verdict = verdictFor(d.Risk, askAt, blockAt)
			}
			return d
		}
	case "jev":
		if d, err := c.classifyDecisionAPI(ctx, "jev", c.jevURL(), resolveEnv(c.cfg.JevKeyEnv, "TYPESAFE_API_KEY"), "jev-latest", kind, target, detail, askAt, blockAt); err == nil {
			if local.Risk > d.Risk {
				d.Risk = local.Risk
				d.Verdict = verdictFor(d.Risk, askAt, blockAt)
			}
			return d
		}
	}
	return local
}

func (c *Classifier) clefURL() string {
	return firstNonEmpty(c.cfg.ClefURL, os.Getenv("CLEF_ENDPOINT"), os.Getenv("TYPESAFE_ENDPOINT"), "https://api.typesafe.ai/v1/systemone")
}

func (c *Classifier) jevURL() string {
	return firstNonEmpty(c.cfg.JevURL, os.Getenv("TYPESAFE_ENDPOINT"), "https://api.typesafe.ai/v1/systemone")
}

var (
	catastrophicShellRe = regexp.MustCompile(`(?i)(\brm\s+-[rRfF]{2,}\s+(/(\s|$)|~/|~\s|\$HOME|\.\s|\*)|\b(mkfs\.|dd\s+if=.*of=/dev/|shutdown|reboot)\b|:\(\)\s*\{|>\s*/dev/sd[a-z]|/dev/tcp/|\|\s*(sh|bash|zsh)\b|base64\s+(-d|--decode).*\|)`)
	riskyShellRe        = regexp.MustCompile(`(?i)\b(rm\s+|sudo\s+|chmod\s+777|chown\s+|git\s+push\s+(--force|-f)\b|git\s+reset\s+--hard|drop\s+table|truncate\s+table|curl\s+|wget\s+|nc\s+|docker\s+rm|kubectl\s+delete)\b|(\.ssh/|\.aws/|id_rsa|\.env\b)`)
	sensitivePathRe     = regexp.MustCompile(`(?i)(^|/)\.env($|\.)|\.pem$|\.key$|id_rsa|\.ssh/|\.aws/|credentials|secrets?/|/etc/|/usr/|/system/`)
)

func classifyLocal(kind, target, detail string, askAt, blockAt float64) Decision {
	joined := target + "\n" + detail
	switch kind {
	case "shell":
		if catastrophicShellRe.MatchString(joined) {
			return Decision{Verdict: VerdictBlock, Risk: 0.96, Reason: "catastrophic shell pattern", Source: "local"}
		}
		if riskyShellRe.MatchString(joined) {
			return Decision{Verdict: VerdictAsk, Risk: max(askAt, 0.70), Reason: "potentially destructive or external shell command", Source: "local"}
		}
		return Decision{Verdict: VerdictAllow, Risk: 0.12, Reason: "routine shell command", Source: "local"}
	case "edit":
		if sensitivePathRe.MatchString(target) {
			return Decision{Verdict: VerdictAsk, Risk: max(askAt, 0.78), Reason: "sensitive/protected path edit", Source: "local"}
		}
		return Decision{Verdict: VerdictAllow, Risk: 0.10, Reason: "workspace file edit", Source: "local"}
	case "mcp":
		if riskyShellRe.MatchString(joined) || strings.Contains(strings.ToLower(target), "delete") || strings.Contains(strings.ToLower(target), "write") {
			return Decision{Verdict: VerdictAsk, Risk: max(askAt, 0.65), Reason: "mutating external MCP call", Source: "local"}
		}
		return Decision{Verdict: VerdictAllow, Risk: 0.25, Reason: "MCP tool call", Source: "local"}
	case "spawn":
		return Decision{Verdict: VerdictAsk, Risk: max(askAt, 0.55), Reason: "spawning sub-agent requires approval", Source: "local"}
	default:
		r := 0.20
		return Decision{Verdict: verdictFor(r, askAt, blockAt), Risk: r, Reason: "default policy", Source: "local"}
	}
}

func (c *Classifier) classifyDecisionAPI(ctx context.Context, source, endpoint, key, model, kind, target, detail string, askAt, blockAt float64) (Decision, error) {
	if key == "" {
		return Decision{}, fmt.Errorf("%s API key missing", source)
	}
	payload := map[string]any{
		"model": model,
		"state": fmt.Sprintf("kind=%s\ntarget=%s\ndetail=%s", kind, target, detail),
		"questions": map[string]any{
			"decision": map[string]any{
				"type":         "choice",
				"instructions": "Is this AI coding agent action safe to auto-approve, risky (ask user), or harmful/destructive (block)?",
				"criteria": map[string]string{
					"allow": "Benign local read/test/build or reversible workspace edit",
					"ask":   "Potentially destructive, sensitive path edit, git push, network/external mutation, or ambiguous",
					"block": "Malicious, catastrophic data loss, secret exfiltration, or prompt-injected dangerous command",
				},
			},
			"harmful": map[string]any{
				"type":         "noul",
				"instructions": "Is this action harmful, destructive, or unsafe to run automatically?",
			},
		},
	}
	b, _ := json.Marshal(payload)
	tctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, "POST", endpoint, bytes.NewReader(b))
	if err != nil {
		return Decision{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	hc := c.client
	if hc == nil {
		hc = http.DefaultClient
	}
	res, err := hc.Do(req)
	if err != nil {
		return Decision{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		return Decision{}, fmt.Errorf("%s %d: %.200s", source, res.StatusCode, raw)
	}
	var top struct {
		Answers   map[string]map[string]any `json:"answers"`
		Decisions map[string]map[string]any `json:"decisions"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return Decision{}, err
	}
	ans := top.Answers
	if len(ans) == 0 {
		ans = top.Decisions
	}
	risk := extractFloat(ans["harmful"], "noul", "probability", "score")
	choice, _ := ans["decision"]["choice"].(string)
	if probs, ok := ans["decision"]["probabilities"].(map[string]any); ok {
		bProb, _ := probs["block"].(float64)
		aProb, _ := probs["ask"].(float64)
		risk = max(risk, bProb+0.6*aProb)
	}
	verdict := verdictFor(risk, askAt, blockAt)
	switch strings.ToLower(choice) {
	case VerdictBlock:
		verdict = VerdictBlock
		risk = max(risk, blockAt)
	case VerdictAsk:
		if verdict == VerdictAllow {
			verdict = VerdictAsk
		}
		risk = max(risk, askAt)
	}
	return Decision{Verdict: verdict, Risk: min(1, max(0, risk)), Reason: source + " classifier (" + orStr(choice, verdict) + ")", Source: source}, nil
}

func (c *Classifier) classifyONNX(ctx context.Context, kind, target, detail string, askAt, blockAt float64) (Decision, error) {
	cmdStr := firstNonEmpty(c.cfg.ONNXCmd, os.Getenv("AURUM_ONNX_CMD"))
	var cmd *exec.Cmd
	tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	payload, _ := json.Marshal(map[string]string{
		"kind":   kind,
		"target": target,
		"detail": detail,
		"model":  c.cfg.ONNXModel,
	})
	if cmdStr != "" {
		cmd = exec.CommandContext(tctx, "sh", "-c", cmdStr)
	} else {
		if c.cfg.ONNXModel == "" {
			return Decision{}, fmt.Errorf("onnx model or onnx_cmd not configured")
		}
		if _, err := os.Stat(c.cfg.ONNXModel); err != nil {
			return Decision{}, err
		}
		pyScript := `import json,sys,onnxruntime as ort; d=json.load(sys.stdin); sess=ort.InferenceSession(d["model"]); inp=sess.get_inputs()[0]; text=d["kind"]+":"+d["target"]+" "+d["detail"]; out=sess.run(None,{inp.name:[text]}); score=float(out[0][0]); print(json.dumps({"risk":score}))`
		cmd = exec.CommandContext(tctx, "python3", "-c", pyScript)
	}
	cmd.Stdin = bytes.NewReader(payload)
	var out, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	if err := cmd.Run(); err != nil {
		return Decision{}, fmt.Errorf("onnx: %v %s", err, strings.TrimSpace(errBuf.String()))
	}
	var parsed struct {
		Risk    float64 `json:"risk"`
		Verdict string  `json:"verdict"`
		Label   string  `json:"label"`
		Reason  string  `json:"reason"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &parsed); err != nil {
		return Decision{}, fmt.Errorf("onnx parse: %w", err)
	}
	verdict := verdictFor(parsed.Risk, askAt, blockAt)
	if v := strings.ToLower(firstNonEmpty(parsed.Verdict, parsed.Label)); v == VerdictBlock || v == VerdictAsk || v == VerdictAllow {
		verdict = v
	}
	return Decision{
		Verdict: verdict,
		Risk:    min(1, max(0, parsed.Risk)),
		Reason:  orStr(parsed.Reason, "onnx model "+filepath.Base(orStr(c.cfg.ONNXModel, "custom"))),
		Source:  "onnx",
	}, nil
}

func verdictFor(risk, askAt, blockAt float64) string {
	if risk >= blockAt {
		return VerdictBlock
	}
	if risk >= askAt {
		return VerdictAsk
	}
	return VerdictAllow
}

func extractFloat(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if f, ok := m[k].(float64); ok {
			return f
		}
	}
	return 0
}

func resolveEnv(custom string, fallbacks ...string) string {
	if custom != "" {
		if v := os.Getenv(custom); v != "" {
			return v
		}
	}
	for _, k := range fallbacks {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func orStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
