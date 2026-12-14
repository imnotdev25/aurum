// Package tools holds aurum's built-in tools, grouped into packs that the
// router loads per turn. External binaries (rg, fd, fzf) are used when present,
// with pure-Go fallbacks so the single binary always works.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/bhavik/aurum/internal/sandbox"
	"github.com/bhavik/aurum/internal/tasks"
)

// ApprovalMode controls whether tool calls require user confirmation.
type ApprovalMode string

const (
	ApproveManual ApprovalMode = "manual" // prompt on file edits, shell commands, and MCP calls
	ApproveEdit   ApprovalMode = "edit"   // auto-approve workspace edits; prompt on risky shell & MCP calls
	ApproveAuto   ApprovalMode = "auto"   // reserved future feature
)

// ParseApprovalMode normalizes a config/flag value. Empty defaults to manual.
func ParseApprovalMode(s string) (ApprovalMode, bool) {
	switch ApprovalMode(strings.ToLower(strings.TrimSpace(s))) {
	case "", ApproveManual:
		return ApproveManual, true
	case ApproveEdit:
		return ApproveEdit, true
	case ApproveAuto:
		return ApproveAuto, true
	default:
		return ApproveManual, false
	}
}

// Memory is the long-term memory the remember/recall tools talk to.
type Memory interface {
	Remember(scope, name, description, body string) (string, error)
	RecallText(query string) string
}

type Context struct {
	Cwd         string
	ScratchDir  string
	Interactive bool
	Approve     ApprovalMode
	// HighRisk is set when the router judged the turn risky; every shell command then needs approval.
	HighRisk bool
	Confirm  func(question string) bool
	// ConfirmAction handles structured approval prompts (e.g. ACP RequestPermission).
	// When nil, Authorize falls back to Confirm.
	ConfirmAction func(kind, target, detail string) bool
	// OnFeedback records user accept/reject decisions for taste learning.
	OnFeedback func(approved bool, kind, target, detail string)
	// SafetyCheck classifies proposed actions when Approve == ApproveAuto
	// ("allow", "ask", or "block", plus risk score and reason).
	SafetyCheck func(kind, target, detail string) (verdict string, risk float64, reason string)
	// Snapshot is called with an absolute path before a tool modifies it (for /undo).
	Snapshot func(path string)
	Todos    []Todo
	OnTodos  func([]Todo)
	Sandbox   *sandbox.Policy // nil runs commands unsandboxed
	Tasks     *tasks.Manager  // nil disables background commands
	TaskBoard *tasks.Board    // nil disables persistent project task manager
	Memory    Memory          // nil disables remember/recall
	LSP       LSP             // nil disables lsp tool

	readCache *readCache
}

type readCache struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (tc *Context) cache() *readCache {
	if tc.readCache == nil {
		tc.readCache = &readCache{seen: map[string]bool{}}
	}
	return tc.readCache
}

func (tc *Context) CheckReadCache(key string) bool {
	c := tc.cache()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[key] {
		return true
	}
	c.seen[key] = true
	return false
}

func (tc *Context) InvalidateRead(absPath string) {
	if tc.readCache == nil {
		return
	}
	c := tc.readCache
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.seen {
		if strings.HasPrefix(k, absPath+"|") {
			delete(c.seen, k)
		}
	}
}

