package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bhavik/aurum/internal/ui"
)

func keys(t *testing.T, s string) []key {
	t.Helper()
	b := []byte(s)
	var out []key
	for len(b) > 0 {
		k, n := parseKey(b)
		if n == 0 {
			t.Fatalf("incomplete sequence %q", b)
		}
		out = append(out, k)
		b = b[n:]
	}
	return out
}

func TestParseKeys(t *testing.T) {
	got := keys(t, "a\x1b[A\x1b[Z\x1b[200~x\ny\x1b[201~\r\x03é")
	want := []string{"rune", "up", "shift-tab", "paste", "enter", "ctrl-c", "rune"}
	if len(got) != len(want) {
		t.Fatalf("got %d keys: %+v", len(got), got)
	}
	for i, k := range got {
		if k.name != want[i] {
			t.Errorf("%d: %s want %s", i, k.name, want[i])
		}
	}
	if got[3].paste != "x\ny" || got[6].r != 'é' {
		t.Fatalf("paste=%q rune=%q", got[3].paste, got[6].r)
	}
	if _, n := parseKey([]byte("\x1b[1;5")); n != 0 {
		t.Fatal("partial CSI should wait for more bytes")
	}
}

func feed(e *Editor, st *state, s string, t *testing.T) (string, Event, bool) {
	for _, k := range keys(t, s) {
		if text, ev, done := e.handle(st, k); done {
			return text, ev, true
		}
	}
	return "", Submit, false
}

func TestCompletionAcceptAndSubmit(t *testing.T) {
	e := &Editor{Complete: func(before string) ([]Item, int) {
		if strings.HasPrefix(before, "/") && !strings.Contains(before, " ") {
			return []Item{{Text: "/help", Submit: true}, {Text: "/mode", Desc: "pin a mode"}}, 0
		}
		return nil, 0
	}}
	st := &state{}
	e.update(st)
	// Arrow down highlights /mode, enter inserts it (it takes arguments).
	if _, _, done := feed(e, st, "/m\x1b[B", t); done {
		t.Fatal("should not be done")
	}
	if _, _, done := feed(e, st, "\x1b[A\x1b[B\r", t); done || string(st.buf) != "/mode " {
		t.Fatalf("buf %q done=%v", string(st.buf), done)
	}
	st = &state{}
	if text, ev, done := feed(e, st, "/h\r", t); !done || ev != Submit || text != "/help" {
		t.Fatalf("submit: %q %v %v", text, ev, done)
	}
}

func TestShellModeAndEditing(t *testing.T) {
	e := &Editor{}
	st := &state{}
	if text, _, done := feed(e, st, "!ls -la\r", t); !done || text != "!ls -la" {
		t.Fatalf("shell: %q", text)
	}
	st = &state{}
	feed(e, st, "!\x7f", t) // backspace on empty shell line leaves shell mode
	if st.shell {
		t.Fatal("should have left shell mode")
	}
	st = &state{}
	if text, _, _ := feed(e, st, "hello world\x17\x17there\r", t); text != "there" {
		t.Fatalf("ctrl-w: %q", text)
	}
	st = &state{}
	if text, _, _ := feed(e, st, "a\\\rb\r", t); text != "a\nb" {
		t.Fatalf("continuation: %q", text)
	}
	st = &state{}
	if _, ev, done := feed(e, st, "\x03", t); !done || ev != Interrupt {
		t.Fatal("ctrl-c on empty line should interrupt")
	}
	st = &state{}
	if _, ev, done := feed(e, st, "\x1b[Z", t); !done || ev != CycleMode {
		t.Fatal("shift-tab should cycle mode")
	}
}

func TestMouseClickPositionsCursor(t *testing.T) {
	e := &Editor{}
	st := &state{
		buf:       []rune("hello\nworld"),
		cur:       11, // end of "world" (row 1, col 5)
		lastCR:    1,
		lastPW:    2, // "› "
		lastTextW: 60,
	}
	// Click on row 10, col 7 (3 + pw(2) + 2 = col 7 -> index 2 of "hello" = 'l')
	// CPR reports cursor currently at row 11, col 10 (row 11 - lastCR(1) = row 10 is first text row).
	feed(e, st, "\x1b[<0;7;10M\x1b[11;10R", t)
	if st.cur != 2 {
		t.Fatalf("expected cursor at index 2 ('l' in hello), got %d", st.cur)
	}
	// Insert 'X' at clicked position -> "heXllo\nworld".
	text, _, done := feed(e, st, "X\r", t)
	if !done || text != "heXllo\nworld" {
		t.Fatalf("got %q done=%v", text, done)
	}
}

