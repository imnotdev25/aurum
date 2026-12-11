package ui

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	mdBoldRe   = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mdItalicRe = regexp.MustCompile(`(?:^|[^*])\*([^*\n]+)\*(?:[^*]|$)`)
	mdCodeRe   = regexp.MustCompile("`([^`\n]+)`")
	mdLinkRe   = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	mdNumRe    = regexp.MustCompile(`^(\d+)\.\s+(.*)$`)
)

// RenderMarkdown formats complete Markdown text for terminal display.
func RenderMarkdown(src string, width int) string {
	if !Color {
		return src
	}
	if width <= 0 {
		width = 88
	}
	var b strings.Builder
	s := NewMarkdownStream(&b, width)
	s.Write(src)
	s.Flush()
	return strings.TrimSuffix(b.String(), "\n")
}

// MarkdownStream parses and renders Markdown incrementally on the fly without
// cursor-rewrite (\r) hacks, handling split tokens across chunks cleanly.
type MarkdownStream struct {
	w           io.Writer
	width       int
	inCode      bool
	atLineStart bool
	codeLine    bool // already emitted "│ " prefix for current code line
	buf         strings.Builder
}

func NewMarkdownStream(w io.Writer, width int) *MarkdownStream {
	if width <= 0 {
		width = 88
	}
	return &MarkdownStream{w: w, width: width, atLineStart: true}
}

func (m *MarkdownStream) Write(delta string) {
	if delta == "" {
		return
	}
	delta = strings.ReplaceAll(delta, "\r", "")
	if !Color {
		fmt.Fprint(m.w, delta)
		return
	}
	for {
		nl := strings.IndexByte(delta, '\n')
		if nl < 0 {
			m.buf.WriteString(delta)
			m.drainPartial()
			return
		}
		m.buf.WriteString(delta[:nl])
		m.finishLine(true)
		delta = delta[nl+1:]
	}
}

func (m *MarkdownStream) Flush() {
	if m.buf.Len() > 0 {
		m.finishLine(false)
	}
	if m.inCode {
		m.inCode = false
		fmt.Fprintln(m.w, Dim("└"+strings.Repeat("─", min(m.width-4, 60))))
	}
}

// drainPartial emits safe, completed prefixes of the active line while holding
// incomplete markdown tokens (line-start markers, unclosed **, *, `, [).
func (m *MarkdownStream) drainPartial() {
	s := m.buf.String()
	if s == "" {
		return
	}
	if m.inCode {
		if m.atLineStart {
			// Hold until we know whether this line is a closing ``` fence.
			trim := strings.TrimLeft(s, " \t")
			if trim == "" || strings.HasPrefix("```", trim) || strings.HasPrefix(trim, "```") {
				return
			}
			m.atLineStart = false
			m.codeLine = true
			fmt.Fprint(m.w, Dim("│ ")+Cyan(s))
			m.buf.Reset()
			return
		}
		if m.codeLine {
			fmt.Fprint(m.w, Cyan(s))
			m.buf.Reset()
		}
		return
	}

	if m.atLineStart {
		trim := strings.TrimLeft(s, " \t")
		if trim == "" {
			return
		}
		// Hold block-level prefixes until newline or until proven non-block.
		if mayBeBlockPrefix(trim) {
			return
		}
		m.atLineStart = false
	}

	// Emit up to the first unclosed inline delimiter (*, `, [), keeping safe tail buffered.
	cut := safeInlineCut(s)
	if cut <= 0 {
		return
	}
	emit := s[:cut]
	rest := s[cut:]
	fmt.Fprint(m.w, renderInline(emit))
	m.buf.Reset()
	m.buf.WriteString(rest)
}

func (m *MarkdownStream) finishLine(newline bool) {
	s := m.buf.String()
	m.buf.Reset()
	defer func() {
		if newline {
			m.atLineStart = true
			m.codeLine = false
		}
	}()

	if !Color {
		if newline {
			fmt.Fprintln(m.w, s)
		} else {
			fmt.Fprint(m.w, s)
		}
		return
	}
	if m.codeLine {
		fmt.Fprint(m.w, Cyan(s))
		if newline {
			fmt.Fprintln(m.w)
		}
		return
	}
	var out string
	if m.atLineStart {
		out = m.renderFullLine(s)
	} else {
		out = renderInline(s)
	}
	if newline {
		fmt.Fprintln(m.w, out)
	} else {
		fmt.Fprint(m.w, out)
	}
}

func mayBeBlockPrefix(trim string) bool {
	if strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, "`") ||
		strings.HasPrefix(trim, ">") || strings.HasPrefix(trim, "-") ||
		strings.HasPrefix(trim, "*") || strings.HasPrefix(trim, "_") {
		// If it's a heading/fence/blockquote/hr/list, wait for newline so the full line styles cleanly.
		return true
	}
	if trim[0] >= '0' && trim[0] <= '9' && len(trim) < 6 {
		return true
	}
	return false
}

