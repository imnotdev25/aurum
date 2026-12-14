package tui

import (
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/bhavik/aurum/internal/ui"
)

// LiveSession keeps the Editor input box visibly docked at the bottom of the
// terminal with an animated gold status bar just above it while Aurum is
// streaming output, allowing the user to type and queue follow-up prompts
// or /btw questions without blocking or interrupting the active turn.
type LiveSession struct {
	ed       *Editor
	st       *state
	out      io.Writer
	onSubmit func(string)
	onCancel func()
	queuedFn func() int

	mu         sync.Mutex
	activity   string
	actSeed    int
	actStart   time.Time
	tick       int
	partial    string
	drawnAbove int
	pending    []byte
	stopped    bool
	paused     atomic.Bool

	restore func()
	keys    chan []byte
	readStop chan struct{}
	readDone chan struct{}
	loopStop chan struct{}
	loopDone chan struct{}
}

// StartLive enters non-blocking live streaming mode: raw input stays active
// and the docked input box + animation remain visible while output writes go
// through Writer(). Returns an error if raw mode cannot be activated.
func (e *Editor) StartLive(out io.Writer, onSubmit func(string), onCancel func(), queuedCount func() int) (*LiveSession, error) {
	restore, err := makeRaw(0)
	if err != nil {
		if restore != nil {
			restore()
		}
		return nil, err
	}
	e.loadHistory()
	ls := newLiveSession(e, out, onSubmit, onCancel, queuedCount)
	ls.restore = restore
	_, _ = io.WriteString(out, "\x1b[?2004h\x1b[?1000h\x1b[?1002h\x1b[?1006h")

	ls.startReaderLocked()
	ls.loopStop = make(chan struct{})
	ls.loopDone = make(chan struct{})

	ls.mu.Lock()
	ls.drawDockLocked()
	ls.mu.Unlock()

	go ls.runLoop()
	return ls, nil
}

func newLiveSession(e *Editor, out io.Writer, onSubmit func(string), onCancel func(), queuedCount func() int) *LiveSession {
	return &LiveSession{
		ed:       e,
		st:       &state{hist: len(e.history)},
		out:      out,
		onSubmit: onSubmit,
		onCancel: onCancel,
		queuedFn: queuedCount,
		actSeed:  rand.IntN(16),
		actStart: time.Now(),
	}
}

func (ls *LiveSession) startReaderLocked() {
	ls.keys = make(chan []byte, 64)
	ls.readStop = make(chan struct{})
	ls.readDone = make(chan struct{})
	go readLoop(ls.keys, ls.readStop, ls.readDone)
}

func (ls *LiveSession) stopReaderLocked() {
	if ls.readStop != nil {
		close(ls.readStop)
		<-ls.readDone
		ls.readStop = nil
		ls.readDone = nil
		ls.keys = nil
	}
}

