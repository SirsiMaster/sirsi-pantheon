//go:build windows

package maat

import (
	"fmt"
	"os"
)

func diskGrowthJournalSupported() bool { return false }
func syncGrowthDirectory(int) error    { return fmt.Errorf("maat disk growth: unsupported platform") }
func appendGrowthRecord(*os.File, []byte) error {
	return fmt.Errorf("maat disk growth: unsupported platform")
}
func recordGrowthJournal(string, growthParentBinding, Decision, func(*os.File, []byte) error, func(*os.File) error, func(int) error, func(*os.File) error) (Decision, bool, error) {
	return Decision{}, false, fmt.Errorf("maat disk growth: unsupported platform")
}

func prepareGrowthJournalParent(string) (growthParentBinding, error) {
	return growthParentBinding{}, fmt.Errorf("maat disk growth: unsupported platform")
}
