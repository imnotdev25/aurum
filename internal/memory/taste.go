package memory

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Taste signal types captured automatically during sessions.
const (
	SignalAccept     = "accept"
	SignalReject     = "reject"
	SignalCorrection = "correction"
	SignalCancel     = "cancel"
	SignalReassign   = "reassign"
)

// TasteEvent records one user feedback interaction used to learn taste.
type TasteEvent struct {
	Time     time.Time `json:"time"`
	Cwd      string    `json:"cwd,omitempty"`
	Signal   string    `json:"signal"`             // accept | reject | correction | cancel | reassign
	Category string    `json:"category,omitempty"` // edit | shell | spawn | mcp | mode | model | approve | sandbox | prompt | turn
	Target   string    `json:"target,omitempty"`
	Detail   string    `json:"detail,omitempty"`
}

var tasteMu sync.Mutex

// RecordTaste appends a feedback signal to project and global taste logs and
// updates the synthesized TASTE.md files immediately. Returns the total
// recorded project/user event count for periodic LLM distillation.
func (s *Store) RecordTaste(ev TasteEvent) (int, error) {
	if s == nil {
		return 0, nil
	}
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	if ev.Cwd == "" {
		ev.Cwd = s.Cwd
	}

	tasteMu.Lock()
	defer tasteMu.Unlock()

	for _, logPath := range []string{s.ProjectTasteLog, s.UserTasteLog} {
		if logPath == "" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
			return 0, err
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return 0, err
		}
		b, _ := json.Marshal(ev)
		_, werr := f.Write(append(b, '\n'))
		_ = f.Close()
		if werr != nil {
			return 0, werr
		}
	}

	var count int
	if s.ProjectTasteLog != "" && s.ProjectTastePath != "" {
		evs := readTasteEvents(s.ProjectTasteLog, 200)
		count = len(evs)
		_ = writeSynthesizedTaste(s.ProjectTastePath, "Project Taste", evs)
	}
	if s.UserTasteLog != "" && s.UserTastePath != "" {
		evs := readTasteEvents(s.UserTasteLog, 300)
		if count == 0 {
			count = len(evs)
		}
		_ = writeSynthesizedTaste(s.UserTastePath, "Global User Taste", evs)
	}
	return count, nil
}

// AddTasteRule appends an explicit user preference rule into TASTE.md.
func (s *Store) AddTasteRule(scope, rule string) error {
	if s == nil {
		return fmt.Errorf("memory is disabled")
	}
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return fmt.Errorf("rule is empty")
	}
	path := s.ProjectTastePath
	title := "Project Taste"
	if scope == "user" || scope == "global" || path == "" {
		path = s.UserTastePath
		title = "Global User Taste"
	}
	if path == "" {
		return fmt.Errorf("taste path not configured")
	}

	tasteMu.Lock()
	defer tasteMu.Unlock()

	manual := readManualSection(path)
	line := "- " + rule
	for _, existing := range manual {
		if existing == line {
			return nil
		}
	}
	manual = append(manual, line)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	logPath := s.ProjectTasteLog
	if path == s.UserTastePath {
		logPath = s.UserTasteLog
	}
	evs := readTasteEvents(logPath, 200)
	return writeTasteFile(path, title, manual, synthesizeRules(evs))
}

// TasteEvents returns recent feedback events (project first, else global).
func (s *Store) TasteEvents(limit int) []TasteEvent {
	if s == nil {
		return nil
	}
	if s.ProjectTasteLog != "" {
		if evs := readTasteEvents(s.ProjectTasteLog, limit); len(evs) > 0 {
			return evs
		}
	}
	if s.UserTasteLog != "" {
		return readTasteEvents(s.UserTasteLog, limit)
	}
	return nil
}

// TastePrompt returns concise project + global taste rules for the system prompt.
func (s *Store) TastePrompt(limit int) string {
	if s == nil {
		return ""
	}
	var sections []string
	for _, item := range []struct {
		label, path string
	}{
		{"project", s.ProjectTastePath},
		{"global", s.UserTastePath},
	} {
		if item.path == "" {
			continue
		}
		b, err := os.ReadFile(item.path)
		if err != nil {
			continue
		}
		txt := strings.TrimSpace(string(b))
		if txt == "" {
			continue
		}
		if len(txt) > limit {
			txt = txt[:limit] + "\n…"
		}
		sections = append(sections, fmt.Sprintf("[%s (%s)]\n%s", item.label, item.path, txt))
	}
	out := strings.Join(sections, "\n\n")
	if limit > 0 && len(out) > limit*2 {
		out = out[:limit*2] + "\n…"
	}
	return out
}

const tasteDistillPrompt = `You extract concise, actionable coding-agent preferences ("user taste") from raw user feedback signals (accept, reject, correction, cancel, reassign).
Output ONLY Markdown bullet lines ("- ..."), max 12 bullets, each concrete and reusable (tools/actions to avoid or prefer, mode/model/approval habits, style/verification rules). No preamble.`

