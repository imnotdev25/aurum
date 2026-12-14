// Package tui is aurum's input box: a raw-mode line editor with a bordered
// box, inline completion menu (commands, arguments, @files), history,
// bracketed paste, shell mode and a status bar underneath.
package tui

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bhavik/aurum/internal/ui"
)

// Item is one completion candidate. Submit means accepting it sends the line.
type Item struct {
	Text, Desc string
	Submit     bool
}

type Event int

const (
	Submit Event = iota
	EOF
	Interrupt     // ctrl-c on an empty line
	Rewind        // esc esc on an empty line
	CycleMode     // shift-tab
	ToggleVerbose // ctrl-o
	ScrollUp      // page-up or mouse wheel up on empty input
	Wake          // something asked the editor to yield (notifications, loops)
)

type Editor struct {
	Prompt         func(shell bool) string // plain text, e.g. "› "
	Status         func() string
	Complete       func(before string) ([]Item, int) // items and the rune index the token starts at
	Placeholder    string
	HistoryPath    string
	Cwd            string
	PasteDir       string
	PasteThreshold int
	Fallback       func() (string, bool) // used when stdin/stdout is not a terminal
	Wake           chan struct{}
	Title          string // shown above the box for the next ReadLine only

	history []string
	loaded  bool
}

type mousePos struct {
	col, row int
}

type state struct {
	buf                []rune
	cur                int
	shell              bool
	selActive          bool
	selAnchor          int
	dragging           bool
	mouseOff           bool
	firstTextRowScreen int
	toast              string
	items              []Item
	start              int
	sel                int
	menuOff            bool
	hist               int
	draft              string
	drawnAbove         int
	lastEsc            time.Time
	lastCR             int
	lastPW             int
	lastTextW          int
	histSearch         bool
	pendingClick       *mousePos
	queryCursor        func() // defaults to writing "\x1b[6n" to stdout
}

func (s *state) text() string {
	if s.shell {
		return "!" + string(s.buf)
	}
	return string(s.buf)
}

// ReadLine edits one message. prefill starting with "!" opens in shell mode.
func (e *Editor) ReadLine(prefill string) (string, Event) {
	e.loadHistory()
	title := e.Title
	e.Title = ""
	restore, err := makeRaw(0)
	if err != nil || !ui.IsTTY(os.Stdout) {
		if restore != nil {
			restore()
		}
		if title != "" {
			fmt.Println(title)
		}
		fmt.Print(ui.Gold(e.prompt(false)))
		line, ok := e.Fallback()
		if !ok {
			return "", EOF
		}
		e.add(line)
		return line, Submit
	}
	fmt.Print("\x1b[?2004h\x1b[?1000h\x1b[?1002h\x1b[?1006h") // bracketed paste + SGR mouse click/drag
	keys, stop, done := make(chan []byte, 64), make(chan struct{}), make(chan struct{})
	go readLoop(keys, stop, done)
	defer func() {
		close(stop)
		<-done
		fmt.Print("\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[?2004l")
		restore()
	}()

	st := &state{
		hist:        len(e.history),
		queryCursor: func() { os.Stdout.WriteString("\x1b[6n") },
	}
	if p, ok := strings.CutPrefix(prefill, "!"); ok {
		st.shell, prefill = true, p
	}
	st.buf = []rune(prefill)
	st.cur = len(st.buf)
	e.update(st)
	e.render(st, title)
	var pending []byte
	for {
		select {
		case <-e.Wake:
			e.clear(st)
			return st.text(), Wake
		case b, ok := <-keys:
			if !ok {
				e.clear(st)
				return "", EOF
			}
			pending = append(pending, b...)
			for len(pending) > 0 {
				k, n := parseKey(pending)
				if n == 0 {
					break // incomplete sequence; wait for more bytes
				}
				pending = pending[n:]
				if text, ev, done := e.handle(st, k); done {
					e.clear(st)
					if ev == Submit {
						if strings.TrimSpace(text) != "" {
							e.add(text)
						}
						e.printSubmitted(st.shell, text)
					}
					return text, ev
				}
			}
			e.render(st, title)
		}
	}
}