func TestCtrlRHistorySearch(t *testing.T) {
	e := &Editor{history: []string{"git status", "go test ./internal/tui", "ls -la"}}
	st := &state{}
	feed(e, st, "\x12tui\r", t)
	if string(st.buf) != "go test ./internal/tui" || st.histSearch {
		t.Fatalf("expected ctrl-r match loaded into buf, got %q histSearch=%v", string(st.buf), st.histSearch)
	}
}

func TestPageUpAndWheelTriggerScrollUp(t *testing.T) {
	e := &Editor{}
	st := &state{}
	if _, ev, done := feed(e, st, "\x1b[5~", t); !done || ev != ScrollUp {
		t.Fatalf("expected PageUp to return ScrollUp, got ev=%v done=%v", ev, done)
	}
	st = &state{}
	if _, ev, done := feed(e, st, "\x1b[<64;10;5M", t); !done || ev != ScrollUp {
		t.Fatalf("expected wheel up on empty input to return ScrollUp, got ev=%v done=%v", ev, done)
	}
}

func TestHistory(t *testing.T) {
	e := &Editor{history: []string{"first", "!echo hi"}}
	st := &state{hist: 2}
	feed(e, st, "draft\x1b[A", t)
	if st.text() != "!echo hi" || !st.shell {
		t.Fatalf("up: %q", st.text())
	}
	feed(e, st, "\x1b[A", t)
	if st.text() != "first" {
		t.Fatalf("up2: %q", st.text())
	}
	feed(e, st, "\x1b[B\x1b[B", t)
	if st.text() != "draft" {
		t.Fatalf("draft restored: %q", st.text())
	}
}

func TestLayoutWrapsAndPlacesCursor(t *testing.T) {
	rows, cr, cc := layout([]rune("abcdef\ngh"), 9, 4)
	if strings.Join(rows, "|") != "abcd|ef|gh" || cr != 2 || cc != 2 {
		t.Fatalf("rows=%q cursor=%d,%d", rows, cr, cc)
	}
	if rows, cr, cc := layout([]rune("abcd"), 4, 4); len(rows) != 2 || cr != 1 || cc != 0 {
		t.Fatalf("full row: %q %d,%d", rows, cr, cc)
	}
}

