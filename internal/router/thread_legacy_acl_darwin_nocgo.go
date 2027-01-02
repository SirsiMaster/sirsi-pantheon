//go:build darwin && !cgo

package router

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Call libSystem's fgetattrlist with the same fixed-size request as the
// existing cgo probe. The trampoline follows x/sys/unix's Darwin syscall
// bridge; it calls the supported libc entry point, not a raw kernel syscall.
// Go's linkname bridge is an internal toolchain interface and must be
// qualified against each supported Go toolchain and Darwin architecture.
func legacyNoExtendedACL(f *os.File) bool {
	attrs := legacyACLAttrList{bitmapCount: 5, common: unix.ATTR_CMN_EXTENDED_SECURITY}
	var result legacyACLResult
	_, _, errno := legacyACLCall6(legacyFgetattrlistTrampolineAddr, f.Fd(), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&result)), unsafe.Sizeof(result), 4, 0)
	runtime.KeepAlive(f)
	runtime.KeepAlive(&attrs)
	runtime.KeepAlive(&result)
	return errno == 0 && result.length == uint32(unsafe.Sizeof(result)) && result.attrLength == 0
}

type legacyACLAttrList struct {
	bitmapCount, reserved                 uint16
	common, volume, directory, file, fork uint32
}

type legacyACLResult struct {
	length     uint32
	attrOffset int32
	attrLength uint32
}

var legacyFgetattrlistTrampolineAddr uintptr

//go:linkname legacyACLCall6 syscall.syscall6
func legacyACLCall6(fn, a1, a2, a3, a4, a5, a6 uintptr) (uintptr, uintptr, syscall.Errno)

//go:cgo_import_dynamic libc_legacy_fgetattrlist fgetattrlist "/usr/lib/libSystem.B.dylib"