func (e *Editor) printSubmitted(shell bool, text string) {
	body := strings.ReplaceAll(strings.TrimPrefix(text, "!"), "\n", "\n  ")
	if shell {
		fmt.Println(ui.UserLabel() + " " + ui.Yellow("!"+body))
		return
	}
	fmt.Println(ui.UserLabel() + " " + body)
}

func (e *Editor) prompt(shell bool) string {
	if e.Prompt == nil {
		if shell {
			return "! "
		}
		return "› "
	}
	return e.Prompt(shell)
}

type key struct {
	name  string
	r     rune
	paste string
	x, y  int
	btn   int
}

func parseKey(b []byte) (key, int) {
	if b[0] == 0x1b {
		if len(b) == 1 {
			return key{name: "esc"}, 1
		}
		if bytes.HasPrefix(b, []byte("\x1b[200~")) {
			end := bytes.Index(b, []byte("\x1b[201~"))
			if end < 0 {
				return key{}, 0
			}
			return key{name: "paste", paste: string(b[6:end])}, end + 6
		}
		if b[1] == '[' || b[1] == 'O' {
			for i := 2; i < len(b); i++ {
				if b[i] >= 0x40 && b[i] <= 0x7e {
					return csi(string(b[1 : i+1])), i + 1
				}
			}
			return key{}, 0
		}
		switch b[1] {
		case '\r', '\n':
			return key{name: "newline"}, 2
		case 'b':
			return key{name: "wordleft"}, 2
		case 'f':
			return key{name: "wordright"}, 2
		case 'c':
			return key{name: "alt-c"}, 2
		case 'm':
			return key{name: "toggle_mouse"}, 2
		case 0x7f:
			return key{name: "wordback"}, 2
		}
		return key{name: "esc"}, 1
	}
	names := map[byte]string{'\r': "enter", '\n': "newline", 0x7f: "backspace", 0x08: "backspace", '\t': "tab",
		0x01: "home", 0x05: "end", 0x03: "ctrl-c", 0x04: "ctrl-d", 0x0b: "kill", 0x12: "ctrl-r", 0x15: "killline", 0x16: "ctrl-v", 0x17: "wordback", 0x19: "ctrl-y",
		0x0c: "ctrl-l", 0x0f: "ctrl-o", 0x10: "up", 0x0e: "down", 0x02: "left", 0x06: "right"}
	if n, ok := names[b[0]]; ok {
		return key{name: n}, 1
	}
	if b[0] < 0x20 {
		return key{name: "ignore"}, 1
	}
	if !utf8.FullRune(b) {
		return key{}, 0
	}
	r, n := utf8.DecodeRune(b)
	return key{name: "rune", r: r}, n
}

