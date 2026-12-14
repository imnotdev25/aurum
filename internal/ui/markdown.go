package ui

import (
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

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

// MarkdownStream renders Markdown incrementally as deltas arrive.
type MarkdownStream struct {
	w                io.Writer
	width            int
	inCode           bool
	fenceChar        rune
	fenceLen         int
	atLineStart      bool
	codeLine         bool // already emitted "│ " prefix for current code line
	hasPendingHeader bool
	pendingHeader    string
	tableRows        []string
	buf              strings.Builder
}

// NewMarkdownStream creates a streaming Markdown formatter targeting w.
func NewMarkdownStream(w io.Writer, width int) *MarkdownStream {
	if width <= 0 {
		width = 88
	}
	return &MarkdownStream{
		w:           w,
		width:       width,
		atLineStart: true,
	}
}

// Write ingests the next chunk of Markdown text and emits safe, styled output.
func (m *MarkdownStream) Write(delta string) {
	if !Color {
		_, _ = io.WriteString(m.w, delta)
		return
	}
	for i := 0; i < len(delta); i++ {
		ch := delta[i]
		if ch == '\n' {
			line := strings.TrimSuffix(m.buf.String(), "\r")
			m.buf.Reset()
			m.finishLine(line)
			continue
		}
		m.buf.WriteByte(ch)
	}
	m.drainPartial()
}

// Flush renders any remaining buffered characters at the end of a stream.
func (m *MarkdownStream) Flush() {
	if !Color {
		return
	}
	if m.buf.Len() > 0 {
		line := strings.TrimSuffix(m.buf.String(), "\r")
		m.buf.Reset()
		m.finishLine(line)
	}
	if len(m.tableRows) > 0 {
		m.flushTable()
	}
	if m.hasPendingHeader {
		hdr := m.pendingHeader
		m.hasPendingHeader = false
		m.pendingHeader = ""
		m.emitNonTableLine(hdr)
	}
	if m.inCode {
		_, _ = io.WriteString(m.w, Dim("└"+strings.Repeat("─", 24))+"\n")
		m.inCode = false
		m.fenceChar = 0
		m.fenceLen = 0
	}
}

func (m *MarkdownStream) drainPartial() {
	if m.buf.Len() == 0 {
		return
	}
	// Do not flush partial lines while resolving a potential or active table.
	if m.hasPendingHeader || len(m.tableRows) > 0 {
		return
	}
	s := m.buf.String()
	if m.inCode {
		if m.atLineStart {
			trim := strings.TrimLeft(s, " \t")
			if couldBeClosingFence(trim, m.fenceChar, m.fenceLen) {
				return
			}
			m.atLineStart = false
			m.codeLine = true
			_, _ = io.WriteString(m.w, Dim("│ "))
		}
		// Keep a tiny tail so a trailing \r stays paired with \n.
		if strings.HasSuffix(s, "\r") {
			emit := s[:len(s)-1]
			if emit != "" {
				_, _ = io.WriteString(m.w, emit)
			}
			m.buf.Reset()
			m.buf.WriteByte('\r')
			return
		}
		_, _ = io.WriteString(m.w, s)
		m.buf.Reset()
		return
	}
	// If the current line could still turn into a GFM table row on '\n', buffer it.
	if strings.ContainsRune(s, '|') || mayBeBlockPrefix(s) {
		return
	}
	if strings.HasSuffix(s, "\r") {
		return
	}
	cut := safeInlineCut(s)
	if cut <= 0 {
		return
	}
	m.atLineStart = false
	_, _ = io.WriteString(m.w, renderInline(s[:cut]))
	rem := s[cut:]
	m.buf.Reset()
	m.buf.WriteString(rem)
}

func (m *MarkdownStream) finishLine(line string) {
	if m.inCode {
		if isClosingFence(line, m.fenceChar, m.fenceLen) {
			if m.codeLine {
				_, _ = io.WriteString(m.w, "\n")
			}
			_, _ = io.WriteString(m.w, Dim("└"+strings.Repeat("─", 24))+"\n")
			m.inCode = false
			m.fenceChar = 0
			m.fenceLen = 0
			m.codeLine = false
			m.atLineStart = true
			return
		}
		if !m.codeLine {
			_, _ = io.WriteString(m.w, Dim("│ "))
		}
		_, _ = io.WriteString(m.w, line+"\n")
		m.codeLine = false
		m.atLineStart = true
		return
	}

	if !m.atLineStart {
		// Partial inline text was already emitted for this line.
		_, _ = io.WriteString(m.w, renderInline(line)+"\n")
		m.atLineStart = true
		return
	}

	// Table buffering state machine (only entered when atLineStart == true).
	if len(m.tableRows) > 0 {
		if isTableContinuation(line) {
			m.tableRows = append(m.tableRows, line)
			if len(m.tableRows) >= 250 {
				m.flushTable()
			}
			m.atLineStart = true
			return
		}
		m.flushTable()
	}

	if m.hasPendingHeader {
		hdr := m.pendingHeader
		m.hasPendingHeader = false
		m.pendingHeader = ""
		if aligns, ok := parseTableAlignments(line); ok {
			hdrCells := splitTableCells(hdr)
			if len(hdrCells) == len(aligns) {
				m.tableRows = []string{hdr, line}
				m.atLineStart = true
				return
			}
		}
		m.emitNonTableLine(hdr)
	}

	if fChar, fLen, lang, ok := parseOpeningFence(line); ok {
		m.inCode = true
		m.fenceChar = fChar
		m.fenceLen = fLen
		m.codeLine = false
		m.atLineStart = true
		header := "─"
		if lang != "" {
			header = "─ " + lang
		}
		_, _ = io.WriteString(m.w, Dim(header)+"\n")
		return
	}

	if isTableHeaderCandidate(line) {
		m.hasPendingHeader = true
		m.pendingHeader = line
		m.atLineStart = true
		return
	}

	m.emitNonTableLine(line)
	m.atLineStart = true
}

func (m *MarkdownStream) emitNonTableLine(line string) {
	if fChar, fLen, lang, ok := parseOpeningFence(line); ok {
		m.inCode = true
		m.fenceChar = fChar
		m.fenceLen = fLen
		m.codeLine = false
		header := "─"
		if lang != "" {
			header = "─ " + lang
		}
		_, _ = io.WriteString(m.w, Dim(header)+"\n")
		return
	}
	_, _ = io.WriteString(m.w, renderFullLine(line, m.width)+"\n")
}

func (m *MarkdownStream) flushTable() {
	if len(m.tableRows) == 0 {
		return
	}
	out := renderTable(m.tableRows, m.width)
	m.tableRows = nil
	_, _ = io.WriteString(m.w, out+"\n")
}

func couldBeClosingFence(trim string, fChar rune, fLen int) bool {
	if trim == "" {
		return true
	}
	for _, r := range trim {
		if r != fChar {
			return false
		}
	}
	_ = fLen
	return true
}

func isClosingFence(line string, fChar rune, fLen int) bool {
	lead, rest := countLeadingSpaces(line)
	if lead > 3 {
		return false
	}
	count := 0
	i := 0
	for i < len(rest) {
		r, sz := utf8.DecodeRuneInString(rest[i:])
		if r != fChar {
			break
		}
		count++
		i += sz
	}
	if count < fLen {
		return false
	}
	return strings.TrimSpace(rest[i:]) == ""
}

func parseOpeningFence(line string) (rune, int, string, bool) {
	lead, rest := countLeadingSpaces(line)
	if lead > 3 || rest == "" {
		return 0, 0, "", false
	}
	first, _ := utf8.DecodeRuneInString(rest)
	if first != '`' && first != '~' {
		return 0, 0, "", false
	}
	count := 0
	i := 0
	for i < len(rest) {
		r, sz := utf8.DecodeRuneInString(rest[i:])
		if r != first {
			break
		}
		count++
		i += sz
	}
	if count < 3 {
		return 0, 0, "", false
	}
	info := strings.TrimSpace(rest[i:])
	if first == '`' && strings.ContainsRune(info, '`') {
		return 0, 0, "", false
	}
	if idx := strings.IndexAny(info, " \t"); idx >= 0 {
		info = info[:idx]
	}
	return first, count, info, true
}

func countLeadingSpaces(s string) (int, string) {
	spaces := 0
	i := 0
	for i < len(s) {
		if s[i] == ' ' {
			spaces++
			i++
		} else if s[i] == '\t' {
			spaces += 4
			i++
		} else {
			break
		}
	}
	return spaces, s[i:]
}

func mayBeBlockPrefix(s string) bool {
	trim := strings.TrimLeft(s, " \t")
	if trim == "" {
		return true
	}
	// Table row starting with pipe
	if strings.HasPrefix(trim, "|") {
		return true
	}
	// ATX Heading: 1..6 '#' either alone (still arriving) or followed by space/tab (full line needed)
	if strings.HasPrefix(trim, "#") {
		hashes := 0
		for hashes < len(trim) && trim[hashes] == '#' {
			hashes++
		}
		if hashes <= 6 && (hashes == len(trim) || trim[hashes] == ' ' || trim[hashes] == '\t') {
			return true
		}
	}
	// Code fence prefix
	if strings.HasPrefix(trim, "`") || strings.HasPrefix(trim, "~") {
		return true
	}
	// Blockquote (entire line is formatted with │ prefix)
	if strings.HasPrefix(trim, ">") {
		return true
	}
	// Horizontal rule, unordered list (- / * / +), or task list (- [ ] / - [x])
	if trim[0] == '-' || trim[0] == '*' || trim[0] == '_' || trim[0] == '+' {
		if isAllHRChars(trim) {
			return true
		}
		if (trim[0] == '-' || trim[0] == '*' || trim[0] == '+') && (len(trim) == 1 || trim[1] == ' ' || trim[1] == '\t') {
			return true
		}
	}
	// Ordered list prefix: digits followed by EOF, or digits + ('.' | ')') + (EOF | ' ' | '\t')
	if trim[0] >= '0' && trim[0] <= '9' {
		i := 0
		for i < len(trim) && i < 9 && trim[i] >= '0' && trim[i] <= '9' {
			i++
		}
		if i == len(trim) && i <= 8 {
			return true
		}
		if i < len(trim) && (trim[i] == '.' || trim[i] == ')') {
			if i+1 == len(trim) || trim[i+1] == ' ' || trim[i+1] == '\t' {
				return true
			}
		}
	}
	return false
}

func isAllHRChars(trim string) bool {
	var target byte
	for i := 0; i < len(trim); i++ {
		c := trim[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c != '-' && c != '*' && c != '_' {
			return false
		}
		if target == 0 {
			target = c
		} else if c != target {
			return false
		}
	}
	return target != 0
}

// safeInlineCut returns the longest prefix of s that contains no unclosed
// inline delimiter, link/image, escape, or code span.
func safeInlineCut(s string) int {
	n := len(s)
	if n == 0 {
		return 0
	}
	type openSpan struct {
		kind string
		pos  int
	}
	var stack []openSpan

	for i := 0; i < n; {
		c := s[i]
		if c == '\\' {
			if i+1 >= n {
				// Trailing backslash waiting for escaped character
				if len(stack) > 0 {
					return stack[0].pos
				}
				return i
			}
			i += 2
			continue
		}

		// Inline code span
		if c == '`' {
			ticks := 0
			for i+ticks < n && s[i+ticks] == '`' {
				ticks++
			}
			closePos := findClosingBackticks(s, i+ticks, ticks)
			if closePos < 0 {
				if len(stack) > 0 && stack[0].pos < i {
					return stack[0].pos
				}
				return i
			}
			i = closePos + ticks
			continue
		}

		// Link or image: ![alt](url) / [label](url) / <url>
		if c == '<' {
			if strings.HasPrefix(s[i:], "<http://") || strings.HasPrefix(s[i:], "<https://") || i+1 == n || strings.HasPrefix(s[i:], "<h") {
				closeIdx := strings.IndexByte(s[i+1:], '>')
				if closeIdx < 0 {
					if len(stack) > 0 && stack[0].pos < i {
						return stack[0].pos
					}
					return i
				}
				i = i + 1 + closeIdx + 1
				continue
			}
		}

		if c == '!' {
			if i+1 == n {
				if len(stack) > 0 && stack[0].pos < i {
					return stack[0].pos
				}
				return i
			}
			if s[i+1] == '[' {
				endIdx, ok := matchCompleteLink(s, i+1)
				if !ok {
					if len(stack) > 0 && stack[0].pos < i {
						return stack[0].pos
					}
					return i
				}
				i = endIdx
				continue
			}
			i++
			continue
		}

		if c == '[' {
			endIdx, ok := matchCompleteLink(s, i)
			if !ok {
				if len(stack) > 0 && stack[0].pos < i {
					return stack[0].pos
				}
				return i
			}
			i = endIdx
			continue
		}

		// Strikethrough ~~
		if c == '~' {
			if i+1 < n && s[i+1] == '~' {
				if len(stack) > 0 && stack[len(stack)-1].kind == "~~" {
					stack = stack[:len(stack)-1]
				} else {
					stack = append(stack, openSpan{kind: "~~", pos: i})
				}
				i += 2
				continue
			}
			if i+1 == n {
				if len(stack) > 0 && stack[0].pos < i {
					return stack[0].pos
				}
				return i
			}
			i++
			continue
		}

		// Emphasis: * / ** / *** or _ / __ / ___
		if c == '*' || c == '_' {
			run := 0
			for i+run < n && s[i+run] == c {
				run++
			}
			// If delimiter sits at end of chunk, hold it so we don't misclassify * vs **
			if i+run == n {
				if len(stack) > 0 && stack[0].pos < i {
					return stack[0].pos
				}
				return i
			}
			if run <= 3 {
				kind := strings.Repeat(string(c), run)
				if len(stack) > 0 && stack[len(stack)-1].kind == kind && canCloseEmphasis(s, i, run, c) {
					stack = stack[:len(stack)-1]
					i += run
					continue
				}
				if canOpenEmphasis(s, i, run, c) {
					stack = append(stack, openSpan{kind: kind, pos: i})
					i += run
					continue
				}
			}
			i += run
			continue
		}

		_, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
	}

	if len(stack) > 0 {
		return stack[0].pos
	}
	return n
}

func matchCompleteLink(s string, bracketPos int) (int, bool) {
	labelEnd, ok := findMatchingBracket(s, bracketPos)
	if !ok {
		return 0, false
	}
	// If ']' is the very last char of chunk, wait for '(' check on next delta
	if labelEnd+1 >= len(s) {
		return 0, false
	}
	if s[labelEnd+1] != '(' {
		// Just literal [text], not a link
		return labelEnd + 1, true
	}
	urlEnd, ok := findMatchingParen(s, labelEnd+1)
	if !ok {
		return 0, false
	}
	return urlEnd + 1, true
}

func renderFullLine(line string, width int) string {
	// Horizontal rule (must check before unordered list so "* * *" or "- - -" is HR)
	if isHorizontalRule(line) {
		ruleWidth := width - 4
		if ruleWidth <= 0 || ruleWidth > 48 {
			ruleWidth = 48
		}
		return Dim(strings.Repeat("─", ruleWidth))
	}

	// Blockquotes (supports nested >, >>, > >, etc.)
	if depth, body, ok := parseBlockquote(line); ok {
		var prefix strings.Builder
		for d := 0; d < depth; d++ {
			prefix.WriteString(Dim("│ "))
		}
		if strings.TrimSpace(body) == "" {
			return strings.TrimRight(prefix.String(), " ")
		}
		return prefix.String() + renderFullLine(body, max(20, width-depth*2))
	}

	// ATX Headings (# .. ######)
	if level, heading, ok := parseATXHeading(line); ok {
		rendered := renderInline(heading)
		switch level {
		case 1:
			return Bold(Gold(rendered))
		case 2:
			return Bold(Amber(rendered))
		case 3:
			return Bold(Cyan(rendered))
		default:
			return Bold(rendered)
		}
	}

	// Lists (task lists, unordered lists -, *, +, ordered lists 1. / 1))
	leadSpaces, rest := countLeadingSpaces(line)
	indentStr := strings.Repeat("  ", leadSpaces/2)

	if len(rest) >= 6 && (rest[0] == '-' || rest[0] == '*' || rest[0] == '+') && (rest[1] == ' ' || rest[1] == '\t') {
		afterBullet := strings.TrimLeft(rest[1:], " \t")
		if strings.HasPrefix(afterBullet, "[ ] ") || afterBullet == "[ ]" {
			item := strings.TrimSpace(strings.TrimPrefix(afterBullet, "[ ]"))
			return indentStr + Dim("☐ ") + renderInline(item)
		}
		if strings.HasPrefix(afterBullet, "[x] ") || strings.HasPrefix(afterBullet, "[X] ") || afterBullet == "[x]" || afterBullet == "[X]" {
			item := strings.TrimSpace(afterBullet[3:])
			return indentStr + Green("☑ ") + renderInline(item)
		}
	}

	if len(rest) >= 2 && (rest[0] == '-' || rest[0] == '*' || rest[0] == '+') && (rest[1] == ' ' || rest[1] == '\t') {
		bullet := "• "
		if leadSpaces >= 2 {
			bullet = "◦ "
		}
		return indentStr + Cyan(bullet) + renderInline(strings.TrimLeft(rest[1:], " \t"))
	}

	if numPrefix, body, ok := parseOrderedListItem(rest); ok {
		return indentStr + Cyan(numPrefix+" ") + renderInline(body)
	}

	return renderInline(line)
}

func isHorizontalRule(line string) bool {
	lead, rest := countLeadingSpaces(line)
	if lead > 3 {
		return false
	}
	trim := strings.TrimSpace(rest)
	if trim == "" {
		return false
	}
	var marker byte
	count := 0
	for i := 0; i < len(trim); i++ {
		c := trim[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c != '-' && c != '*' && c != '_' {
			return false
		}
		if marker == 0 {
			marker = c
		} else if c != marker {
			return false
		}
		count++
	}
	return count >= 3
}

func parseBlockquote(line string) (int, string, bool) {
	lead, rest := countLeadingSpaces(line)
	if lead > 3 || !strings.HasPrefix(rest, ">") {
		return 0, "", false
	}
	depth := 0
	cur := rest
	for {
		cur = strings.TrimLeft(cur, " ")
		if !strings.HasPrefix(cur, ">") {
			break
		}
		depth++
		cur = cur[1:]
		if strings.HasPrefix(cur, " ") {
			cur = cur[1:]
		}
	}
	if depth == 0 {
		return 0, "", false
	}
	return depth, cur, true
}

func parseATXHeading(line string) (int, string, bool) {
	lead, rest := countLeadingSpaces(line)
	if lead > 3 || !strings.HasPrefix(rest, "#") {
		return 0, "", false
	}
	level := 0
	for level < len(rest) && rest[level] == '#' {
		level++
	}
	if level < 1 || level > 6 {
		return 0, "", false
	}
	if level < len(rest) && rest[level] != ' ' && rest[level] != '\t' {
		return 0, "", false
	}
	content := strings.TrimSpace(rest[level:])
	// CommonMark optional closing sequence of '#' preceded by whitespace
	trimmedRight := strings.TrimRight(content, "#")
	if trimmedRight != content && (trimmedRight == "" || strings.HasSuffix(trimmedRight, " ") || strings.HasSuffix(trimmedRight, "\t")) {
		content = strings.TrimSpace(trimmedRight)
	}
	return level, content, true
}

func parseOrderedListItem(rest string) (string, string, bool) {
	i := 0
	for i < len(rest) && i < 9 && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i == 0 || i+1 >= len(rest) {
		return "", "", false
	}
	if rest[i] != '.' && rest[i] != ')' {
		return "", "", false
	}
	if rest[i+1] != ' ' && rest[i+1] != '\t' {
		return "", "", false
	}
	return rest[:i+1], strings.TrimLeft(rest[i+1:], " \t"), true
}

// --- Table detection & rendering ---

type tableAlign int

const (
	alignLeft tableAlign = iota
	alignCenter
	alignRight
)

func isTableHeaderCandidate(line string) bool {
	trim := strings.TrimSpace(line)
	if trim == "" {
		return false
	}
	if isHorizontalRule(line) || isNonTableBlock(line) {
		return false
	}
	if _, ok := parseTableAlignments(line); ok {
		return false
	}
	return containsUnescapedPipe(trim)
}

func isTableContinuation(line string) bool {
	trim := strings.TrimSpace(line)
	if trim == "" {
		return false
	}
	if _, _, _, ok := parseOpeningFence(line); ok {
		return false
	}
	if strings.HasPrefix(trim, "|") {
		return true
	}
	if isHorizontalRule(line) || isNonTableBlock(line) {
		return false
	}
	return containsUnescapedPipe(trim)
}

func isNonTableBlock(line string) bool {
	if _, _, ok := parseATXHeading(line); ok {
		return true
	}
	if _, _, ok := parseBlockquote(line); ok {
		return true
	}
	_, rest := countLeadingSpaces(line)
	if len(rest) >= 2 && (rest[0] == '-' || rest[0] == '*' || rest[0] == '+') && (rest[1] == ' ' || rest[1] == '\t') {
		return true
	}
	if _, _, ok := parseOrderedListItem(rest); ok {
		return true
	}
	return false
}

func containsUnescapedPipe(s string) bool {
	inBacktick := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '`' {
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			if inBacktick == 0 {
				inBacktick = ticks
			} else if inBacktick == ticks {
				inBacktick = 0
			}
			i += ticks - 1
			continue
		}
		if s[i] == '|' && inBacktick == 0 {
			return true
		}
	}
	return false
}

func splitTableCells(line string) []string {
	s := strings.TrimSpace(line)
	if strings.HasPrefix(s, "|") {
		s = s[1:]
	}
	if strings.HasSuffix(s, "|") && !isEscapedTrailingPipe(s) {
		s = s[:len(s)-1]
	}
	var cells []string
	var cur strings.Builder
	inBacktick := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) && s[i+1] == '|' {
			cur.WriteByte('|')
			i++
			continue
		}
		if c == '`' {
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			if inBacktick == 0 {
				inBacktick = ticks
			} else if inBacktick == ticks {
				inBacktick = 0
			}
			cur.WriteString(s[i : i+ticks])
			i += ticks - 1
			continue
		}
		if c == '|' && inBacktick == 0 {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	return cells
}

func isEscapedTrailingPipe(s string) bool {
	if !strings.HasSuffix(s, "|") {
		return false
	}
	backslashes := 0
	for i := len(s) - 2; i >= 0 && s[i] == '\\'; i-- {
		backslashes++
	}
	return backslashes%2 == 1
}

func parseTableAlignments(line string) ([]tableAlign, bool) {
	if !containsUnescapedPipe(line) {
		return nil, false
	}
	cells := splitTableCells(line)
	if len(cells) == 0 {
		return nil, false
	}
	aligns := make([]tableAlign, 0, len(cells))
	for _, cell := range cells {
		if cell == "" {
			return nil, false
		}
		leftColon := strings.HasPrefix(cell, ":")
		rightColon := strings.HasSuffix(cell, ":")
		core := cell
		if leftColon {
			core = core[1:]
		}
		if rightColon {
			if core == "" {
				return nil, false
			}
			core = core[:len(core)-1]
		}
		if core == "" {
			return nil, false
		}
		for i := 0; i < len(core); i++ {
			if core[i] != '-' {
				return nil, false
			}
		}
		switch {
		case leftColon && rightColon:
			aligns = append(aligns, alignCenter)
		case rightColon:
			aligns = append(aligns, alignRight)
		default:
			aligns = append(aligns, alignLeft)
		}
	}
	return aligns, true
}

func renderTable(rows []string, width int) string {
	if len(rows) < 2 {
		return strings.Join(rows, "\n")
	}
	aligns, ok := parseTableAlignments(rows[1])
	if !ok || len(aligns) == 0 {
		var out []string
		for _, r := range rows {
			out = append(out, renderFullLine(r, width))
		}
		return strings.Join(out, "\n")
	}

	numCols := len(aligns)
	headerRaw := normalizeRowCells(splitTableCells(rows[0]), numCols)
	headerStyled := make([]string, numCols)
	colWidths := make([]int, numCols)
	for c := 0; c < numCols; c++ {
		headerStyled[c] = Bold(renderInline(headerRaw[c]))
		w := visibleWidth(headerStyled[c])
		if w < 1 {
			w = 1
		}
		colWidths[c] = w
	}

	bodyStyled := make([][]string, 0, len(rows)-2)
	for _, r := range rows[2:] {
		rawCells := normalizeRowCells(splitTableCells(r), numCols)
		styledRow := make([]string, numCols)
		for c := 0; c < numCols; c++ {
			styledRow[c] = renderInline(rawCells[c])
			w := visibleWidth(styledRow[c])
			if w > colWidths[c] {
				colWidths[c] = w
			}
		}
		bodyStyled = append(bodyStyled, styledRow)
	}

	// Shrink wide columns cleanly if total table exceeds terminal width.
	borderOverhead := 3*numCols + 1
	if width > 0 && borderOverhead+numCols*4 <= width {
		totalText := 0
		for _, w := range colWidths {
			totalText += w
		}
		maxText := width - borderOverhead
		if totalText > maxText {
			shrinkColumnWidths(colWidths, maxText)
		}
	}

	var b strings.Builder
	b.WriteString(renderTableBorder("┌", "┬", "┐", colWidths))
	b.WriteByte('\n')
	b.WriteString(renderTableRow(headerStyled, colWidths, aligns))
	b.WriteByte('\n')
	b.WriteString(renderTableBorder("├", "┼", "┤", colWidths))
	for _, row := range bodyStyled {
		b.WriteByte('\n')
		b.WriteString(renderTableRow(row, colWidths, aligns))
	}
	b.WriteByte('\n')
	b.WriteString(renderTableBorder("└", "┴", "┘", colWidths))
	return b.String()
}

func normalizeRowCells(cells []string, numCols int) []string {
	out := make([]string, numCols)
	for i := 0; i < numCols && i < len(cells); i++ {
		out[i] = cells[i]
	}
	return out
}

func shrinkColumnWidths(colWidths []int, maxTotal int) {
	// Greedily trim the widest columns above 4 runes until sum fits maxTotal.
	for {
		sum := 0
		maxIdx := -1
		maxVal := 0
		for i, w := range colWidths {
			sum += w
			if w > maxVal {
				maxVal = w
				maxIdx = i
			}
		}
		if sum <= maxTotal || maxIdx < 0 || maxVal <= 4 {
			return
		}
		colWidths[maxIdx]--
	}
}

func renderTableBorder(left, mid, right string, colWidths []int) string {
	var b strings.Builder
	b.WriteString(left)
	for i, w := range colWidths {
		b.WriteString(strings.Repeat("─", w+2))
		if i+1 < len(colWidths) {
			b.WriteString(mid)
		}
	}
	b.WriteString(right)
	return Dim(b.String())
}

func renderTableRow(cells []string, colWidths []int, aligns []tableAlign) string {
	wrappedCells := make([][]string, len(cells))
	maxLines := 1
	for c, cell := range cells {
		lines := wrapANSI(cell, colWidths[c])
		if len(lines) == 0 {
			lines = []string{""}
		}
		wrappedCells[c] = lines
		if len(lines) > maxLines {
			maxLines = len(lines)
		}
	}

	var b strings.Builder
	for lineIdx := 0; lineIdx < maxLines; lineIdx++ {
		if lineIdx > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(Dim("│"))
		for c := range cells {
			txt := ""
			if lineIdx < len(wrappedCells[c]) {
				txt = wrappedCells[c][lineIdx]
			}
			padded := padAligned(txt, colWidths[c], aligns[c])
			b.WriteByte(' ')
			b.WriteString(padded)
			b.WriteByte(' ')
			b.WriteString(Dim("│"))
		}
	}
	return b.String()
}

func padAligned(s string, width int, align tableAlign) string {
	vis := visibleWidth(s)
	if vis >= width {
		return s
	}
	pad := width - vis
	switch align {
	case alignRight:
		return strings.Repeat(" ", pad) + s
	case alignCenter:
		left := pad / 2
		right := pad - left
		return strings.Repeat(" ", left) + s + strings.Repeat(" ", right)
	default:
		return s + strings.Repeat(" ", pad)
	}
}

// wrapANSI wraps an ANSI-styled string to fit within maxWidth visible columns,
// preserving and cleanly resetting SGR codes across line breaks.
func wrapANSI(s string, maxWidth int) []string {
	if maxWidth <= 0 || visibleWidth(s) <= maxWidth {
		return []string{s}
	}
	// Tokenize into ANSI sequences and printable runes.
	type unit struct {
		ansi string
		r    rune
	}
	var units []unit
	for i := 0; i < len(s); {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			loc := ansiEscapeRe.FindStringIndex(s[i:])
			if loc != nil && loc[0] == 0 {
				units = append(units, unit{ansi: s[i : i+loc[1]]})
				i += loc[1]
				continue
			}
		}
		r, sz := utf8.DecodeRuneInString(s[i:])
		units = append(units, unit{r: r})
		i += sz
	}

	var lines []string
	var cur strings.Builder
	var activeCodes []string
	curWidth := 0

	flushLine := func() {
		if len(activeCodes) > 0 {
			cur.WriteString("\033[0m")
		}
		lines = append(lines, cur.String())
		cur.Reset()
		for _, code := range activeCodes {
			cur.WriteString(code)
		}
		curWidth = 0
	}

	for _, u := range units {
		if u.ansi != "" {
			cur.WriteString(u.ansi)
			if u.ansi == "\033[0m" || u.ansi == "\x1b[0m" {
				activeCodes = nil
			} else {
				activeCodes = append(activeCodes, u.ansi)
			}
			continue
		}
		rw := runeDisplayWidth(u.r)
		if curWidth+rw > maxWidth && curWidth > 0 {
			// Trim trailing space when breaking cleanly on whitespace.
			if u.r == ' ' {
				flushLine()
				continue
			}
			flushLine()
		}
		cur.WriteRune(u.r)
		curWidth += rw
	}
	if curWidth > 0 || len(lines) == 0 {
		if len(activeCodes) > 0 {
			cur.WriteString("\033[0m")
		}
		lines = append(lines, cur.String())
	}
	return lines
}

func visibleWidth(s string) int {
	clean := ansiEscapeRe.ReplaceAllString(s, "")
	w := 0
	for _, r := range clean {
		w += runeDisplayWidth(r)
	}
	return w
}

func runeDisplayWidth(r rune) int {
	if r < 0x20 || r == 0x7f {
		return 0
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
		return 0
	}
	// Wide CJK / fullwidth / emoji blocks.
	if r >= 0x1100 && (r <= 0x115f ||
		r == 0x2329 || r == 0x232a ||
		(r >= 0x2e80 && r <= 0xa4cf && r != 0x303f) ||
		(r >= 0xac00 && r <= 0xd7a3) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xfe10 && r <= 0xfe19) ||
		(r >= 0xfe30 && r <= 0xfe6f) ||
		(r >= 0xff00 && r <= 0xff60) ||
		(r >= 0xffe0 && r <= 0xffe6) ||
		(r >= 0x1f300 && r <= 0x1faff) ||
		(r >= 0x20000 && r <= 0x3ffff)) {
		return 2
	}
	return 1
}

