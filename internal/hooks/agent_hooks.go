package hooks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bhavik/aurum/internal/config"
)

// MatchedAgentHook pairs a triggered AgentHook with the changed files that matched it.
type MatchedAgentHook struct {
	Hook         config.AgentHook
	MatchedFiles []string
}

func (r *Runner) projectAgentHooksPath() string {
	if r == nil || r.cwd == "" {
		return ""
	}
	return filepath.Join(r.cwd, ".aurum", "agent-hooks.json")
}

func (r *Runner) loadProjectAgentHooks() []config.AgentHook {
	p := r.projectAgentHooksPath()
	if p == "" {
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var out []config.AgentHook
	_ = json.Unmarshal(b, &out)
	return out
}

func (r *Runner) saveProjectAgentHooks(hs []config.AgentHook) error {
	p := r.projectAgentHooksPath()
	if p == "" {
		return fmt.Errorf("workspace path not set")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(hs, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o644)
}

// AgentHooks returns project hooks (.aurum/agent-hooks.json) merged with
// global hooks from config.toml (project overrides global on same name).
func (r *Runner) AgentHooks() []config.AgentHook {
	if r == nil {
		return nil
	}
	proj := r.loadProjectAgentHooks()
	seen := map[string]bool{}
	var out []config.AgentHook
	for _, h := range proj {
		seen[h.Name] = true
		out = append(out, h)
	}
	for _, h := range r.cfg.AgentHooks {
		if !seen[h.Name] {
			h.Global = true
			out = append(out, h)
		}
	}
	return out
}

// AddAgentHook saves or replaces a project-level prompt agent hook.
func (r *Runner) AddAgentHook(name string, paths []string, prompt string) (config.AgentHook, error) {
	name = strings.TrimSpace(name)
	prompt = strings.TrimSpace(prompt)
	if name == "" || prompt == "" {
		return config.AgentHook{}, fmt.Errorf("hook name and prompt are required")
	}
	cleanPaths := make([]string, 0, len(paths))
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			cleanPaths = append(cleanPaths, p)
		}
	}
	h := config.AgentHook{Name: name, Enabled: true, Paths: cleanPaths, Prompt: prompt}
	all := r.loadProjectAgentHooks()
	replaced := false
	for i := range all {
		if strings.EqualFold(all[i].Name, name) {
			all[i] = h
			replaced = true
			break
		}
	}
	if !replaced {
		all = append(all, h)
	}
	return h, r.saveProjectAgentHooks(all)
}

// SetAgentHookEnabled enables or disables a project hook (or toggles a global
// hook by copying it into project overrides).
func (r *Runner) SetAgentHookEnabled(name string, enabled bool) error {
	all := r.loadProjectAgentHooks()
	for i := range all {
		if strings.EqualFold(all[i].Name, name) {
			all[i].Enabled = enabled
			return r.saveProjectAgentHooks(all)
		}
	}
	for _, g := range r.cfg.AgentHooks {
		if strings.EqualFold(g.Name, name) {
			g.Enabled = enabled
			g.Global = false
			return r.saveProjectAgentHooks(append(all, g))
		}
	}
	return fmt.Errorf("agent hook %q not found", name)
}

// RemoveAgentHook removes a project agent hook by name.
func (r *Runner) RemoveAgentHook(name string) error {
	all := r.loadProjectAgentHooks()
	before := len(all)
	all = slices.DeleteFunc(all, func(h config.AgentHook) bool {
		return strings.EqualFold(h.Name, name)
	})
	if len(all) == before {
		return fmt.Errorf("project agent hook %q not found", name)
	}
	return r.saveProjectAgentHooks(all)
}

// MatchAgentHooks returns all enabled agent hooks whose Paths match at least
// one file in changedFiles.
func (r *Runner) MatchAgentHooks(changedFiles []string) []MatchedAgentHook {
	if r == nil || len(changedFiles) == 0 {
		return nil
	}
	norm := make([]string, 0, len(changedFiles))
	for _, f := range changedFiles {
		rel := f
		if r.cwd != "" && filepath.IsAbs(f) {
			if p, err := filepath.Rel(r.cwd, f); err == nil {
				rel = p
			}
		}
		rel = filepath.ToSlash(filepath.Clean(rel))
		if rel != "." && rel != "" && !slices.Contains(norm, rel) {
			norm = append(norm, rel)
		}
	}
	if len(norm) == 0 {
		return nil
	}

	var matched []MatchedAgentHook
	for _, h := range r.AgentHooks() {
		if !h.Enabled {
			continue
		}
		var files []string
		for _, f := range norm {
			if agentHookMatchesFile(h.Paths, f) {
				files = append(files, f)
			}
		}
		if len(files) > 0 {
			matched = append(matched, MatchedAgentHook{Hook: h, MatchedFiles: files})
		}
	}
	return matched
}

func agentHookMatchesFile(patterns []string, rel string) bool {
	if len(patterns) == 0 {
		return true
	}
	base := filepath.Base(rel)
	ext := filepath.Ext(rel)
	for _, raw := range patterns {
		p := strings.TrimSpace(filepath.ToSlash(raw))
		if p == "" {
			continue
		}
		if p == "*" || p == "**" || p == "." {
			return true
		}
		// Extension shorthand: ".py"
		if strings.HasPrefix(p, ".") && !strings.Contains(p, "/") {
			if strings.EqualFold(ext, p) {
				return true
			}
			continue
		}
		// Directory prefix: "app", "app/", "app/**", "app/*"
		trimmed := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(p, "/**"), "/*"), "/")
		if trimmed != "" && !strings.ContainsAny(trimmed, "*?[") {
			if rel == trimmed || strings.HasPrefix(rel, trimmed+"/") {
				return true
			}
		}
		if strings.HasSuffix(p, "/**") {
			dir := strings.TrimSuffix(p, "/**")
			if rel == dir || strings.HasPrefix(rel, dir+"/") {
				return true
			}
		}
		if matchPattern(p, rel) || matchPattern(p, base) {
			return true
		}
	}
	return false
}
