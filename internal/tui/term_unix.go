//go:build darwin || linux

package tui

import (
	"syscall"
	"unsafe"
)

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

// makeRaw puts the terminal in raw mode. Reads time out every 100ms (VMIN=0,
// VTIME=1) so the reader goroutine can stop without stealing input from fzf
// or prompts that run after the editor returns.
func makeRaw(fd int) (func(), error) {
	var old syscall.Termios
	if err := ioctl(fd, ioctlGet, unsafe.Pointer(&old)); err != nil {
		return nil, err
	}
	t := old
	t.Iflag &^= syscall.ICRNL | syscall.INLCR | syscall.IGNCR | syscall.IXON
	t.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cc[syscall.VMIN], t.Cc[syscall.VTIME] = 0, 1
	if err := ioctl(fd, ioctlSet, unsafe.Pointer(&t)); err != nil {
		return nil, err
	}
	return func() { _ = ioctl(fd, ioctlSet, unsafe.Pointer(&old)) }, nil
}

type winsize struct{ Row, Col, X, Y uint16 }

func termCols() int {
	var ws winsize
	if ioctl(1, syscall.TIOCGWINSZ, unsafe.Pointer(&ws)) != nil || ws.Col == 0 {
		return 80
	}
	return int(ws.Col)
}

func termRows() int {
	var ws winsize
	if ioctl(1, syscall.TIOCGWINSZ, unsafe.Pointer(&ws)) != nil || ws.Row == 0 {
		return 24
	}
	return int(ws.Row)
}

func readLoop(out chan<- []byte, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	buf := make([]byte, 4096)
	for {
		select {
		case <-stop:
			return
		default:
		}
		n, err := syscall.Read(0, buf)
		if n > 0 {
			select {
			case out <- append([]byte(nil), buf[:n]...):
			case <-stop:
				return
			}
		}
		if err != nil && err != syscall.EINTR && err != syscall.EAGAIN {
			close(out)
			<-stop
			return
		}
	}
}
