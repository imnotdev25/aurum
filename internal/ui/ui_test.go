package ui

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestLabelsBadgesAndToolColors(t *testing.T) {
	prev := Color
	Color = true
	defer func() { Color = prev }()

	if !strings.Contains(UserLabel(), "You") || !strings.Contains(UserLabel(), "◆") || !strings.Contains(AssistantLabel(), "Aurum") || !strings.Contains(AssistantLabel(), "✦") {
		t.Fatalf("unexpected speaker labels: user=%q aurum=%q", UserLabel(), AssistantLabel())
	}
	sb := SkillBadge([]string{"go-pro", "tdd"})
	if !strings.Contains(sb, "🧩") || !strings.Contains(sb, "go-pro, tdd") {
		t.Fatalf("unexpected skill badge: %q", sb)
	}

	readCall := ToolCallLine("read_file", `{"path":"main.go"}`)
	editCall := ToolCallLine("edit_file", `{"path":"main.go"}`)
	bashCall := ToolCallLine("bash", `{"command":"go test"}`)
	if !strings.Contains(readCall, "📖") || !strings.Contains(editCall, "✏️") || !strings.Contains(bashCall, "⚡") {
		t.Fatalf("expected distinct tool emojis: %q %q %q", readCall, editCall, bashCall)
	}
	if readCall == editCall {
		t.Fatal("tool calls should be distinct")
	}

	okRes := ToolResultSummary(false, "line1\nline2")
	errRes := ToolResultSummary(true, "boom")
	if !strings.Contains(okRes, "✓") || !strings.Contains(okRes, "\033[32m") {
		t.Fatalf("expected green ok summary, got %q", okRes)
	}
	if !strings.Contains(errRes, "❌") || !strings.Contains(errRes, "\033[31m") {
		t.Fatalf("expected red err summary, got %q", errRes)
	}

	bar := goldPulseBar(2, 7)
	if !strings.Contains(bar, "◆") || !strings.Contains(bar, "38;5;220m") {
		t.Fatalf("expected gold pulse bar animation, got %q", bar)
	}

	var buf bytes.Buffer
	stop := Spin(&buf, "assaying")
	stop()

	// Multiple rotating gold verbs + SpinFrame output
	v0 := ThinkingCycle(0, 0)
	v1 := ThinkingCycle(15, 0)
	v2 := ThinkingCycle(30, 0)
	if v0 == v1 || v1 == v2 {
		t.Fatalf("expected rotating gold verbs across ticks, got %q %q %q", v0, v1, v2)
	}
	frame := SpinFrame("", 15, 0, 1200*time.Millisecond)
	if !strings.Contains(frame, "₇₉Au") || !strings.Contains(frame, "1.2s") {
		t.Fatalf("unexpected SpinFrame: %q", frame)
	}
}
