// Package sandbox runs shell commands under an OS sandbox: sandbox-exec
// (Seatbelt) on macOS, bubblewrap on Linux. Writes are limited to the
// workspace, temp dirs and common toolchain caches; network is optional.
package sandbox

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

type Mode string

const (
	Off       Mode = "off"
	Workspace Mode = "workspace" // write only inside the workspace (+ temp, caches)
	ReadOnly  Mode = "read-only" // write only to temp dirs
)

type Policy struct {
	Mode     Mode
	Network  bool
	Writable []string // extra writable paths
	Remote   *RemoteConfig
}

var (
	once    sync.Once
	backend string
)

// Backend reports the available sandbox ("sandbox-exec", "bwrap" or "").
func Backend() string {
	once.Do(func() {
		switch runtime.GOOS {
		case "darwin":
			if _, err := exec.LookPath("sandbox-exec"); err == nil {
				// Probe: sandbox-exec fails inside some nested sandboxes.
				if exec.Command("sandbox-exec", "-p", "(version 1)(allow default)", "true").Run() == nil {
					backend = "sandbox-exec"
				}
			}
		case "linux":
			if _, err := exec.LookPath("bwrap"); err == nil {
				backend = "bwrap"
			}
		}
	})
	return backend
}

// Parse turns a config string into a mode; "" and "auto" mean workspace when available.
func Parse(s string) Mode {
	switch Mode(s) {
	case Off, ReadOnly, Workspace:
		return Mode(s)
	}
	if Backend() == "" {
		return Off
	}
	return Workspace
}

// Active reports whether commands will actually be sandboxed.
func (p *Policy) Active() bool {
	if p == nil {
		return false
	}
	if p.IsRemote() {
		return true
	}
	return p.Mode != Off && Backend() != ""
}

func (p *Policy) String() string {
	if p != nil && p.IsRemote() {
		net := "network on"
		if !p.Network {
			net = "network off"
		}
		return fmt.Sprintf("%s · %s · %s", orStr(string(p.Mode), "workspace"), p.ProviderName(), net)
	}
	if !p.Active() {
		if p != nil && p.Mode != Off {
			return "off (no sandbox backend found)"
		}
		return "off"
	}
	net := "network on"
	if !p.Network {
		net = "network off"
	}
	return fmt.Sprintf("%s · %s · %s", p.Mode, Backend(), net)
}

func orStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Cmd builds a command for `sh -c script` (or `cmd /C` on Windows) run in dir,
// sandboxed per the policy. A nil or inactive policy runs it directly.
func (p *Policy) Cmd(ctx context.Context, dir, script string) *exec.Cmd {
	var cmd *exec.Cmd
	switch {
	case !p.Active():
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(ctx, "cmd", "/C", script)
		} else {
			cmd = exec.CommandContext(ctx, "sh", "-c", script)
		}
	case Backend() == "sandbox-exec":
		cmd = exec.CommandContext(ctx, "sandbox-exec", "-p", p.seatbelt(dir), "sh", "-c", script)
	default:
		cmd = exec.CommandContext(ctx, "bwrap", append(p.bwrapArgs(dir), "sh", "-c", script)...)
	}
	cmd.Dir = dir
	return cmd
}

func sensitiveReadDirs() []string {
	home, _ := os.UserHomeDir()
	if home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".gnupg"),
		filepath.Join(home, ".kube"),
		filepath.Join(home, ".config", "gcloud"),
	}
}

func sensitiveReadFiles() []string {
	home, _ := os.UserHomeDir()
	aurumHome := os.Getenv("AURUM_HOME")
	if aurumHome == "" && home != "" {
		aurumHome = filepath.Join(home, ".aurum")
	}
	if aurumHome == "" {
		return nil
	}
	return []string{
		filepath.Join(aurumHome, "config.toml"),
		filepath.Join(aurumHome, "config.json"),
		filepath.Join(aurumHome, "mcp-tokens.json"),
	}
}

func (p *Policy) writable(dir string) []string {
	var out []string
	add := func(path string) {
		if path == "" {
			return
		}
		if real, err := filepath.EvalSymlinks(path); err == nil {
			out = append(out, real)
		}
	}
	add(os.TempDir())
	add("/tmp")
	add("/private/var/folders")
	if p.Mode == Workspace {
		add(dir)
		home, _ := os.UserHomeDir()
		for _, c := range []string{".cache", "go/pkg/mod", "Library/Caches", ".npm", ".cargo/registry", ".cargo/git", ".gradle", ".m2", ".bun/install", ".pnpm-store", ".yarn"} {
			add(filepath.Join(home, c))
		}
		if gc := os.Getenv("GOCACHE"); gc != "" {
			add(gc)
		}
	}
	for _, w := range p.Writable {
		add(w)
	}
	return out
}

func (p *Policy) seatbelt(dir string) string {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n(deny file-write*)\n")
	b.WriteString(`(allow file-write* (regex #"^/dev/(null|zero|tty|fd/|stdout|stderr|dtracehelper|ptmx|ttys)"))` + "\n")
	for _, w := range p.writable(dir) {
		fmt.Fprintf(&b, "(allow file-write* (subpath %q))\n", w)
	}
	for _, d := range sensitiveReadDirs() {
		if real, err := filepath.EvalSymlinks(d); err == nil {
			fmt.Fprintf(&b, "(deny file-read-data (subpath %q))\n", real)
		}
	}
	for _, f := range sensitiveReadFiles() {
		if real, err := filepath.EvalSymlinks(f); err == nil {
			fmt.Fprintf(&b, "(deny file-read-data (literal %q))\n", real)
		}
	}
	if !p.Network {
		b.WriteString("(deny network*)\n(allow network* (local unix))\n")
	}
	return b.String()
}

func (p *Policy) bwrapArgs(dir string) []string {
	args := []string{"--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--die-with-parent"}
	for _, w := range p.writable(dir) {
		args = append(args, "--bind", w, w)
	}
	for _, d := range sensitiveReadDirs() {
		if _, err := os.Stat(d); err == nil {
			args = append(args, "--tmpfs", d)
		}
	}
	for _, f := range sensitiveReadFiles() {
		if _, err := os.Stat(f); err == nil {
			args = append(args, "--ro-bind", "/dev/null", f)
		}
	}
	if !p.Network {
		args = append(args, "--unshare-net")
	}
	return args
}
