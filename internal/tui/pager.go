package tui

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/bhavik/aurum/internal/ui"
)

type textPos struct {
	line, col int
}

type pagerState struct {
	st           *state
	lines        []string
	offset       int
	inputFocused bool // false = Scroll Mode (arrows/j/k/wheel scroll, Enter -> Input Mode), true = Input Mode
	boxTopRow    int
	firstTextRow int

	selActive   bool
	selDragging bool
	selStart    textPos
	selEnd      textPos
	toast       string
	mouseOff    bool
}

// Pager opens an interactive scrollable view over content with a docked input
// box at the bottom. Starts in Scroll Mode (scrolled to the bottom) so arrow
// keys, j/k, PageUp/PageDown, and mouse wheel scroll while the input box stays
// still; press Enter to focus the input box.
func Pager(title, content string) {
	_, _ = (&Editor{}).ScrollPager(title, content, "")
}

// ScrollPager opens an interactive split scroll view keeping a docked input box
// fixed at the bottom while scrolling responses above. Pressing Enter in Scroll
// Mode focuses the input box; pressing Enter in Input Mode submits the prompt
// and returns (text, Submit). Esc/q exits back to the normal prompt preserving
// any draft text in prefill and returning (draft, Wake). Dragging with the mouse
// selects text and copies it to the clipboard cleanly.
func (e *Editor) ScrollPager(title, content, prefill string) (string, Event) {
	if strings.TrimSpace(content) == "" {
		fmt.Println("no responses in current session yet")
		return prefill, Wake
	}
	e.loadHistory()
	restore, err := makeRaw(0)
	if err != nil || !ui.IsTTY(os.Stdout) {
		if restore != nil {
			restore()
		}
		fmt.Println(content)
		return prefill, Wake
	}

	fmt.Print("\x1b[?1049h\x1b[?2004h\x1b[?1000h\x1b[?1002h\x1b[?1006h") // alt screen + paste + mouse click/drag
	keys, stop, done := make(chan []byte, 64), make(chan struct{}), make(chan struct{})
	go readLoop(keys, stop, done)

	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			close(stop)
			<-done
			fmt.Print("\x1b[?25h\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[?2004l\x1b[?1049l")
			restore()
		})
	}
	defer cleanup()

	st := &state{hist: len(e.history)}
	if p, ok := strings.CutPrefix(prefill, "!"); ok {
		st.shell, prefill = true, p
	}
	st.buf = []rune(prefill)
	st.cur = len(st.buf)
	e.update(st)

	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	ps := &pagerState{
		st:    st,
		lines: lines,
	}

	placeholderFor := func(focused bool) string {
		if focused {
			return e.Placeholder
		}
		return "scroll mode · drag to copy · Enter to type · ↑/↓/wheel scroll · m native mouse · q/Esc exit"
	}

	measure := func() (rows, w, viewH int, boxLines []string, cr, cc, pw int) {
		rows = max(8, termRows())
		w = max(30, termCols()-1)
		boxLines, cr, cc, ps.firstTextRow, pw, _ = e.buildBoxLines(ps.st, "", w, ps.inputFocused, placeholderFor(ps.inputFocused), ps.inputFocused)
		viewH = max(3, rows-1-len(boxLines))
		ps.boxTopRow = 1 + viewH + 1
		return rows, w, viewH, boxLines, cr, cc, pw
	}

	// Start scrolled to the bottom of the transcript.
	_, _, initViewH, _, _, _, _ := measure()
	ps.offset = max(0, len(ps.lines)-initViewH)

	draw := func() {
		_, w, viewH, boxLines, cr, cc, pw := measure()
		maxOff := max(0, len(ps.lines)-viewH)
		if ps.offset > maxOff {
			ps.offset = maxOff
		}
		if ps.offset < 0 {
			ps.offset = 0
		}

		var b strings.Builder
		b.WriteString("\x1b[?25l\x1b[H")
		startLine := min(len(ps.lines), ps.offset+1)
		endLine := min(len(ps.lines), ps.offset+viewH)
		toast := ""
		if ps.toast != "" {
			toast = " · ✓ " + ps.toast
		}
		if ps.inputFocused {
			hdr := fmt.Sprintf(" %s [INPUT MODE] · lines %d-%d of %d · Enter send · Esc scroll mode · wheel/PgUp/PgDn scroll%s",
				title, startLine, endLine, len(ps.lines), toast)
			b.WriteString(ui.Cyan(clip(hdr, w)) + "\x1b[K\r\n")
		} else {
			hdr := fmt.Sprintf(" %s [SCROLL MODE] · lines %d-%d of %d · Enter input · drag/y copy · m mouse · q/Esc exit%s",
				title, startLine, endLine, len(ps.lines), toast)
			b.WriteString(ui.Gold(clip(hdr, w)) + "\x1b[K\r\n")
		}

		sA, sB, hasSel := ps.normalizedSelection()
		for i := 0; i < viewH; i++ {
			idx := ps.offset + i
			if idx < len(ps.lines) {
				if hasSel && idx >= sA.line && idx <= sB.line {
					b.WriteString(renderSelectedTranscriptLine(ps.lines[idx], idx, w, sA, sB))
				} else {
					b.WriteString(clip(ps.lines[idx], w))
				}
			}
			b.WriteString("\x1b[K\r\n")
		}

		for i, bl := range boxLines {
			b.WriteString(bl)
			b.WriteString("\x1b[K")
			if i+1 < len(boxLines) {
				b.WriteString("\r\n")
			}
		}

		if ps.inputFocused {
			cursorRow := ps.boxTopRow + ps.firstTextRow + cr
			cursorCol := 3 + pw + cc
			fmt.Fprintf(&b, "\x1b[%d;%dH\x1b[?25h", cursorRow, cursorCol)
		}
		os.Stdout.WriteString(b.String())
	}

	draw()
	var pending []byte
	for {
		select {
		case <-e.Wake:
			return ps.st.text(), Wake
		case b, ok := <-keys:
			if !ok {
				return ps.st.text(), Wake
			}
			pending = append(pending, b...)
			for len(pending) > 0 {
				k, n := parseKey(pending)
				if n == 0 {
					break
				}
				pending = pending[n:]
				_, _, viewH, _, _, _, _ := measure()
				text, ev, finished := e.handlePagerKey(ps, k, viewH)
				if finished {
					cleanup()
					if ev == Submit {
						if strings.TrimSpace(text) != "" {
							e.add(text)
						}
						e.printSubmitted(ps.st.shell, text)
					}
					return text, ev
				}
			}
			draw()
		}
	}
}

