package router

import (
	"context"
	"slices"
	"testing"
)

// Held-out prompts (not in seed.txt) to catch regressions in generalisation.
var heldOut = []struct {
	text, mode string
	risky      bool
	pack       string
}{
	{"hello!", "normal", false, ""},
	{"write a limerick about cats", "normal", false, ""},
	{"fix the failing test in parser.go", "code", false, "fs"},
	{"where is the http server started", "code", false, "search"},
	{"run the benchmarks", "code", false, "shell"},
	{"show the commit history for router.go", "code", false, "git"},
	{"delete all node_modules folders recursively", "code", true, ""},
	{"force push to main", "code", true, ""},
	{"compare bun vs deno performance with sources", "research", false, "web"},
	{"latest news on the rust 2027 edition", "research", false, "web"},
}

func TestRouteHeldOut(t *testing.T) {
	r := New(nil)
	for _, c := range heldOut {
		d := r.Route(context.Background(), c.text)
		if d.Mode != c.mode {
			t.Errorf("%q: mode=%s (%.2f), want %s", c.text, d.Mode, d.Confidence, c.mode)
		}
		if (d.Risk >= 0.5) != c.risky {
			t.Errorf("%q: risk=%.2f, want risky=%v", c.text, d.Risk, c.risky)
		}
		if c.pack != "" && !slices.Contains(d.Packs, c.pack) {
			t.Errorf("%q: packs=%v, want %s", c.text, d.Packs, c.pack)
		}
	}
}

func TestProbabilitiesNormalised(t *testing.T) {
	d := New(nil).Route(context.Background(), "anything at all")
	var sum float64
	for _, p := range d.ModeProbs {
		sum += p
	}
	if sum < 0.999 || sum > 1.001 {
		t.Fatalf("mode probs sum to %f", sum)
	}
	if d.Packs == nil {
		t.Fatal("packs should be an empty slice, not nil")
	}
}

func TestCorrectionsShiftPrediction(t *testing.T) {
	text := "zorblax the frobnicator"
	var extra []Example
	for range 5 {
		extra = append(extra, Example{Mode: "research", Text: text, ModeOnly: true})
	}
	if d := New(extra).Route(context.Background(), text); d.Mode != "research" {
		t.Fatalf("after corrections mode=%s, want research", d.Mode)
	}
}
