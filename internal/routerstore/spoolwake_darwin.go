//go:build darwin

package routerstore

import (
	"context"
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// spoolWakeEnv set to "0" disables wake-on-arrival: both sides fall back to the
// pure spoolPoll loop (docs/ROUTER_M1_SPOOL_WAKE.md). Read at waker creation.
// Non-darwin builds always poll, so the switch only exists here.
const spoolWakeEnv = "SIRSI_SPOOL_WAKE"

// dirWaker blocks until a watched directory changes, via one kqueue. It is not
// safe for concurrent use: each owner (the relay serve loop, one client call)
// drives it from a single goroutine. A nil *dirWaker is valid and means pure
// polling: add is a no-op and wait just sleeps.
//
// fsnotify is deliberately not used: its kqueue backend opens every file in a
// watched directory, which a busy spool cannot afford.
type dirWaker struct {
	kq   int
	fds  map[string]int // key -> directory fd
	keys map[int]string // directory fd -> key
}

// testWakerAdd (tests only) intercepts add: an error fails that registration,
// watch=false records it without watching, so its events are never delivered.
var testWakerAdd func(key string) (watch bool, err error)

// newDirWaker returns (nil, nil) when SIRSI_SPOOL_WAKE=0, which is the rollback
// lever and means pure polling.
func newDirWaker() (*dirWaker, error) {
	if os.Getenv(spoolWakeEnv) == "0" {
		return nil, nil
	}
	kq, err := unix.Kqueue()
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(kq)
	return &dirWaker{kq: kq, fds: map[string]int{}, keys: map[int]string{}}, nil
}

// add watches path under key. Adding a registered key is a no-op. Callers
// register BEFORE their first existence check on the directory: EV_CLEAR keeps
// an event raised between that check and the next wait queued.
func (w *dirWaker) add(key, path string) error {
	if w == nil {
		return nil
	}
	if _, ok := w.fds[key]; ok {
		return nil
	}
	if h := testWakerAdd; h != nil {
		watch, err := h(key)
		if err != nil {
			return err
		}
		if !watch {
			w.fds[key] = -1 // registered but deaf: a missed event
			return nil
		}
	}
	fd, err := unix.Open(path, unix.O_EVTONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	ev := unix.Kevent_t{
		Ident:  uint64(fd),
		Filter: unix.EVFILT_VNODE,
		Flags:  unix.EV_ADD | unix.EV_CLEAR,
		Fflags: unix.NOTE_WRITE | unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_REVOKE,
	}
	if _, err := unix.Kevent(w.kq, []unix.Kevent_t{ev}, nil, nil); err != nil {
		_ = unix.Close(fd)
		return err
	}
	w.fds[key] = fd
	w.keys[fd] = key
	return nil
}

func (w *dirWaker) has(key string) bool {
	if w == nil {
		return false
	}
	_, ok := w.fds[key]
	return ok
}

// wait blocks for at most max (and never past ctx's deadline) and reports
// whether a directory event ended it. A deleted, renamed or revoked directory
// is dropped so a later add re-registers whatever replaced it.
func (w *dirWaker) wait(ctx context.Context, max time.Duration) bool {
	_, woke := w.waitKeys(ctx, max)
	return woke
}

// waitKeys is wait that also names the registered keys whose directories fired,
// so a caller can rescan only those instead of everything it watches.
func (w *dirWaker) waitKeys(ctx context.Context, max time.Duration) (fired []string, woke bool) {
	if ctx.Err() != nil {
		return nil, false
	}
	if w == nil {
		sleepCtx(ctx, max)
		return nil, false
	}
	if dl, ok := ctx.Deadline(); ok {
		if r := time.Until(dl); r < max {
			max = r
		}
	}
	end := time.Now().Add(max)
	var evs [16]unix.Kevent_t
	for {
		left := time.Until(end)
		if left <= 0 {
			return nil, false
		}
		ts := unix.NsecToTimespec(left.Nanoseconds())
		n, err := unix.Kevent(w.kq, nil, evs[:], &ts)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n == 0 {
			return nil, false
		}
		for _, e := range evs[:n] {
			if key, ok := w.keys[int(e.Ident)]; ok {
				fired = append(fired, key)
			}
			if e.Fflags&(unix.NOTE_DELETE|unix.NOTE_RENAME|unix.NOTE_REVOKE) != 0 {
				fd := int(e.Ident)
				if key, ok := w.keys[fd]; ok {
					delete(w.fds, key)
					delete(w.keys, fd)
					_ = unix.Close(fd)
				}
			}
		}
		return fired, true
	}
}

func (w *dirWaker) close() {
	if w == nil {
		return
	}
	for fd := range w.keys {
		_ = unix.Close(fd)
	}
	w.fds, w.keys = map[string]int{}, map[int]string{}
	_ = unix.Close(w.kq)
}
