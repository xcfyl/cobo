package workspace

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func openPTY(cols, rows int) (*os.File, *os.File, error) {
	const flags = unix.O_RDWR | unix.O_NOCTTY | unix.O_CLOEXEC
	const ptmx = "/dev/ptmx"
	mfd, err := unix.Open(ptmx, flags|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", ptmx, err)
	}
	if err := unix.IoctlSetPointerInt(mfd, unix.TIOCSPTLCK, 0); err != nil {
		_ = unix.Close(mfd)
		return nil, nil, fmt.Errorf("unlock PTY: %w", err)
	}
	// Open the peer directly so the slave comes from the master's devpts mount.
	peer, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(mfd), unix.TIOCGPTPEER, flags)
	if errno != 0 {
		_ = unix.Close(mfd)
		return nil, nil, fmt.Errorf("open PTY peer: %w", errno)
	}
	sfd := int(peer)
	if cols > 0 && rows > 0 {
		size := &unix.Winsize{Col: uint16(cols), Row: uint16(rows)}
		if err := unix.IoctlSetWinsize(mfd, unix.TIOCSWINSZ, size); err != nil {
			_ = unix.Close(sfd)
			_ = unix.Close(mfd)
			return nil, nil, fmt.Errorf("set PTY window size: %w", err)
		}
	}
	return os.NewFile(uintptr(mfd), ptmx), os.NewFile(uintptr(sfd), "pty slave"), nil
}
