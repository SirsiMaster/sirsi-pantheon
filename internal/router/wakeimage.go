package router

import (
	"context"
	"os"
	"path/filepath"
)

type wakeImageReplacementKey struct{}

func wakeImageReplaced(ctx context.Context, image *wakeExecutable) bool {
	if check, ok := ctx.Value(wakeImageReplacementKey{}).(func() bool); ok {
		return check()
	}
	return image.replaced()
}

type wakeImageIdentity struct{ device, inode uint64 }

// wakeExecutable watches the installer-owned executable name, not a version
// string or a renamed old image. Installation must replace that regular file
// atomically; the installer remains responsible for signature verification.
type wakeExecutable struct {
	path   string
	loaded wakeImageIdentity
}

func watchWakeExecutable(path string, loaded wakeImageIdentity) (*wakeExecutable, error) {
	if !filepath.IsAbs(path) || loaded.inode == 0 {
		return nil, os.ErrInvalid
	}
	return &wakeExecutable{path: path, loaded: loaded}, nil
}

func (w *wakeExecutable) replaced() bool {
	if w == nil {
		return false
	}
	info, err := os.Lstat(w.path)
	// A partial/failed installation must not evict the running generation.
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return false
	}
	identity, err := wakeFileIdentity(info)
	return err == nil && identity != w.loaded
}

// WatchOwnExecutable is the wake loop's identity watch for any other resident
// service: it pins the running image's device/inode and reports whether the
// installer-owned name (os.Args[0]) now points at a different regular file.
func WatchOwnExecutable() (func() bool, error) {
	loaded, err := nativeWakeImageIdentity()
	if err != nil {
		return nil, err
	}
	path, err := filepath.Abs(os.Args[0])
	if err != nil {
		return nil, err
	}
	image, err := watchWakeExecutable(path, loaded)
	if err != nil {
		return nil, err
	}
	return image.replaced, nil
}

func wakeUpgradeReady(replaced, consumerRunning bool) bool {
	return replaced && !consumerRunning
}
