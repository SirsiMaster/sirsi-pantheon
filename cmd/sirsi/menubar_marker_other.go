//go:build !darwin && !linux

package main

import (
	"errors"

	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
)

func checkMenubarQuarantineMarker(*liveness.MenubarLifecycleLock) error {
	return errors.New("menubar marker operations unavailable")
}
func publishMenubarQuarantineMarker(*liveness.MenubarLifecycleLock, []byte) error {
	return errors.New("menubar marker operations unavailable")
}
func removeMenubarQuarantineMarker(*liveness.MenubarLifecycleLock) error {
	return errors.New("menubar marker operations unavailable")
}
