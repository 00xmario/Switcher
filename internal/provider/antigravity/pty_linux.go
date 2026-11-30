//go:build linux

package antigravity

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openPTY opens a Linux pseudo-terminal pair while keeping master in Go's
// non-blocking netpoller (using SyscallConn instead of master.Fd()) so
// SetReadDeadline and Close always interrupt concurrent reads cleanly.
func openPTY() (*os.File, *os.File, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	sc, err := master.SyscallConn()
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	var ptsNum int
	var ctrlErr error
	if err := sc.Control(func(fd uintptr) {
		ptsNum, ctrlErr = unix.IoctlGetInt(int(fd), unix.TIOCGPTN)
		if ctrlErr != nil {
			return
		}
		if ctrlErr = unix.IoctlSetPointerInt(int(fd), unix.TIOCSPTLCK, 0); ctrlErr != nil {
			return
		}
		_ = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: 80})
	}); err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	if ctrlErr != nil {
		_ = master.Close()
		return nil, nil, ctrlErr
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", ptsNum), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}
