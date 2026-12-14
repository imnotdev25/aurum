package agent

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bhavik/aurum/internal/provider"
	"github.com/bhavik/aurum/internal/runtime"
	"github.com/bhavik/aurum/internal/ui"
)

// checkpoint records what a turn changed so /undo can revert it.
type checkpoint struct {
	historyLen int               // -1 after compaction
	files      map[string][]byte // original content; nil means the file did not exist
}

const maxCheckpoints = 50

func (a *Agent) beginCheckpoint() {
	if a.depth > 0 {
		return
	}
	a.checkpoints = append(a.checkpoints, checkpoint{historyLen: len(a.history), files: map[string][]byte{}})
	if len(a.checkpoints) > maxCheckpoints {
		a.checkpoints = a.checkpoints[1:]
	}
	a.Tools.Snapshot = func(path string) {
		a.mu.Lock() // sub-agents share this hook
		defer a.mu.Unlock()
		if len(a.checkpoints) == 0 {
			return
		}
		cp := &a.checkpoints[len(a.checkpoints)-1]
		if _, seen := cp.files[path]; seen {
			return // keep the state from before the turn's first change
		}
		data, err := os.ReadFile(path)
		if err != nil {
			cp.files[path] = nil
			return
		}
		cp.files[path] = data
	}
}

// Undo reverts the last turn's file edits (write_file/edit_file only; shell
// side effects are not tracked) and drops the turn from history.
func (a *Agent) Undo() ([]string, error) {
	if len(a.checkpoints) == 0 {
		return nil, fmt.Errorf("nothing to undo")
	}
	cp := a.checkpoints[len(a.checkpoints)-1]
	a.checkpoints = a.checkpoints[:len(a.checkpoints)-1]
	touched, err := restore(cp)
	if err != nil {
		return touched, err
	}
	if cp.historyLen >= 0 && cp.historyLen <= len(a.history) {
		a.history = repair(a.history[:cp.historyLen])
	}
	a.save()
	return touched, nil
}

// restore writes back a checkpoint's original file contents.
func restore(cp checkpoint) ([]string, error) {
	var touched []string
	for path, data := range cp.files {
		var err error
		if data == nil {
			err = os.Remove(path)
		} else {
			err = os.WriteFile(path, data, 0o644)
		}
		if err != nil && !os.IsNotExist(err) {
			return touched, err
		}
		touched = append(touched, path)
	}
	slices.Sort(touched)
	return touched, nil
}

type Session struct {
	ID      string             `json:"id"`
	Cwd     string             `json:"cwd"`
	Title   string             `json:"title"`
	Created time.Time          `json:"created"`
	Updated time.Time          `json:"updated"`
	History []provider.Message `json:"history"`
	Todos   json.RawMessage    `json:"todos,omitempty"`
}

