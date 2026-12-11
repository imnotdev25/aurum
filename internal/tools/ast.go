package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var codeTreeTool = Tool{
	Name: "code_tree", Pack: "search", Refine: "select",
	Description: "AST symbol outline & line ranges for a file or directory (Go native AST + TS/JS/Py/Rust/MD). Use before read_file to save tokens.",
	Schema: obj(nil, map[string]any{
		"path":      str("File or directory relative to workspace (default .)"),
		"depth":     intp("Directory recursion depth (default 2, max 5)"),
		"max_lines": intp("Max output lines (default 150, max 400)"),
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct {
			Path     string
			Depth    int
			MaxLines int `json:"max_lines"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		root, err := tc.resolveRead(or(in.Path, "."))
		if err != nil {
			return "", err
		}
		info, err := os.Stat(root)
		if err != nil {
			return "", err
		}
		maxLines := clamp(in.MaxLines, 150, 400)
		if !info.IsDir() {
			out := renderFileOutline(tc.Cwd, root)
			return capLines(out, maxLines), nil
		}
		depth := clamp(in.Depth, 2, 5)
		var files []string
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			if d.IsDir() {
				if p != root && skipDirs[d.Name()] {
					return filepath.SkipDir
				}
				if rel != "." && strings.Count(rel, string(filepath.Separator))+1 > depth {
					return filepath.SkipDir
				}
				return nil
			}
			if isCodeFile(d.Name()) {
				files = append(files, p)
			}
			return nil
		})
		sort.Strings(files)
		if len(files) == 0 {
			return "(no source files)", nil
		}
		var b strings.Builder
		lines := 0
		for _, f := range files {
			if lines >= maxLines {
				fmt.Fprintf(&b, "... (%d more files; narrow path)\n", len(files))
				break
			}
			sec := renderFileOutline(tc.Cwd, f)
			b.WriteString(sec)
			lines += strings.Count(sec, "\n")
		}
		return capLines(b.String(), maxLines), nil
	},
}

func isCodeFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".py", ".rs", ".java", ".kt", ".c", ".cc", ".cpp", ".h", ".hpp", ".md":
		return true
	}
	return false
}

func renderFileOutline(cwd, path string) string {
	data, err := os.ReadFile(path)
	if err != nil || bytes.IndexByte(data, 0) >= 0 {
		return ""
	}
	rel, err := filepath.Rel(cwd, path)
	if err != nil {
		rel = path
	}
	totalLines := bytes.Count(data, []byte{'\n'}) + 1
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".go" {
		if out, ok := goASTOutline(rel, data, totalLines); ok {
			return out
		}
	}
	syms := genericOutline(ext, string(data))
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%dL)\n", rel, totalLines)
	for _, s := range syms {
		fmt.Fprintf(&b, "  %s\n", s)
	}
	return b.String()
}

func goASTOutline(rel string, data []byte, totalLines int) (string, bool) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, data, 0)
	if err != nil {
		return "", false
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%dL, pkg %s)\n", rel, totalLines, file.Name.Name)
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			start := fset.Position(d.Pos()).Line
			end := fset.Position(d.End()).Line
			sig := formatFuncSig(fset, d)
			fmt.Fprintf(&b, "  %s [L%d-L%d]\n", sig, start, end)
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			for _, spec := range d.Specs {
				switch sp := spec.(type) {
				case *ast.TypeSpec:
					start := fset.Position(sp.Pos()).Line
					end := fset.Position(sp.End()).Line
					kind := "type"
					switch sp.Type.(type) {
					case *ast.StructType:
						kind = "struct"
					case *ast.InterfaceType:
						kind = "interface"
					}
					fmt.Fprintf(&b, "  %s %s [L%d-L%d]\n", kind, sp.Name.Name, start, end)
				case *ast.ValueSpec:
					start := fset.Position(sp.Pos()).Line
					end := fset.Position(sp.End()).Line
					var names []string
					for _, id := range sp.Names {
						if id.Name != "_" {
							names = append(names, id.Name)
						}
					}
					if len(names) > 0 && d.Tok == token.VAR {
						fmt.Fprintf(&b, "  var %s [L%d-L%d]\n", strings.Join(names, ", "), start, end)
					}
				}
			}
		}
	}
	return b.String(), true
}

func formatFuncSig(fset *token.FileSet, fn *ast.FuncDecl) string {
	clone := *fn
	clone.Body = nil
	clone.Doc = nil
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, &clone)
	return strings.Join(strings.Fields(buf.String()), " ")
}

var (
	tsOutlineRe = regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:async\s+)?(function|class|interface|type|enum|const\s+\w+\s*=\s*(?:async\s+)?\()\s*([A-Za-z0-9_$]*)`)
	pyOutlineRe = regexp.MustCompile(`^(async\s+def|def|class)\s+([A-Za-z0-9_]+[^:]*)`)
	rsOutlineRe = regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(fn|struct|enum|trait|impl)\s+([A-Za-z0-9_<>,\s]+)`)
	mdHeadRe    = regexp.MustCompile(`^(#{1,3})\s+(.+)$`)
)

func genericOutline(ext, content string) []string {
	lines := strings.Split(content, "\n")
	var out []string
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		ln := i + 1
		switch ext {
		case ".ts", ".tsx", ".js", ".jsx", ".mjs":
			if m := tsOutlineRe.FindStringSubmatch(line); len(m) > 0 {
				out = append(out, fmt.Sprintf("%s [L%d]", trunc(strings.TrimSuffix(line, "{"), 100), ln))
			}
		case ".py":
			if strings.HasPrefix(raw, "def ") || strings.HasPrefix(raw, "async def ") || strings.HasPrefix(raw, "class ") ||
				strings.HasPrefix(raw, "    def ") || strings.HasPrefix(raw, "    async def ") {
				if m := pyOutlineRe.FindStringSubmatch(line); len(m) > 0 {
					out = append(out, fmt.Sprintf("%s %s [L%d]", m[1], trunc(m[2], 80), ln))
				}
			}
		case ".rs":
			if rsOutlineRe.MatchString(line) {
				out = append(out, fmt.Sprintf("%s [L%d]", trunc(strings.TrimSuffix(line, "{"), 100), ln))
			}
		case ".md":
			if m := mdHeadRe.FindStringSubmatch(line); len(m) > 0 {
				out = append(out, fmt.Sprintf("%s %s [L%d]", m[1], trunc(m[2], 80), ln))
			}
		default:
			if strings.HasPrefix(line, "class ") || strings.HasPrefix(line, "func ") || strings.HasPrefix(line, "def ") || strings.HasPrefix(line, "interface ") {
				out = append(out, fmt.Sprintf("%s [L%d]", trunc(strings.TrimSuffix(line, "{"), 100), ln))
			}
		}
	}
	return out
}
