// Package shellsession owns an isolated, non-interactive execution shell.
// Its owner must enforce authorization, approval, leases and audit before use.
// It deliberately has no connection to the interactive terminal or Agent RPCs.
package shellsession

import (
	"errors"
	"strings"
)

var (
	ErrLost    = errors.New("execution shell state was lost; pending commands were not executed")
	ErrOrder   = errors.New("stale sequence or changed command; execution was not replayed")
	ErrBusy    = errors.New("execution shell is busy")
	ErrInvalid = errors.New("invalid execution command or working directory")
)

const MaxOutputBytes = 1024 * 1024
const MaxCommandBytes = 64 * 1024

func quote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
