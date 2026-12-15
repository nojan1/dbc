//go:build !windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

const defaultEditor = "vi"

// DefaultPager is used when neither $DBC_PAGER nor $PAGER is set ("" = none).
const DefaultPager = "less -SRFX"

// Detach makes cmd run in its own session, so Ctrl-C or closing the
// terminal does not take it down.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// TryLock takes an exclusive lock on f without waiting. The lock is released
// when f is closed (or the process exits).
func TryLock(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return ErrLocked
	}
	return err
}

// Shell runs a command line through the shell.
func Shell(cmdline string) *exec.Cmd {
	return exec.Command("sh", "-c", cmdline)
}

// ShellWithFile runs a command line with a file name appended as its last
// argument (e.g. an editor command that may carry options).
func ShellWithFile(cmdline, file string) *exec.Cmd {
	return exec.Command("sh", "-c", cmdline+` "$1"`, "sh", file)
}

// RestrictFile makes a file (the daemon socket) private to the user.
func RestrictFile(path string) error { return os.Chmod(path, 0o600) }

// RuntimeDirName is the default runtime directory name under os.TempDir.
func RuntimeDirName() string { return "dbc-" + strconv.Itoa(os.Getuid()) }
