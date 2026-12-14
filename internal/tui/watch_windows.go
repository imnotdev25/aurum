//go:build windows

package tui

import (
	"bytes"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// StartLineWatcher reads complete lines from stdin while an agent turn is
// running so follow-up prompts can be queued and /btw questions answered
// without interrupting the turn. Returns a stop function that waits for exit.
func StartLineWatcher(paused func() bool, onLine func(string)) func() {
	stopCh := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		h := windows.Handle(os.Stdin.Fd())
		var acc bytes.Buffer
		tmp := make([]byte, 256)
		for {
			select {
			case <-stopCh:
				return
			default:
			}
			if paused != nil && paused() {
				select {
				case <-stopCh:
					return
				case <-time.After(40 * time.Millisecond):
					continue
				}
			}
			nr, ok, err := readStdinChunk(h, tmp, winReadPollMs)
			if paused != nil && paused() {
				continue
			}
			if nr > 0 {
				flushWatchedLines(&acc, tmp[:nr], onLine)
				continue
			}
			if !ok && err != nil {
				return
			}
		}
	}()
	return func() {
		close(stopCh)
		<-done
	}
}