func csi(s string) key {
	switch s {
	case "[A", "OA":
		return key{name: "up"}
	case "[B", "OB":
		return key{name: "down"}
	case "[C", "OC":
		return key{name: "right"}
	case "[D", "OD":
		return key{name: "left"}
	case "[H", "OH", "[1~", "[7~":
		return key{name: "home"}
	case "[F", "OF", "[4~", "[8~":
		return key{name: "end"}
	case "[3~":
		return key{name: "delete"}
	case "[5~":
		return key{name: "pageup"}
	case "[6~":
		return key{name: "pagedown"}
	case "[Z":
		return key{name: "shift-tab"}
	case "[1;5C", "[1;3C":
		return key{name: "wordright"}
	case "[1;5D", "[1;3D":
		return key{name: "wordleft"}
	case "[1;2D":
		return key{name: "shift_left"}
	case "[1;2C":
		return key{name: "shift_right"}
	case "[1;2H":
		return key{name: "shift_home"}
	case "[1;2F":
		return key{name: "shift_end"}
	case "OQ", "[12~":
		return key{name: "toggle_mouse"}
	case "[13;2u", "[27;2;13~":
		return key{name: "newline"}
	}
	if strings.HasPrefix(s, "[<") && (strings.HasSuffix(s, "M") || strings.HasSuffix(s, "m")) {
		press := strings.HasSuffix(s, "M")
		parts := strings.Split(s[2:len(s)-1], ";")
		if len(parts) == 3 {
			var btn, col, row int
			fmt.Sscanf(parts[0], "%d", &btn)
			fmt.Sscanf(parts[1], "%d", &col)
			fmt.Sscanf(parts[2], "%d", &row)
			if press && btn == 0 {
				return key{name: "mouse_click", btn: btn, x: col, y: row}
			}
			if press && (btn == 32 || btn == 33) {
				return key{name: "mouse_drag", btn: btn, x: col, y: row}
			}
			if !press && (btn == 0 || btn == 32) {
				return key{name: "mouse_release", btn: btn, x: col, y: row}
			}
			if press && btn == 64 {
				return key{name: "wheel_up", x: col, y: row}
			}
			if press && btn == 65 {
				return key{name: "wheel_down", x: col, y: row}
			}
		}
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "R") {
		var row, col int
		if n, _ := fmt.Sscanf(s[1:len(s)-1], "%d;%d", &row, &col); n == 2 {
			return key{name: "cpr", x: col, y: row}
		}
	}
	return key{name: "ignore"}
}

func (e *Editor) menuOpen(st *state) bool { return len(st.items) > 0 && !st.menuOff }

func selectionRange(st *state) (int, int, bool) {
	if !st.selActive || st.selAnchor == st.cur {
		return 0, 0, false
	}
	a, b := st.selAnchor, st.cur
	if a > b {
		a, b = b, a
	}
	a = max(0, min(a, len(st.buf)))
	b = max(0, min(b, len(st.buf)))
	if a >= b {
		return 0, 0, false
	}
	return a, b, true
}

func deleteSelection(st *state) bool {
	a, b, ok := selectionRange(st)
	if !ok {
		st.selActive = false
		return false
	}
	st.buf = append(st.buf[:a], st.buf[b:]...)
	st.cur = a
	st.selActive = false
	return true
}

func selectedInputText(st *state) string {
	a, b, ok := selectionRange(st)
	if !ok {
		return ""
	}
	return string(st.buf[a:b])
}

func (e *Editor) applyPaste(st *state, raw string) string {
	norm := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(raw)
	if norm == "" {
		return ""
	}
	if ShouldExternalizePaste(norm, e.PasteThreshold) {
		if ref, lines, nbytes, err := SavePaste(e.PasteDir, e.Cwd, norm); err == nil {
			st.toast = fmt.Sprintf("saved paste -> %s", ref)
			return fmt.Sprintf("[pasted %s · %d lines · %s]", ref, lines, humanBytes(nbytes))
		}
	}
	return norm
}

