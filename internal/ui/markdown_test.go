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
