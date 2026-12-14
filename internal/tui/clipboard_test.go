package tui

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFlushWatchedLinesCRLFAndPartials(t *testing.T) {
	var acc bytes.Buffer
	var got []string
	onLine := func(l string) { got = append(got, l) }

	flushWatchedLines(&acc, []byte("first "), onLine)
	if len(got) != 0 {
		t.Fatalf("partial chunk should not flush yet: %v", got)
	}
	flushWatchedLines(&acc, []byte("line\r\n   \r\nsecond line\r\n/btw hi\ntrail"), onLine)
	want := []string{"first line", "second line", "/btw hi"}
	if !slices.Equal(got, want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
	if acc.String() != "trail" {
		t.Fatalf("expected trailing partial %q, got %q", "trail", acc.String())
	}
}

func TestSaveImagePasteAndReadClipboardImage(t *testing.T) {
	dir := t.TempDir()
	pasteDir := filepath.Join(dir, ".aurum", "pastes")
	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}

	rel, size, err := SaveImagePaste(pasteDir, dir, ".png", png)
	if err != nil {
		t.Fatalf("SaveImagePaste failed: %v", err)
	}
	if size != len(png) || !strings.HasPrefix(rel, ".aurum/pastes/") || !strings.HasSuffix(rel, ".png") {
		t.Fatalf("unexpected image paste result: rel=%q size=%d", rel, size)
	}
	got, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil || string(got) != string(png) {
		t.Fatalf("saved image mismatch: err=%v len=%d", err, len(got))
	}

	prev := clipboardReadImageFn
	clipboardReadImageFn = func() ([]byte, error) { return png, nil }
	defer func() { clipboardReadImageFn = prev }()
	clipImg, err := ReadClipboardImage()
	if err != nil || string(clipImg) != string(png) {
		t.Fatalf("ReadClipboardImage failed: err=%v len=%d", err, len(clipImg))
	}
}
