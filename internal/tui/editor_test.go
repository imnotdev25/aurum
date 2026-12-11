package tui

import (
	"strings"
	"testing"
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
