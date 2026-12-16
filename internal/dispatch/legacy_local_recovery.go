package dispatch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// LocalLegacyRecovery is a point-in-time observation, not a reservation or an
// acknowledgement. Failure positions are authoritative even when IDs are empty
// or duplicated. No result/error text is included.
type LocalLegacyRecovery struct {
	Receipt  routerstore.LegacyReceiptInspection
	Failures []LocalLegacyFailure
}

type LocalLegacyFailure struct {
	Index int
	ID    string
}

// InspectLocalLegacyRecovery verifies an active, completed receipt against its
// retained snapshot and maps every failure to an item ID. An omitted failure,
// pending attempt, missing snapshot, changed receipt or digest mismatch is an
// error. A false result means only that no active pointer was observed; it does
// not establish lineage, absence of orphans, or safe permission to reimport.
// Callers must not use this observation alone to acknowledge or mutate state.
func (f *Facade) InspectLocalLegacyRecovery(home string) (LocalLegacyRecovery, bool, error) {
	inspector, ok := f.store.(interface {
		InspectActiveLegacyAttempt() (routerstore.LegacyReceiptInspection, bool, error)
	})
	if !ok {
		return LocalLegacyRecovery{}, false, errors.New("dispatch: local legacy inspection unsupported")
	}
	return inspectLocalLegacyRecovery(inspector.InspectActiveLegacyAttempt, func(id string) (string, []routerstore.Item, error) { return LoadAtomicLegacyBatch(home, id) }, true)
}

// InspectPromotedLocalLegacyRecovery discovers a promoted receipt and matches
// it to the retained snapshot. Absence does not prove how authority was set.
func (f *Facade) InspectPromotedLocalLegacyRecovery(home string) (LocalLegacyRecovery, bool, error) {
	inspector, ok := f.store.(interface {
		InspectPromotedLegacyAttempt() (routerstore.LegacyReceiptInspection, bool, error)
	})
	if !ok {
		return LocalLegacyRecovery{}, false, errors.New("dispatch: promoted legacy inspection unsupported")
	}
	return inspectLocalLegacyRecovery(inspector.InspectPromotedLegacyAttempt, func(id string) (string, []routerstore.Item, error) { return LoadAtomicLegacyBatch(home, id) }, false)
}

// PromoteLocalLegacyRecovery is experimental and requires externally verified
// ledger lineage, exclusion of old/file writers and a coordinated rollout.
// Its observation is not proof of those prerequisites or result delivery.
// The caller must durably retain the expected receipt before promotion; it
// binds retries to the same attempt and input after process restart. If it
// returns an error, the promotion may already have committed; a retry with the
// same expected receipt can recover the matching promoted outcome.
func (f *Facade) PromoteLocalLegacyRecovery(home string, expected routerstore.LegacyReceiptInspection) (LocalLegacyRecovery, error) {
	promoter, ok := f.store.(interface {
		PromoteLegacyWithReceipt(string, string, []routerstore.Item) error
	})
	if !ok {
		return LocalLegacyRecovery{}, errors.New("dispatch: local legacy promotion unsupported")
	}
	if expected.State != "completed" || expected.AttemptID == "" || expected.ActiveAttemptID != expected.AttemptID || expected.ErrorCount != 0 || expected.FailuresOmitted != 0 {
		return LocalLegacyRecovery{}, errors.New("dispatch: expected clean active receipt required")
	}
	before, found, err := f.InspectLocalLegacyRecovery(home)
	if err != nil {
		return before, err
	}
	if !found {
		after, promoted, err := f.InspectPromotedLocalLegacyRecovery(home)
		if err != nil {
			return before, err
		}
		if !promoted || !matchesPromotedReceipt(expected, after.Receipt) {
			return before, errors.New("dispatch: expected legacy receipt not active or promoted")
		}
		return after, nil
	}
	if !reflect.DeepEqual(before.Receipt, expected) {
		return before, errors.New("dispatch: active legacy receipt differs from expected")
	}
	if len(before.Failures) != 0 {
		return before, errors.New("dispatch: legacy import has failures")
	}
	authority, items, err := LoadAtomicLegacyBatch(home, before.Receipt.AttemptID)
	if err != nil {
		return before, err
	}
	if _, err := matchCompletedLegacySnapshot(before.Receipt, authority, items, true); err != nil {
		return before, err
	}
	if err := promoter.PromoteLegacyWithReceipt(before.Receipt.AttemptID, authority, items); err != nil {
		return before, err
	}
	after, found, err := f.InspectPromotedLocalLegacyRecovery(home)
	if err != nil {
		return before, errors.Join(routerstore.ErrLegacyTransactionUncertain, err)
	}
	if !found || !matchesPromotedReceipt(expected, after.Receipt) {
		return before, errors.Join(routerstore.ErrLegacyTransactionUncertain, errors.New("dispatch: promoted receipt readback mismatch"))
	}
	return after, nil
}

func matchesPromotedReceipt(expected, promoted routerstore.LegacyReceiptInspection) bool {
	expected.ActiveAttemptID = ""
	return reflect.DeepEqual(expected, promoted)
}

func inspectLocalLegacyRecovery(inspect func() (routerstore.LegacyReceiptInspection, bool, error), load func(string) (string, []routerstore.Item, error), active bool) (LocalLegacyRecovery, bool, error) {
	before, found, err := inspect()
	if err != nil || !found {
		return LocalLegacyRecovery{}, found, err
	}
	authority, items, err := load(before.AttemptID)
	if err != nil {
		return LocalLegacyRecovery{}, true, fmt.Errorf("dispatch: load retained legacy snapshot: %w", err)
	}
	failures, err := matchCompletedLegacySnapshot(before, authority, items, active)
	if err != nil {
		return LocalLegacyRecovery{}, true, err
	}
	after, found, err := inspect()
	if err != nil {
		return LocalLegacyRecovery{}, true, err
	}
	if !found || !reflect.DeepEqual(before, after) {
		return LocalLegacyRecovery{}, true, errors.New("dispatch: legacy receipt changed during inspection")
	}
	return LocalLegacyRecovery{Receipt: before, Failures: failures}, true, nil
}

func matchCompletedLegacySnapshot(view routerstore.LegacyReceiptInspection, authority string, items []routerstore.Item, active bool) ([]LocalLegacyFailure, error) {
	if view.State != "completed" || view.AttemptID == "" || (active && view.ActiveAttemptID != view.AttemptID) || (!active && view.ActiveAttemptID != "") || authority != view.AuthorityID || view.Seen != len(items) {
		return nil, errors.New("dispatch: completed receipt and matching snapshot required")
	}
	if view.FailuresOmitted != 0 || view.ErrorCount != len(view.FailureIndices) {
		return nil, errors.New("dispatch: legacy failure list is incomplete")
	}
	data, err := json.Marshal(items)
	if err != nil {
		return nil, fmt.Errorf("dispatch: encode legacy snapshot: %w", err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != view.InputSHA256 {
		return nil, errors.New("dispatch: legacy snapshot digest mismatch")
	}
	failures := make([]LocalLegacyFailure, 0, len(view.FailureIndices))
	previous := -1
	for _, index := range view.FailureIndices {
		if index <= previous || index >= len(items) {
			return nil, errors.New("dispatch: invalid legacy failure index")
		}
		failures = append(failures, LocalLegacyFailure{Index: index, ID: items[index].ID})
		previous = index
	}
	return failures, nil
}
