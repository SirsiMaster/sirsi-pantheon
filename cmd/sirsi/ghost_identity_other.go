//go:build !darwin && !linux

package main

import (
	"fmt"
	"os"
)

func ghostIdentityOf(os.FileInfo) (ghostIdentity, error) {
	return ghostIdentity{}, fmt.Errorf("ghost residual identity is unsupported on this platform")
}
