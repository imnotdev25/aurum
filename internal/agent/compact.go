package agent

import (
	"context"
	"fmt"
	"strings"

	"time"

	"github.com/bhavik/aurum/internal/memory"
	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/ui"
)

const compactPrompt = `Summarise this coding-agent conversation so the agent can continue with no other context. Keep:
- the user's goals and explicit instructions, verbatim where short
- decisions made and why
- files read or changed (paths) and their current state
- commands run and key results or errors
- open tasks and the immediate next step
Be dense and factual. Use short headed sections. No preamble.`

// maybeCompact summarises history when the last request used more than
// CompactAt of the context window.
func (a *Agent) maybeCompact(ctx context.Context) error {
	window := a.ContextWindow
	if window <= 0 {
		window = 200_000
	}
	at := a.CompactAt
	if at <= 0 {
		at = 0.8
	}
	used := max(a.lastInput, estimateTokens(a.history)+len(a.lastSystem)/4)
	if float64(used) < at*float64(window) || len(a.history) < 3 {
		return nil
	}
	fmt.Fprintln(a.Out, ui.Dim(fmt.Sprintf("[auto-compact: ~%s of %s tokens]", tok(used), tok(window))))
	return a.Compact(ctx)
}

// Compact replaces history with a summary. Mid-turn (history ends with tool
// results) the summary becomes the user message the loop continues from.
func (a *Agent) Compact(ctx context.Context) error {
	if len(a.history) == 0 {
		return nil
	}
	if a.Provider == nil {
		return fmt.Errorf("no model connected")
	}
	transcript := render(a.history, 150_000)
	p, model := a.Provider, a.Model
	if a.Refiner != nil { // summarising is a small-model job
		p, model = a.Refiner.Provider, a.Refiner.Model
	}
	stop := a.spin("compacting")
	res, err := p.Complete(ctx, provider.Request{
		Model: model, MaxTokens: 4096, System: compactPrompt,
		Messages: []provider.Message{{Role: "user", Content: []provider.Block{{Type: "text", Text: transcript}}}},
	})
	stop()
	if err != nil {
		return err
	}
	if a.Refiner != nil {
		a.Refiner.AddUsage(res.Usage.InputTokens, res.Usage.OutputTokens, 1)
	} else {
		a.addUsage(res.Usage.InputTokens, res.Usage.OutputTokens)
	}
	var sum strings.Builder
	for _, b := range res.Content {
		if b.Type == "text" {
			sum.WriteString(b.Text)
		}
	}
	if sum.Len() == 0 {
		return fmt.Errorf("empty summary")
	}
	before := len(a.history)
	if a.Memory != nil && a.depth == 0 { // a compaction summary doubles as an episode
		_ = a.Memory.AddEpisode(memory.Episode{Time: time.Now(), Cwd: a.Tools.Cwd, Session: a.Session,
			Title: title(a.history), Summary: trunc(sum.String(), 1500)})
	}
	summary := "<conversation_summary>\n" + sum.String() + "\n</conversation_summary>"
	if len(a.Pins) > 0 {
		summary += "\n\n<pinned_invariants>\n- " + strings.Join(a.Pins, "\n- ") + "\n</pinned_invariants>"
	}
	if a.history[len(a.history)-1].Role == "user" {
		a.history = []provider.Message{{Role: "user", Content: []provider.Block{{Type: "text",
			Text: summary + "\n\nThe conversation was compacted mid-task. Continue the current request: " + trunc(a.goal, 1000)}}}}
	} else {
		a.history = []provider.Message{
			{Role: "user", Content: []provider.Block{{Type: "text", Text: summary}}},
			{Role: "assistant", Content: []provider.Block{{Type: "text", Text: "Understood, continuing from the summary."}}},
		}
	}
	a.lastInput = 0
	for i := range a.checkpoints {
		a.checkpoints[i].historyLen = -1 // history indices no longer apply; file undo still works
	}
	fmt.Fprintln(a.Out, ui.Dim(fmt.Sprintf("[compacted %d messages → %d]", before, len(a.history))))
	return nil
}

// render flattens history to text, keeping the most recent part when long.
func render(h []provider.Message, limit int) string {
	var b strings.Builder
	for _, m := range h {
		for _, blk := range m.Content {
			switch blk.Type {
			case "text":
				fmt.Fprintf(&b, "[%s] %s\n", m.Role, trunc(blk.Text, 4000))
			case "image":
				mime := "image"
				if blk.Source != nil && blk.Source.MediaType != "" {
					mime = blk.Source.MediaType
				}
				fmt.Fprintf(&b, "[%s] [attached %s]\n", m.Role, mime)
			case "tool_use":
				fmt.Fprintf(&b, "[tool call] %s %s\n", blk.Name, trunc(string(blk.Input), 500))
			case "tool_result":
				fmt.Fprintf(&b, "[tool result] %s\n", trunc(blk.Content, 1500))
			}
		}
	}
	s := b.String()
	if len(s) > limit {
		s = "[earlier conversation omitted]\n" + s[len(s)-limit:]
	}
	return s
}

// estimateTokens is a rough chars/4 count, used before any call reports usage.
func estimateTokens(h []provider.Message) int {
	n := 0
	for _, m := range h {
		for _, b := range m.Content {
			n += len(b.Text) + len(b.Content) + len(b.Input)
		}
	}
	return n / 4
}