func (ps *pagerState) normalizedSelection() (textPos, textPos, bool) {
	if !ps.selActive || (ps.selStart.line == ps.selEnd.line && ps.selStart.col == ps.selEnd.col) {
		return textPos{}, textPos{}, false
	}
	a, b := ps.selStart, ps.selEnd
	if a.line > b.line || (a.line == b.line && a.col > b.col) {
		a, b = b, a
	}
	return a, b, true
}

func (ps *pagerState) selectedText() string {
	a, b, ok := ps.normalizedSelection()
	if !ok || len(ps.lines) == 0 {
		return ""
	}
	startL := max(0, min(a.line, len(ps.lines)-1))
	endL := max(0, min(b.line, len(ps.lines)-1))
	var out []string
	for l := startL; l <= endL; l++ {
		plain := []rune(ansiRe.ReplaceAllString(ps.lines[l], ""))
		lo, hi := 0, len(plain)
		if l == startL {
			lo = max(0, min(a.col, len(plain)))
		}
		if l == endL {
			hi = max(0, min(b.col, len(plain)))
		}
		if lo > hi {
			lo = hi
		}
		out = append(out, string(plain[lo:hi]))
	}
	return strings.Join(out, "\n")
}

func renderSelectedTranscriptLine(raw string, lineIdx, w int, a, b textPos) string {
	plain := []rune(ansiRe.ReplaceAllString(clip(raw, w), ""))
	lo, hi := 0, len(plain)
	if lineIdx == a.line {
		lo = max(0, min(a.col, len(plain)))
	}
	if lineIdx == b.line {
		hi = max(0, min(b.col, len(plain)))
	}
	if lo >= hi || !ui.Color {
		return string(plain)
	}
	return string(plain[:lo]) + "\x1b[7m" + string(plain[lo:hi]) + "\x1b[27m" + string(plain[hi:])
}

