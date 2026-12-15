// Package platform hides the differences between Unix and Windows: starting
// the daemon detached, the daemon lock, and running user-supplied commands
// (password_cmd, editor, pager).
package platform

import (
	"errors"
	"os"
)

// ErrLocked is returned by TryLock when another process holds the lock.
var ErrLocked = errors.New("locked by another process")

// Editor returns the editor command: $VISUAL, $EDITOR or the platform default.
func Editor() string {
	if e := os.Getenv("VISUAL"); e != "" {
		return e
	}
	if e := os.Getenv("EDITOR"); e != "" {
		return e
	}
	return defaultEditor
}
