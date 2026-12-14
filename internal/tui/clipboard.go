package tui

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bhavik/aurum/internal/ui"
)

var (
	clipboardWriteFn     = systemCopyClipboard
	clipboardReadFn      = systemReadClipboard
	clipboardReadImageFn = systemReadClipboardImage
)

// CopyClipboard copies text to the system clipboard (when available) and emits
// an OSC 52 escape sequence for terminals / SSH sessions.
func CopyClipboard(text string) error {
	return clipboardWriteFn(text)
}

// ReadClipboard reads plain text from the system clipboard.
func ReadClipboard() (string, error) {
	return clipboardReadFn()
}

// ReadClipboardImage reads PNG image bytes from the system clipboard when available.
func ReadClipboardImage() ([]byte, error) {
	return clipboardReadImageFn()
}

func systemCopyClipboard(text string) error {
	if ui.IsTTY(os.Stdout) && len(text) <= 74000 {
		enc := base64.StdEncoding.EncodeToString([]byte(text))
		_, _ = os.Stdout.WriteString("\x1b]52;c;" + enc + "\a")
	}
	cmd := clipboardWriteCommand()
	if cmd == nil {
		return nil
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

func systemReadClipboard() (string, error) {
	cmd := clipboardReadCommand()
	if cmd == nil {
		return "", fmt.Errorf("no clipboard tool available")
	}
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func clipboardWriteCommand() *exec.Cmd {
	switch runtime.GOOS {
	case "darwin":
		if _, err := exec.LookPath("pbcopy"); err == nil {
			return exec.Command("pbcopy")
		}
	case "windows":
		if _, err := exec.LookPath("clip"); err == nil {
			return exec.Command("clip")
		}
		if _, err := exec.LookPath("powershell"); err == nil {
			return exec.Command("powershell", "-NoProfile", "-Command", "$input | Set-Clipboard")
		}
	default:
		for _, cand := range [][]string{
			{"wl-copy"},
			{"xclip", "-selection", "clipboard"},
			{"xsel", "--clipboard", "--input"},
		} {
			if _, err := exec.LookPath(cand[0]); err == nil {
				return exec.Command(cand[0], cand[1:]...)
			}
		}
	}
	return nil
}

func clipboardReadCommand() *exec.Cmd {
	switch runtime.GOOS {
	case "darwin":
		if _, err := exec.LookPath("pbpaste"); err == nil {
			return exec.Command("pbpaste")
		}
	case "windows":
		if _, err := exec.LookPath("powershell"); err == nil {
			return exec.Command("powershell", "-NoProfile", "-Command", "Get-Clipboard -Raw")
		}
	default:
		for _, cand := range [][]string{
			{"wl-paste", "--no-newline"},
			{"xclip", "-o", "-selection", "clipboard"},
			{"xsel", "--clipboard", "--output"},
		} {
			if _, err := exec.LookPath(cand[0]); err == nil {
				return exec.Command(cand[0], cand[1:]...)
			}
		}
	}
	return nil
}

func systemReadClipboardImage() ([]byte, error) {
	switch runtime.GOOS {
	case "darwin":
		if _, err := exec.LookPath("osascript"); err != nil {
			return nil, err
		}
		return readClipboardImageViaTemp(func(tmpPath string) *exec.Cmd {
			script := fmt.Sprintf(`try
set d to the clipboard as «class PNGf»
set f to open for access POSIX file %q with write permission
write d to f
close access f
on error errMsg
try
close access POSIX file %q
end try
error errMsg
end try`, tmpPath, tmpPath)
			return exec.Command("osascript", "-e", script)
		})
	case "windows":
		if _, err := exec.LookPath("powershell"); err != nil {
			return nil, err
		}
		return readClipboardImageViaTemp(func(tmpPath string) *exec.Cmd {
			ps := fmt.Sprintf(`Add-Type -AssemblyName System.Windows.Forms,System.Drawing; $img = [System.Windows.Forms.Clipboard]::GetImage(); if ($null -eq $img) { exit 1 }; $img.Save(%q, [System.Drawing.Imaging.ImageFormat]::Png)`, tmpPath)
			return exec.Command("powershell", "-NoProfile", "-Command", ps)
		})
	default:
		for _, cand := range [][]string{
			{"wl-paste", "--type", "image/png"},
			{"xclip", "-selection", "clipboard", "-t", "image/png", "-o"},
		} {
			if _, err := exec.LookPath(cand[0]); err == nil {
				out, err := exec.Command(cand[0], cand[1:]...).Output()
				if err == nil && len(out) > 0 {
					return out, nil
				}
			}
		}
		return nil, fmt.Errorf("no clipboard image tool available")
	}
}

func readClipboardImageViaTemp(makeCmd func(tmpPath string) *exec.Cmd) ([]byte, error) {
	tmp, err := os.CreateTemp("", "aurum-clip-*.png")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)
	if err := makeCmd(tmpPath).Run(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(tmpPath)
	if err != nil || len(data) == 0 {
		return nil, fmt.Errorf("no image on clipboard")
	}
	return data, nil
}

// ShouldExternalizePaste reports whether pasted text is large enough to spill
// into .aurum/pastes/<random-name>.txt instead of inlining into the input box.
func ShouldExternalizePaste(text string, threshold int) bool {
	if threshold <= 0 {
		threshold = 1000
	}
	norm := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	return len(norm) >= threshold || strings.Count(norm, "\n") >= 12
}

var pasteAdjs = []string{
	"amber", "brisk", "clear", "crisp", "dense", "fair", "fine", "fresh",
	"gold", "keen", "lucid", "neat", "pure", "quiet", "sharp", "warm",
}

var pasteNouns = []string{
	"arc", "bark", "beam", "cedar", "cloud", "draft", "fern", "flint",
	"forge", "grain", "leaf", "mint", "note", "peak", "shard", "trace",
}

// SavePaste stores normalized pasted text under dir/<random-name>.txt and
// returns a workspace-relative path when possible, line count, and byte count.
func SavePaste(dir, cwd, content string) (refPath string, lineCount int, byteCount int, err error) {
	norm := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(content)
	ref, err := allocPasteFile(dir, cwd, ".txt", func(f *os.File) error {
		_, werr := f.WriteString(norm)
		return werr
	})
	if err != nil {
		return "", 0, 0, err
	}
	return ref, strings.Count(norm, "\n") + 1, len(norm), nil
}

// SaveImagePaste stores raw image bytes under dir/<random-name><ext> and returns
// its workspace-relative path and byte size.
func SaveImagePaste(dir, cwd, ext string, raw []byte) (refPath string, byteCount int, err error) {
	if ext == "" {
		ext = ".png"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	ref, err := allocPasteFile(dir, cwd, ext, func(f *os.File) error {
		_, werr := f.Write(raw)
		return werr
	})
	if err != nil {
		return "", 0, err
	}
	return ref, len(raw), nil
}

func allocPasteFile(dir, cwd, ext string, write func(*os.File) error) (string, error) {
	if dir == "" {
		dir = filepath.Join(cwd, ".aurum", "pastes")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	var full string
	for attempt := 0; attempt < 16; attempt++ {
		name := randomPasteBase() + ext
		cand := filepath.Join(dir, name)
		f, ferr := os.OpenFile(cand, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if ferr != nil {
			if os.IsExist(ferr) {
				continue
			}
			return "", ferr
		}
		werr := write(f)
		_ = f.Close()
		if werr != nil {
			return "", werr
		}
		full = cand
		break
	}
	if full == "" {
		return "", fmt.Errorf("could not allocate paste file")
	}
	ref := full
	if cwd != "" {
		if rel, rerr := filepath.Rel(cwd, full); rerr == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			ref = filepath.ToSlash(rel)
		}
	}
	return ref, nil
}

func randomPasteBase() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	adj := pasteAdjs[int(b[0])%len(pasteAdjs)]
	noun := pasteNouns[int(b[1])%len(pasteNouns)]
	return fmt.Sprintf("%s-%s-%s", adj, noun, hex.EncodeToString(b[2:4]))
}

func humanBytes(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%dB", n)
	}
	return fmt.Sprintf("%.1fKB", float64(n)/1024.0)
}
