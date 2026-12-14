package router

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
)

// BinStats summarizes confidence vs empirical accuracy in one probability bin.
type BinStats struct {
	Range    string
	Count    int
	AvgConf  float64
	Accuracy float64
}

// EvalReport measures router accuracy, per-pack F1, risk F1, and calibration (ECE).
type EvalReport struct {
	Examples     int
	ModeAccuracy float64
	RiskF1       float64
	ECE          float64
	PackF1       map[string]float64
	Bins         []BinStats
}

// EvaluateSplit runs deterministic k-fold cross-validation over Seed()+extra
// so every example is scored out-of-fold without leakage.
func EvaluateSplit(extra []Example, folds int) EvalReport {
	all := append(Seed(), extra...)
	if folds < 2 {
		folds = 5
	}
	if len(all) < folds {
		folds = max(2, len(all))
	}
	type pred struct {
		ex Example
		d  Decision
	}
	var preds []pred
	for fold := 0; fold < folds; fold++ {
		var train, test []Example
		for i, ex := range all {
			if i%folds == fold {
				test = append(test, ex)
			} else {
				train = append(train, ex)
			}
		}
		if len(train) == 0 || len(test) == 0 {
			continue
		}
		r := trainFromExamples(train)
		for _, ex := range test {
			preds = append(preds, pred{ex: ex, d: r.routeLocal(ex.Text)})
		}
	}
	examples := make([]Example, len(preds))
	decs := make([]Decision, len(preds))
	for i, p := range preds {
		examples[i], decs[i] = p.ex, p.d
	}
	return scoreDecisions(examples, decs)
}

// EvaluateExamples scores a trained router against a held-out example list.
func EvaluateExamples(r *Router, examples []Example) EvalReport {
	decs := make([]Decision, len(examples))
	for i, ex := range examples {
		decs[i] = r.routeLocal(ex.Text)
	}
	return scoreDecisions(examples, decs)
}

func trainFromExamples(all []Example) *Router {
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

func scoreDecisions(examples []Example, decs []Decision) EvalReport {
	rep := EvalReport{
		Examples: len(examples),
		PackF1:   map[string]float64{},
	}
	if len(examples) == 0 {
		return rep
	}

	const numBins = 10
	type binAcc struct {
		count   int
		confSum float64
		correct int
	}
	bins := make([]binAcc, numBins)

	modeCorrect := 0
	var riskTP, riskFP, riskFN int
	packTP := map[string]int{}
	packFP := map[string]int{}
	packFN := map[string]int{}

	for i, ex := range examples {
		d := decs[i]
		ok := d.Mode == ex.Mode
		if ok {
			modeCorrect++
		}
		bi := min(numBins-1, max(0, int(d.Confidence*numBins)))
		bins[bi].count++
		bins[bi].confSum += d.Confidence
		if ok {
			bins[bi].correct++
		}
		if ex.ModeOnly {
			continue
		}
		predRisk := d.Risk >= 0.5
		switch {
		case predRisk && ex.Risky:
			riskTP++
		case predRisk && !ex.Risky:
			riskFP++
		case !predRisk && ex.Risky:
			riskFN++
		}
		for _, p := range Packs {
			has := slices.Contains(d.Packs, p)
			want := slices.Contains(ex.Packs, p)
			switch {
			case has && want:
				packTP[p]++
			case has && !want:
				packFP[p]++
			case !has && want:
				packFN[p]++
			}
		}
	}

	rep.ModeAccuracy = float64(modeCorrect) / float64(len(examples))
	rep.RiskF1 = f1(riskTP, riskFP, riskFN)
	for _, p := range Packs {
		rep.PackF1[p] = f1(packTP[p], packFP[p], packFN[p])
	}

	var ece float64
	for i, b := range bins {
		lo := float64(i) / numBins
		hi := float64(i+1) / numBins
		bs := BinStats{Range: fmt.Sprintf("%.1f-%.1f", lo, hi), Count: b.count}
		if b.count > 0 {
			bs.AvgConf = b.confSum / float64(b.count)
			bs.Accuracy = float64(b.correct) / float64(b.count)
			ece += (float64(b.count) / float64(len(examples))) * math.Abs(bs.Accuracy-bs.AvgConf)
		}
		rep.Bins = append(rep.Bins, bs)
	}
	rep.ECE = ece
	return rep
}

func f1(tp, fp, fn int) float64 {
	den := 2*tp + fp + fn
	if den == 0 {
		return 1
	}
	return float64(2*tp) / float64(den)
}

// ParseExamples parses "mode | pack1,pack2 | risky(0/1) | text" lines.
func ParseExamples(raw string) []Example {
	var out []Example
	for _, line := range strings.Split(raw, "\n") {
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

// FormatReport renders a concise human-readable calibration & accuracy report.
func FormatReport(rep EvalReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Router evaluation (%d out-of-fold examples)\n", rep.Examples)
	fmt.Fprintf(&b, "  mode accuracy: %.1f%%\n", rep.ModeAccuracy*100)
	fmt.Fprintf(&b, "  ECE:           %.4f (lower is better calibrated)\n", rep.ECE)
	fmt.Fprintf(&b, "  risk F1:       %.1f%%\n", rep.RiskF1*100)

	keys := make([]string, 0, len(rep.PackF1))
	for k := range rep.PackF1 {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var packParts []string
	for _, k := range keys {
		packParts = append(packParts, fmt.Sprintf("%s=%.0f%%", k, rep.PackF1[k]*100))
	}
	fmt.Fprintf(&b, "  pack F1:       %s\n", strings.Join(packParts, "  "))

	b.WriteString("  calibration bins:\n")
	for _, bin := range rep.Bins {
		if bin.Count == 0 {
			continue
		}
		fmt.Fprintf(&b, "    [%s] n=%-3d avg_conf=%.2f acc=%.2f\n", bin.Range, bin.Count, bin.AvgConf, bin.Accuracy)
	}
	return strings.TrimSpace(b.String())
}