func TestScrollPagerInteractiveModesAndFixedBox(t *testing.T) {
	e := &Editor{
		Status: func() string { return "status-bar" },
	}
	st := &state{
		buf: []rune("draft"),
		cur: 5,
	}
	ps := &pagerState{
		st:           st,
		lines:        make([]string, 40),
		offset:       20,
		inputFocused: false,
		boxTopRow:    18,
		firstTextRow: 1,
	}
	viewH := 16

	// 1. PageUp in Editor preserves typed draft.
	text, ev, done := feed(e, &state{buf: []rune("draft"), cur: 5}, "\x1b[5~", t)
	if !done || ev != ScrollUp || text != "draft" {
		t.Fatalf("expected ScrollUp with preserved draft, got text=%q ev=%v done=%v", text, ev, done)
	}

	// 2. While in Scroll Mode, scrolling keys move offset and leave input box unfocused & unchanged.
	for _, k := range keys(t, "kk\x1b[B") { // -1, -1, +3 => net +1
		if _, _, done := e.handlePagerKey(ps, k, viewH); done {
			t.Fatal("scrolling keys should not exit pager")
		}
	}
	if ps.offset != 21 || ps.inputFocused || st.text() != "draft" {
		t.Fatalf("scroll state mismatch: offset=%d focused=%v draft=%q", ps.offset, ps.inputFocused, st.text())
	}

	// Verify buildBoxLines height stays fixed regardless of transcript scrolling.
	box1, _, _, _, _, _ := e.buildBoxLines(ps.st, "", 80, ps.inputFocused, "scroll", false)
	ps.offset = 0
	box2, _, _, _, _, _ := e.buildBoxLines(ps.st, "", 80, ps.inputFocused, "scroll", false)
	if len(box1) != len(box2) || len(box1) != 4 { // top, row, bottom, status
		t.Fatalf("docked box height changed while scrolling: %d vs %d", len(box1), len(box2))
	}

	// 3. Pressing Enter switches from Scroll Mode to Input Mode (does not exit or submit).
	if _, _, done := e.handlePagerKey(ps, keys(t, "\r")[0], viewH); done || !ps.inputFocused {
		t.Fatalf("expected Enter to enter Input Mode without exiting, focused=%v done=%v", ps.inputFocused, done)
	}

	// 4. Typing edits the docked input box, and mouse wheel still scrolls transcript above.
	for _, k := range keys(t, "!\x1b[<64;10;4M") {
		if _, _, done := e.handlePagerKey(ps, k, viewH); done {
			t.Fatal("typing and wheel in Input Mode should not exit")
		}
	}
	if st.text() != "draft!" || ps.offset != 0 {
		t.Fatalf("expected buf='draft!' and offset clamped to 0, got %q offset=%d", st.text(), ps.offset)
	}

	// 5. Esc in Input Mode returns to Scroll Mode while keeping draft; 'q' then exits returning Wake + draft.
	if _, _, done := e.handlePagerKey(ps, keys(t, "\x1b")[0], viewH); done || ps.inputFocused {
		t.Fatalf("expected Esc in Input Mode to return to Scroll Mode, focused=%v done=%v", ps.inputFocused, done)
	}
	gotDraft, ev, done := e.handlePagerKey(ps, keys(t, "q")[0], viewH)
	if !done || ev != Wake || gotDraft != "draft!" {
		t.Fatalf("expected q in Scroll Mode to return Wake with draft, got draft=%q ev=%v done=%v", gotDraft, ev, done)
	}

	// 6. Pressing Enter to enter Input Mode and Enter again submits the prompt.
	ps.inputFocused = false
	_, _, _ = e.handlePagerKey(ps, keys(t, "\r")[0], viewH)
	subText, subEv, subDone := e.handlePagerKey(ps, keys(t, "\r")[0], viewH)
	if !subDone || subEv != Submit || subText != "draft!" {
		t.Fatalf("expected second Enter to submit 'draft!', got %q ev=%v done=%v", subText, subEv, subDone)
	}

	// 7. Clicking inside the docked input box focuses Input Mode and positions cursor.
	ps.inputFocused = false
	ps.st.lastPW = 2
	ps.st.lastTextW = 60
	// row 19 = boxTopRow(18) + firstTextRow(1), col 7 = 3 + 2 + 2 -> index 2 of "draft!"
	if _, _, done := e.handlePagerKey(ps, keys(t, "\x1b[<0;7;19M")[0], viewH); done || !ps.inputFocused || ps.st.cur != 2 {
		t.Fatalf("expected click on docked box to focus and place cursor at 2, got focused=%v cur=%d done=%v", ps.inputFocused, ps.st.cur, done)
	}
}

func TestEditorSelectionCopyAndCtrlVPaste(t *testing.T) {
	prevW, prevR := clipboardWriteFn, clipboardReadFn
	defer func() { clipboardWriteFn, clipboardReadFn = prevW, prevR }()

	copied := ""
	clipboardWriteFn = func(s string) error { copied = s; return nil }
	clipboardReadFn = func() (string, error) { return "CLIP", nil }

	e := &Editor{}
	st := &state{buf: []rune("hello world"), cur: 11}
	// Shift+Left 5 times selects "world", then Ctrl-C copies without wiping buffer.
	feed(e, st, "\x1b[1;2D\x1b[1;2D\x1b[1;2D\x1b[1;2D\x1b[1;2D\x03", t)
	if copied != "world" {
		t.Fatalf("expected copied='world', got %q", copied)
	}
	if st.text() != "hello world" {
		t.Fatalf("Ctrl-C with active selection must not clear input, got %q", st.text())
	}

	// Re-select "world" via mouse drag and release, then Ctrl-V replaces selection with "CLIP".
	st.lastCR, st.lastPW, st.lastTextW = 0, 2, 60
	feed(e, st, "\x1b[<0;11;5M\x1b[5;15R", t) // col 11 -> index 6 ('w')
	feed(e, st, "\x1b[<32;16;5M\x1b[<0;16;5m", t)
	if copied != "world" {
		t.Fatalf("expected mouse drag copy 'world', got %q", copied)
	}
	feed(e, st, "\x16", t) // Ctrl-V
	if st.text() != "hello CLIP" {
		t.Fatalf("expected Ctrl-V to replace selection -> 'hello CLIP', got %q", st.text())
	}
}

