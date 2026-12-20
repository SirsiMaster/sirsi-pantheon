package routerstore

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync/atomic"
	"time"
)

// An installer replaces the relay's executable file, but launchd keeps the old
// image running until something restarts it. ServeRefreshing makes the serving
// relay notice that replacement, drain through the same prepareDrain the root
// refresh endpoint uses (admitted requests finish and publish; nothing is
// canceled or replayed), then exit non-zero so launchd (KeepAlive=true or
// SuccessfulExit=false) starts the new image. See ROOT_RELAY_REFRESH.md.

// RelayRefreshEnv set to "0" turns the self-refresh off (rollback lever).
const RelayRefreshEnv = "SIRSI_RELAY_REFRESH"

// ErrRelayImageReplaced is the deliberate non-zero exit after a clean drain.
var ErrRelayImageReplaced = errors.New("relay: installed executable was replaced; exiting after a clean drain so launchd starts the new image")

const (
	relayRefreshInterval = 30 * time.Second
	relayRefreshDrain    = 15 * time.Second // same bound as the maintenance endpoint
	// After a refused drain, wait this many checks (10 x 30 s = 5 min) before
	// trying again; a newer image seen meanwhile is picked up at that attempt.
	relayRefreshBackoffChecks = 10
)

// relayImage identifies an executable file without hashing it.
type relayImage struct {
	dev, ino uint64
	size     int64
	mtime    int64
}

// ServeRefreshing is Serve plus the replaced-executable watch on exe. interval
// and drainTimeout of zero use the production values. SIGTERM/ctx cancellation
// behaves exactly as Serve.
func (rl *Relay) ServeRefreshing(ctx context.Context, exe string, interval, drainTimeout time.Duration) error {
	if rl.Log == nil {
		rl.Log = slog.Default()
	}
	if os.Getenv(RelayRefreshEnv) == "0" {
		rl.Log.Info("relay: self-refresh disabled by " + RelayRefreshEnv + "=0")
		return rl.Serve(ctx)
	}
	start, regular, _ := relayImageStat(exe)
	if !regular {
		// Cannot establish what we started as; never guess.
		rl.Log.Warn("relay: self-refresh off, cannot identify own executable", "path", exe)
		return rl.Serve(ctx)
	}
	if interval <= 0 {
		interval = relayRefreshInterval
	}
	if drainTimeout <= 0 {
		drainTimeout = relayRefreshDrain
	}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var replaced atomic.Bool
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		if rl.watchImage(sctx, exe, start, interval, drainTimeout) {
			replaced.Store(true)
			cancel()
		}
	}()
	err := rl.Serve(sctx)
	cancel()
	<-watched
	if replaced.Load() && ctx.Err() == nil {
		rl.Log.Warn("relay: exiting for refresh; launchd will start the installed image", "path", exe)
		return errors.Join(err, ErrRelayImageReplaced)
	}
	return err
}

// watchImage returns true only after a clean drain of a replaced, trusted,
// stable executable. It returns false when ctx ends first.
func (rl *Relay) watchImage(ctx context.Context, exe string, start relayImage, interval, drainTimeout time.Duration) bool {
	var prev *relayImage
	var warned relayImage
	wait := 0 // checks left before the next drain attempt
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
		if wait > 0 {
			wait--
		}
		stat := relayImageStat
		if rl.imageStatFn != nil {
			stat = rl.imageStatFn
		}
		cur, regular, trusted := stat(exe)
		// Missing, unreadable, non-executable or unchanged: nothing to act on.
		if !regular || cur == start {
			prev = nil
			continue
		}
		// Act only on a file identical on two consecutive checks (an install
		// that is still being written changes size/mtime between them).
		if prev == nil || *prev != cur {
			c := cur
			prev = &c
			continue
		}
		if !trusted {
			if warned != cur {
				warned = cur
				rl.Log.Warn("relay: executable replaced but not trusted (owner is neither root nor this uid, or group/other-writable); not refreshing", "path", exe)
			}
			continue
		}
		if wait > 0 {
			continue // backing off after a refused drain; keep serving normally
		}
		rl.Log.Warn("relay: installed executable replaced; draining before exit", "path", exe)
		dctx, cancel := context.WithTimeout(ctx, drainTimeout)
		err := rl.prepareDrain(dctx)
		cancel()
		if err != nil {
			// prepareDrain already reopened admission on every failure it owns;
			// a drain someone else prepared is left untouched.
			// Each attempt closes admission for up to drainTimeout, so retrying
			// every check would pause a struggling relay (service outage, sticky
			// settlement debt) for a large share of its time. Back off instead.
			wait = relayRefreshBackoffChecks
			rl.Log.Warn("relay: refresh drain refused; still serving, next attempt after the backoff", "err", err, "backoff", time.Duration(wait)*interval)
			continue
		}
		return true
	}
}
