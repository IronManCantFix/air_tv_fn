//go:build unix

package app

import (
	"log/slog"
	"os"
	"syscall"
)

// execSelf replaces the current process image with the freshly installed binary.
// A successful call never returns: the PID is preserved, so the fnOS pidfile that
// cmd/main wrote stays valid and the gateway socket is re-created by the new image.
func execSelf(path string, log *slog.Logger) error {
	if log != nil {
		log.Info("restarting into updated binary", "path", path)
	}
	return syscall.Exec(path, os.Args, os.Environ())
}
