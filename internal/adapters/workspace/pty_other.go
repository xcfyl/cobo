//go:build !darwin && !linux

package workspace

import (
	"errors"
	"os"
)

func openPTY(_, _ int) (*os.File, *os.File, error) {
	return nil, nil, errors.New("pty unavailable on this platform")
}
