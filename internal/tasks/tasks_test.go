package tasks

import (
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScheduleParsing(t *testing.T) {
	base := time.Date(2026, 10, 25, 9, 7, 30, 0, time.UTC) // a Sunday
	cases := map[string]time.Time{
		"*/15 * * * *":  time.Date(2026, 10, 25, 9, 15, 0, 0, time.UTC),
		"0 9 * * 1-5":   time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC), // next weekday
		"@daily":        time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC),
		"30 8,12 * * *": time.Date(2026, 10, 25, 12, 30, 0, 0, time.UTC),
		"every 2h":      base.Add(2 * time.Hour),
		"0 0 * * 7":     time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), // 7 = Sunday
	}
	for expr, want := range cases {
		s, err := ParseSchedule(expr)
		if err != nil {
			t.Errorf("%q: %v", expr, err)
			continue
		}
		if got := s.Next(base); !got.Equal(want) {
			t.Errorf("%q: next=%v want %v", expr, got, want)
		}
	}
	for _, bad := range []string{"* * *", "61 * * * *", "every 10s", "*/0 * * * *"} {
		if _, err := ParseSchedule(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestCronDue(t *testing.T) {
	c := &Cron{Path: filepath.Join(t.TempDir(), "cron.json")}
	j, err := c.Add("every 1h", "check CI", "/repo")
	if err != nil {
		t.Fatal(err)
	}
	if due := c.Due(time.Now()); len(due) != 0 {
		t.Fatal("job should not be due yet")
	}
	if due := c.Due(j.NextRun.Add(time.Second)); len(due) != 1 || due[0].Prompt != "check CI" {
		t.Fatalf("due: %+v", due)
	}
	if next := c.Load()[0].NextRun; !next.After(j.NextRun) {
		t.Fatal("next run should advance")
	}
	if err := c.Remove(j.ID); err != nil || len(c.Load()) != 0 {
		t.Fatal("remove failed")
	}
}

func TestManagerShellAndKill(t *testing.T) {
	m := NewManager(t.TempDir())
	tk, err := m.StartShell("echo", func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "echo hello")
	})
	if err != nil {
		t.Fatal(err)
	}
	done := <-m.Notify
	if done.ID != tk.ID || done.Status != "done" {
		t.Fatalf("got %+v", done)
	}
	if out, _ := m.Output(tk.ID, 0); !strings.Contains(out, "hello") {
		t.Fatalf("output %q", out)
	}

	slow, _ := m.Start("agent", "slow", func(ctx context.Context, _ io.Writer) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	if m.Running() != 1 {
		t.Fatalf("running=%d", m.Running())
	}
	if err := m.Kill(slow.ID); err != nil {
		t.Fatal(err)
	}
	if k := <-m.Notify; k.Status != "killed" {
		t.Fatalf("status %s", k.Status)
	}
}
