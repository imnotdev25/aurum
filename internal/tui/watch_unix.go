//go:build darwin || linux

package tui

import (
	"bytes"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// StartLineWatcher reads complete lines from stdin while an agent turn is
// running so follow-up prompts can be queued and /btw questions answered
// without interrupting the turn. Returns a stop function that waits for exit.
func StartLineWatcher(paused func() bool, onLine func(string)) func() {
	stopCh := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var acc bytes.Buffer
		tmp := make([]byte, 256)
		fds := []unix.PollFd{{Fd: 0, Events: unix.POLLIN}}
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
			n, err := unix.Poll(fds, 60)
			if err != nil {
				if err == unix.EINTR {
					continue
				}
				return
			}
			if n <= 0 || fds[0].Revents&unix.POLLIN == 0 {
				continue
			}
			// Re-check paused right before Read so we don't race a confirmation prompt.
			if paused != nil && paused() {
				continue
			}
			nr, err := syscall.Read(0, tmp)
			if nr <= 0 {
				if err == nil || (err != syscall.EINTR && err != syscall.EAGAIN) {
					return
				}
				continue
			}
			flushWatchedLines(&acc, tmp[:nr], onLine)
		}
	}()
	return func() {
		close(stopCh)
		<-done
	}
}
