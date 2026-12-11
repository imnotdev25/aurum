// Package memory keeps long-term facts (per user and per project, one
// markdown file each) and episodic memory (one summary per finished session),
// recalled by lexical similarity. Everything lives under AURUM_HOME.
package memory

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

type Fact struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Scope       string `json:"scope"` // user | project
	Body        string `json:"body"`
	Path        string `json:"path"`
}

type Episode struct {
	Time    time.Time `json:"time"`
	Cwd     string    `json:"cwd"`
	Session string    `json:"session"`
	Title   string    `json:"title"`
	Summary string    `json:"summary"`
}

type Store struct {
	UserDir, ProjectDir, EpisodesPath string
	ProjectEpisodesPath               string
	UserTastePath, ProjectTastePath   string
	UserTasteLog, ProjectTasteLog     string
	Cwd                               string
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 50 {
		s = s[:50]
	}
	if s == "" {
		s = fmt.Sprintf("note-%d", time.Now().Unix())
	}
	return s
}

func (s *Store) dir(scope string) string {
	if scope == "project" {
		return s.ProjectDir
	}
	return s.UserDir
}

// Save writes or replaces a fact and refreshes that scope's MEMORY.md index.
func (s *Store) Save(scope, name, description, body string) (Fact, error) {
	if scope != "project" {
		scope = "user"
	}
	dir := s.dir(scope)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Fact{}, err
	}
	f := Fact{Name: slug(name), Description: strings.TrimSpace(description), Scope: scope, Body: strings.TrimSpace(body)}
	if f.Description == "" {
		f.Description = firstLine(f.Body)
	}
	f.Path = filepath.Join(dir, f.Name+".md")
	text := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s\n", f.Name, f.Description, f.Body)
	if err := os.WriteFile(f.Path, []byte(text), 0o600); err != nil {
		return Fact{}, err
	}
	return f, s.reindex(scope)
}

func (s *Store) Delete(name string) error {
	for _, f := range s.Facts() {
		if f.Name == name || f.Name == slug(name) {
			if err := os.Remove(f.Path); err != nil {
				return err
			}
			return s.reindex(f.Scope)
		}
	}
	return fmt.Errorf("no memory named %q", name)
}

// Facts lists project facts first, then user facts.
func (s *Store) Facts() []Fact {
	var out []Fact
	for _, scope := range []string{"project", "user"} {
		entries, _ := os.ReadDir(s.dir(scope))
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") || e.Name() == "MEMORY.md" {
				continue
			}
			p := filepath.Join(s.dir(scope), e.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			f := parse(string(b))
			f.Scope, f.Path = scope, p
			if f.Name == "" {
				f.Name = strings.TrimSuffix(e.Name(), ".md")
			}
			out = append(out, f)
		}
	}
	return out
}

func parse(text string) Fact {
	var f Fact
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		f.Body = strings.TrimSpace(text)
		f.Description = firstLine(f.Body)
		return f
	}
	meta, body, _ := strings.Cut(rest, "\n---")
	for _, line := range strings.Split(meta, "\n") {
		k, v, _ := strings.Cut(line, ":")
		switch strings.TrimSpace(k) {
		case "name":
			f.Name = strings.TrimSpace(v)
		case "description":
			f.Description = strings.TrimSpace(v)
		}
	}
	f.Body = strings.TrimSpace(body)
	return f
}

func (s *Store) reindex(scope string) error {
	var b strings.Builder
	for _, f := range s.Facts() {
		if f.Scope == scope {
			fmt.Fprintf(&b, "- [%s](%s.md) — %s\n", f.Name, f.Name, f.Description)
		}
	}
	return os.WriteFile(filepath.Join(s.dir(scope), "MEMORY.md"), []byte(b.String()), 0o600)
}

// Prompt renders facts for the system prompt: full bodies while they fit,
// then names and descriptions only (the model can recall the rest).
func (s *Store) Prompt(limit int) string {
	facts := s.Facts()
	if len(facts) == 0 {
		return ""
	}
	var b strings.Builder
	for _, f := range facts {
		entry := fmt.Sprintf("- [%s/%s] %s\n  %s\n", f.Scope, f.Name, f.Description, strings.ReplaceAll(f.Body, "\n", "\n  "))
		if b.Len()+len(entry) > limit {
			entry = fmt.Sprintf("- [%s/%s] %s (use recall for details)\n", f.Scope, f.Name, f.Description)
		}
		if b.Len()+len(entry) > limit*2 {
			break
		}
		b.WriteString(entry)
	}
	return b.String()
}

