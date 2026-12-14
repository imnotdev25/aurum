// Package skills loads SKILL.md files. Only frontmatter is used for routing;
// the body is injected into the system prompt when a skill is selected.
// Compatible with the .claude/skills layout so existing skills just work.
package skills

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type Skill struct {
	Name        string
	Description string
	Modes       []string
	Keywords    []string
	Body        string
	Path        string
}

var allModes = []string{"normal", "code", "research"}

// Parse reads a SKILL.md with optional frontmatter (name, description, modes, keywords).
func Parse(dirName, path, text string) Skill {
	s := Skill{Name: dirName, Path: path, Body: strings.TrimSpace(text)}
	if rest, ok := strings.CutPrefix(text, "---\n"); ok {
		if meta, body, ok := strings.Cut(rest, "\n---"); ok {
			s.Body = strings.TrimSpace(body)
			for _, line := range strings.Split(meta, "\n") {
				k, v, ok := strings.Cut(line, ":")
				if !ok {
					continue
				}
				v = strings.TrimSpace(v)
				switch strings.TrimSpace(k) {
				case "name":
					s.Name = v
				case "description":
					s.Description = v
				case "modes":
					for _, m := range list(v) {
						if m == "chat" {
							m = "normal"
						} else if m == "coding" {
							m = "code"
						}
						s.Modes = append(s.Modes, m)
					}
				case "keywords":
					s.Keywords = list(v)
				}
			}
		}
	}
	s.Modes = slices.DeleteFunc(s.Modes, func(m string) bool { return !slices.Contains(allModes, m) })
	if len(s.Modes) == 0 {
		s.Modes = allModes
	}
	if s.Description == "" {
		s.Description = s.Name
	}
	return s
}

func list(v string) []string {
	var out []string
	for _, x := range strings.Split(v, ",") {
		if x = strings.ToLower(strings.TrimSpace(x)); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// Load reads <dir>/<name>/SKILL.md for each dir. Missing dirs are skipped.
func Load(dirs ...string) []Skill {
	var out []Skill
	seen := map[string]bool{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			path := filepath.Join(dir, e.Name(), "SKILL.md")
			b, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			s := Parse(e.Name(), path, string(b))
			if !seen[s.Name] { // earlier dirs (project-local) win
				seen[s.Name] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// Match is the offline matcher: the skill must allow the mode and its name
// (or a keyword) must appear in the text.
func Match(text, mode string, all []Skill) []string {
	lower := strings.ToLower(text)
	var out []string
	for _, s := range all {
		if !slices.Contains(s.Modes, mode) {
			continue
		}
		for _, k := range append([]string{strings.ToLower(s.Name)}, s.Keywords...) {
			if k != "" && strings.Contains(lower, k) {
				out = append(out, s.Name)
				break
			}
		}
	}
	return out
}
