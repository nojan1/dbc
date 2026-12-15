//go:build windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

const defaultEditor = "notepad"

// DefaultPager is used when neither $DBC_PAGER nor $PAGER is set ("" = none).
const DefaultPager = ""

// Detach starts cmd without a console in its own process group, so closing
// the terminal or Ctrl-C does not take it down.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS,
		HideWindow:    true,
	}
}

// TryLock takes an exclusive lock on f without waiting. The lock is released
// when f is closed (or the process exits).
func TryLock(f *os.File) error {
	err := windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrLocked
	}
	return err
}

// Shell runs a command line through cmd.exe.
func Shell(cmdline string) *exec.Cmd {
	cmd := exec.Command("cmd")
	// /S /C "...": cmd strips just the outer quotes and runs the rest as is.
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `/S /C "` + cmdline + `"`}
	return cmd
}

// ShellWithFile runs a command line with a file name appended as its last
// argument (e.g. an editor command that may carry options).
func ShellWithFile(cmdline, file string) *exec.Cmd {
	return Shell(cmdline + ` "` + file + `"`)
}

// RestrictFile is a no-op: the runtime directory lives in the user's
// profile, which other users cannot read.
func RestrictFile(string) error { return nil }

// RuntimeDirName is the default runtime directory name under os.TempDir
// (which is per-user on Windows).
func RuntimeDirName() string { return "dbc" }
