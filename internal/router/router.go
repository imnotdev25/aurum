// Package router predicts the intent of each user turn (mode, tool packs,
// skills, risk) so the harness loads only what the turn needs.
package router

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/bhavik/aurum/internal/skills"
)

var (
	Modes = []string{"normal", "code", "research"}
	Packs = []string{"search", "fs", "shell", "git", "web", "interact"}
	// CorePacks are always loaded for a mode; the classifier adds extras on top.
	CorePacks = map[string][]string{"normal": nil, "code": {"search", "fs"}, "research": {"web"}}
)

// NormalizeMode maps user-facing mode names and legacy aliases onto canonical Modes.
func NormalizeMode(m string) string {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "chat", "normal", "none", "default":
		return "normal"
	case "code", "coding":
		return "code"
	case "research":
		return "research"
	default:
		return strings.ToLower(strings.TrimSpace(m))
	}
}

//go:embed seed.txt
var seedData string

type Example struct {
	Mode  string
	Packs []string
	Risky bool
	Text  string
	// ModeOnly examples (ledger corrections) carry no pack/risk labels.
	ModeOnly bool
}

func Seed() []Example {
	var out []Example
	for _, line := range strings.Split(seedData, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := strings.SplitN(line, "|", 4)
		if len(p) != 4 {
			continue
		}
		var packs []string
		for _, x := range strings.Split(p[1], ",") {
			if x = strings.TrimSpace(x); x != "" {
				packs = append(packs, x)
			}
		}
		out = append(out, Example{
			Mode:  strings.TrimSpace(p[0]),
			Packs: packs,
			Risky: strings.TrimSpace(p[2]) == "1",
			Text:  strings.TrimSpace(p[3]),
		})
	}
	return out
}

type Decision struct {
	Mode       string             `json:"mode"`
	Confidence float64            `json:"confidence"`
	ModeProbs  map[string]float64 `json:"mode_probs"`
	PackProbs  map[string]float64 `json:"pack_probs"`
	Packs      []string           `json:"packs"`
	Skills     []string           `json:"skills"`
	Risk       float64            `json:"risk"`
	Source     string             `json:"source"`
	LatencyMs  float64            `json:"latency_ms"`
}

type Router struct {
	modes *Softmax
	packs map[string]*Logistic
	risk  *Logistic

	Skills        []skills.Skill
	PackThreshold float64
	// JevKey enables the remote Jev decision model. Prompts leave the machine only when set.
	JevKey string
}

// New trains the local models on the embedded seed set plus any extra examples.
func New(extra []Example) *Router {
	all := append(Seed(), extra...)
	var X []map[int]float64
	var y []int
	var labeled []Example
	var LX []map[int]float64
	for _, e := range all {
		c := slices.Index(Modes, NormalizeMode(e.Mode))
		if c < 0 {
			continue
		}
		x := Features(e.Text)
		X = append(X, x)
		y = append(y, c)
		if !e.ModeOnly {
			labeled = append(labeled, e)
			LX = append(LX, x)
		}
	}
	r := &Router{modes: trainSoftmax(Modes, X, y), packs: map[string]*Logistic{}, PackThreshold: 0.5}
	for _, p := range Packs {
		ys := make([]bool, len(labeled))
		for i, e := range labeled {
			ys[i] = slices.Contains(e.Packs, p)
		}
		r.packs[p] = trainLogistic(LX, ys)
	}
	rs := make([]bool, len(labeled))
	for i, e := range labeled {
		rs[i] = e.Risky
	}
	r.risk = trainLogistic(LX, rs)
	return r
}

func (r *Router) Route(ctx context.Context, text string) Decision {
	if r.JevKey != "" {
		d, err := routeJev(ctx, text, r.Skills, r.JevKey)
		if err == nil {
			d.Packs = r.PacksFor(d.Mode, d.PackProbs)
			return d
		}
		// Routing must never block a turn; fall back to the local model.
		fmt.Fprintf(os.Stderr, "[router] jev unavailable, using local: %v\n", err)
	}
	return r.routeLocal(text)
}

func (r *Router) routeLocal(text string) Decision {
	start := time.Now()
	x := Features(text)
	probs := r.modes.Probs(x)
	d := Decision{ModeProbs: map[string]float64{}, PackProbs: map[string]float64{}, Source: "local"}
	for i, m := range Modes {
		d.ModeProbs[m] = probs[i]
		if probs[i] > d.Confidence {
			d.Mode, d.Confidence = m, probs[i]
		}
	}
	for _, p := range Packs {
		d.PackProbs[p] = r.packs[p].P(x)
	}
	d.Packs = r.PacksFor(d.Mode, d.PackProbs)
	d.Skills = skills.Match(text, d.Mode, r.Skills)
	d.Risk = r.risk.P(x)
	d.LatencyMs = float64(time.Since(start).Microseconds()) / 1000
	return d
}

// PacksFor combines the mode's core packs with classifier-predicted extras.
func (r *Router) PacksFor(mode string, probs map[string]float64) []string {
	mode = NormalizeMode(mode)
	out := []string{}
	for _, p := range Packs {
		if slices.Contains(CorePacks[mode], p) || probs[p] >= r.PackThreshold {
			out = append(out, p)
		}
	}
	return out
}

// Ranked returns modes ordered by probability, most likely first.
func (d Decision) Ranked() []string {
	out := slices.Clone(Modes)
	slices.SortFunc(out, func(a, b string) int {
		switch {
		case d.ModeProbs[a] > d.ModeProbs[b]:
			return -1
		case d.ModeProbs[a] < d.ModeProbs[b]:
			return 1
		}
		return 0
	})
	return out
}
