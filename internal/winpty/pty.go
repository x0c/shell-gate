// Package winpty provides a ttyd-compatible terminal HTTP/WebSocket server backed
// by Windows ConPTY so Windows hosts can act as native ShellGate terminal upstreams.
package winpty

import (
	"context"
	"errors"
	"io"
)

// ErrUnsupportedPlatform is returned when attempting to start a Windows ConPTY
// session on a non-Windows operating system.
var ErrUnsupportedPlatform = errors.New("windows ConPTY is only supported on Windows")

// Session represents a live pseudo-terminal process.
type Session interface {
	io.ReadWriteCloser
	Resize(cols, rows int) error
}

// StartOptions configures a pseudo-terminal child process.
type StartOptions struct {
	CommandLine string
	WorkDir     string
	Env         []string
	Cols        int
	Rows        int
}

// Starter launches a new pseudo-terminal session.
type Starter func(ctx context.Context, opts StartOptions) (Session, error)

// Start launches a platform-native ConPTY session on Windows.
func Start(ctx context.Context, opts StartOptions) (Session, error) {
	return startConPTY(ctx, opts)
}