// Search ranks facts by similarity to the query.
func (s *Store) Search(q string, k int) []Fact {
	qv := Vector(q)
	type scored struct {
		f Fact
		s float64
	}
	var all []scored
	for _, f := range s.Facts() {
		if sc := Cosine(qv, Vector(f.Name+" "+f.Description+" "+f.Body)); sc > 0 {
			all = append(all, scored{f, sc})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].s > all[j].s })
	var out []Fact
	for i := 0; i < len(all) && i < k; i++ {
		out = append(out, all[i].f)
	}
	return out
}

var epMu sync.Mutex

func (s *Store) AddEpisode(e Episode) error {
	epMu.Lock()
	defer epMu.Unlock()
	for _, path := range []string{s.EpisodesPath, s.ProjectEpisodesPath} {
		if path == "" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		b, _ := json.Marshal(e)
		_, err = f.Write(append(b, '\n'))
		_ = f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Episodes() []Episode {
	var out []Episode
	bySession := map[string]int{}
	seenAnon := map[string]bool{}
	for _, path := range []string{s.ProjectEpisodesPath, s.EpisodesPath} {
		if path == "" {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var e Episode
			if json.Unmarshal(sc.Bytes(), &e) != nil {
				continue
			}
			if e.Session != "" {
				if idx, ok := bySession[e.Session]; ok {
					if e.Time.After(out[idx].Time) {
						out[idx] = e
					}
					continue
				}
				bySession[e.Session] = len(out)
				out = append(out, e)
				continue
			}
			key := e.Title + "|" + e.Time.Format(time.RFC3339Nano)
			if !seenAnon[key] {
				seenAnon[key] = true
				out = append(out, e)
			}
		}
		_ = f.Close()
	}
	return out
}

// Recall returns up to k past episodes relevant to q, favouring this
// directory and recent sessions. Episodes below minScore are dropped.
func (s *Store) Recall(q string, k int, minScore float64) []Episode {
	qv := Vector(q)
	type scored struct {
		e Episode
		s float64
	}
	var all []scored
	for _, e := range s.Episodes() {
		sc := Cosine(qv, Vector(e.Title+" "+e.Summary))
		if sc <= 0 {
			continue
		}
		if e.Cwd == s.Cwd {
			sc *= 1.3
		}
		age := time.Since(e.Time).Hours() / 24
		sc *= 1 / (1 + age/30) // halve relevance after a month
		if sc >= minScore {
			all = append(all, scored{e, sc})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].s > all[j].s })
	var out []Episode
	for i := 0; i < len(all) && i < k; i++ {
		out = append(out, all[i].e)
	}
	return out
}

// Remember implements tools.Memory.
func (s *Store) Remember(scope, name, description, body string) (string, error) {
	f, err := s.Save(scope, name, description, body)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("saved %s memory %q", f.Scope, f.Name), nil
}

// RecallText implements tools.Memory.
func (s *Store) RecallText(q string) string {
	var b strings.Builder
	for _, f := range s.Search(q, 5) {
		fmt.Fprintf(&b, "## [%s] %s\n%s\n%s\n\n", f.Scope, f.Name, f.Description, f.Body)
	}
	for _, e := range s.Recall(q, 3, 0.05) {
		fmt.Fprintf(&b, "## episode %s · %s\n%s\n\n", e.Time.Format("2006-01-02"), e.Title, e.Summary)
	}
	if b.Len() == 0 {
		return "no matching memories"
	}
	return b.String()
}

var (
	wordRe    = regexp.MustCompile(`[a-z0-9_]+`)
	stopwords = map[string]bool{"the": true, "and": true, "for": true, "with": true, "this": true, "that": true, "from": true,
		"are": true, "was": true, "you": true, "your": true, "can": true, "how": true, "what": true, "into": true, "use": true}
)

// Vector is an L2-normalised term-frequency map.
func Vector(text string) map[string]float64 {
	v := map[string]float64{}
	for _, w := range wordRe.FindAllString(strings.ToLower(text), -1) {
		if len(w) > 2 && !stopwords[w] {
			v[w]++
		}
	}
	var n float64
	for _, x := range v {
		n += x * x
	}
	n = math.Sqrt(n)
	for k := range v {
		v[k] /= n
	}
	return v
}

func Cosine(a, b map[string]float64) float64 {
	if len(a) > len(b) {
		a, b = b, a
	}
	var s float64
	for k, x := range a {
		s += x * b[k]
	}
	return s
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if len(line) > 100 {
		line = line[:100]
	}
	return line
}