// handle applies a key; done reports the editor should return.
func (e *Editor) handle(st *state, k key) (string, Event, bool) {
	changed := false
	st.toast = ""
	insert := func(rs []rune) {
		deleteSelection(st)
		st.buf = append(st.buf[:st.cur], append(rs, st.buf[st.cur:]...)...)
		st.cur += len(rs)
		st.selActive = false
		changed = true
	}
	extendSel := func(move func()) {
		if !st.selActive {
			st.selAnchor = st.cur
		}
		move()
		st.selActive = st.cur != st.selAnchor
	}
	switch k.name {
	case "rune":
		if k.r == '!' && len(st.buf) == 0 && !st.shell {
			st.shell = true
			changed = true
		} else {
			insert([]rune{k.r})
		}
	case "paste":
		if txt := e.applyPaste(st, k.paste); txt != "" {
			insert([]rune(txt))
		}
	case "ctrl-v":
		if clipText, err := ReadClipboard(); err == nil && clipText != "" {
			if txt := e.applyPaste(st, clipText); txt != "" {
				insert([]rune(txt))
			}
		} else if imgBytes, err := ReadClipboardImage(); err == nil && len(imgBytes) > 0 {
			if ref, nbytes, serr := SaveImagePaste(e.PasteDir, e.Cwd, ".png", imgBytes); serr == nil {
				st.toast = fmt.Sprintf("attached clipboard image → %s (%s)", ref, humanBytes(nbytes))
				insert([]rune(fmt.Sprintf("[pasted %s · image/png · %s]", ref, humanBytes(nbytes))))
			} else {
				st.toast = "image paste failed"
			}
		} else {
			st.toast = "clipboard empty"
		}
	case "alt-c", "ctrl-y":
		txt := selectedInputText(st)
		if txt == "" {
			txt = st.text()
		}
		if txt != "" && CopyClipboard(txt) == nil {
			st.toast = fmt.Sprintf("copied %d chars", utf8.RuneCountInString(txt))
		}
	case "toggle_mouse":
		st.mouseOff = !st.mouseOff
		if ui.IsTTY(os.Stdout) {
			if st.mouseOff {
				fmt.Print("\x1b[?1002l\x1b[?1000l")
				st.toast = "native select on (F2/Alt-M mouse mode)"
			} else {
				fmt.Print("\x1b[?1000h\x1b[?1002h\x1b[?1006h")
				st.toast = "mouse click/drag on"
			}
		}
	case "newline":
		insert([]rune{'\n'})
	case "enter":
		if e.menuOpen(st) {
			if e.accept(st) {
				return st.text(), Submit, true
			}
			changed = true
			break
		}
		if st.cur > 0 && st.buf[st.cur-1] == '\\' { // trailing backslash continues the line
			st.buf[st.cur-1] = '\n'
			changed = true
			break
		}
		return st.text(), Submit, true
	case "tab":
		if e.menuOpen(st) {
			it := st.items[st.sel]
			it.Submit = false
			st.items[st.sel] = it
			e.accept(st)
			changed = true
		}
	case "pageup":
		return st.text(), ScrollUp, true
	case "wheel_up":
		if len(st.buf) == 0 && !e.menuOpen(st) {
			return st.text(), ScrollUp, true
		}
		if strings.ContainsRune(string(st.buf), '\n') {
			moveLine(st, -1)
		} else if !e.menuOpen(st) {
			e.historyMove(st, -1)
			changed = true
		}
	case "wheel_down":
		if strings.ContainsRune(string(st.buf), '\n') {
			moveLine(st, 1)
		} else if !e.menuOpen(st) {
			e.historyMove(st, 1)
			changed = true
		}
	case "up", "down":
		delta := -1
		if k.name == "down" {
			delta = 1
		}
		switch {
		case e.menuOpen(st):
			st.sel = (st.sel + delta + len(st.items)) % len(st.items)
		case strings.ContainsRune(string(st.buf), '\n') && moveLine(st, delta):
			st.selActive = false
		default:
			st.selActive = false
			e.historyMove(st, delta)
			changed = true
		}
	case "left":
		st.selActive = false
		st.cur = max(0, st.cur-1)
	case "right":
		st.selActive = false
		st.cur = min(len(st.buf), st.cur+1)
	case "home":
		st.selActive = false
		st.cur = lineStart(st.buf, st.cur)
	case "end":
		st.selActive = false
		st.cur = lineEnd(st.buf, st.cur)
	case "shift_left":
		extendSel(func() { st.cur = max(0, st.cur-1) })
	case "shift_right":
		extendSel(func() { st.cur = min(len(st.buf), st.cur+1) })
	case "shift_home":
		extendSel(func() { st.cur = lineStart(st.buf, st.cur) })
	case "shift_end":
		extendSel(func() { st.cur = lineEnd(st.buf, st.cur) })
	case "wordleft":
		st.selActive = false
		st.cur = wordLeft(st.buf, st.cur)
	case "wordright":
		st.selActive = false
		for st.cur < len(st.buf) && st.buf[st.cur] == ' ' {
			st.cur++
		}
		for st.cur < len(st.buf) && st.buf[st.cur] != ' ' {
			st.cur++
		}
	case "backspace":
		if deleteSelection(st) {
			changed = true
			break
		}
		if st.cur > 0 {
			st.buf = append(st.buf[:st.cur-1], st.buf[st.cur:]...)
			st.cur--
		} else if len(st.buf) == 0 && st.shell {
			st.shell = false
		}
		changed = true
	case "delete":
		if deleteSelection(st) {
			changed = true
			break
		}
		if st.cur < len(st.buf) {
			st.buf = append(st.buf[:st.cur], st.buf[st.cur+1:]...)
			changed = true
		}
	case "wordback":
		if deleteSelection(st) {
			changed = true
			break
		}
		w := wordLeft(st.buf, st.cur)
		st.buf = append(st.buf[:w], st.buf[st.cur:]...)
		st.cur = w
		changed = true
	case "kill":
		st.selActive = false
		st.buf = st.buf[:st.cur]
		changed = true
	case "killline":
		st.selActive = false
		st.buf, st.cur = st.buf[st.cur:], 0
		changed = true
	case "ctrl-c":
		if sel := selectedInputText(st); sel != "" {
			if CopyClipboard(sel) == nil {
				st.toast = fmt.Sprintf("copied %d chars", utf8.RuneCountInString(sel))
			}
			st.selActive = false
			break
		}
		if len(st.buf) > 0 || st.shell {
			st.buf, st.cur, st.shell, st.selActive = nil, 0, false, false
			changed = true
			break
		}
		return "", Interrupt, true
	case "ctrl-d":
		if len(st.buf) == 0 && !st.shell {
			return "", EOF, true
		}
		if deleteSelection(st) {
			changed = true
			break
		}
		if st.cur < len(st.buf) {
			st.buf = append(st.buf[:st.cur], st.buf[st.cur+1:]...)
			changed = true
		}
	case "ctrl-l":
		fmt.Print("\x1b[H\x1b[2J")
		st.drawnAbove = 0
	case "ctrl-o":
		return st.text(), ToggleVerbose, true
	case "ctrl-r":
		st.selActive = false
		st.histSearch = !st.histSearch
		st.menuOff = false
		st.sel = 0
		e.update(st)
		return "", Submit, false
	case "shift-tab":
		return st.text(), CycleMode, true
	case "mouse_click":
		if st.lastTextW > 0 {
			st.dragging = true
			st.selActive = false
			st.pendingClick = &mousePos{col: k.x, row: k.y}
			if st.queryCursor != nil {
				st.queryCursor()
			}
		}
	case "mouse_drag":
		if st.dragging && st.lastTextW > 0 && st.firstTextRowScreen > 0 {
			targetRow := k.y - st.firstTextRowScreen
			targetCol := k.x - (3 + st.lastPW)
			st.cur = cursorAt(st.buf, st.lastTextW, targetRow, targetCol)
			st.selActive = st.cur != st.selAnchor
		}
	case "mouse_release":
		if st.dragging {
			st.dragging = false
			if st.lastTextW > 0 && st.firstTextRowScreen > 0 {
				targetRow := k.y - st.firstTextRowScreen
				targetCol := k.x - (3 + st.lastPW)
				st.cur = cursorAt(st.buf, st.lastTextW, targetRow, targetCol)
				st.selActive = st.cur != st.selAnchor
			}
			if sel := selectedInputText(st); sel != "" {
				if CopyClipboard(sel) == nil {
					st.toast = fmt.Sprintf("copied %d chars", utf8.RuneCountInString(sel))
				}
			}
		}
	case "cpr":
		if st.pendingClick != nil && st.lastTextW > 0 {
			click := st.pendingClick
			st.pendingClick = nil
			firstTextRow := k.y - st.lastCR
			st.firstTextRowScreen = firstTextRow
			targetRow := click.row - firstTextRow
			targetCol := click.col - (3 + st.lastPW)
			st.cur = cursorAt(st.buf, st.lastTextW, targetRow, targetCol)
			st.selAnchor = st.cur
			st.selActive = false
			changed = true
		}
	case "esc":
		now := time.Now()
		switch {
		case st.histSearch:
			st.histSearch = false
			st.items = nil
		case e.menuOpen(st):
			st.menuOff = true
		case len(st.buf) > 0:
			if now.Sub(st.lastEsc) < 600*time.Millisecond {
				st.buf, st.cur = nil, 0
				changed = true
			}
		default:
			if now.Sub(st.lastEsc) < 600*time.Millisecond {
				return "", Rewind, true
			}
		}
		st.lastEsc = now
	}
	if changed {
		e.update(st)
	}
	return "", Submit, false
}