func TestLargePasteSpillsToDotAurumPastes(t *testing.T) {
	cwd := t.TempDir()
	e := &Editor{
		Cwd:            cwd,
		PasteDir:       filepath.Join(cwd, ".aurum", "pastes"),
		PasteThreshold: 120,
	}
	st := &state{}
	big := strings.Repeat("log line with detail\n", 10)
	feed(e, st, "\x1b[200~"+big+"\x1b[201~", t)

	got := st.text()
	if !strings.HasPrefix(got, "[pasted .aurum/pastes/") || !strings.HasSuffix(got, "]") {
		t.Fatalf("expected compact paste reference token, got %q", got)
	}
	inside := strings.TrimPrefix(got, "[pasted ")
	relPath, _, _ := strings.Cut(inside, " ")
	data, err := os.ReadFile(filepath.Join(cwd, relPath))
	if err != nil {
		t.Fatalf("expected saved paste file at %s: %v", relPath, err)
	}
	if string(data) != big {
		t.Fatalf("saved paste file contents mismatch")
	}

	// Small pastes still inline directly.
	st2 := &state{}
	feed(e, st2, "\x1b[200~tiny\x1b[201~", t)
	if st2.text() != "tiny" {
		t.Fatalf("expected small paste inline, got %q", st2.text())
	}
}

func TestScrollPagerMouseDragSelectAndCopy(t *testing.T) {
	prevColor := ui.Color
	ui.Color = true
	defer func() { ui.Color = prevColor }()

	prevW := clipboardWriteFn
	defer func() { clipboardWriteFn = prevW }()
	copied := ""
	clipboardWriteFn = func(s string) error { copied = s; return nil }

	e := &Editor{}
	ps := &pagerState{
		st: &state{},
		lines: []string{
			"\x1b[36malpha beta\x1b[0m",
			"gamma delta",
			"epsilon",
		},
		offset:    0,
		boxTopRow: 10,
	}
	viewH := 8

	// Drag from row 2 col 7 ('b' in "alpha beta") to row 3 col 6 (after "gamma").
	for _, k := range keys(t, "\x1b[<0;7;2M\x1b[<32;6;3M\x1b[<0;6;3m") {
		if _, _, done := e.handlePagerKey(ps, k, viewH); done {
			t.Fatal("drag select should stay in Scroll Mode")
		}
	}
	if copied != "beta\ngamma" {
		t.Fatalf("expected copied 'beta\\ngamma', got %q", copied)
	}
	// Rendered selected line should wrap selection in reverse video without ANSI leakage.
	a, b, ok := ps.normalizedSelection()
	if !ok {
		t.Fatal("expected active selection")
	}
	rendered := renderSelectedTranscriptLine(ps.lines[0], 0, 80, a, b)
	if !strings.Contains(rendered, "alpha \x1b[7mbeta\x1b[27m") {
		t.Fatalf("unexpected selected line render: %q", rendered)
	}
}

func TestLiveSessionStreamsAndQueuesNonBlocking(t *testing.T) {
	prevColor := ui.Color
	ui.Color = true
	defer func() { ui.Color = prevColor }()

	var out strings.Builder
	var queued []string
	cancelled := false
	e := &Editor{}
	ls := newLiveSession(e, &out, func(s string) {
		queued = append(queued, s)
	}, func() {
		cancelled = true
	}, func() int {
		return len(queued)
	})

	// Simulate streaming partial + newline output while user types and submits a queued prompt.
	w := ls.Writer()
	_, _ = w.Write([]byte("partial "))
	ls.feedBytes([]byte("next prompt"))
	if ls.st.text() != "next prompt" {
		t.Fatalf("expected live typing preserved while streaming, got %q", ls.st.text())
	}
	ls.feedBytes([]byte("\r")) // Submit -> should queue without blocking!
	if len(queued) != 1 || queued[0] != "next prompt" {
		t.Fatalf("expected queued prompt ['next prompt'], got %+v", queued)
	}
	if ls.st.text() != "" {
		t.Fatalf("expected input box cleared after queuing, got %q", ls.st.text())
	}

	// Simulate remaining stream newline + typing draft preserved on Stop().
	_, _ = w.Write([]byte("done\n"))
	ls.feedBytes([]byte("half typed"))
	draft := ls.Stop()
	if draft != "half typed" {
		t.Fatalf("expected draft preserved after Stop(), got %q", draft)
	}
	if !strings.Contains(out.String(), "partial done") || !strings.Contains(out.String(), "₇₉Au") {
		t.Fatalf("expected streamed output and aurum animation in live output, got:\n%s", out.String())
	}
	if cancelled {
		t.Fatal("should not have cancelled")
	}
}
