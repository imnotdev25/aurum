//go:build !darwin && !linux && !windows

package tui

import "errors"

// Other platforms use the plain line-mode fallback.
func makeRaw(int) (func(), error) { return nil, errors.New("raw mode not supported") }

func termCols() int { return 80 }
func termRows() int { return 24 }

func readLoop(_ chan<- []byte, _ <-chan struct{}, done chan<- struct{}) { close(done) }
