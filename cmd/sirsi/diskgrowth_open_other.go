//go:build !darwin && !linux

package main

import (
	"fmt"
	"os"
)

// Platforms without the qualified nonblocking open fail closed for this input.
func openGrowthSnapshot(string) (*os.File, error) {
	return nil, fmt.Errorf("growth: safe snapshot opening is unavailable on this platform")
}