// safeInlineCut finds the longest prefix of s with no unclosed `, *, or [ marker.
func safeInlineCut(s string) int {
	// If there is an open inline marker anywhere, only emit before the earliest unclosed one.
	inCode := false
	codeStart := -1
	boldStart := -1
	linkStart := -1

	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '`':
			if !inCode {
				inCode = true
				codeStart = i
			} else {
				inCode = false
				codeStart = -1
			}
		case '[':
			if !inCode && linkStart < 0 {
				linkStart = i
			}
		case ')':
			if !inCode && linkStart >= 0 {
				linkStart = -1
			}
		case '*':
			if !inCode {
				if boldStart < 0 {
					boldStart = i
				} else if i+1 < len(s) && s[i+1] == '*' && i > boldStart+1 {
					i++
					boldStart = -1
				} else if boldStart >= 0 && i > boldStart && s[boldStart:boldStart+1] == "*" && (boldStart+1 >= len(s) || s[boldStart+1] != '*') {
					boldStart = -1
				}
			}
		}
	}
	cut := len(s)
	for _, idx := range []int{codeStart, boldStart, linkStart} {
		if idx >= 0 && idx < cut {
			cut = idx
		}
	}
	// Avoid splitting a multi-byte UTF-8 rune.
	for cut > 0 && cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return cut
}

func (m *MarkdownStream) renderFullLine(line string) string {
	trim := strings.TrimSpace(line)
	if strings.HasPrefix(trim, "```") {
		if !m.inCode {
			m.inCode = true
			lang := strings.TrimSpace(strings.TrimPrefix(trim, "```"))
			label := "─"
			if lang != "" {
				label = "─ " + lang + " "
			}
			pad := max(4, min(m.width-4, 60)-utf8.RuneCountInString(label))
			return Dim("┌" + label + strings.Repeat("─", pad))
		}
		m.inCode = false
		return Dim("└" + strings.Repeat("─", min(m.width-4, 60)))
	}
	if m.inCode {
		return Dim("│ ") + Cyan(line)
	}
	switch {
	case trim == "---" || trim == "***" || trim == "___":
		return Dim(strings.Repeat("─", min(m.width-4, 60)))
	case strings.HasPrefix(trim, "#### "):
		return Amber(Bold(renderInline(strings.TrimPrefix(trim, "#### "))))
	case strings.HasPrefix(trim, "### "):
		return Amber(Bold(renderInline(strings.TrimPrefix(trim, "### "))))
	case strings.HasPrefix(trim, "## "):
		return Gold(Bold(renderInline(strings.TrimPrefix(trim, "## "))))
	case strings.HasPrefix(trim, "# "):
		return Gold(Bold(renderInline(strings.TrimPrefix(trim, "# "))))
	case strings.HasPrefix(trim, "> "):
		return Amber("│ ") + Dim(renderInline(strings.TrimPrefix(trim, "> ")))
	case strings.HasPrefix(trim, "- ") || strings.HasPrefix(trim, "* "):
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		return strings.Repeat(" ", indent) + Gold("• ") + renderInline(trim[2:])
	default:
		if num := mdNumRe.FindStringSubmatch(trim); len(num) == 3 {
			indent := len(line) - len(strings.TrimLeft(line, " \t"))
			return strings.Repeat(" ", indent) + Gold(num[1]+". ") + renderInline(num[2])
		}
		return renderInline(line)
	}
}

func renderInline(s string) string {
	if !Color {
		return s
	}
	var codes []string
	s = mdCodeRe.ReplaceAllStringFunc(s, func(m string) string {
		inner := m[1 : len(m)-1]
		idx := len(codes)
		codes = append(codes, Cyan(inner))
		return fmt.Sprintf("\x00C%d\x00", idx)
	})
	s = mdLinkRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := mdLinkRe.FindStringSubmatch(m)
		if len(parts) != 3 {
			return m
		}
		return Bold(parts[1]) + " " + Dim("("+parts[2]+")")
	})
	s = mdBoldRe.ReplaceAllStringFunc(s, func(m string) string {
		return Bold(m[2 : len(m)-2])
	})
	s = mdItalicRe.ReplaceAllStringFunc(s, func(m string) string {
		i := strings.IndexByte(m, '*')
		j := strings.LastIndexByte(m, '*')
		if i < 0 || j <= i {
			return m
		}
		return m[:i] + "\033[3m" + m[i+1:j] + "\033[0m" + m[j+1:]
	})
	for i, c := range codes {
		s = strings.ReplaceAll(s, fmt.Sprintf("\x00C%d\x00", i), c)
	}
	return s
}