// accept replaces the current token with the selected item; true means submit.
func (e *Editor) accept(st *state) bool {
	it := st.items[st.sel]
	if st.histSearch {
		st.histSearch = false
		st.shell = strings.HasPrefix(it.Text, "!")
		st.buf = []rune(strings.TrimPrefix(it.Text, "!"))
		st.cur = len(st.buf)
		st.items = nil
		return false
	}
	rs := []rune(it.Text)
	if !it.Submit && !strings.HasSuffix(it.Text, "/") {
		rs = append(rs, ' ')
	}
	start := min(st.start, st.cur)
	st.buf = append(append(append([]rune{}, st.buf[:start]...), rs...), st.buf[st.cur:]...)
	st.cur = start + len(rs)
	if it.Submit {
		st.buf = []rune(strings.TrimRight(string(st.buf), " "))
		return true
	}
	return false
}

func (e *Editor) update(st *state) {
	st.items, st.sel, st.menuOff = nil, 0, false
	if st.histSearch {
		q := strings.ToLower(strings.TrimSpace(string(st.buf)))
		seen := map[string]bool{}
		for i := len(e.history) - 1; i >= 0 && len(st.items) < 8; i-- {
			h := e.history[i]
			if seen[h] {
				continue
			}
			if q == "" || strings.Contains(strings.ToLower(h), q) {
				seen[h] = true
				st.items = append(st.items, Item{Text: h, Desc: "history"})
			}
		}
		return
	}
	if e.Complete == nil || st.shell {
		return
	}
	st.items, st.start = e.Complete(string(st.buf[:st.cur]))
	if len(st.items) > 8 {
		st.items = st.items[:8]
	}
}