// --- Inline scanner ---

func renderInline(s string) string {
	var b strings.Builder
	n := len(s)
	for i := 0; i < n; {
		c := s[i]

		// Backslash escapes for Markdown punctuation
		if c == '\\' && i+1 < n && isMarkdownPunct(s[i+1]) {
			b.WriteByte(s[i+1])
			i += 2
			continue
		}

		// Inline code span (`...`, ``...``, etc.)
		if c == '`' {
			ticks := 0
			for i+ticks < n && s[i+ticks] == '`' {
				ticks++
			}
			if closePos := findClosingBackticks(s, i+ticks, ticks); closePos >= 0 {
				inner := s[i+ticks : closePos]
				if len(inner) >= 2 && inner[0] == ' ' && inner[len(inner)-1] == ' ' && strings.Trim(inner, " ") != "" {
					inner = inner[1 : len(inner)-1]
				}
				b.WriteString(Cyan(inner))
				i = closePos + ticks
				continue
			}
			b.WriteString(s[i : i+ticks])
			i += ticks
			continue
		}

		// Autolink <https://...> or <http://...>
		if c == '<' && (strings.HasPrefix(s[i:], "<https://") || strings.HasPrefix(s[i:], "<http://")) {
			if closeIdx := strings.IndexByte(s[i+1:], '>'); closeIdx > 0 {
				url := s[i+1 : i+1+closeIdx]
				b.WriteString(Cyan(url))
				i = i + 1 + closeIdx + 1
				continue
			}
		}

		// Image ![alt](url)
		if c == '!' && i+1 < n && s[i+1] == '[' {
			if labelEnd, ok := findMatchingBracket(s, i+1); ok && labelEnd+1 < n && s[labelEnd+1] == '(' {
				if urlEnd, ok := findMatchingParen(s, labelEnd+1); ok {
					alt := s[i+2 : labelEnd]
					url := parseLinkTarget(s[labelEnd+2 : urlEnd])
					if alt != "" {
						b.WriteString(Dim("[img: ") + renderInline(alt) + Dim("] (") + Cyan(url) + Dim(")"))
					} else {
						b.WriteString(Dim("[img] (") + Cyan(url) + Dim(")"))
					}
					i = urlEnd + 1
					continue
				}
			}
		}

		// Link [label](url)
		if c == '[' {
			if labelEnd, ok := findMatchingBracket(s, i); ok && labelEnd+1 < n && s[labelEnd+1] == '(' {
				if urlEnd, ok := findMatchingParen(s, labelEnd+1); ok {
					label := s[i+1 : labelEnd]
					url := parseLinkTarget(s[labelEnd+2 : urlEnd])
					b.WriteString(renderInline(label) + Dim(" (") + Cyan(url) + Dim(")"))
					i = urlEnd + 1
					continue
				}
			}
		}

		// Strikethrough ~~text~~
		if c == '~' && i+1 < n && s[i+1] == '~' {
			if closePos := findClosingDoubleTilde(s, i+2); closePos >= 0 {
				inner := renderInline(s[i+2 : closePos])
				b.WriteString(Dim("\033[9m" + inner + "\033[29m"))
				i = closePos + 2
				continue
			}
		}

		// Emphasis (*, **, ***, _, __, ___)
		if c == '*' || c == '_' {
			run := 0
			for i+run < n && s[i+run] == c {
				run++
			}
			if run <= 3 && canOpenEmphasis(s, i, run, c) {
				if closePos, matchedRun := findClosingEmphasis(s, i+run, run, c); closePos >= 0 {
					inner := renderInline(s[i+matchedRun : closePos])
					switch matchedRun {
					case 3:
						b.WriteString(Bold("\033[3m" + inner + "\033[23m"))
					case 2:
						b.WriteString(Bold(inner))
					default:
						b.WriteString("\033[3m" + inner + "\033[23m")
					}
					i = closePos + matchedRun
					continue
				}
			}
			b.WriteString(s[i : i+run])
			i += run
			continue
		}

		_, sz := utf8.DecodeRuneInString(s[i:])
		b.WriteString(s[i : i+sz])
		i += sz
	}
	return b.String()
}

