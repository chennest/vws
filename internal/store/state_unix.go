//go:build !windows

package store

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func lockFile(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX)
}

func timerProcess() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
