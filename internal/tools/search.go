package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

const maxMatches = 200

var skipDirs = map[string]bool{".git": true, "node_modules": true, "vendor": true, "target": true, "dist": true, "build": true, ".venv": true}

var grepTool = Tool{
	Name: "grep", Pack: "search", Refine: "select",
	Description: "Search file contents with a regex (ripgrep when installed). Returns path:line:text.",
	Schema: obj([]string{"pattern"}, map[string]any{
		"pattern":     str("Regular expression"),
		"path":        str("Directory or file to search, relative to the workspace (default .)"),
		"glob":        str("Optional file glob filter, e.g. *.go"),
		"ignore_case": boolp("Case-insensitive match"),
	}),
	Run: func(ctx context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct {
			Pattern, Path, Glob string
			IgnoreCase          bool `json:"ignore_case"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		root, err := tc.resolveRead(or(in.Path, "."))
		if err != nil {
			return "", err
		}
		if Has("rg") {
			args := []string{"--line-number", "--no-heading", "--color=never", "--max-columns=300", "-m", "50"}
			if in.IgnoreCase {
				args = append(args, "-i")
			}
			if in.Glob != "" {
				args = append(args, "-g", in.Glob)
			}
			args = append(args, "--", in.Pattern, root)
			out, err := exec.CommandContext(ctx, "rg", args...).Output()
			// rg exits 1 when nothing matches.
			if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
				return "no matches", nil
			} else if err != nil {
				return "", fmt.Errorf("rg: %v", err)
			}
			return relLines(tc.Cwd, capLines(string(out), maxMatches)), nil
		}
		return grepGo(tc.Cwd, root, in.Pattern, in.Glob, in.IgnoreCase)
	},
}

func grepGo(cwd, root, pattern, glob string, ic bool) (string, error) {
	if ic {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	n := 0
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || n >= maxMatches {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] && p != root {
				return filepath.SkipDir
			}
			return nil
		}
		if glob != "" {
			if ok, _ := filepath.Match(glob, d.Name()); !ok {
				return nil
			}
		}
		if info, _ := d.Info(); info == nil || info.Size() > 2<<20 {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || bytes.IndexByte(data, 0) >= 0 { // skip binaries
			return nil
		}
		rel, _ := filepath.Rel(cwd, p)
		sc := bufio.NewScanner(bytes.NewReader(data))
		for ln := 1; sc.Scan() && n < maxMatches; ln++ {
			if re.MatchString(sc.Text()) {
				fmt.Fprintf(&b, "%s:%d:%s\n", rel, ln, trunc(sc.Text(), 300))
				n++
			}
		}
		return nil
	})
	if b.Len() == 0 {
		return "no matches", err
	}
	return b.String(), err
}

var findTool = Tool{
	Name: "find_files", Pack: "search", Refine: "select",
	Description: "List files whose path matches a regex (fd when installed). Respects .gitignore with fd.",
	Schema: obj([]string{"pattern"}, map[string]any{
		"pattern": str("Regex matched against the relative path, e.g. 'router.*\\.go$'"),
		"path":    str("Directory to search (default .)"),
	}),
	Run: func(ctx context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct{ Pattern, Path string }
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		root, err := resolve(tc.Cwd, or(in.Path, "."))
		if err != nil {
			return "", err
		}
		if Has("fd") {
			out, err := exec.CommandContext(ctx, "fd", "--type", "f", "--full-path", "--color=never", "--", in.Pattern, root).Output()
			if err != nil {
				return "", fmt.Errorf("fd: %v", err)
			}
			return or(relLines(tc.Cwd, capLines(string(out), maxMatches)), "no files"), nil
		}
		re, err := regexp.Compile(in.Pattern)
		if err != nil {
			return "", err
		}
		var out []string
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || len(out) >= maxMatches {
				return nil
			}
			if d.IsDir() {
				if skipDirs[d.Name()] && p != root {
					return filepath.SkipDir
				}
				return nil
			}
			if rel, _ := filepath.Rel(tc.Cwd, p); re.MatchString(rel) {
				out = append(out, rel)
			}
			return nil
		})
		return or(strings.Join(out, "\n"), "no files"), nil
	},
}

// ListFiles returns workspace files for the fuzzy picker.
func ListFiles(cwd string) []string {
	if Has("fd") {
		out, err := exec.Command("fd", "--type", "f", "--color=never", ".", cwd).Output()
		if err == nil {
			return strings.Split(strings.TrimSpace(relLines(cwd, string(out))), "\n")
		}
	}
	var files []string
	filepath.WalkDir(cwd, func(p string, d fs.DirEntry, err error) error {
		if err != nil || len(files) > 20000 {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] && p != cwd {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(cwd, p)
		files = append(files, rel)
		return nil
	})
	return files
}

func relLines(cwd, s string) string {
	prefix := strings.TrimSuffix(cwd, "/") + "/"
	return strings.ReplaceAll(s, prefix, "")
}

func capLines(s string, n int) string {
	lines := strings.SplitAfter(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "") + fmt.Sprintf("... (%d more lines truncated, narrow the search)\n", len(lines)-n)
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
