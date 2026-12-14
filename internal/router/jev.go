package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/bhavik/aurum/internal/skills"
)

// Jev (TypeSafe "System One") answers every routing question in one parallel
// call: mode (choice), each pack and skill (noul), risk (score). The contract
// follows TypeSafe's published examples; responses are parsed defensively.

var modeCriteria = map[string]string{
	"normal":   "General conversation, explanation, writing or brainstorming that needs no coding or research mode",
	"code":     "Reading, writing, debugging, testing or running code in the local project",
	"research": "Gathering and comparing information from the web or documents, with sources",
}

var packQuestions = map[string]string{
	"search":   "Answering requires searching file contents or locating files in the project",
	"fs":       "Answering requires reading or modifying local files",
	"shell":    "Answering requires running shell commands (build, test, install, scripts)",
	"git":      "Answering requires git history, status or diffs",
	"web":      "Answering requires fetching information from the internet",
	"interact": "The assistant should ask the user to pick between options",
}

var riskLevels = []string{"Read-only", "Local reversible edits", "Hard to reverse", "Destructive or affects shared systems"}

func routeJev(ctx context.Context, text string, sk []skills.Skill, key string) (Decision, error) {
	start := time.Now()
	q := map[string]any{
		"mode": map[string]any{"type": "choice", "instructions": "Which assistant mode best fits the user's message?", "criteria": modeCriteria},
		"risk": map[string]any{"type": "score", "instructions": "How risky are the actions this request implies?", "criteria": riskLevels},
	}
	for _, p := range Packs {
		q["pack_"+p] = map[string]any{"type": "noul", "instructions": packQuestions[p]}
	}
	for _, s := range sk {
		q["skill_"+s.Name] = map[string]any{"type": "noul", "instructions": "This skill is relevant: " + s.Description}
	}
	body, _ := json.Marshal(map[string]any{"model": "jev-latest", "state": text, "questions": q})

	endpoint := os.Getenv("TYPESAFE_ENDPOINT")
	if endpoint == "" {
		endpoint = "https://api.typesafe.ai/v1/systemone"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(body))
	req.Header.Set("content-type", "application/json")
	req.Header.Set("authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return Decision{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != 200 {
		return Decision{}, fmt.Errorf("jev %d: %.200s", res.StatusCode, raw)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return Decision{}, err
	}
	ans := top
	for _, k := range []string{"answers", "decisions"} {
		if m, ok := top[k].(map[string]any); ok {
			ans = m
		}
	}

	dist := choiceDist(ans["mode"])
	var total float64
	for _, m := range Modes {
		total += dist[m]
	}
	if total <= 0 {
		return Decision{}, fmt.Errorf("jev: no mode distribution in response")
	}
	d := Decision{ModeProbs: map[string]float64{}, PackProbs: map[string]float64{}, Source: "jev"}
	for _, m := range Modes {
		d.ModeProbs[m] = dist[m] / total
		if d.ModeProbs[m] > d.Confidence {
			d.Mode, d.Confidence = m, d.ModeProbs[m]
		}
	}
	for _, p := range Packs {
		d.PackProbs[p] = prob(ans["pack_"+p])
	}
	for _, s := range sk {
		if prob(ans["skill_"+s.Name]) >= 0.6 {
			d.Skills = append(d.Skills, s.Name)
		}
	}
	d.Risk = min(1, prob(ans["risk"])/float64(len(riskLevels)-1)) // score is a weighted level index
	d.LatencyMs = float64(time.Since(start).Microseconds()) / 1000
	return d, nil
}

func prob(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case map[string]any:
		for _, k := range []string{"noul", "probability", "p", "score"} {
			if f, ok := x[k].(float64); ok {
				return f
			}
		}
	}
	return 0
}

func choiceDist(v any) map[string]float64 {
	out := map[string]float64{}
	m, ok := v.(map[string]any)
	if !ok {
		return out
	}
	for _, k := range []string{"probabilities", "distribution", "options", "choice"} {
		if d, ok := m[k].(map[string]any); ok {
			for name, p := range d {
				if f, ok := p.(float64); ok {
					out[name] = f
				}
			}
			return out
		}
	}
	return out
}
