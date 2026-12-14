package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bhavik/aurum/internal/memory"
	"github.com/bhavik/aurum/internal/provider"
)

type MsgInfo struct {
	Index   int
	Role    string
	Kind    string // text, call <tool>, result, thinking (joined with +)
	Preview string
	Tokens  int
}

type ContextInfo struct {
	Window, System, Tools, Messages int
	Items                           []MsgInfo
}

func (c ContextInfo) Used() int { return c.System + c.Tools + c.Messages }

// Context reports what the next request will carry (tokens are estimates).
func (a *Agent) Context() ContextInfo {
	window := a.ContextWindow
	if window <= 0 {
		window = 200_000
	}
	ci := ContextInfo{Window: window, System: len(a.lastSystem) / 4}
	if b, err := json.Marshal(a.lastTools); err == nil && len(a.lastTools) > 0 {
		ci.Tools = len(b) / 4
	}
	for i, m := range a.history {
		info := MsgInfo{Index: i, Role: m.Role}
		var kinds []string
		var preview string
		n := 0
		for _, b := range m.Content {
			n += len(b.Text) + len(b.Content) + len(b.Input) + len(b.Thinking)
			k, p := b.Type, ""
			switch b.Type {
			case "text":
				p = b.Text
			case "image":
				k, p = "image", "[image]"
				if b.Source != nil {
					p = "[image: " + b.Source.MediaType + "]"
				}
			case "tool_use":
				k, p = "call "+b.Name, b.Name+" "+string(b.Input)
			case "tool_result":
				k, p = "result", b.Content
			}
			if !slices.Contains(kinds, k) {
				kinds = append(kinds, k)
			}
			if preview == "" {
				preview = p
			}
		}
		info.Kind, info.Preview, info.Tokens = strings.Join(kinds, "+"), oneLine(preview, 90), n/4
		ci.Messages += info.Tokens
		ci.Items = append(ci.Items, info)
	}
	return ci
}

// ContextPercent is the share of the window the last request used.
func (a *Agent) ContextPercent() int {
	window := a.ContextWindow
	if window <= 0 {
		window = 200_000
	}
	used := a.lastInput
	if used == 0 {
		used = estimateTokens(a.history) + len(a.lastSystem)/4
	}
	return min(100, used*100/window)
}

// RemoveMessages drops messages by index and repairs tool call/result pairs.
func (a *Agent) RemoveMessages(idx []int) int {
	before := len(a.history)
	var keep []provider.Message
	for i, m := range a.history {
		if !slices.Contains(idx, i) {
			keep = append(keep, m)
		}
	}
	a.history = repair(keep)
	a.afterEdit()
	return before - len(a.history)
}

