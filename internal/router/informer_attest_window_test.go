package router

import (
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// Pins the window routerstore's TestNotifyBackoffCapFitsAttestWindow budgets
// against (the backoff cap there is unexported, so the two halves meet on this
// formula): changing informerAttestFresh must revisit the remote backoff cap.
func TestInformerAttestWindowCoversNotifyBackoff(t *testing.T) {
	if want := 2*routerstore.NotifyPollInterval + 10*time.Second; informerAttestFresh != want {
		t.Fatalf("informerAttestFresh = %s, want %s; re-derive notifyWokeBackoffCap in routerstore/remote.go", informerAttestFresh, want)
	}
}
