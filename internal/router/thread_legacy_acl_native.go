//go:build linux || (darwin && cgo)

package router

import (
	"os"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func legacyNoExtendedACL(f *os.File) bool { return routerstore.NoExtendedACL(int(f.Fd())) }
