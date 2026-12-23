// Command cask-check lets the hosted release job verify handed-off Cask bytes
// from source. It imports only caskrelease and the standard library, so it
// builds without private modules or the signed CLI.
package main

import (
	"fmt"
	"os"

	"github.com/SirsiMaster/sirsi-pantheon/internal/caskrelease"
)

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: cask-check VERSION DMG_SHA256 FILE")
		os.Exit(2)
	}
	raw, err := os.ReadFile(os.Args[3])
	if err == nil {
		err = caskrelease.Verify(raw, caskrelease.Input{Version: os.Args[1], DMGSHA256: os.Args[2]})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "cask-check:", err)
		os.Exit(1)
	}
}
