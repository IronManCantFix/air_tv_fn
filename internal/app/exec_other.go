//go:build !unix

package app

import (
	"errors"
	"log/slog"
)

// execSelf is unsupported on non-Unix platforms; AIR_TV only ships for fnOS Linux.
func execSelf(path string, log *slog.Logger) error {
	_ = path
	_ = log
	return errors.New("self restart is only supported on unix platforms")
}
