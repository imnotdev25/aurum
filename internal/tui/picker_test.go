package tui

import (
	"slices"
	"strings"
	"testing"
)

func TestFilterOptionsRanksSubstringBeforeFuzzy(t *testing.T) {
	opts := []string{"alpha_beta", "commands.go", "cmd.go", "readme.md"}
	got := filterOptions(opts, "cmd")
	if len(got) != 2 {
		t.Fatalf("expected 2 matches, got %v", got)
	}
	// Exact substring "cmd.go" (idx 2) ranks before subsequence "commands.go" (idx 1).
	if got[0] != 2 || got[1] != 1 {
		t.Fatalf("unexpected match ranking %v (want [2 1])", got)
	}
}

func TestPickerSingleNavigationAndAllowFree(t *testing.T) {
	ps := newPickerState("Model", []string{"claude-sonnet", "gpt-4.1", "qwen-coder"}, false, false)
	ps.handleKey(key{name: "down"}, 8)
	done, cancelled := ps.handleKey(key{name: "enter"}, 8)
	if !done || cancelled {
		t.Fatalf("expected confirmed enter, got done=%v cancelled=%v", done, cancelled)
	}
	if got := ps.result(); !slices.Equal(got, []string{"gpt-4.1"}) {
		t.Fatalf("expected gpt-4.1, got %v", got)
	}

	psFree := newPickerState("Model", []string{"claude-sonnet", "gpt-4.1"}, true, false)
	for _, r := range "custom-local" {
		psFree.handleKey(key{name: "rune", r: r}, 8)
	}
	if len(psFree.filtered) != 0 {
		t.Fatalf("expected zero matches for custom-local, got %v", psFree.filtered)
	}
	if got := psFree.result(); !slices.Equal(got, []string{"custom-local"}) {
		t.Fatalf("expected free-text result custom-local, got %v", got)
	}
}

func TestPickerMultiMarkAndCancel(t *testing.T) {
	opts := []string{"a.go", "b.go", "c.go", "d.go"}
	ps := newPickerState("Files", opts, false, true)

	// Mark index 0 ("a.go"), move to index 2 ("c.go"), mark it.
	ps.handleKey(key{name: "tab"}, 8)
	ps.handleKey(key{name: "down"}, 8)
	ps.handleKey(key{name: "tab"}, 8)
	if got := ps.result(); !slices.Equal(got, []string{"a.go", "c.go"}) {
		t.Fatalf("expected [a.go c.go], got %v", got)
	}

	done, cancelled := ps.handleKey(key{name: "esc"}, 8)
	if !done || !cancelled {
		t.Fatalf("expected esc to cancel, got done=%v cancelled=%v", done, cancelled)
	}

	// Render clamps lines to maxVis+header+query and displays marked count.
	lines := ps.renderLines(80, 2)
	if len(lines) != 4 {
		t.Fatalf("expected 4 rendered lines (header+query+2 rows), got %d", len(lines))
	}
	if !strings.Contains(lines[1], "2 marked") {
		t.Fatalf("expected marked count in query line %q", lines[1])
	}
}