// MessageText returns the text blocks of a message.
func (a *Agent) MessageText(i int) (string, bool) {
	if i < 0 || i >= len(a.history) {
		return "", false
	}
	var parts []string
	for _, b := range a.history[i].Content {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n"), len(parts) > 0
}

// EditMessage replaces a message's text, keeping its tool blocks.
func (a *Agent) EditMessage(i int, text string) error {
	if i < 0 || i >= len(a.history) {
		return fmt.Errorf("no message %d", i)
	}
	var blocks []provider.Block
	placed := false
	for _, b := range a.history[i].Content {
		if b.Type == "text" {
			if !placed && text != "" {
				blocks = append(blocks, provider.Block{Type: "text", Text: text})
				placed = true
			}
			continue
		}
		blocks = append(blocks, b)
	}
	if !placed && text != "" {
		blocks = append(blocks, provider.Block{Type: "text", Text: text})
	}
	a.history[i].Content = blocks
	a.history = repair(a.history)
	a.afterEdit()
	return nil
}

func (a *Agent) afterEdit() {
	a.lastInput = 0
	for i := range a.checkpoints {
		a.checkpoints[i].historyLen = -1
	}
	a.save()
}

// UserTurns lists messages the user typed (not tool results), oldest first.
func (a *Agent) UserTurns() []MsgInfo {
	var out []MsgInfo
	for i, m := range a.history {
		if m.Role != "user" || len(m.Content) == 0 || m.Content[0].Type != "text" {
			continue
		}
		text := m.Content[0].Text
		if strings.HasPrefix(text, "<conversation_summary>") {
			continue
		}
		out = append(out, MsgInfo{Index: i, Role: "user", Kind: "text", Preview: oneLine(Typed(text), 90)})
	}
	return out
}

// Typed strips attachments (files, shell output) aurum appended to a message.
func Typed(text string) string {
	for _, tag := range []string{"\n\n<file path=", "\n\n<shell command=", "\n\n<stdin>"} {
		if i := strings.Index(text, tag); i >= 0 {
			text = text[:i]
		}
	}
	return text
}

// Rewind cuts history back to before message i so it can be edited and
// re-sent. With revert, file edits made from that turn on are undone.
func (a *Agent) Rewind(i int, revert bool) ([]string, error) {
	if i < 0 || i >= len(a.history) {
		return nil, fmt.Errorf("no message %d", i)
	}
	var touched []string
	for len(a.checkpoints) > 0 {
		cp := a.checkpoints[len(a.checkpoints)-1]
		if cp.historyLen < i { // older turn, or unknown position after compaction
			break
		}
		a.checkpoints = a.checkpoints[:len(a.checkpoints)-1]
		if revert {
			files, err := restore(cp)
			touched = append(touched, files...)
			if err != nil {
				return touched, err
			}
		}
	}
	a.history = repair(a.history[:i])
	a.lastInput = 0
	a.save()
	return touched, nil
}

// repair makes edited history valid for providers: every tool_use has its
// tool_result and vice versa, no empty messages, roles alternate, the first
// message is the user's, and tool_result blocks lead their message.
func repair(h []provider.Message) []provider.Message {
	for pass := 0; pass < 3; pass++ {
		uses, results := map[string]bool{}, map[string]bool{}
		for _, m := range h {
			for _, b := range m.Content {
				switch b.Type {
				case "tool_use":
					uses[b.ID] = true
				case "tool_result":
					results[b.ToolUseID] = true
				}
			}
		}
		var out []provider.Message
		for _, m := range h {
			var keep []provider.Block
			substantive := false
			for _, b := range m.Content {
				if b.Type == "tool_use" && !results[b.ID] || b.Type == "tool_result" && !uses[b.ToolUseID] {
					continue
				}
				if b.Type != "thinking" && b.Type != "redacted_thinking" {
					substantive = true
				}
				keep = append(keep, b)
			}
			if !substantive {
				continue
			}
			if n := len(out); n > 0 && out[n-1].Role == m.Role {
				out[n-1].Content = append(out[n-1].Content, keep...)
				continue
			}
			out = append(out, provider.Message{Role: m.Role, Content: keep})
		}
		for len(out) > 0 && out[0].Role != "user" {
			out = out[1:]
		}
		for i := range out {
			if out[i].Role == "user" {
				slices.SortStableFunc(out[i].Content, func(x, y provider.Block) int {
					return boolInt(y.Type == "tool_result") - boolInt(x.Type == "tool_result")
				})
			}
		}
		h = out
	}
	return h
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const episodePrompt = `Summarise this agent session for future recall. Reply with JSON only:
{"title": "under 8 words", "summary": "under 120 words: the goal, what was done, key decisions, files touched, and anything left unfinished"}`

// SaveEpisode stores a summary of the current session in episodic memory.
func (a *Agent) SaveEpisode(ctx context.Context) error {
	if a.Memory == nil || a.depth > 0 || len(a.history) < 4 || a.Provider == nil || len(a.history) == a.episodeLen {
		return nil
	}
	a.episodeLen = len(a.history)
	return a.saveSessionEpisode(ctx, a.Session, a.Tools.Cwd, or(a.SessionTitle, title(a.history)), a.history)
}

// SnapshotEpisodeAsync summarizes the current session snapshot in the background
// without blocking interactive commands or exit.
func (a *Agent) SnapshotEpisodeAsync() {
	if a == nil || a.Memory == nil || a.depth > 0 || a.Provider == nil {
		return
	}
	hist := a.HistorySnapshot()
	if len(hist) < 4 || len(hist) == a.episodeLen {
		return
	}
	a.episodeLen = len(hist)
	sessID := a.Session
	cwd := a.Tools.Cwd
	fallbackTitle := or(a.SessionTitle, title(hist))
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = a.saveSessionEpisode(ctx, sessID, cwd, fallbackTitle, hist)
	}()
}

// BackfillEpisodes summarizes recent unsummarized sessions (e.g. right after
// startup) so episodic memory updates never block session exit.
func (a *Agent) BackfillEpisodes(ctx context.Context, sessions []Session, maxCount int) int {
	if a == nil || a.Memory == nil || a.Provider == nil || len(sessions) == 0 {
		return 0
	}
	if maxCount <= 0 {
		maxCount = 3
	}
	recorded := map[string]time.Time{}
	for _, ep := range a.Memory.Episodes() {
		if ep.Session != "" && ep.Time.After(recorded[ep.Session]) {
			recorded[ep.Session] = ep.Time
		}
	}
	done := 0
	for _, s := range sessions {
		if ctx.Err() != nil || done >= maxCount {
			break
		}
		if s.ID == "" || s.ID == a.Session || len(s.History) < 4 {
			continue
		}
		if last, ok := recorded[s.ID]; ok && !s.Updated.After(last) {
			continue
		}
		if err := a.saveSessionEpisode(ctx, s.ID, or(s.Cwd, a.Tools.Cwd), or(s.Title, title(s.History)), s.History); err == nil {
			done++
		}
	}
	return done
}

func (a *Agent) saveSessionEpisode(ctx context.Context, sessionID, cwd, fallbackTitle string, hist []provider.Message) error {
	p, model, small := a.Provider, a.Model, false
	if a.Refiner != nil {
		p, model, small = a.Refiner.Provider, a.Refiner.Model, true
	}
	if p == nil || model == "" {
		return nil
	}
	res, err := p.Complete(ctx, provider.Request{Model: model, MaxTokens: 600, System: episodePrompt,
		Messages: []provider.Message{{Role: "user", Content: []provider.Block{{Type: "text", Text: render(hist, 60000)}}}}})
	if err != nil {
		return err
	}
	if small {
		a.Refiner.AddUsage(res.Usage.InputTokens, res.Usage.OutputTokens, 1)
	}
	var text strings.Builder
	for _, b := range res.Content {
		if b.Type == "text" {
			text.WriteString(b.Text)
		}
	}
	var ep struct{ Title, Summary string }
	s := text.String()
	if i, j := strings.Index(s, "{"), strings.LastIndex(s, "}"); i >= 0 && j > i {
		_ = json.Unmarshal([]byte(s[i:j+1]), &ep)
	}
	if ep.Summary == "" {
		ep.Summary = trunc(s, 800)
	}
	return a.Memory.AddEpisode(memory.Episode{Time: time.Now(), Cwd: cwd, Session: sessionID,
		Title: or(ep.Title, fallbackTitle), Summary: ep.Summary})
}

func oneLine(s string, n int) string {
	return trunc(strings.Join(strings.Fields(s), " "), n)
}