type sessionLine struct {
	Type    string            `json:"type"` // meta | message
	ID      string            `json:"id,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Title   string            `json:"title,omitempty"`
	Created time.Time         `json:"created,omitempty"`
	Updated time.Time         `json:"updated,omitempty"`
	Todos   json.RawMessage   `json:"todos,omitempty"`
	Message *provider.Message `json:"message,omitempty"`
}

func (a *Agent) save() {
	if a.SessionDir == "" || a.depth > 0 || len(a.history) == 0 {
		return
	}
	if a.Session == "" {
		a.Session, a.created = newID(), time.Now()
	}
	if a.SessionTitle == "" {
		a.SessionTitle = title(a.history)
	}
	todos, _ := json.Marshal(a.Tools.Todos)
	var buf bytes.Buffer
	meta, err := json.Marshal(sessionLine{
		Type: "meta", ID: a.Session, Cwd: a.Tools.Cwd, Title: a.SessionTitle,
		Created: a.created, Updated: time.Now(), Todos: todos,
	})
	if err != nil {
		return
	}
	buf.Write(meta)
	buf.WriteByte('\n')
	for i := range a.history {
		m := a.history[i]
		line, err := json.Marshal(sessionLine{Type: "message", Message: &m})
		if err != nil {
			continue
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	_ = os.MkdirAll(a.SessionDir, 0o700)
	_ = os.WriteFile(filepath.Join(a.SessionDir, a.Session+".jsonl"), buf.Bytes(), 0o600)
}

// Sessions lists saved sessions (.jsonl and legacy .json) for cwd, newest first.
func Sessions(dir, cwd string) []Session {
	entries, _ := os.ReadDir(dir)
	var out []Session
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		switch {
		case strings.HasSuffix(e.Name(), ".jsonl"):
			if s, ok := readJSONLSession(p); ok && (cwd == "" || sameDir(s.Cwd, cwd)) {
				out = append(out, s)
			}
		case strings.HasSuffix(e.Name(), ".json"):
			if b, err := os.ReadFile(p); err == nil {
				var s Session
				if json.Unmarshal(b, &s) == nil && (cwd == "" || sameDir(s.Cwd, cwd)) {
					out = append(out, s)
				}
			}
		}
	}
	slices.SortFunc(out, func(x, y Session) int { return y.Updated.Compare(x.Updated) })
	return out
}

func sameDir(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(ca)
	rb, err2 := filepath.EvalSymlinks(cb)
	return err1 == nil && err2 == nil && ra == rb
}

func readJSONLSession(path string) (Session, bool) {
	f, err := os.Open(path)
	if err != nil {
		return Session{}, false
	}
	defer f.Close()
	var s Session
	var hasMeta bool
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var l sessionLine
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		switch l.Type {
		case "meta":
			hasMeta = true
			s.ID, s.Cwd, s.Title, s.Created, s.Updated, s.Todos = l.ID, l.Cwd, l.Title, l.Created, l.Updated, l.Todos
		case "message":
			if l.Message != nil {
				s.History = append(s.History, *l.Message)
			}
		}
	}
	return s, hasMeta
}

// Resume loads a session into the agent.
func (a *Agent) Resume(s Session) {
	a.Session, a.SessionTitle, a.created, a.history = s.ID, s.Title, s.Created, repair(s.History)
	if a.SessionTitle == "" {
		a.SessionTitle = title(a.history)
	}
	a.checkpoints, a.lastInput, a.episodeLen = nil, 0, 0
	_ = json.Unmarshal(s.Todos, &a.Tools.Todos)
}

// Clear starts a new session.
func (a *Agent) Clear() {
	a.mu.Lock()
	a.Session, a.SessionTitle, a.history, a.checkpoints, a.lastInput, a.episodeLen = "", "", nil, nil, 0, 0
	a.Usage = provider.Usage{}
	a.SessionCostUSD, a.budgetWarned = 0, false
	a.mu.Unlock()
	a.Tools.Todos = nil
	a.doom = runtime.Doom{}
}

func (a *Agent) Messages() int { return len(a.history) }

// RenderHistory formats the lastN messages of the session with its title header
// for terminal display when resuming a conversation. If lastN <= 0, all messages are shown.
func (a *Agent) RenderHistory(lastN int) string {
	if len(a.history) == 0 {
		return ""
	}
	start := 0
	if lastN > 0 && len(a.history) > lastN {
		start = len(a.history) - lastN
	}
	var b strings.Builder
	sessTitle := or(a.SessionTitle, title(a.history))
	if a.Session != "" {
		fmt.Fprintf(&b, "%s\n", ui.Amber(fmt.Sprintf("─── Session: %s (#%s) ───", sessTitle, a.Session)))
	} else {
		fmt.Fprintf(&b, "%s\n", ui.Amber(fmt.Sprintf("─── Session: %s ───", sessTitle)))
	}
	if start > 0 {
		fmt.Fprintf(&b, "%s\n", ui.Dim(fmt.Sprintf("... %d earlier message(s); run /scroll to view full history", start)))
	}
	for _, m := range a.history[start:] {
		for _, blk := range m.Content {
			switch blk.Type {
			case "text":
				txt := strings.TrimSpace(Typed(blk.Text))
				if txt == "" {
					continue
				}
				if m.Role == "user" {
					fmt.Fprintf(&b, "\n%s %s\n", ui.UserLabel(), txt)
				} else {
					rendered := txt
					if ui.Color {
						rendered = ui.RenderMarkdown(txt, 100)
					}
					fmt.Fprintf(&b, "\n%s\n%s\n", ui.AssistantLabel(), rendered)
				}
			case "image":
				if blk.Source != nil {
					fmt.Fprintf(&b, "  %s\n", ui.Dim("[image: "+blk.Source.MediaType+"]"))
				}
			case "tool_use":
				fmt.Fprintf(&b, "  %s\n", ui.ToolCallLine(blk.Name, trunc(string(blk.Input), 90)))
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// Fork creates a branched session copy from the current conversation history
// so the original session file on disk remains untouched.
func (a *Agent) Fork(newTitle string) (oldID, forkedID string, err error) {
	a.histMu.RLock()
	hasHist := len(a.history) > 0
	a.histMu.RUnlock()
	if !hasHist {
		return "", "", fmt.Errorf("nothing to fork in empty session")
	}
	oldID = a.Session
	forkedID = newID()
	if forkedID == oldID {
		forkedID += "_fork"
	}
	baseTitle := or(a.SessionTitle, title(a.history))
	a.mu.Lock()
	a.Session = forkedID
	a.created = time.Now()
	if t := strings.TrimSpace(newTitle); t != "" {
		a.SessionTitle = t
	} else {
		a.SessionTitle = "fork: " + baseTitle
	}
	a.checkpoints = nil
	a.Usage = provider.Usage{}
	a.SessionCostUSD, a.budgetWarned = 0, false
	a.mu.Unlock()
	a.save()
	return oldID, forkedID, nil
}

// SessionSearchHit represents one matching saved session from full-transcript search.
type SessionSearchHit struct {
	Session      Session
	MatchCount   int
	MatchPreview string
}

// SearchSessions performs case-insensitive search across session IDs, titles,
// and full message transcripts (text, thinking, tool calls, tool outputs).
func SearchSessions(sessions []Session, query string) []SessionSearchHit {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	var hits []SessionSearchHit
	for _, s := range sessions {
		count := 0
		preview := ""
		addMatch := func(src string) {
			low := strings.ToLower(src)
			n := strings.Count(low, q)
			if n == 0 {
				return
			}
			count += n
			if preview == "" {
				idx := strings.Index(low, q)
				start := max(0, idx-30)
				end := min(len(src), idx+len(q)+50)
				preview = oneLine(src[start:end], 90)
			}
		}
		addMatch(s.ID)
		addMatch(s.Title)
		for _, m := range s.History {
			for _, blk := range m.Content {
				addMatch(blk.Text)
				addMatch(blk.Thinking)
				addMatch(blk.Name)
				addMatch(blk.Content)
			}
		}
		if count > 0 {
			hits = append(hits, SessionSearchHit{Session: s, MatchCount: count, MatchPreview: preview})
		}
	}
	return hits
}

func title(h []provider.Message) string {
	for _, m := range h {
		for _, b := range m.Content {
			if m.Role == "user" && b.Type == "text" && b.Text != "" {
				return oneLine(Typed(b.Text), 60)
			}
		}
	}
	return "(untitled)"
}

var (
	adjectives = []string{"amber", "bright", "calm", "clear", "crisp", "deep", "fast", "gold", "keen", "mint", "pure", "quick", "sharp", "solid", "warm", "wise"}
	nouns      = []string{"anvil", "beacon", "cedar", "compass", "falcon", "forge", "harbor", "horizon", "lantern", "meadow", "nexus", "otter", "prism", "quartz", "river", "spark"}
)

func newID() string {
	var b [2]byte
	_, _ = rand.Read(b[:])
	adj := adjectives[int(b[0])%len(adjectives)]
	noun := nouns[int(b[1])%len(nouns)]
	return fmt.Sprintf("%s_%s_%s", adj, noun, time.Now().Format("20060102_150405"))
}
