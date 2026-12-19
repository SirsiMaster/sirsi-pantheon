//go:build !darwin

package routerstore

import (
	"context"
	"time"
)

// dirWaker is the non-darwin stand-in (ADR-032, Mac-first): pure polling. A nil
// *dirWaker is valid; every method is safe to call.
type dirWaker struct{}

func newDirWaker() (*dirWaker, error) { return nil, nil }

func (*dirWaker) add(string, string) error { return nil }

func (*dirWaker) has(string) bool { return false }

func (*dirWaker) wait(ctx context.Context, max time.Duration) bool {
	if ctx.Err() == nil {
		sleepCtx(ctx, max)
	}
	return false
}

func (w *dirWaker) waitKeys(ctx context.Context, max time.Duration) ([]string, bool) {
	return nil, w.wait(ctx, max)
}

func (*dirWaker) close() {}