// DistillTaste runs a small LLM pass over recent taste events to refine
// project and global TASTE.md learned rules while preserving manual entries.
func (s *Store) DistillTaste(ctx context.Context, complete func(ctx context.Context, system, user string) (string, error)) error {
	if s == nil || complete == nil {
		return nil
	}
	for _, target := range []struct {
		title, logPath, mdPath string
	}{
		{"Project Taste", s.ProjectTasteLog, s.ProjectTastePath},
		{"Global User Taste", s.UserTasteLog, s.UserTastePath},
	} {
		if target.logPath == "" || target.mdPath == "" {
			continue
		}
		evs := readTasteEvents(target.logPath, 60)
		if len(evs) == 0 {
			continue
		}
		var raw strings.Builder
		for _, ev := range evs {
			fmt.Fprintf(&raw, "- [%s] %s/%s: %s\n", ev.Signal, ev.Category, ev.Target, ev.Detail)
		}
		if cur, err := os.ReadFile(target.mdPath); err == nil && len(cur) > 0 {
			fmt.Fprintf(&raw, "\nCurrent file:\n%s\n", string(cur))
		}
		res, err := complete(ctx, tasteDistillPrompt, raw.String())
		if err != nil || strings.TrimSpace(res) == "" {
			continue
		}
		var bullets []string
		for _, line := range strings.Split(res, "\n") {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") {
				bullets = append(bullets, "- "+strings.TrimSpace(t[2:]))
			}
		}
		if len(bullets) == 0 {
			continue
		}
		tasteMu.Lock()
		manual := readManualSection(target.mdPath)
		_ = writeTasteFile(target.mdPath, target.title, manual, bullets)
		tasteMu.Unlock()
	}
	return nil
}

func readTasteEvents(path string, limit int) []TasteEvent {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var all []TasteEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 256<<10), 2<<20)
	for sc.Scan() {
		var ev TasteEvent
		if json.Unmarshal(sc.Bytes(), &ev) == nil {
			all = append(all, ev)
		}
	}
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all
}

func writeSynthesizedTaste(path, title string, evs []TasteEvent) error {
	manual := readManualSection(path)
	learned := synthesizeRules(evs)
	return writeTasteFile(path, title, manual, learned)
}

func writeTasteFile(path, title string, manual, learned []string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", title)
	if len(manual) > 0 {
		b.WriteString("## Explicit Preferences\n")
		for _, m := range manual {
			b.WriteString(m + "\n")
		}
		b.WriteString("\n")
	}
	if len(learned) > 0 {
		b.WriteString("## Learned Signals\n")
		for _, l := range learned {
			b.WriteString(l + "\n")
		}
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

func readManualSection(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	inManual := false
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "## ") {
			inManual = strings.EqualFold(line, "## Explicit Preferences")
			continue
		}
		if inManual && strings.HasPrefix(line, "- ") {
			out = append(out, line)
		}
	}
	return out
}

func synthesizeRules(evs []TasteEvent) []string {
	if len(evs) == 0 {
		return nil
	}
	type bucket struct {
		signal, category, target string
		count                    int
		lastDetail               string
	}
	agg := map[string]*bucket{}
	var corrections []string
	seenCorr := map[string]bool{}

	for _, ev := range evs {
		if ev.Signal == SignalCorrection {
			msg := strings.TrimSpace(ev.Detail)
			if msg == "" {
				msg = strings.TrimSpace(ev.Target)
			}
			if msg != "" && !seenCorr[msg] {
				seenCorr[msg] = true
				corrections = append(corrections, msg)
			}
		}
		key := ev.Signal + "|" + ev.Category + "|" + ev.Target
		b := agg[key]
		if b == nil {
			b = &bucket{signal: ev.Signal, category: ev.Category, target: ev.Target}
			agg[key] = b
		}
		b.count++
		if ev.Detail != "" {
			b.lastDetail = ev.Detail
		}
	}

	var list []*bucket
	for _, b := range agg {
		list = append(list, b)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].signal < list[j].signal
	})

	var rules []string
	for _, c := range corrections[max(0, len(corrections)-5):] {
		rules = append(rules, fmt.Sprintf("- Correction: %s", oneLineTaste(c, 120)))
	}
	for _, b := range list {
		if len(rules) >= 14 {
			break
		}
		switch b.signal {
		case SignalReject:
			if b.category == "spawn" {
				rules = append(rules, fmt.Sprintf("- Avoid proposing sub-agents (%dx rejected); handle tasks directly unless asked", b.count))
			} else {
				rules = append(rules, fmt.Sprintf("- Avoid %s %q (%dx rejected)", b.category, oneLineTaste(b.target, 70), b.count))
			}
		case SignalCancel:
			rules = append(rules, fmt.Sprintf("- Watch scope on %s %q (%dx cancelled mid-turn)", b.category, oneLineTaste(b.target, 70), b.count))
		case SignalReassign:
			rules = append(rules, fmt.Sprintf("- Preference shift (%s): %s (%dx)", b.category, oneLineTaste(b.lastDetail, 80), b.count))
		case SignalAccept:
			if b.count >= 2 {
				rules = append(rules, fmt.Sprintf("- Trusted %s %q (%dx accepted)", b.category, oneLineTaste(b.target, 70), b.count))
			}
		}
	}
	return rules
}

func oneLineTaste(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