func isMarkdownPunct(c byte) bool {
	switch c {
	case '\\', '`', '*', '_', '{', '}', '[', ']', '(', ')', '#', '+', '-', '.', '!', '|', '~', '>', '<':
		return true
	}
	return false
}

func findClosingBackticks(s string, start, ticks int) int {
	for i := start; i < len(s); {
		if s[i] == '`' {
			count := 0
			for i+count < len(s) && s[i+count] == '`' {
				count++
			}
			if count == ticks {
				return i
			}
			i += count
			continue
		}
		i++
	}
	return -1
}

func findMatchingBracket(s string, openPos int) (int, bool) {
	depth := 0
	for i := openPos; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '`' {
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			if end := findClosingBackticks(s, i+ticks, ticks); end >= 0 {
				i = end + ticks - 1
				continue
			}
		}
		if s[i] == '[' {
			depth++
		} else if s[i] == ']' {
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}

func findMatchingParen(s string, openPos int) (int, bool) {
	depth := 0
	for i := openPos; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '(' {
			depth++
		} else if s[i] == ')' {
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}

func parseLinkTarget(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "<") {
		if end := strings.IndexByte(raw[1:], '>'); end >= 0 {
			return raw[1 : 1+end]
		}
	}
	if idx := strings.IndexAny(raw, " \t"); idx >= 0 {
		return raw[:idx]
	}
	return raw
}

func findClosingDoubleTilde(s string, start int) int {
	for i := start; i+1 < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == '`' {
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			if end := findClosingBackticks(s, i+ticks, ticks); end >= 0 {
				i = end + ticks - 1
				continue
			}
		}
		if s[i] == '~' && s[i+1] == '~' && i > start {
			return i
		}
	}
	return -1
}

