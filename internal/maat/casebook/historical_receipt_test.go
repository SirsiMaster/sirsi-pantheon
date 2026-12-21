package casebook

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"golang.org/x/sys/unix"
)

func TestDashboardMaatReceiptUsesExactBoundExistingStore(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	if _, err := maat.InitializeDefaultStore(); err != nil {
		t.Fatal(err)
	}
	store, err := maat.OpenDefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	scope := maat.Scope{Component: "pantheon", Profile: "local-macos", Operation: "inert-dashboard"}
	receipt, err := store.Preflight(scope)
	if err != nil {
		t.Fatal(err)
	}
	retained, err := store.RetainPreflightReceipt(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	ref := retained.Reference()
	c := Case{Resource: scope.Component, Affected: scope.Profile, Assessed: scope.Operation, Determination: string(receipt.Decision), FailureMemoryReceipt: &ref}
	got, err := ReadHistoricalReceipt(context.Background(), c)
	if err != nil || got.ReceiptSHA256 != ref.ReceiptSHA256 || got.ActionAuthorized || !got.DetailsWithheld {
		t.Fatalf("bound receipt: %+v %v", got, err)
	}
	for name, mutate := range map[string]func(*Case, *maat.PreflightReceiptReference){
		"foreign-store": func(_ *Case, r *maat.PreflightReceiptReference) {
			r.StoreBinding.StoreUUID = "c4d626b3-5884-4764-97e2-9b684d3dff56"
		},
		"legacy-store":       func(_ *Case, r *maat.PreflightReceiptReference) { r.StoreBinding.State = "legacy-explicit" },
		"different-scope":    func(c *Case, _ *maat.PreflightReceiptReference) { c.Assessed = "other" },
		"different-decision": func(c *Case, _ *maat.PreflightReceiptReference) { c.Determination = "reject" },
	} {
		t.Run(name, func(t *testing.T) {
			copyCase, copyRef := c, ref
			copyCase.FailureMemoryReceipt = &copyRef
			mutate(&copyCase, &copyRef)
			if _, err := ReadHistoricalReceipt(context.Background(), copyCase); err == nil {
				t.Fatal("mismatch accepted")
			}
		})
	}
	lock, err := os.OpenFile(filepath.Join(home, ".sirsi", "maat", "failure-memory", ".lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	if _, err := ReadHistoricalReceipt(context.Background(), c); err == nil {
		t.Fatal("busy store accepted")
	}
}
