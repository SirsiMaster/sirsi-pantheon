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
	return inspectLocalLegacyRecovery(inspector.InspectActiveLegacyAttempt, func(id string) (string, []routerstore.Item, error) { return LoadAtomicLegacyBatch(home, id) })
}

func inspectLocalLegacyRecovery(inspect func() (routerstore.LegacyReceiptInspection, bool, error), load func(string) (string, []routerstore.Item, error)) (LocalLegacyRecovery, bool, error) {
	before, found, err := inspect()
	if err != nil || !found {
		return LocalLegacyRecovery{}, found, err
	}
	authority, items, err := load(before.AttemptID)
	if err != nil {
		return LocalLegacyRecovery{}, true, fmt.Errorf("dispatch: load retained legacy snapshot: %w", err)
	}
	failures, err := matchCompletedLegacySnapshot(before, authority, items)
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

func matchCompletedLegacySnapshot(view routerstore.LegacyReceiptInspection, authority string, items []routerstore.Item) ([]LocalLegacyFailure, error) {
	if view.State != "completed" || view.AttemptID == "" || view.ActiveAttemptID != view.AttemptID || authority != view.AuthorityID || view.Seen != len(items) {
		return nil, errors.New("dispatch: active completed receipt and matching snapshot required")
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