func canOpenEmphasis(s string, pos, run int, marker byte) bool {
	if pos+run >= len(s) {
		return false
	}
	nextR, _ := utf8.DecodeRuneInString(s[pos+run:])
	if unicode.IsSpace(nextR) {
		return false
	}
	if marker == '_' && pos > 0 {
		prevR, _ := utf8.DecodeLastRuneInString(s[:pos])
		// Do not open _ emphasis inside snake_case_identifier.
		if isWordRune(prevR) {
			return false
		}
	}
	return true
}

func canCloseEmphasis(s string, pos, run int, marker byte) bool {
	if pos <= 0 {
		return false
	}
	prevR, _ := utf8.DecodeLastRuneInString(s[:pos])
	if unicode.IsSpace(prevR) {
		return false
	}
	if marker == '_' && pos+run < len(s) {
		nextR, _ := utf8.DecodeRuneInString(s[pos+run:])
		// Do not close _ emphasis inside snake_case_identifier.
		if isWordRune(nextR) {
			return false
		}
	}
	return true
}

func findClosingEmphasis(s string, start, openRun int, marker byte) (int, int) {
	// Prefer exact match of openRun; if openRun == 3 and we see ** first (e.g. ***bold*** or **a**b), check exact first.
	for target := openRun; target >= 1; target-- {
		for i := start; i < len(s); {
			if s[i] == '\\' {
				i += 2
				continue
			}
			if s[i] == '`' {
				ticks := 0
				for i+ticks < len(s) && s[i+ticks] == '`' {
					ticks++
				}
				if end := findClosingBackticks(s, i+ticks, ticks); end >= 0 {
					i = end + ticks
					continue
				}
			}
			if s[i] == marker {
				run := 0
				for i+run < len(s) && s[i+run] == marker {
					run++
				}
				if run >= target && canCloseEmphasis(s, i, target, marker) && i > start {
					if run == target {
						return i, target
					}
				}
				i += run
				continue
			}
			_, sz := utf8.DecodeRuneInString(s[i:])
			i += sz
		}
	}
	return -1, 0
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}
