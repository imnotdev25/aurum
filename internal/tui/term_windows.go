//go:build windows

package tui

import (
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	keyEventRecord = 0x0001
	winReadPollMs  = 60
)

var (
	modKernel32          = windows.NewLazySystemDLL("kernel32.dll")
	procPeekConsoleInput = modKernel32.NewProc("PeekConsoleInputW")
	procReadConsoleInput = modKernel32.NewProc("ReadConsoleInputW")
)

// winInputRecord mirrors the Win32 INPUT_RECORD structure (20 bytes).
type winInputRecord struct {
	EventType uint16
	_         uint16
	Event     [16]byte
}

func init() {
	enableVTOutput(windows.STD_OUTPUT_HANDLE)
	enableVTOutput(windows.STD_ERROR_HANDLE)
}

func enableVTOutput(stdHandle uint32) (uint32, bool) {
	h, err := windows.GetStdHandle(stdHandle)
	if err != nil || h == 0 || h == windows.InvalidHandle {
		return 0, false
	}
	var old uint32
	if err := windows.GetConsoleMode(h, &old); err != nil {
		return 0, false
	}
	_ = windows.SetConsoleMode(h, old|windows.ENABLE_PROCESSED_OUTPUT|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
	return old, true
}

func stdinHandle(fd int) (windows.Handle, error) {
	if fd == 0 {
		return windows.Handle(os.Stdin.Fd()), nil
	}
	return windows.Handle(fd), nil
}

// makeRaw puts the Windows console into raw VT input mode and ensures VT output
// processing is enabled for ANSI sequences.
func makeRaw(fd int) (func(), error) {
	inH, err := stdinHandle(fd)
	if err != nil || inH == 0 || inH == windows.InvalidHandle {
		return nil, syscall.EBADF
	}
	var oldIn uint32
	if err := windows.GetConsoleMode(inH, &oldIn); err != nil {
		return nil, err
	}
	rawIn := oldIn &^ (windows.ENABLE_ECHO_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_MOUSE_INPUT | windows.ENABLE_WINDOW_INPUT)
	rawIn |= windows.ENABLE_VIRTUAL_TERMINAL_INPUT | windows.ENABLE_EXTENDED_FLAGS
	if err := windows.SetConsoleMode(inH, rawIn); err != nil {
		// Retry without optional extended/VT flags if running on an older console host.
		fallbackIn := oldIn &^ (windows.ENABLE_ECHO_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_PROCESSED_INPUT)
		if err2 := windows.SetConsoleMode(inH, fallbackIn); err2 != nil {
			return nil, err
		}
	}

	oldOut, hasOut := enableVTOutput(windows.STD_OUTPUT_HANDLE)
	oldErr, hasErr := enableVTOutput(windows.STD_ERROR_HANDLE)

	return func() {
		_ = windows.SetConsoleMode(inH, oldIn)
		if hasOut {
			if h, herr := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE); herr == nil {
				_ = windows.SetConsoleMode(h, oldOut)
			}
		}
		if hasErr {
			if h, herr := windows.GetStdHandle(windows.STD_ERROR_HANDLE); herr == nil {
				_ = windows.SetConsoleMode(h, oldErr)
			}
		}
	}, nil
}

func termCols() int {
	h, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE)
	if err != nil {
		return 80
	}
	var info windows.ConsoleScreenBufferInfo
	if windows.GetConsoleScreenBufferInfo(h, &info) != nil {
		return 80
	}
	if w := int(info.Window.Right - info.Window.Left + 1); w > 0 {
		return w
	}
	if info.Size.X > 0 {
		return int(info.Size.X)
	}
	return 80
}

func termRows() int {
	h, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE)
	if err != nil {
		return 24
	}
	var info windows.ConsoleScreenBufferInfo
	if windows.GetConsoleScreenBufferInfo(h, &info) != nil {
		return 24
	}
	if rows := int(info.Window.Bottom - info.Window.Top + 1); rows > 0 {
		return rows
	}
	return 24
}

func readLoop(out chan<- []byte, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	h := windows.Handle(os.Stdin.Fd())
	buf := make([]byte, 4096)
	for {
		select {
		case <-stop:
			return
		default:
		}
		n, ok, err := readStdinChunk(h, buf, winReadPollMs)
		if n > 0 {
			select {
			case out <- append([]byte(nil), buf[:n]...):
			case <-stop:
				return
			}
		}
		if !ok && err != nil {
			close(out)
			<-stop
			return
		}
	}
}

// readStdinChunk waits up to waitMs for readable input on h without blocking
// indefinitely when stop closes. On console handles, non-key records (focus,
// window resize) are drained first so ReadFile never stalls.
func readStdinChunk(h windows.Handle, buf []byte, waitMs uint32) (n int, ok bool, err error) {
	ev, werr := windows.WaitForSingleObject(h, waitMs)
	if werr != nil {
		return 0, false, werr
	}
	if ev == uint32(windows.WAIT_TIMEOUT) {
		return 0, true, nil
	}
	if ev != windows.WAIT_OBJECT_0 {
		return 0, true, nil
	}
	var mode uint32
	if windows.GetConsoleMode(h, &mode) == nil {
		if !consoleHasKeyInput(h) {
			return 0, true, nil
		}
	}
	var nr uint32
	rerr := windows.ReadFile(h, buf, &nr, nil)
	if rerr != nil {
		return 0, false, rerr
	}
	return int(nr), true, nil
}

func consoleHasKeyInput(h windows.Handle) bool {
	var rec winInputRecord
	var count uint32
	for {
		r1, _, _ := procPeekConsoleInput.Call(
			uintptr(h),
			uintptr(unsafe.Pointer(&rec)),
			1,
			uintptr(unsafe.Pointer(&count)),
		)
		if r1 == 0 || count == 0 {
			return false
		}
		if rec.EventType == keyEventRecord {
			return true
		}
		// Consume non-key records (focus/menu/buffer resize) so WaitForSingleObject doesn't spin.
		var discarded uint32
		_, _, _ = procReadConsoleInput.Call(
			uintptr(h),
			uintptr(unsafe.Pointer(&rec)),
			1,
			uintptr(unsafe.Pointer(&discarded)),
		)
	}
}
