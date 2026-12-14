package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/bhavik/aurum/internal/tui"
)

// Stdin is shared by the REPL and pickers so buffered input is never lost.
var Stdin = bufio.NewReader(os.Stdin)

var askTool = Tool{
	Name: "ask_user", Pack: "interact",
	Description: "Ask the user to pick one of several options (fuzzy picker). Use when a choice is genuinely theirs to make.",
	Schema: obj([]string{"question", "options"}, map[string]any{
		"question": str("The question to ask"),
		"options":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "2-20 options"},
	}),
	Run: func(_ context.Context, tc *Context, raw json.RawMessage) (string, error) {
		var in struct {
			Question string
			Options  []string
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", err
		}
		if !tc.Interactive {
			return "user is not available (non-interactive run); choose the most reasonable option and state the assumption", nil
		}
		choice, err := Pick(in.Question, in.Options, true)
		if err != nil {
			return "", err
		}
		return "user chose: " + choice, nil
	},
}

// Pick shows options in fzf when available, otherwise an interactive TUI picker or numbered list.
// With allowFree, typing text that matches nothing returns the typed text.
func Pick(prompt string, options []string, allowFree bool) (string, error) {
	if Has("fzf") {
		args := []string{"--height=40%", "--reverse", "--border", "--prompt", prompt + " > "}
		if allowFree {
			args = append(args, "--print-query")
		}
		out, err := fzf(args, options)
		if err != nil && out == "" {
			return "", fmt.Errorf("selection cancelled")
		}
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		if allowFree {
			// --print-query prints the query first, then the selection (if any).
			if len(lines) > 1 && lines[1] != "" {
				return lines[1], nil
			}
			return lines[0], nil
		}
		return lines[0], nil
	}
	if chosen, err := tui.PickList(prompt, options, allowFree, false); err == nil {
		if len(chosen) > 0 {
			return chosen[0], nil
		}
		return "", fmt.Errorf("selection cancelled")
	} else if !errors.Is(err, tui.ErrUnsupportedTTY) {
		return "", err
	}
	fmt.Fprintln(os.Stderr, prompt)
	for i, o := range options {
		fmt.Fprintf(os.Stderr, "  %d) %s\n", i+1, o)
	}
	fmt.Fprint(os.Stderr, "> ")
	line, _ := Stdin.ReadString('\n')
	line = strings.TrimSpace(line)
	if n, err := strconv.Atoi(line); err == nil && n >= 1 && n <= len(options) {
		return options[n-1], nil
	}
	if line == "" {
		return "", fmt.Errorf("selection cancelled")
	}
	return line, nil
}

// PickMulti lets the user mark several options (tab in fzf/TUI picker, or "1 3 5-7").
func PickMulti(prompt string, options []string) ([]string, error) {
	if Has("fzf") {
		out, err := fzf([]string{"--multi", "--height=50%", "--reverse", "--border", "--prompt", prompt + " (tab marks) > "}, options)
		if err != nil && out == "" {
			return nil, fmt.Errorf("selection cancelled")
		}
		return strings.Split(strings.TrimRight(out, "\n"), "\n"), nil
	}
	if chosen, err := tui.PickList(prompt, options, false, true); err == nil {
		return chosen, nil
	} else if !errors.Is(err, tui.ErrUnsupportedTTY) {
		return nil, err
	}
	fmt.Fprintln(os.Stderr, prompt)
	for i, o := range options {
		fmt.Fprintf(os.Stderr, "  %d) %s\n", i+1, o)
	}
	fmt.Fprint(os.Stderr, "numbers, e.g. 1 3 5-7 > ")
	line, _ := Stdin.ReadString('\n')
	var out []string
	for _, n := range ParseIndexes(line) {
		if n >= 1 && n <= len(options) {
			out = append(out, options[n-1])
		}
	}
	return out, nil
}

// ParseIndexes reads "3 5-7,9" (also "#3") into numbers.
func ParseIndexes(s string) []int {
	var out []int
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' }) {
		f = strings.TrimPrefix(f, "#")
		a, b, isRange := strings.Cut(f, "-")
		x, err := strconv.Atoi(a)
		if err != nil {
			continue
		}
		y := x
		if isRange {
			if y, err = strconv.Atoi(b); err != nil {
				continue
			}
		}
		for i := x; i <= y && i-x < 1000; i++ {
			out = append(out, i)
		}
	}
	return out
}

// PickFiles lets the user fuzzy-select files with a preview pane or in-TUI picker.
func PickFiles(cwd string) ([]string, error) {
	files := ListFiles(cwd)
	if !Has("fzf") {
		if len(files) > 0 {
			if chosen, err := tui.PickList("attach files", files, true, true); err == nil {
				return chosen, nil
			} else if !errors.Is(err, tui.ErrUnsupportedTTY) {
				return nil, nil
			}
		}
		fmt.Fprint(os.Stderr, "file path(s), space separated: ")
		line, _ := Stdin.ReadString('\n')
		return strings.Fields(line), nil
	}
	preview := "head -100 {}"
	if Has("bat") {
		preview = "bat --color=always --line-range :100 {}"
	}
	out, err := fzf([]string{"--multi", "--height=60%", "--reverse", "--border", "--prompt", "attach > ", "--preview", preview}, files)
	if err != nil && out == "" {
		return nil, nil
	}
	return strings.Fields(out), nil
}

// fzf feeds options on stdin; fzf draws its UI on /dev/tty, so stdout stays clean.
func fzf(args, options []string) (string, error) {
	cmd := exec.Command("fzf", args...)
	cmd.Stdin = strings.NewReader(strings.Join(options, "\n"))
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	return string(out), err
}
