package sandbox

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Worktree describes an isolated git worktree managed by aurum.
type Worktree struct {
	Name       string
	Path       string
	Branch     string
	RepoRoot   string
	BaseBranch string
	Created    time.Time
}

// RepoRoot returns the git top-level directory containing dir.
func RepoRoot(dir string) (string, error) {
	out, err := gitOut(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("not a git repository: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// CreateWorktree creates an isolated git worktree + branch under worktreeBase.
func CreateWorktree(worktreeBase, repoDir, name string) (Worktree, error) {
	root, err := RepoRoot(repoDir)
	if err != nil {
		return Worktree{}, err
	}
	baseBranch, _ := gitOut(root, "rev-parse", "--abbrev-ref", "HEAD")
	baseBranch = strings.TrimSpace(baseBranch)

	name = sanitizeName(name)
	if name == "" {
		name = "wt-" + time.Now().Format("20060102-150405")
	}
	if worktreeBase == "" {
		worktreeBase = filepath.Join(root, ".aurum", "worktrees")
	}
	if err := os.MkdirAll(worktreeBase, 0o755); err != nil {
		return Worktree{}, err
	}
	wtPath := filepath.Join(worktreeBase, name)
	if _, err := os.Stat(wtPath); err == nil {
		wtPath = fmt.Sprintf("%s-%d", wtPath, time.Now().Unix()%10000)
	}
	branch := "aurum/" + filepath.Base(wtPath)
	if _, err := gitOut(root, "worktree", "add", "-b", branch, wtPath, "HEAD"); err != nil {
		return Worktree{}, err
	}
	return Worktree{
		Name:       filepath.Base(wtPath),
		Path:       wtPath,
		Branch:     branch,
		RepoRoot:   root,
		BaseBranch: baseBranch,
		Created:    time.Now(),
	}, nil
}

// ListWorktrees returns all active git worktrees for repoDir.
func ListWorktrees(repoDir string) ([]Worktree, error) {
	root, err := RepoRoot(repoDir)
	if err != nil {
		return nil, err
	}
	out, err := gitOut(root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var wts []Worktree
	var cur Worktree
	flush := func() {
		if cur.Path != "" {
			cur.Name = filepath.Base(cur.Path)
			cur.RepoRoot = root
			wts = append(wts, cur)
			cur = Worktree{}
		}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flush()
			continue
		}
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			cur.Path = p
		} else if b, ok := strings.CutPrefix(line, "branch refs/heads/"); ok {
			cur.Branch = b
		}
	}
	flush()
	return wts, nil
}

// DiffWorktree returns uncommitted changes plus committed diff relative to BaseBranch.
func DiffWorktree(wt Worktree) (string, error) {
	var sections []string
	if st, err := gitOut(wt.Path, "status", "--short"); err == nil && strings.TrimSpace(st) != "" {
		sections = append(sections, "Uncommitted:\n"+strings.TrimSpace(st))
	}
	if d, err := gitOut(wt.Path, "diff"); err == nil && strings.TrimSpace(d) != "" {
		sections = append(sections, strings.TrimSpace(d))
	}
	if wt.BaseBranch != "" && wt.BaseBranch != "HEAD" {
		if cd, err := gitOut(wt.Path, "diff", wt.BaseBranch+"...HEAD"); err == nil && strings.TrimSpace(cd) != "" {
			sections = append(sections, fmt.Sprintf("Committed vs %s:\n%s", wt.BaseBranch, strings.TrimSpace(cd)))
		}
	}
	if len(sections) == 0 {
		return "(no changes in worktree " + wt.Name + ")", nil
	}
	return strings.Join(sections, "\n\n"), nil
}

// MergeWorktree commits any dirty changes in wt (if dirty) and merges its branch
// back into wt.RepoRoot.
func MergeWorktree(wt Worktree) (string, error) {
	st, err := gitOut(wt.Path, "status", "--porcelain")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(st) != "" {
		if _, err := gitOut(wt.Path, "add", "-A"); err != nil {
			return "", err
		}
		if _, err := gitOut(wt.Path, "commit", "-m", "aurum: worktree "+wt.Name); err != nil {
			return "", err
		}
	}
	out, err := gitOut(wt.RepoRoot, "merge", "--no-ff", "--no-edit", wt.Branch)
	if err != nil {
		return out, err
	}
	return strings.TrimSpace(out), nil
}

// RemoveWorktree removes the worktree directory and optionally deletes its branch.
func RemoveWorktree(wt Worktree, deleteBranch bool) error {
	if wt.RepoRoot == "" || wt.Path == "" {
		return nil
	}
	if _, err := gitOut(wt.RepoRoot, "worktree", "remove", "--force", wt.Path); err != nil {
		return err
	}
	if deleteBranch && strings.HasPrefix(wt.Branch, "aurum/") {
		_, _ = gitOut(wt.RepoRoot, "branch", "-D", wt.Branch)
	}
	return nil
}

func gitOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(out.String())
		if msg != "" {
			return out.String(), fmt.Errorf("git %s: %s", args[0], msg)
		}
		return out.String(), err
	}
	return out.String(), nil
}

func sanitizeName(s string) string {
	return strings.Trim(strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		if r == ' ' || r == '/' {
			return '-'
		}
		return -1
	}, strings.TrimSpace(s)), "-")
}
