package tools

import (
	"fmt"
	"strings"

	"github.com/bhavik/aurum/internal/ui"
)

// RenderDiff builds a compact colored unified diff preview between before and after.
func RenderDiff(path, before, after string, maxLines int) string {
	if maxLines <= 0 {
		maxLines = 40
	}
	a := strings.Split(strings.ReplaceAll(before, "\r\n", "\n"), "\n")
	b := strings.Split(strings.ReplaceAll(after, "\r\n", "\n"), "\n")

	// Find common prefix and suffix to keep the preview focused on changed hunks.
	pref := 0
	for pref < len(a) && pref < len(b) && a[pref] == b[pref] {
		pref++
	}
	suf := 0
	for suf < len(a)-pref && suf < len(b)-pref && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	if pref == len(a) && pref == len(b) {
		return ""
	}

	ctx := 2
	start := max(0, pref-ctx)
	endA := min(len(a), len(a)-suf+ctx)
	endB := min(len(b), len(b)-suf+ctx)

	var lines []string
	lines = append(lines, ui.Dim("--- a/"+path))
	lines = append(lines, ui.Dim("+++ b/"+path))
	lines = append(lines, ui.Cyan(fmt.Sprintf("@@ -%d,%d +%d,%d @@", start+1, endA-start, start+1, endB-start)))

	for i := start; i < pref; i++ {
		lines = append(lines, "  "+a[i])
	}
	for i := pref; i < len(a)-suf; i++ {
		lines = append(lines, ui.Red("- "+a[i]))
	}
	for i := pref; i < len(b)-suf; i++ {
		lines = append(lines, ui.Green("+ "+b[i]))
	}
	tailStart := len(a) - suf
	for i := tailStart; i < endA; i++ {
		lines = append(lines, "  "+a[i])
	}
	if len(lines) > maxLines {
		omitted := len(lines) - maxLines
		lines = append(lines[:maxLines], ui.Dim(fmt.Sprintf("... (%d more diff lines)", omitted)))
	}
	return strings.Join(lines, "\n")
}