// Authorize checks whether the active ApprovalMode permits an action of kind
// ("edit", "shell", "mcp") or prompts the user.
func (tc *Context) Authorize(kind, target, detail string) error {
	needPrompt := false
	switch tc.Approve {
	case ApproveManual:
		needPrompt = true
	case ApproveEdit:
		needPrompt = kind != "edit"
	case ApproveAuto:
		if tc.SafetyCheck != nil {
			verdict, risk, reason := tc.SafetyCheck(kind, target, detail)
			switch verdict {
			case "allow":
				if tc.OnFeedback != nil {
					tc.OnFeedback(true, kind, target, fmt.Sprintf("[auto allow %.2f] %s", risk, reason))
				}
				return nil
			case "block":
				if tc.OnFeedback != nil {
					tc.OnFeedback(false, kind, target, fmt.Sprintf("[auto block %.2f] %s", risk, reason))
				}
				return fmt.Errorf("blocked in auto mode (%s, risk=%.2f): %s", reason, risk, target)
			default:
				needPrompt = true
				if reason != "" {
					detail = fmt.Sprintf("%s\n[auto safety · risk %.2f · %s]", detail, risk, reason)
				}
			}
		} else {
			needPrompt = kind == "shell" || kind == "spawn" || kind == "mcp"
		}
	case "":
		// Unset in unit tests: keep historic behavior (only explicit shell Ask or spawn prompts).
		needPrompt = kind == "shell" || kind == "spawn"
	default:
		needPrompt = true
	}
	if !needPrompt {
		return nil
	}
	if tc.ConfirmAction != nil {
		ok := tc.ConfirmAction(kind, target, detail)
		if tc.OnFeedback != nil {
			tc.OnFeedback(ok, kind, target, detail)
		}
		if !ok {
			return fmt.Errorf("user did not approve %s: %s", kind, target)
		}
		return nil
	}
	if !tc.Interactive || tc.Confirm == nil {
		return fmt.Errorf("user did not approve %s: %s", kind, target)
	}
	ok := tc.Confirm(detail)
	if tc.OnFeedback != nil {
		tc.OnFeedback(ok, kind, target, detail)
	}
	if !ok {
		return fmt.Errorf("user did not approve %s: %s", kind, target)
	}
	return nil
}

type Tool struct {
	Name        string
	Pack        string
	Description string
	Schema      map[string]any
	// Refine is how large output is shrunk by the small model: "select" (verbatim
	// line ranges), "summarize" (prose), or "" to never refine.
	Refine string
	Run    func(ctx context.Context, tc *Context, input json.RawMessage) (string, error)
}

// All returns every built-in tool.
func All() []Tool {
	return []Tool{listTool, todoTool, taskManagerTool, rememberTool, recallTool, codeTreeTool, bm25SearchTool, lspTool, grepTool, findTool, readTool, writeTool, editTool, bashTool, taskOutputTool, taskKillTool, gitTool, searchTool, fetchTool, askTool}
}

// ForPacks returns the tools belonging to any of the given packs.
func ForPacks(packs []string) []Tool {
	var out []Tool
	for _, t := range All() {
		if slices.Contains(packs, t.Pack) {
			out = append(out, t)
		}
	}
	return out
}

// Named returns the built-in tools with the given names.
func Named(names []string) []Tool {
	var out []Tool
	for _, t := range All() {
		if slices.Contains(names, t.Name) {
			out = append(out, t)
		}
	}
	return out
}

func Find(tools []Tool, name string) (Tool, bool) {
	for _, t := range tools {
		if t.Name == name {
			return t, true
		}
	}
	return Tool{}, false
}

func Has(bin string) bool {
	_, err := exec.LookPath(bin)
	return err == nil
}

// obj builds a JSON schema object with the given properties; required names are listed first.
func obj(required []string, props map[string]any) map[string]any {
	if required == nil {
		required = []string{} // providers reject "required": null
	}
	return map[string]any{"type": "object", "properties": props, "required": required}
}

func str(desc string) map[string]any  { return map[string]any{"type": "string", "description": desc} }
func intp(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
func boolp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

// resolve makes p absolute relative to cwd and refuses paths that escape it.
func resolve(cwd, p string) (string, error) {
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)
	rel, err := filepath.Rel(cwd, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("path %q is outside the workspace", p)
	}
	return p, nil
}

// resolveRead is resolve plus read access to the scratch dir, where full
// copies of offloaded and refined output are saved.
func (tc *Context) resolveRead(p string) (string, error) {
	if tc.ScratchDir != "" && filepath.IsAbs(p) {
		clean := filepath.Clean(p)
		if rel, err := filepath.Rel(tc.ScratchDir, clean); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			return clean, nil
		}
	}
	return resolve(tc.Cwd, p)
}
