//go:build windows

package dispatch

import (
	"strings"
	"testing"
)

func TestAtomicLegacyBatchWindowsFailsClosed(t *testing.T) {
	if _, err := RetainAtomicLegacyBatch(t.TempDir(), strings.Repeat("a", 32), strings.Repeat("b", 32), nil); err == nil {
		t.Fatal("unqualified Windows private-directory contract was accepted")
	}
}
