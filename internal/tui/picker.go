package tui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/bhavik/aurum/internal/ui"
)

// ErrUnsupportedTTY is returned by PickList when stdin/stderr is not an interactive terminal.
var ErrUnsupportedTTY = errors.New("interactive picker requires a terminal")

type pickerState struct {
	prompt    string
	options   []string
	allowFree bool
	multi     bool

	query    []rune
	filtered []int
	cursor   int
	offset   int
	selected map[int]bool
}

func newPickerState(prompt string, options []string, allowFree, multi bool) *pickerState {
	ps := &pickerState{
		prompt:    prompt,
		options:   options,
		allowFree: allowFree,
		multi:     multi,
		selected:  make(map[int]bool),
	}
	ps.refilter()
	return ps
}

func (ps *pickerState) refilter() {
	ps.filtered = filterOptions(ps.options, string(ps.query))
	if len(ps.filtered) == 0 {
		ps.cursor = 0
		ps.offset = 0
		return
	}
	if ps.cursor >= len(ps.filtered) {
		ps.cursor = len(ps.filtered) - 1
	}
	if ps.cursor < 0 {
		ps.cursor = 0
	}
	if ps.offset > ps.cursor {
		ps.offset = ps.cursor
	}
}

func (ps *pickerState) clampWindow(maxVis int) {
	if maxVis < 1 {
		maxVis = 1
	}
	if ps.cursor < ps.offset {
		ps.offset = ps.cursor
	}
	if ps.cursor >= ps.offset+maxVis {
		ps.offset = ps.cursor - maxVis + 1
	}
	if ps.offset < 0 {
		ps.offset = 0
	}
}

func (ps *pickerState) handleKey(k key, maxVis int) (done, cancelled bool) {
	switch k.name {
	case "esc", "ctrl-c", "ctrl-d":
		return true, true
	case "enter", "newline":
		return true, false
	case "up":
		if ps.cursor > 0 {
			ps.cursor--
		}
	case "down":
		if ps.cursor+1 < len(ps.filtered) {
			ps.cursor++
		}
	case "pageup":
		ps.cursor = max(0, ps.cursor-maxVis)
	case "pagedown":
		if len(ps.filtered) > 0 {
			ps.cursor = min(len(ps.filtered)-1, ps.cursor+maxVis)
		}
	case "home":
		ps.cursor = 0
	case "end":
		if len(ps.filtered) > 0 {
			ps.cursor = len(ps.filtered) - 1
		}
	case "tab":
		if ps.multi && len(ps.filtered) > 0 {
			idx := ps.filtered[ps.cursor]
			ps.selected[idx] = !ps.selected[idx]
			if ps.cursor+1 < len(ps.filtered) {
				ps.cursor++
			}
		}
	case "backspace":
		if len(ps.query) > 0 {
			ps.query = ps.query[:len(ps.query)-1]
			ps.cursor = 0
			ps.refilter()
		}
	case "wordback":
		n := len(ps.query)
		for n > 0 && unicode.IsSpace(ps.query[n-1]) {
			n--
		}
		for n > 0 && !unicode.IsSpace(ps.query[n-1]) {
			n--
		}
		ps.query = ps.query[:n]
		ps.cursor = 0
		ps.refilter()
	case "killline":
		ps.query = nil
		ps.cursor = 0
		ps.refilter()
	case "paste":
		for _, r := range k.paste {
			if r != '\r' && r != '\n' {
				ps.query = append(ps.query, r)
			}
		}
		ps.cursor = 0
		ps.refilter()
	case "rune":
		ps.query = append(ps.query, k.r)
		ps.cursor = 0
		ps.refilter()
	}
	ps.clampWindow(maxVis)
	return false, false
}

func (ps *pickerState) result() []string {
	q := strings.TrimSpace(string(ps.query))
	if ps.multi {
		var out []string
		for i, opt := range ps.options {
			if ps.selected[i] {
				out = append(out, opt)
			}
		}
		if len(out) > 0 {
			return out
		}
		if len(ps.filtered) > 0 {
			return []string{ps.options[ps.filtered[ps.cursor]]}
		}
		if ps.allowFree && q != "" {
			return []string{q}
		}
		return nil
	}
	if len(ps.filtered) > 0 {
		return []string{ps.options[ps.filtered[ps.cursor]]}
	}
	if ps.allowFree && q != "" {
		return []string{q}
	}
	return nil
}

// filterOptions returns indices into options matching query tokens.
// Exact/substring matches are ranked ahead of subsequence fuzzy matches.
func filterOptions(options []string, query string) []int {
	tokens := strings.Fields(strings.ToLower(query))
	if len(tokens) == 0 {
		all := make([]int, len(options))
		for i := range options {
			all[i] = i
		}
		return all
	}
	var sub, fuzzy []int
	for i, opt := range options {
		low := strings.ToLower(opt)
		allSub, allFuzzy := true, true
		for _, tok := range tokens {
			if !strings.Contains(low, tok) {
				allSub = false
			}
			if !isSubseq(low, tok) {
				allFuzzy = false
				break
			}
		}
		if allSub {
			sub = append(sub, i)
		} else if allFuzzy {
			fuzzy = append(fuzzy, i)
		}
	}
	return append(sub, fuzzy...)
}

