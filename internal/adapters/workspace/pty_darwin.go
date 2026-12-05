//go:build darwin

package workspace

import (
	"bytes"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func openPTY(cols, rows int) (master *os.File, slave *os.File, err error) {
	mfd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	cleanupMaster := func() { _ = unix.Close(mfd) }

	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(mfd), unix.TIOCPTYGRANT, 0); errno != 0 {
		cleanupMaster()
		return nil, nil, errno
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(mfd), unix.TIOCPTYUNLK, 0); errno != 0 {
		cleanupMaster()
		return nil, nil, errno
	}
	var nameBuf [128]byte
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(mfd), unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&nameBuf[0]))); errno != 0 {
		cleanupMaster()
		return nil, nil, errno
	}
	n := bytes.IndexByte(nameBuf[:], 0)
	if n <= 0 {
		cleanupMaster()
		return nil, nil, syscall.EINVAL
	}
	slavePath := string(nameBuf[:n])
	sfd, err := unix.Open(slavePath, unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		cleanupMaster()
		return nil, nil, err
	}
	if cols > 0 && rows > 0 {
		ws := &unix.Winsize{Col: uint16(cols), Row: uint16(rows)}
		_ = unix.IoctlSetWinsize(mfd, unix.TIOCSWINSZ, ws)
	}
	return os.NewFile(uintptr(mfd), "/dev/ptmx"), os.NewFile(uintptr(sfd), slavePath), nil
}