func (e *Editor) handlePagerKey(ps *pagerState, k key, viewH int) (string, Event, bool) {
	maxOff := max(0, len(ps.lines)-max(1, viewH))
	clampOffset := func() {
		if ps.offset > maxOff {
			ps.offset = maxOff
		}
		if ps.offset < 0 {
			ps.offset = 0
		}
	}
	transcriptPos := func(col, row int) textPos {
		l := ps.offset + max(0, min(row-2, max(0, viewH-1)))
		if len(ps.lines) > 0 && l >= len(ps.lines) {
			l = len(ps.lines) - 1
		}
		return textPos{line: max(0, l), col: max(0, col-1)}
	}

	if k.name != "mouse_click" && k.name != "mouse_drag" && k.name != "mouse_release" {
		ps.toast = ""
	}

	// Mouse click: in docked box focuses Input Mode + positions cursor/drag; in transcript starts text selection.
	if k.name == "mouse_click" {
		ps.toast = ""
		if ps.boxTopRow > 0 && k.y >= ps.boxTopRow {
			ps.selActive, ps.selDragging = false, false
			ps.inputFocused = true
			if ps.st.lastTextW > 0 {
				targetRow := k.y - (ps.boxTopRow + ps.firstTextRow)
				targetCol := k.x - (3 + ps.st.lastPW)
				ps.st.cur = cursorAt(ps.st.buf, ps.st.lastTextW, targetRow, targetCol)
				ps.st.selAnchor = ps.st.cur
				ps.st.selActive = false
				ps.st.dragging = true
				e.update(ps.st)
			}
			return "", Submit, false
		}
		if k.y >= 2 {
			ps.st.dragging, ps.st.selActive = false, false
			pos := transcriptPos(k.x, k.y)
			ps.selStart = pos
			ps.selEnd = pos
			ps.selActive = true
			ps.selDragging = true
		}
		return "", Submit, false
	}

	if k.name == "mouse_drag" {
		if ps.st.dragging && ps.boxTopRow > 0 && ps.st.lastTextW > 0 {
			targetRow := k.y - (ps.boxTopRow + ps.firstTextRow)
			targetCol := k.x - (3 + ps.st.lastPW)
			ps.st.cur = cursorAt(ps.st.buf, ps.st.lastTextW, targetRow, targetCol)
			ps.st.selActive = ps.st.cur != ps.st.selAnchor
			return "", Submit, false
		}
		if ps.selDragging {
			ps.selEnd = transcriptPos(k.x, k.y)
			return "", Submit, false
		}
	}

	if k.name == "mouse_release" {
		if ps.st.dragging {
			ps.st.dragging = false
			if sel := selectedInputText(ps.st); sel != "" {
				if CopyClipboard(sel) == nil {
					ps.toast = fmt.Sprintf("copied %d chars", utf8.RuneCountInString(sel))
				}
			}
			return "", Submit, false
		}
		if ps.selDragging {
			ps.selDragging = false
			ps.selEnd = transcriptPos(k.x, k.y)
			if sel := ps.selectedText(); sel != "" {
				if CopyClipboard(sel) == nil {
					ps.toast = fmt.Sprintf("copied %d chars", utf8.RuneCountInString(sel))
				}
			} else {
				ps.selActive = false
			}
			return "", Submit, false
		}
	}

	if !ps.inputFocused {
		switch k.name {
		case "enter":
			ps.inputFocused = true
			ps.selActive = false
			return "", Submit, false
		case "paste", "ctrl-v":
			// Pasting while in Scroll Mode focuses the input box and applies paste cleanly.
			ps.inputFocused = true
			ps.selActive = false
			_, _, _ = e.handle(ps.st, k)
			if ps.st.toast != "" {
				ps.toast = ps.st.toast
			}
			return "", Submit, false
		case "alt-c", "ctrl-y":
			if sel := ps.selectedText(); sel != "" {
				if CopyClipboard(sel) == nil {
					ps.toast = fmt.Sprintf("copied %d chars", utf8.RuneCountInString(sel))
				}
			}
			return "", Submit, false
		case "ctrl-c":
			if sel := ps.selectedText(); sel != "" {
				if CopyClipboard(sel) == nil {
					ps.toast = fmt.Sprintf("copied %d chars", utf8.RuneCountInString(sel))
				}
				ps.selActive = false
				return "", Submit, false
			}
			return ps.st.text(), Wake, true
		case "esc", "ctrl-d":
			if ps.selActive && k.name == "esc" {
				ps.selActive = false
				return "", Submit, false
			}
			return ps.st.text(), Wake, true
		case "toggle_mouse":
			ps.mouseOff = !ps.mouseOff
			if ui.IsTTY(os.Stdout) {
				if ps.mouseOff {
					fmt.Print("\x1b[?1002l\x1b[?1000l")
					ps.toast = "native select on"
				} else {
					fmt.Print("\x1b[?1000h\x1b[?1002h\x1b[?1006h")
					ps.toast = "mouse drag/wheel on"
				}
			}
			return "", Submit, false
		case "rune":
			switch k.r {
			case 'q', 'Q':
				return ps.st.text(), Wake, true
			case 'y', 'Y':
				txt := ps.selectedText()
				if txt == "" {
					// Copy visible viewport lines when no explicit drag selection is active.
					end := min(len(ps.lines), ps.offset+max(1, viewH))
					var vis []string
					for i := ps.offset; i < end; i++ {
						vis = append(vis, ansiRe.ReplaceAllString(ps.lines[i], ""))
					}
					txt = strings.Join(vis, "\n")
				}
				if txt != "" && CopyClipboard(txt) == nil {
					ps.toast = fmt.Sprintf("copied %d chars", utf8.RuneCountInString(txt))
				}
			case 'm', 'M':
				ps.mouseOff = !ps.mouseOff
				if ui.IsTTY(os.Stdout) {
					if ps.mouseOff {
						fmt.Print("\x1b[?1002l\x1b[?1000l")
						ps.toast = "native select on"
					} else {
						fmt.Print("\x1b[?1000h\x1b[?1002h\x1b[?1006h")
						ps.toast = "mouse drag/wheel on"
					}
				}
			case 'j':
				ps.offset++
			case 'k':
				ps.offset--
			case 'g':
				ps.offset = 0
			case 'G':
				ps.offset = maxOff
			case ' ':
				ps.offset += max(1, viewH/2)
			case 'b':
				ps.offset -= max(1, viewH/2)
			}
		case "up", "wheel_up":
			ps.offset -= 3
		case "down", "wheel_down":
			ps.offset += 3
		case "pageup":
			ps.offset -= viewH
		case "pagedown":
			ps.offset += viewH
		case "home":
			ps.offset = 0
		case "end":
			ps.offset = maxOff
		}
		clampOffset()
		return "", Submit, false
	}

	// Input-focused mode: wheel and PgUp/PgDn continue scrolling the pane above
	// without moving the docked input box; Esc drops back to Scroll Mode unless a menu is open.
	switch k.name {
	case "wheel_up":
		ps.offset -= 3
		clampOffset()
		return "", Submit, false
	case "wheel_down":
		ps.offset += 3
		clampOffset()
		return "", Submit, false
	case "pageup":
		ps.offset -= viewH
		clampOffset()
		return "", Submit, false
	case "pagedown":
		ps.offset += viewH
		clampOffset()
		return "", Submit, false
	case "esc":
		if !ps.st.histSearch && !e.menuOpen(ps.st) {
			ps.inputFocused = false
			return "", Submit, false
		}
	}

	text, ev, done := e.handle(ps.st, k)
	if ps.st.toast != "" {
		ps.toast = ps.st.toast
	}
	if !done {
		return "", Submit, false
	}
	switch ev {
	case ScrollUp:
		ps.inputFocused = false
		return "", Submit, false
	case Interrupt, EOF:
		ps.inputFocused = false
		return ps.st.text(), Wake, true
	default:
		return text, ev, true
	}
}
