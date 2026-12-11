package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/tools"
)

const judgePrompt = `You judge whether an autonomous coding agent has achieved its goal. Be skeptical: say done only when the transcript shows the work was completed AND verified (build, tests or observed output), not merely claimed.
Reply with JSON only: {"done": true|false, "reason": "one sentence", "next": "the most useful next step if not done"}`

type verdict struct {
	Done   bool   `json:"done"`
	Reason string `json:"reason"`
	Next   string `json:"next"`
}

// RunGoal works toward an objective across turns until the model calls
// goal_done, the judge confirms completion, or maxIter turns have run.
// progress is called before each iteration.
func (a *Agent) RunGoal(ctx context.Context, objective string, maxIter int, progress func(i, max int, note string)) (string, error) {
	if maxIter <= 0 {
		maxIter = 10
	}
	a.goalActive, a.goalDone = true, ""
	pinned := a.Pinned
	defer func() { a.goalActive, a.Pinned = false, pinned }()

	prompt := "GOAL: " + objective + "\n\nWork autonomously toward this goal. Plan with todo_write, make the changes, and verify them (build, tests, or by inspecting output). " +
		"When it is fully done and verified, call goal_done with a summary. Don't stop to ask questions; make reasonable assumptions and state them."
	note := "starting"
	for i := 1; i <= maxIter; i++ {
		if progress != nil {
			progress(i, maxIter, note)
		}
		out, err := a.Turn(ctx, prompt)
		if err != nil {
			return out, err
		}
		if i == 1 && a.Pinned == "" {
			a.Pinned = a.Last.Mode // keep the mode stable across iterations
		}
		if a.goalDone != "" {
			return a.goalDone, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		v := a.judge(ctx, objective, out)
		if v.Done {
			return "verified by judge: " + v.Reason, nil
		}
		note = v.Reason
		prompt = fmt.Sprintf("GOAL (iteration %d/%d): %s\n\nNot done yet: %s\nSuggested next step: %s\nContinue. Call goal_done once it is complete and verified.",
			i+1, maxIter, objective, v.Reason, v.Next)
	}
	return "", fmt.Errorf("goal not reached after %d iterations (last check: %s)", maxIter, note)
}

func (a *Agent) judge(ctx context.Context, objective, last string) verdict {
	p, model, small := a.Provider, a.Model, false
	if a.Refiner != nil {
		p, model, small = a.Refiner.Provider, a.Refiner.Model, true
	}
	recent := a.history[max(0, len(a.history)-12):]
	user := fmt.Sprintf("<goal>%s</goal>\n<task_list>\n%s</task_list>\n<last_reply>\n%s\n</last_reply>\n<recent_transcript>\n%s\n</recent_transcript>",
		objective, tools.RenderTodos(a.Tools.Todos), trunc(last, 4000), render(recent, 30000))
	res, err := p.Complete(ctx, provider.Request{Model: model, MaxTokens: 512, System: judgePrompt,
		Messages: []provider.Message{{Role: "user", Content: []provider.Block{{Type: "text", Text: user}}}}})
	if err != nil {
		return verdict{Reason: "judge unavailable: " + err.Error(), Next: "continue toward the goal"}
	}
	if small {
		a.Refiner.AddUsage(res.Usage.InputTokens, res.Usage.OutputTokens, 1)
	} else {
		a.addUsage(res.Usage.InputTokens, res.Usage.OutputTokens)
	}
	var text strings.Builder
	for _, b := range res.Content {
		if b.Type == "text" {
			text.WriteString(b.Text)
		}
	}
	var v verdict
	s := text.String()
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		_ = json.Unmarshal([]byte(s[i:j+1]), &v)
	}
	if v.Reason == "" {
		v.Reason = "no clear evidence of completion"
	}
	return v
}

// GoalActive reports whether a goal loop is running (for the status bar).
func (a *Agent) GoalActive() bool { return a.goalActive }
