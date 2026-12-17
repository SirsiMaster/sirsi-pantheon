package machineid

import (
	"context"
	"testing"
)

func TestProbeContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := ProbeContext(ctx); got != "" {
		t.Fatal("canceled probe returned an identity")
	}
}
