//go:build !windows

package winpty

import "context"

func checkConPTYSupport() error { return ErrUnsupportedPlatform }

func startConPTY(_ context.Context, _ StartOptions) (Session, error) {
	return nil, ErrUnsupportedPlatform
}
