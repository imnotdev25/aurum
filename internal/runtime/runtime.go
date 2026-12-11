// Package runtime holds the guards that keep long sessions healthy:
// output offloading, doom-loop detection and the decision ledger.
package runtime

import (
	"bufio"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// OffloadLimit is the size above which tool output goes to a scratch file.
const OffloadLimit = 8000

// Offload keeps head and tail of large outputs in context and writes the full
// text to scratchDir, so one verbose command cannot flood the window.
func Offload(scratchDir, tool, out string) string {
	if len(out) <= OffloadLimit {
		return out
	}
	path, err := Save(scratchDir, tool, out)
	if err != nil {
		return out[:OffloadLimit] + "\n... [truncated]"
	}
	head, tail := out[:3000], out[len(out)-2000:]
	return fmt.Sprintf("%s\n\n... [%d bytes omitted; full output saved to %s, use read_file or grep on it] ...\n\n%s",
		head, len(out)-5000, path, tail)
}

// Save writes full tool output to the scratch dir and returns its path.
func Save(scratchDir, tool, out string) (string, error) {
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		return "", err
	}
	sum := sha1.Sum([]byte(out))
	path := filepath.Join(scratchDir, fmt.Sprintf("%s-%s.txt", tool, hex.EncodeToString(sum[:4])))
	return path, os.WriteFile(path, []byte(out), 0o644)
}

// Doom tracks recent tool-call fingerprints to catch agents repeating themselves.
type Doom struct {
	window []string
	Size   int
}

// Seen records a call and returns how many times it appears in the window.
func (d *Doom) Seen(name string, input []byte) int {
	sum := sha1.Sum(append([]byte(name+"\x00"), input...))
	fp := hex.EncodeToString(sum[:])
	size := d.Size
	if size == 0 {
		size = 20
	}
	d.window = append(d.window, fp)
	if len(d.window) > size {
		d.window = d.window[len(d.window)-size:]
	}
	n := 0
	for _, x := range d.window {
		if x == fp {
			n++
		}
	}
	return n
}

// Entry is one routing decision. When Chosen differs from Predicted (or the
// user pinned a mode) it becomes a training example on the next start.
type Entry struct {
	Time       time.Time `json:"time"`
	Text       string    `json:"text"`
	Predicted  string    `json:"predicted"`
	Confidence float64   `json:"confidence"`
	Chosen     string    `json:"chosen"`
	UserChose  bool      `json:"user_chose"`
	Source     string    `json:"source"`
}

func Append(path string, e Entry) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	b, _ := json.Marshal(e)
	_, err = f.Write(append(b, '\n'))
	return err
}

func Read(path string) []Entry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out
}
