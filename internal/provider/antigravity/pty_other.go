//go:build !linux && !darwin

package antigravity

import (
	"errors"
	"os"
)

func openPTY() (*os.File, *os.File, error) {
	return nil, nil, errors.New("local agy PTY sync is not supported on this platform")
}
