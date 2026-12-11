package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreeCreateDiffMergeAndRemove(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.name", "Aurum Test")
	runGit(t, repo, "config", "user.email", "aurum@example.com")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "app.txt")
	runGit(t, repo, "commit", "-m", "init")

	wtBase := filepath.Join(t.TempDir(), "worktrees")
	wt, err := CreateWorktree(wtBase, repo, "feature-auth")
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "app.txt")); err != nil {
		t.Fatalf("expected app.txt in worktree: %v", err)
	}

	if err := os.WriteFile(filepath.Join(wt.Path, "app.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diff, err := DiffWorktree(wt)
	if err != nil || !strings.Contains(diff, "+v2") {
		t.Fatalf("DiffWorktree: %q %v", diff, err)
	}

	wts, err := ListWorktrees(repo)
	if err != nil || len(wts) < 2 {
		t.Fatalf("ListWorktrees: %+v %v", wts, err)
	}

	if _, err := MergeWorktree(wt); err != nil {
		t.Fatalf("MergeWorktree: %v", err)
	}
	merged, _ := os.ReadFile(filepath.Join(repo, "app.txt"))
	if string(merged) != "v2\n" {
		t.Fatalf("expected merged content v2, got %q", string(merged))
	}

	if err := RemoveWorktree(wt, true); err != nil {
		t.Fatalf("RemoveWorktree: %v", err)
	}
	if _, err := os.Stat(wt.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree dir removed, got err=%v", err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