func isSubseq(haystack, needle string) bool {
	if needle == "" {
		return true
	}
	nr := []rune(needle)
	j := 0
	for _, r := range haystack {
		if r == nr[j] {
			j++
			if j == len(nr) {
				return true
			}
		}
	}
	return false
}

// PickList opens an inline raw-mode interactive selector on stderr when fzf is unavailable.
func PickList(prompt string, options []string, allowFree, multi bool) ([]string, error) {
	if !ui.IsTTY(os.Stdin) || !ui.IsTTY(os.Stderr) {
		return nil, ErrUnsupportedTTY
	}
	restore, err := makeRaw(0)
	if err != nil {
		return nil, ErrUnsupportedTTY
	}

	keys, stop, done := make(chan []byte, 32), make(chan struct{}), make(chan struct{})
	go readLoop(keys, stop, done)
	defer func() {
		close(stop)
		<-done
		restore()
	}()

	ps := newPickerState(prompt, options, allowFree, multi)
	renderedLines := 0
	render := func(clearOnly bool) {
		if renderedLines > 0 {
			fmt.Fprintf(os.Stderr, "\r\x1b[%dA\x1b[J", renderedLines)
		} else {
			fmt.Fprint(os.Stderr, "\r\x1b[J")
		}
		if clearOnly {
			renderedLines = 0
			return
		}
		lines := ps.renderLines(termCols(), pickerMaxRows())
		for _, l := range lines {
			fmt.Fprintf(os.Stderr, "%s\r\n", l)
		}
		renderedLines = len(lines)
	}

	render(false)
	var pending []byte
	for {
		b := <-keys
		pending = append(pending, b...)
		for len(pending) > 0 {
			if len(pending) == 1 && pending[0] == 0x1b {
				// Briefly wait to distinguish lone Esc from an arrow/function escape sequence.
				select {
				case more := <-keys:
					pending = append(pending, more...)
				case <-time.After(25 * time.Millisecond):
				}
			}
			k, n := parseKey(pending)
			if n == 0 {
				break
			}
			pending = pending[n:]
			fin, cancelled := ps.handleKey(k, pickerMaxRows())
			if fin {
				render(true)
				if cancelled {
					return nil, errors.New("selection cancelled")
				}
				return ps.result(), nil
			}
		}
		render(false)
	}
}

func pickerMaxRows() int {
	r := termRows()/3 - 2
	if r < 4 {
		return 4
	}
	if r > 12 {
		return 12
	}
	return r
}

func (ps *pickerState) renderLines(cols, maxVis int) []string {
	if cols < 20 {
		cols = 80
	}
	hint := "type to filter · ↑↓ move · enter confirm · esc cancel"
	if ps.multi {
		hint = "type to filter · ↑↓ move · tab mark · enter confirm · esc cancel"
	}
	header := ui.Amber(ui.Bold("◆ "+ps.prompt)) + " " + ui.Dim("["+hint+"]")
	lines := []string{clip(header, cols)}

	counts := fmt.Sprintf("(%d/%d)", len(ps.filtered), len(ps.options))
	if ps.multi && len(ps.selected) > 0 {
		marked := 0
		for _, v := range ps.selected {
			if v {
				marked++
			}
		}
		if marked > 0 {
			counts = fmt.Sprintf("(%d/%d · %d marked)", len(ps.filtered), len(ps.options), marked)
		}
	}
	qLine := ui.Gold("> ") + string(ps.query) + ui.Dim("█ "+counts)
	lines = append(lines, clip(qLine, cols))

	if len(ps.filtered) == 0 {
		empty := "  " + ui.Dim("(no matches)")
		if ps.allowFree && strings.TrimSpace(string(ps.query)) != "" {
			empty = "  " + ui.Cyan("press enter to use: "+strings.TrimSpace(string(ps.query)))
		}
		return append(lines, clip(empty, cols))
	}

	ps.clampWindow(maxVis)
	end := min(len(ps.filtered), ps.offset+maxVis)
	for row := ps.offset; row < end; row++ {
		idx := ps.filtered[row]
		opt := ps.options[idx]
		prefix := "  "
		if row == ps.cursor {
			prefix = ui.Gold("▸ ")
		}
		mark := ""
		if ps.multi {
			if ps.selected[idx] {
				mark = ui.Green("[✓] ")
			} else {
				mark = ui.Dim("[ ] ")
			}
		}
		text := opt
		if row == ps.cursor {
			text = ui.Bold(opt)
		}
		lines = append(lines, clip(prefix+mark+text, cols))
	}
	return lines
}