func (e *Editor) historyMove(st *state, delta int) {
	if st.hist == len(e.history) {
		st.draft = st.text()
	}
	n := st.hist + delta
	if n < 0 || n > len(e.history) {
		return
	}
	st.hist = n
	text := st.draft
	if n < len(e.history) {
		text = e.history[n]
	}
	st.shell = strings.HasPrefix(text, "!")
	st.buf = []rune(strings.TrimPrefix(text, "!"))
	st.cur = len(st.buf)
}

func moveLine(st *state, delta int) bool {
	ls := lineStart(st.buf, st.cur)
	col := st.cur - ls
	if delta < 0 {
		if ls == 0 {
			return false
		}
		prev := lineStart(st.buf, ls-1)
		st.cur = min(prev+col, ls-1)
		return true
	}
	le := lineEnd(st.buf, st.cur)
	if le >= len(st.buf) {
		return false
	}
	next := le + 1
	st.cur = min(next+col, lineEnd(st.buf, next))
	return true
}

func lineStart(b []rune, i int) int {
	for i > 0 && b[i-1] != '\n' {
		i--
	}
	return i
}

func lineEnd(b []rune, i int) int {
	for i < len(b) && b[i] != '\n' {
		i++
	}
	return i
}

func wordLeft(b []rune, i int) int {
	for i > 0 && (b[i-1] == ' ' || b[i-1] == '\n') {
		i--
	}
	for i > 0 && b[i-1] != ' ' && b[i-1] != '\n' {
		i--
	}
	return i
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// Visible is the on-screen width of s, ignoring colour codes.
func Visible(s string) int { return utf8.RuneCountInString(ansiRe.ReplaceAllString(s, "")) }

func clip(s string, w int) string {
	if Visible(s) <= w {
		return s
	}
	plain := []rune(ansiRe.ReplaceAllString(s, ""))
	if w < 1 {
		return ""
	}
	return string(plain[:w-1]) + "…"
}

// layout wraps the buffer into rows of width w and locates the cursor.
func layout(buf []rune, cur, w int) (rows []string, cr, cc int) {
	rows, _, cr, cc = layoutWithStarts(buf, cur, w)
	return rows, cr, cc
}

func layoutWithStarts(buf []rune, cur, w int) (rows []string, starts []int, cr, cc int) {
	var row []rune
	rowStart := 0
	r, c := 0, 0
	for i, ch := range buf {
		if i == cur {
			cr, cc = r, c
		}
		if ch == '\n' {
			rows = append(rows, string(row))
			starts = append(starts, rowStart)
			row, rowStart, r, c = nil, i+1, r+1, 0
			continue
		}
		if c == w {
			rows = append(rows, string(row))
			starts = append(starts, rowStart)
			row, rowStart, r, c = nil, i, r+1, 0
			if i == cur {
				cr, cc = r, c
			}
		}
		row = append(row, ch)
		c++
	}
	if cur >= len(buf) {
		cr, cc = r, c
		if c == w {
			rows = append(rows, string(row))
			starts = append(starts, rowStart)
			row, rowStart, cr, cc = nil, len(buf), r+1, 0
		}
	}
	return append(rows, string(row)), append(starts, rowStart), cr, cc
}

func cursorAt(buf []rune, w, targetRow, targetCol int) int {
	var row []rune
	var rows [][]rune
	var starts []int
	start := 0
	c := 0
	for i, ch := range buf {
		if ch == '\n' {
			rows = append(rows, row)
			starts = append(starts, start)
			row, start, c = nil, i+1, 0
			continue
		}
		if c == w {
			rows = append(rows, row)
			starts = append(starts, start)
			row, start, c = nil, i, 0
		}
		row = append(row, ch)
		c++
	}
	rows = append(rows, row)
	starts = append(starts, start)

	if targetRow < 0 {
		targetRow = 0
	}
	if targetRow >= len(rows) {
		targetRow = len(rows) - 1
	}
	if targetCol < 0 {
		targetCol = 0
	}
	if targetCol > len(rows[targetRow]) {
		targetCol = len(rows[targetRow])
	}
	return starts[targetRow] + targetCol
}

// Cols returns the current terminal width in columns.
func Cols() int { return termCols() }

func highlightRowSelection(row string, rowStart, selA, selB int) string {
	rs := []rune(row)
	lo := max(0, selA-rowStart)
	hi := min(len(rs), selB-rowStart)
	if lo >= hi || lo >= len(rs) || hi <= 0 {
		return row
	}
	left := string(rs[:lo])
	mid := string(rs[lo:hi])
	right := string(rs[hi:])
	if !ui.Color {
		return left + mid + right
	}
	return left + "\x1b[7m" + mid + "\x1b[27m" + right
}

func (e *Editor) buildBoxLines(st *state, title string, w int, focused bool, placeholder string, showMenu bool) (lines []string, cr, cc, firstTextRow, pw, textW int) {
	prompt := e.prompt(st.shell)
	pw = Visible(prompt)
	textW = max(10, w-4-pw)
	rows, starts, cr, cc := layoutWithStarts(st.buf, st.cur, textW)
	selA, selB, hasSel := selectionRange(st)
	st.lastCR, st.lastPW, st.lastTextW = cr, pw, textW
	border, promptC := ui.Amber, ui.Gold
	if st.shell {
		border, promptC = ui.Yellow, ui.Yellow
	}
	if !focused {
		border, promptC = ui.Dim, ui.Dim
	}
	if title != "" {
		lines = append(lines, ui.Dim(clip(title, w)))
	}
	firstTextRow = len(lines) + 1
	boxLabel := "You"
	if st.shell {
		boxLabel = "You · shell !"
	} else if !focused {
		boxLabel = "Scroll Mode"
	}
	dashFill := max(0, w-5-utf8.RuneCountInString(boxLabel))
	lines = append(lines, border("╭─ ")+ui.Bold(border(boxLabel))+border(" "+strings.Repeat("─", dashFill)+"╮"))
	for i, row := range rows {
		lead := strings.Repeat(" ", pw)
		if i == 0 {
			lead = promptC(prompt)
		}
		content, vis := row, utf8.RuneCountInString(row)
		if len(st.buf) == 0 && i == 0 {
			hint := placeholder
			if st.shell {
				hint = "shell command · backspace to leave shell mode"
			}
			content = ui.Dim(clip(hint, textW))
			vis = Visible(content)
		} else if hasSel {
			content = highlightRowSelection(row, starts[i], selA, selB)
		}
		lines = append(lines, border("│ ")+lead+content+strings.Repeat(" ", max(0, textW-vis))+border(" │"))
	}
	lines = append(lines, border("╰"+strings.Repeat("─", w-2)+"╯"))
	if showMenu && e.menuOpen(st) {
		nameW := 0
		for _, it := range st.items {
			nameW = max(nameW, utf8.RuneCountInString(it.Text))
		}
		nameW = min(nameW, w/2)
		for i, it := range st.items {
			name := clip(it.Text, nameW)
			name += strings.Repeat(" ", max(0, nameW-Visible(name)))
			desc := clip(it.Desc, max(0, w-nameW-6))
			if i == st.sel {
				lines = append(lines, "  "+wrapInverse(" "+name+" ")+" "+desc)
			} else {
				lines = append(lines, "   "+ui.Gold(name)+"  "+ui.Dim(desc))
			}
		}
	}
	if e.Status != nil {
		status := e.Status()
		if st.toast != "" {
			status = status + "  " + ui.Green("✓ "+st.toast)
		}
		lines = append(lines, "  "+clip(status, w-2))
	} else if st.toast != "" {
		lines = append(lines, "  "+ui.Green("✓ "+clip(st.toast, w-4)))
	}
	return lines, cr, cc, firstTextRow, pw, textW
}

func (e *Editor) render(st *state, title string) {
	w := termCols() - 1
	if w < 30 {
		w = 30
	}
	lines, cr, cc, firstTextRow, pw, _ := e.buildBoxLines(st, title, w, true, e.Placeholder, true)
	cursorRow := firstTextRow + cr
	var b strings.Builder
	if st.drawnAbove > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", st.drawnAbove)
	}
	b.WriteString("\r\x1b[J")
	b.WriteString(strings.Join(lines, "\r\n"))
	if up := len(lines) - 1 - cursorRow; up > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", up)
	}
	fmt.Fprintf(&b, "\r\x1b[%dG", 3+pw+cc)
	os.Stdout.WriteString(b.String())
	st.drawnAbove = cursorRow
}

