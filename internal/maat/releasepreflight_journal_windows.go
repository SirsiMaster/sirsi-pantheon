//go:build windows

package maat

import (
	"fmt"
	"os"
)

type pinnedReleaseJournal struct{}

func defaultReleaseIntentAnchor() (string, error) {
	return "", fmt.Errorf("release review: unavailable")
}

func withPinnedReleaseJournal(_, _ string, _ func(*pinnedReleaseJournal) error) error {
	return fmt.Errorf("release review: idempotent recording is unavailable on this platform")
}
func (*pinnedReleaseJournal) read() ([]Decision, int64, error) {
	return nil, 0, fmt.Errorf("release review: unavailable")
}
func (*pinnedReleaseJournal) append([]byte) error { return fmt.Errorf("release review: unavailable") }
func (*pinnedReleaseJournal) sync(func(*os.File) error) error {
	return fmt.Errorf("release review: unavailable")
}
func (*pinnedReleaseJournal) bindAttempt(ReleaseReviewAttempt, Decision, bool) error {
	return fmt.Errorf("release review: unavailable")
}

func (*pinnedReleaseJournal) intentAttempt(ReleaseReviewAttempt, *Decision, bool) ([]byte, error) {
	return nil, fmt.Errorf("release review: unavailable")
}

func withPinnedReleaseJournalMode(_, _ string, _ bool, _ func(*pinnedReleaseJournal) error) error {
	return fmt.Errorf("release review: unavailable")
}
