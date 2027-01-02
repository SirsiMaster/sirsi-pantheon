package main

import (
	"context"
	"errors"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/ka"
	"github.com/spf13/cobra"
)

func TestGhostCommandsRefuseIncompleteScan(t *testing.T) {
	cause := errors.New("synthetic incomplete app inventory")
	scan := func(_ context.Context, sudo bool) ([]ka.Ghost, error) {
		if sudo {
			t.Fatal("cleanup must not request sudo")
		}
		return []ka.Ghost{{AppName: "synthetic", Residuals: []ka.Residual{{Path: "/synthetic/never-remove", SizeBytes: 1}}}}, cause
	}
	oldConfirm, oldJSON, oldSudo := ghostsCleanConfirm, JsonOutput, anubisSudo
	defer func() { ghostsCleanConfirm, JsonOutput, anubisSudo = oldConfirm, oldJSON, oldSudo }()
	JsonOutput, anubisSudo = true, false
	for _, confirmed := range []bool{false, true} {
		ghostsCleanConfirm = confirmed
		calls := 0
		err := runGhostsCleanWith(&cobra.Command{}, scan, func(string) error { calls++; return nil })
		if !errors.Is(err, cause) || calls != 0 {
			t.Fatalf("confirmed=%v cleanup err=%v moves=%d", confirmed, err, calls)
		}
	}
	if err := runKaWith(context.Background(), scan); !errors.Is(err, cause) {
		t.Fatalf("report should fail rather than report an empty scan: %v", err)
	}
}
