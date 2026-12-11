package tui

import (
	"fmt"
	"os"
	"strings"

	"github.com/bhavik/aurum/internal/ui"
)

// Pager opens an interactive scrollable view over content (supporting arrow keys,
// j/k, PageUp/PageDown, g/G, and mouse wheel). Starts scrolled to the bottom
// so the user can immediately scroll up through prior responses.
func Pager(title, content string) {
	if strings.TrimSpace(content) == "" {
		fmt.Println("no responses in current session yet")
		return
	}
	restore, err := makeRaw(0)
	if err != nil || !ui.IsTTY(os.Stdout) {
		if restore != nil {
			restore()
		}
		fmt.Println(content)
		return
	}
	fmt.Print("\x1b[?1049h\x1b[?1000h\x1b[?1006h") // alternate screen + mouse wheel
	keys, stop, done := make(chan []byte, 64), make(chan struct{}), make(chan struct{})
	go readLoop(keys, stop, done)
	defer func() {
		close(stop)
		<-done
		fmt.Print("\x1b[?1006l\x1b[?1000l\x1b[?1049l")
		restore()
	}()

	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	rows := max(8, termRows())
	viewH := max(3, rows-2)
	offset := max(0, len(lines)-viewH)

	draw := func() {
		w := max(30, termCols()-1)
		maxOff := max(0, len(lines)-viewH)
		if offset > maxOff {
			offset = maxOff
		}
		if offset < 0 {
			offset = 0
		}
		var b strings.Builder
		b.WriteString("\x1b[H\x1b[2J")
		hdr := fmt.Sprintf(" %s · lines %d-%d of %d · ↑/↓/wheel scroll · PgUp/PgDn · g/G top/end · q/Esc exit",
			title, offset+1, min(len(lines), offset+viewH), len(lines))
		b.WriteString(ui.Gold(clip(hdr, w)) + "\r\n")
		end := min(len(lines), offset+viewH)
		for i := offset; i < end; i++ {
			b.WriteString(clip(lines[i], w) + "\r\n")
		}
		os.Stdout.WriteString(b.String())
	}

	draw()
	var pending []byte
	for b := range keys {
		pending = append(pending, b...)
		for len(pending) > 0 {
			k, n := parseKey(pending)
			if n == 0 {
				break
			}
			pending = pending[n:]
			switch k.name {
			case "esc", "ctrl-c", "ctrl-d", "enter":
				return
			case "rune":
				switch k.r {
				case 'q', 'Q':
					return
				case 'j':
					offset++
				case 'k':
					offset--
				case 'g':
					offset = 0
				case 'G':
					offset = max(0, len(lines)-viewH)
				case ' ':
					offset += viewH / 2
				case 'b':
					offset -= viewH / 2
				}
			case "up", "wheel_up":
				offset -= 3
			case "down", "wheel_down":
				offset += 3
			case "pageup":
				offset -= viewH
			case "pagedown":
				offset += viewH
			case "home":
				offset = 0
			case "end":
				offset = max(0, len(lines)-viewH)
			}
		}
		draw()
	}
}
