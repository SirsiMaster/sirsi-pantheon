//go:build darwin && !cgo

#include "textflag.h"

TEXT legacy_fgetattrlist_trampoline<>(SB),NOSPLIT,$0-0
	JMP libc_legacy_fgetattrlist(SB)
GLOBL ·legacyFgetattrlistTrampolineAddr(SB), RODATA, $8
DATA ·legacyFgetattrlistTrampolineAddr(SB)/8, $legacy_fgetattrlist_trampoline<>(SB)
