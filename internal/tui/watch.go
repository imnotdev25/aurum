package tui

import (
	"bytes"
	"strings"
)

func flushWatchedLines(acc *bytes.Buffer, chunk []byte, onLine func(string)) {
	if len(chunk) == 0 {
		return
	}
	acc.Write(chunk)
	for {
		data := acc.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			break
		}
		line := strings.TrimRight(string(data[:idx]), "\r")
		rest := append([]byte(nil), data[idx+1:]...)
		acc.Reset()
		acc.Write(rest)
		if trimmed := strings.TrimSpace(line); trimmed != "" && onLine != nil {
			onLine(trimmed)
		}
	}
}