func wrapInverse(s string) string {
	if !ui.Color {
		return "[" + s + "]"
	}
	return "\x1b[7;38;5;220m" + s + "\x1b[0m"
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (e *Editor) clear(st *state) {
	var b strings.Builder
	if st.drawnAbove > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", st.drawnAbove)
	}
	b.WriteString("\r\x1b[J")
	os.Stdout.WriteString(b.String())
	st.drawnAbove = 0
}

func (e *Editor) loadHistory() {
	if e.loaded || e.HistoryPath == "" {
		return
	}
	e.loaded = true
	f, err := os.Open(e.HistoryPath)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var s string
		if json.Unmarshal(sc.Bytes(), &s) == nil {
			e.history = append(e.history, s)
		}
	}
	if len(e.history) > 500 {
		e.history = e.history[len(e.history)-500:]
	}
}

func (e *Editor) add(line string) {
	if strings.TrimSpace(line) == "" || (len(e.history) > 0 && e.history[len(e.history)-1] == line) {
		return
	}
	e.history = append(e.history, line)
	if e.HistoryPath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(e.HistoryPath), 0o700)
	if f, err := os.OpenFile(e.HistoryPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		b, _ := json.Marshal(line)
		f.Write(append(b, '\n'))
		f.Close()
	}
}
