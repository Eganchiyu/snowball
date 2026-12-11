//go:build linux

package maid

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openPTY allocates a Linux pseudo-terminal pair (master, slave) using pure Go ioctls
// with zero CGO dependency so Snowball stays a CGO_ENABLED=0 static binary.
func openPTY(rows, cols uint16) (master *os.File, slave *os.File, err error) {
	mfd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open /dev/ptmx: %w", err)
	}
	master = os.NewFile(uintptr(mfd), "/dev/ptmx")
	cleanupMaster := true
	defer func() {
		if cleanupMaster {
			_ = master.Close()
		}
	}()

	// Unlock slave PTY (grantpt/unlockpt equivalent on modern Linux devpts).
	if err := unix.IoctlSetPointerInt(mfd, unix.TIOCSPTLCK, 0); err != nil {
		return nil, nil, fmt.Errorf("unlockpt ioctl: %w", err)
	}
	ptsNum, err := unix.IoctlGetInt(mfd, unix.TIOCGPTN)
	if err != nil {
		return nil, nil, fmt.Errorf("ptsname ioctl: %w", err)
	}

	slaveName := fmt.Sprintf("/dev/pts/%d", ptsNum)
	sfd, err := syscall.Open(slaveName, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", slaveName, err)
	}
	slave = os.NewFile(uintptr(sfd), slaveName)

	if rows == 0 {
		rows = 40
	}
	if cols == 0 {
		cols = 160
	}
	_ = unix.IoctlSetWinsize(sfd, unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols})

	cleanupMaster = false
	return master, slave, nil
}
