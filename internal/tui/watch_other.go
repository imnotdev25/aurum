//go:build !darwin && !linux && !windows

package tui

// StartLineWatcher is a no-op on platforms without polling/console wait support.
func StartLineWatcher(_ func() bool, _ func(string)) func() {
	return func() {}
}
