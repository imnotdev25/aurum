package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOffload(t *testing.T) {
	dir := t.TempDir()
	if Offload(dir, "bash", "small") != "small" {
		t.Fatal("small output should pass through")
	}
	big := strings.Repeat("x", 20000)
	out := Offload(dir, "bash", big)
	if len(out) >= len(big) || !strings.Contains(out, dir) {
		t.Fatalf("expected offload, got %d bytes", len(out))
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 1 {
		t.Fatalf("want 1 scratch file, got %d", len(files))
	}
}

func TestDoom(t *testing.T) {
	var d Doom
	for i := 1; i <= 3; i++ {
		if n := d.Seen("read_file", []byte(`{"path":"x"}`)); n != i {
			t.Fatalf("call %d: seen=%d", i, n)
		}
	}
	if d.Seen("read_file", []byte(`{"path":"y"}`)) != 1 {
		t.Fatal("different args should be a new fingerprint")
	}
}

func TestLedgerRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.jsonl")
	Append(path, Entry{Text: "a", Predicted: "chat", Chosen: "code", UserChose: true})
	Append(path, Entry{Text: "b", Predicted: "code", Chosen: "code"})
	if es := Read(path); len(es) != 2 || es[0].Chosen != "code" || !es[0].UserChose {
		t.Fatalf("got %+v", es)
	}
}