func (ls *LiveSession) runLoop() {
	defer close(ls.loopDone)
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()
	for {
		ls.mu.Lock()
		keysCh := ls.keys
		ls.mu.Unlock()

		select {
		case <-ls.loopStop:
			return
		case <-ticker.C:
			if ls.paused.Load() {
				continue
			}
			ls.mu.Lock()
			if !ls.stopped && !ls.paused.Load() {
				ls.tick++
				ls.redrawDockLocked()
			}
			ls.mu.Unlock()
		case b, ok := <-keysCh:
			if keysCh == nil {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			if !ok {
				continue
			}
			ls.feedBytes(b)
		}
	}
}

func (ls *LiveSession) feedBytes(b []byte) {
	var toSubmit []string
	var cancelNow bool

	ls.mu.Lock()
	if ls.stopped || ls.paused.Load() {
		ls.mu.Unlock()
		return
	}
	ls.pending = append(ls.pending, b...)
	for len(ls.pending) > 0 {
		k, n := parseKey(ls.pending)
		if n == 0 {
			break
		}
		ls.pending = ls.pending[n:]
		text, ev, done := ls.ed.handle(ls.st, k)
		if done {
			switch ev {
			case Submit:
				if strings.TrimSpace(text) != "" {
					ls.ed.add(text)
					toSubmit = append(toSubmit, text)
				}
				ls.st.buf, ls.st.cur, ls.st.shell, ls.st.selActive = nil, 0, false, false
				ls.st.hist = len(ls.ed.history)
				ls.ed.update(ls.st)
			case Interrupt:
				cancelNow = true
			case CycleMode:
				// Ignore mode cycle cleanly while streaming.
			}
		}
	}
	ls.redrawDockLocked()
	ls.mu.Unlock()

	for _, txt := range toSubmit {
		if ls.onSubmit != nil {
			ls.onSubmit(txt)
		}
	}
	if cancelNow && ls.onCancel != nil {
		ls.onCancel()
	}
}

// Writer returns an io.Writer synchronized with the docked animation + input box.
func (ls *LiveSession) Writer() io.Writer {
	return liveWriter{ls: ls}
}

type liveWriter struct{ ls *LiveSession }

func (w liveWriter) Write(p []byte) (int, error) {
	w.ls.writeOutput(p)
	return len(p), nil
}

func (ls *LiveSession) writeOutput(p []byte) {
	if len(p) == 0 {
		return
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.stopped || ls.paused.Load() {
		_, _ = ls.out.Write(p)
		return
	}
	ls.eraseDockLocked()
	s := strings.ReplaceAll(string(p), "\r\n", "\n")
	combined := ls.partial + s
	if idx := strings.LastIndexByte(combined, '\n'); idx >= 0 {
		_, _ = io.WriteString(ls.out, combined[:idx+1])
		ls.partial = combined[idx+1:]
	} else {
		ls.partial = combined
	}
	ls.drawDockLocked()
}

// SetActivity updates the live processing spinner label above the input box
// and returns a stop callback.
func (ls *LiveSession) SetActivity(msg string) func() {
	ls.mu.Lock()
	ls.activity = msg
	ls.actStart = time.Now()
	if !ls.stopped && !ls.paused.Load() {
		ls.redrawDockLocked()
	}
	ls.mu.Unlock()
	return func() {
		ls.mu.Lock()
		if ls.activity == msg {
			ls.activity = ""
			ls.actStart = time.Now()
		}
		if !ls.stopped && !ls.paused.Load() {
			ls.redrawDockLocked()
		}
		ls.mu.Unlock()
	}
}

// Pause temporarily restores cooked terminal mode while running an interactive
// prompt (such as tool approval confirmation), then resumes the live dock.
func (ls *LiveSession) Pause(fn func() bool) bool {
	ls.paused.Store(true)
	ls.mu.Lock()
	ls.eraseDockLocked()
	if ls.partial != "" {
		_, _ = io.WriteString(ls.out, ls.partial+"\n")
		ls.partial = ""
	}
	ls.stopReaderLocked()
	_, _ = io.WriteString(ls.out, "\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[?2004l")
	if ls.restore != nil {
		ls.restore()
	}
	ls.mu.Unlock()

	ok := fn()

	ls.mu.Lock()
	if !ls.stopped {
		if restore, err := makeRaw(0); err == nil {
			ls.restore = restore
		}
		_, _ = io.WriteString(ls.out, "\x1b[?2004h\x1b[?1000h\x1b[?1002h\x1b[?1006h")
		ls.startReaderLocked()
		ls.paused.Store(false)
		ls.drawDockLocked()
	} else {
		ls.paused.Store(false)
	}
	ls.mu.Unlock()
	return ok
}

// Stop terminates the live session, cleans up the dock and raw mode, and returns
// any unsubmitted draft text typed into the input box.
func (ls *LiveSession) Stop() string {
	ls.mu.Lock()
	if ls.stopped {
		draft := ls.st.text()
		ls.mu.Unlock()
		return draft
	}
	ls.stopped = true
	ls.mu.Unlock()

	if ls.loopStop != nil {
		close(ls.loopStop)
		<-ls.loopDone
	}

	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.stopReaderLocked()
	ls.eraseDockLocked()
	if ls.partial != "" {
		_, _ = io.WriteString(ls.out, ls.partial+"\n")
		ls.partial = ""
	}
	_, _ = io.WriteString(ls.out, "\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[?2004l")
	if ls.restore != nil {
		ls.restore()
		ls.restore = nil
	}
	return ls.st.text()
}

func (ls *LiveSession) eraseDockLocked() {
	if ls.drawnAbove > 0 {
		fmt.Fprintf(ls.out, "\x1b[%dA\r\x1b[J", ls.drawnAbove)
		ls.drawnAbove = 0
	} else {
		_, _ = io.WriteString(ls.out, "\r\x1b[J")
	}
}

func (ls *LiveSession) redrawDockLocked() {
	ls.eraseDockLocked()
	ls.drawDockLocked()
}

func (ls *LiveSession) drawDockLocked() {
	w := termCols() - 1
	if w < 30 {
		w = 30
	}
	var b strings.Builder
	partialRows := 0
	if ls.partial != "" {
		b.WriteString(ls.partial)
		b.WriteString("\r\n")
		visP := max(1, Visible(ls.partial))
		partialRows = (visP + w - 1) / w
	}

	// Cool animated gold/aurum line directly above the docked input box.
	anim := ui.SpinFrame(ls.activity, ls.tick, ls.actSeed, time.Since(ls.actStart))
	if ls.queuedFn != nil {
		if qn := ls.queuedFn(); qn > 0 {
			anim += "  " + ui.Cyan(fmt.Sprintf("📬 %d queued", qn))
		}
	}
	b.WriteString(clip(anim, w))
	b.WriteString("\r\n")

	hint := "streaming · type to queue follow-up or /btw · Ctrl-C cancels"
	boxLines, cr, cc, firstTextRow, pw, _ := ls.ed.buildBoxLines(ls.st, "", w, true, hint, true)
	b.WriteString(strings.Join(boxLines, "\r\n"))

	// Cursor sits inside the live input box so typing feels seamless.
	dockTopOffset := partialRows + 1 // partial lines + animation line
	cursorRow := dockTopOffset + firstTextRow + cr
	totalTempRows := dockTopOffset + len(boxLines)
	if up := totalTempRows - 1 - cursorRow; up > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", up)
	}
	fmt.Fprintf(&b, "\r\x1b[%dG", 3+pw+cc)
	_, _ = io.WriteString(ls.out, b.String())
	ls.drawnAbove = cursorRow
	ls.st.drawnAbove = cursorRow
	_ = utf8.RuneCountInString("")
}
