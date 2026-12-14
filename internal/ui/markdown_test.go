package ui

import (
	"strings"
	"testing"
)

func TestRenderMarkdownWithColor(t *testing.T) {
	prev := Color
	Color = true
	defer func() { Color = prev }()

	in := "# Title\n\n- item **bold** and `code` [docs](https://example.com)\n\n```go\nfunc main() {}\n```"
	out := RenderMarkdown(in, 80)
	for _, want := range []string{"Title", "• ", "bold", "code", "https://example.com", "─ go", "func main() {}"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "\033[") {
		t.Fatal("expected ANSI formatting when Color=true")
	}

	Color = false
	if plain := RenderMarkdown(in, 80); plain != in {
		t.Fatalf("expected raw markdown when Color=false, got:\n%s", plain)
	}
}

func TestMarkdownStreamSplitsTokensAcrossChunks(t *testing.T) {
	prev := Color
	Color = true
	defer func() { Color = prev }()

	var out strings.Builder
	ms := NewMarkdownStream(&out, 80)
	chunks := []string{"## Hea", "ding\n", "Use **bo", "ld** and `co", "de`\n```g", "o\nx := 1\n``", "`\n"}
	for _, c := range chunks {
		ms.Write(c)
	}
	ms.Flush()
	got := out.String()
	for _, want := range []string{"Heading", "bold", "code", "─ go", "x := 1", "└"} {
		if !strings.Contains(got, want) {
			t.Fatalf("stream missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "## ") || strings.Contains(got, "**") {
		t.Fatalf("expected markdown syntax to be rendered, got:\n%s", got)
	}
}

func stripTestANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || s[j] == ';') {
				j++
			}
			if j < len(s) && s[j] == 'm' {
				i = j
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func TestRenderMarkdownTablesAndAlignment(t *testing.T) {
	prev := Color
	Color = true
	defer func() { Color = prev }()

	in := strings.Join([]string{
		"| Feature | Status | Notes | Count |",
		"| :--- | :---: | :--- | ---: |",
		"| **Tables** | `ready` | Includes [docs](https://example.com) and `a\\|b` | 42 |",
		"| *Streaming* | ok | ~~old~~ ***new*** | 7 |",
	}, "\n")

	got := RenderMarkdown(in, 120)
	plain := stripTestANSI(got)

	for _, want := range []string{"┌", "┬", "┐", "├", "┼", "┤", "└", "┴", "┘", "Feature", "Tables", "ready", "a|b", "https://example.com", "Streaming", "new", "42", "7"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected table output to contain %q, got:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "| :--- |") || strings.Contains(plain, "**Tables**") || strings.Contains(plain, "~~old~~") || strings.Contains(plain, "***new***") {
		t.Fatalf("raw markdown markers leaked into rendered table:\n%s", plain)
	}

	// Verify every rendered box line has identical visible rune width (ANSI-aware padding).
	lines := strings.Split(plain, "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 table lines (top, hdr, sep, 2 rows, bottom), got %d:\n%s", len(lines), plain)
	}
	wantWidth := len([]rune(lines[0]))
	for i, ln := range lines {
		if gotW := len([]rune(ln)); gotW != wantWidth {
			t.Fatalf("table line %d width mismatch: got %d want %d\nline: %q\nfull:\n%s", i, gotW, wantWidth, ln, plain)
		}
	}
}

func TestRenderMarkdownTableWithoutOuterPipesAndWrapping(t *testing.T) {
	prev := Color
	Color = true
	defer func() { Color = prev }()

	in := strings.Join([]string{
		"Col A | Col B",
		"--- | ---:",
		"alpha | 1",
		"very long description inside narrow column | 999",
	}, "\n")

	got := RenderMarkdown(in, 36)
	plain := stripTestANSI(got)
	if !strings.Contains(plain, "Col A") || !strings.Contains(plain, "999") || !strings.Contains(plain, "┌") {
		t.Fatalf("expected borderless-pipe table to render as table, got:\n%s", plain)
	}
	for i, ln := range strings.Split(plain, "\n") {
		if w := len([]rune(ln)); w > 36 {
			t.Fatalf("line %d exceeded max width 36 (width=%d): %q", i, w, ln)
		}
	}
}

func TestMarkdownStreamTableSplitAcrossChunks(t *testing.T) {
	prev := Color
	Color = true
	defer func() { Color = prev }()

	var sb strings.Builder
	s := NewMarkdownStream(&sb, 100)
	chunks := []string{
		"Intro paragraph.\n\n| Na",
		"me | Rol",
		"e |\n|---|",
		"---|\n| Al",
		"ice | **Adm",
		"in** |\n| Bob | `de",
		"v` |\n\nOutro ",
		"text.",
	}
	for _, c := range chunks {
		s.Write(c)
	}
	s.Flush()

	plain := stripTestANSI(sb.String())
	for _, want := range []string{"Intro paragraph.", "┌", "Alice", "Admin", "Bob", "dev", "└", "Outro text."} {
		if !strings.Contains(plain, want) {
			t.Fatalf("streamed table missing %q in:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "|---|---|") || strings.Contains(plain, "**") {
		t.Fatalf("raw markdown syntax leaked in streamed table:\n%s", plain)
	}
}

func TestRenderMarkdownAllConstructs(t *testing.T) {
	prev := Color
	Color = true
	defer func() { Color = prev }()

	in := strings.Join([]string{
		"# H1",
		"## H2",
		"### H3",
		"#### H4",
		"##### H5",
		"###### H6 ##",
		"",
		"+ Plus item",
		"  * Nested item",
		"1. First ordered",
		"2) Second ordered",
		"- [ ] Todo item",
		"- [x] Done item",
		"",
		"> Quote line with __bold__ and _italic_ and `my_var_name` and my_snake_case",
		">> Nested quote with ![pic](https://img.example/a.png) and <https://auto.example>",
		"",
		"Escaped \\*literal\\* and ``double `tick` span`` and 2 * 3 * 4 and ~~gone~~ and ***all***",
		"",
		"---",
		"",
		"~~~python",
		"print('hello')",
		"~~~",
	}, "\n")

	got := RenderMarkdown(in, 90)
	plain := stripTestANSI(got)

	for _, want := range []string{
		"H1", "H2", "H3", "H4", "H5", "H6",
		"• Plus item", "◦ Nested item",
		"1. First ordered", "2) Second ordered",
		"☐ Todo item", "☑ Done item",
		"│ Quote line with bold and italic and my_var_name and my_snake_case",
		"│ │ Nested quote with [img: pic] (https://img.example/a.png) and https://auto.example",
		"Escaped *literal* and double `tick` span and 2 * 3 * 4 and gone and all",
		"────",
		"─ python", "print('hello')", "└",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in rendered markdown:\n%s", want, plain)
		}
	}
	for _, unwanted := range []string{"##### ", "###### ", "##\n", "__bold__", "_italic_", "~~gone~~", "***all***", "~~~python"} {
		if strings.Contains(plain, unwanted) {
			t.Fatalf("unexpected raw syntax %q in rendered markdown:\n%s", unwanted, plain)
		}
	}

	// Color=false must return verbatim input in both RenderMarkdown and MarkdownStream.
	Color = false
	if verbatim := RenderMarkdown(in, 90); verbatim != in {
		t.Fatalf("expected verbatim output when Color=false")
	}
	var sb strings.Builder
	ms := NewMarkdownStream(&sb, 90)
	ms.Write(in)
	ms.Flush()
	if sb.String() != in {
		t.Fatalf("expected verbatim stream output when Color=false")
	}
}
