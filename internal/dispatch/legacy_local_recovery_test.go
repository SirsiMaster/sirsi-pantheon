//go:build !windows

package dispatch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

func TestLocalLegacyPromotionRetryBindsExpectedReceipt(t *testing.T) {
	for _, lostResponse := range []bool{false, true} {
		t.Run(fmt.Sprintf("lost_response_%v", lostResponse), func(t *testing.T) {
			t.Setenv(routercfg.StoreWakeEnv, "0")
			f := testFacade(t)
			if _, err := work.SendTyped(f.root, "a", "b", "fixture", "review", "body"); err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			if _, err := f.MigrateWithLocalReceipt(home); err != nil {
				t.Fatal(err)
			}
			before, found, err := f.InspectLocalLegacyRecovery(home)
			if err != nil || !found {
				t.Fatalf("active: %+v %v %v", before, found, err)
			}
			if lostResponse {
				authority, items, err := LoadAtomicLegacyBatch(home, before.Receipt.AttemptID)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.Store().(*routerstore.SQLiteStore).PromoteLegacyWithReceipt(before.Receipt.AttemptID, authority, items); err != nil {
					t.Fatal(err)
				}
			} else if _, err := f.PromoteLocalLegacyRecovery(home, before.Receipt); err != nil {
				t.Fatal(err)
			}
			after, err := f.PromoteLocalLegacyRecovery(home, before.Receipt)
			if err != nil || after.Receipt.AttemptID != before.Receipt.AttemptID || after.Receipt.ActiveAttemptID != "" {
				t.Fatalf("retry: %+v %v", after, err)
			}
			wrong := before.Receipt
			wrong.InputSHA256 = strings.Repeat("0", 64)
			if _, err := f.PromoteLocalLegacyRecovery(home, wrong); err == nil {
				t.Fatal("different expected receipt accepted")
			}
		})
	}
}

func TestLocalLegacyRecoveryMatchesActualRetainedImport(t *testing.T) {
	f := testFacade(t)
	home := t.TempDir()
	s := f.Store().(*routerstore.SQLiteStore)
	items := []routerstore.Item{{ID: "accepted"}, {ID: "rejected", Status: "invalid"}}
	rep, _, err := s.BackfillLegacyWithReceipt(func() ([]routerstore.Item, error) { return items, nil }, func(id, authority string, captured []routerstore.Item) (string, error) {
		return RetainAtomicLegacyBatch(home, id, authority, captured)
	})
	if err != nil {
		t.Fatal(err)
	}
	view, found, err := f.InspectLocalLegacyRecovery(home)
	if err != nil || !found || view.Receipt.AttemptID != rep.BatchID || !reflect.DeepEqual(view.Failures, []LocalLegacyFailure{{Index: 1, ID: "rejected"}}) || !reflect.DeepEqual(view.Receipt.FailureIndices, []int{1}) {
		t.Fatalf("recovery: %+v found=%v err=%v", view, found, err)
	}
	if _, err := f.PromoteLocalLegacyRecovery(home, view.Receipt); err == nil {
		t.Fatal("partial import promoted")
	}
	if active, found, err := s.InspectActiveLegacyAttempt(); err != nil || !found || active.AttemptID != rep.BatchID {
		t.Fatalf("partial receipt lost: %+v %v %v", active, found, err)
	}
	if _, _, err := f.InspectLocalLegacyRecovery(t.TempDir()); err == nil {
		t.Fatal("missing snapshot accepted")
	}
}

func TestLocalLegacyRecoveryRejectsChangedReceiptAndIdentifiesPositions(t *testing.T) {
	items := []routerstore.Item{{ID: ""}, {ID: "duplicate"}, {ID: "duplicate"}}
	data, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	view := routerstore.LegacyReceiptInspection{AttemptID: "attempt", ActiveAttemptID: "attempt", AuthorityID: "authority", State: "completed", InputSHA256: hex.EncodeToString(sum[:]), Seen: 3, ErrorCount: 3, FailureIndices: []int{0, 1, 2}}
	load := func(string) (string, []routerstore.Item, error) { return "authority", items, nil }
	inspect := func() (routerstore.LegacyReceiptInspection, bool, error) { return view, true, nil }
	result, found, err := inspectLocalLegacyRecovery(inspect, load, true)
	want := []LocalLegacyFailure{{Index: 0, ID: ""}, {Index: 1, ID: "duplicate"}, {Index: 2, ID: "duplicate"}}
	if err != nil || !found || !reflect.DeepEqual(result.Failures, want) {
		t.Fatalf("result: %+v found=%v err=%v", result, found, err)
	}
	for _, disappearance := range []bool{false, true} {
		calls := 0
		changing := func() (routerstore.LegacyReceiptInspection, bool, error) {
			calls++
			if calls == 2 {
				if disappearance {
					return routerstore.LegacyReceiptInspection{}, false, nil
				}
				other := view
				other.ActiveAttemptID = "other"
				return other, true, nil
			}
			return view, true, nil
		}
		if _, _, err := inspectLocalLegacyRecovery(changing, load, true); err == nil {
			t.Fatalf("changed receipt accepted, disappearance=%v", disappearance)
		}
	}
}

func TestLocalLegacyRecoveryRejectsMismatchedAndIncompleteEvidence(t *testing.T) {
	items := []routerstore.Item{{ID: "one"}, {ID: "two"}}
	data, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	base := routerstore.LegacyReceiptInspection{AttemptID: "attempt", ActiveAttemptID: "attempt", AuthorityID: "authority", State: "completed", InputSHA256: hex.EncodeToString(sum[:]), Seen: 2, ErrorCount: 1, FailureIndices: []int{1}}
	for _, tc := range []struct {
		name      string
		change    func(*routerstore.LegacyReceiptInspection)
		authority string
		items     []routerstore.Item
	}{
		{"authority", func(*routerstore.LegacyReceiptInspection) {}, "other", items},
		{"snapshot", func(*routerstore.LegacyReceiptInspection) {}, "authority", []routerstore.Item{{ID: "different"}, {ID: "two"}}},
		{"pending", func(v *routerstore.LegacyReceiptInspection) { v.State = "pending" }, "authority", items},
		{"different active", func(v *routerstore.LegacyReceiptInspection) { v.ActiveAttemptID = "other" }, "authority", items},
		{"omitted", func(v *routerstore.LegacyReceiptInspection) { v.FailuresOmitted = 1 }, "authority", items},
		{"bad index", func(v *routerstore.LegacyReceiptInspection) { v.FailureIndices = []int{2} }, "authority", items},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := base
			tc.change(&view)
			if _, err := matchCompletedLegacySnapshot(view, tc.authority, tc.items, true); err == nil {
				t.Fatal("unqualified evidence accepted")
			}
		})
	}
}
