//go:build !darwin && !linux

package verdict

import "testing"

func TestRecentWriteUnsupportedRefuses(t *testing.T) {
	if _, err := newestWrite("/"); err == nil {
		t.Fatal("unsupported scan accepted")
	}
}
