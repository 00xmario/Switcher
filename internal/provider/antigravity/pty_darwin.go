//go:build darwin

package antigravity

import (
	"bytes"
	"errors"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openPTY opens a macOS pseudo-terminal pair while keeping master in Go's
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
	var nameBuf [128]byte
	var ctrlErr error
	if err := sc.Control(func(fd uintptr) {
		if ctrlErr = unix.IoctlSetInt(int(fd), unix.TIOCPTYGRANT, 0); ctrlErr != nil {
			return
		}
		if ctrlErr = unix.IoctlSetInt(int(fd), unix.TIOCPTYUNLK, 0); ctrlErr != nil {
			return
		}
		// golang.org/x/sys/unix has no typed TIOCPTYGNAME helper; 128 bytes
		// matches IOCPARM_LEN(TIOCPTYGNAME) == 0x80.
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, fd, uintptr(unix.TIOCPTYGNAME), uintptr(unsafe.Pointer(&nameBuf[0]))); errno != 0 {
			ctrlErr = errno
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
	n := bytes.IndexByte(nameBuf[:], 0)
	if n <= 0 {
		_ = master.Close()
		return nil, nil, errors.New("could not resolve pty slave name")
	}
	slave, err := os.OpenFile(string(nameBuf[:n]), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}
