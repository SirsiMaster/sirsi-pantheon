package maat

import (
	"context"
	"errors"
	"time"
)

// HistoricalReceiptProjection is a deliberately limited, linkable view of a
// retained receipt. It withholds free-text scope, findings and recovery
// instructions. A receipt digest identifies the original bytes, not this view.
type HistoricalReceiptProjection struct {
	Schema                 string            `json:"schema"`
	ReceiptSHA256          string            `json:"receipt_sha256"`
	ActionManifestSHA256   string            `json:"action_manifest_sha256"`
	RegistrySnapshotSHA256 string            `json:"registry_snapshot_sha256"`
	HistoricalDecision     PreflightDecision `json:"historical_decision"`
	EvaluatedAtUTC         time.Time         `json:"evaluated_at_utc"`
	ReadAtUTC              time.Time         `json:"read_at_utc"`
	RegistryRelation       string            `json:"registry_relation"`
	Freshness              string            `json:"freshness"`
	ActionAuthorized       bool              `json:"action_authorized"`
	DetailsWithheld        bool              `json:"details_withheld"`
}

const HistoricalReceiptProjectionSchema = "sirsi.maat.historical-receipt-projection.v1"

var ErrHistoricalProjectionUnavailable = errors.New("historical receipt unavailable or unverifiable")

// HistoricalReceiptReader opens existing custody only. The caller owns the
// timeout; individual filesystem operations can still block.
type HistoricalReceiptReader interface {
	TryReadPreflightReceiptContext(context.Context, string) (PreflightReceiptRead, error)
	Close() error
}

// ReadHistoricalReceipt closes custody even when a read fails. Errors from
// storage are not returned to surface adapters because they can contain paths.
func ReadHistoricalReceipt(ctx context.Context, digest string, open func() (HistoricalReceiptReader, error)) (PreflightReceiptRead, error) {
	if !ValidReceiptDigest(digest) || open == nil || ctx.Err() != nil {
		return PreflightReceiptRead{}, ErrHistoricalProjectionUnavailable
	}
	store, err := open()
	if err != nil || store == nil {
		return PreflightReceiptRead{}, ErrHistoricalProjectionUnavailable
	}
	read, readErr := store.TryReadPreflightReceiptContext(ctx, digest)
	closeErr := store.Close()
	if readErr != nil || closeErr != nil || ctx.Err() != nil {
		return PreflightReceiptRead{}, ErrHistoricalProjectionUnavailable
	}
	if _, err := ProjectHistoricalReceipt(read, digest); err != nil {
		return PreflightReceiptRead{}, ErrHistoricalProjectionUnavailable
	}
	return read, nil
}

// ValidReceiptDigest accepts only the canonical lowercase representation.
func ValidReceiptDigest(digest string) bool {
	return validDigest(digest)
}

// ProjectHistoricalReceipt verifies the read's identity and historical-only
// contract before producing the common privacy-limited view. It does not open
// a store, recover bytes, or authorize an action.
func ProjectHistoricalReceipt(read PreflightReceiptRead, digest string) (HistoricalReceiptProjection, error) {
	invalid := ErrHistoricalProjectionUnavailable
	if !ValidReceiptDigest(digest) {
		return HistoricalReceiptProjection{}, invalid
	}
	actual, err := read.Receipt.Digest()
	if err != nil || actual != digest || read.ReceiptSHA256 != digest || read.Schema != PreflightReceiptReadSchema || read.Freshness != "historical" || read.ActionAuthorized || read.ReadAtUTC.IsZero() {
		return HistoricalReceiptProjection{}, invalid
	}
	switch read.RegistryRelation {
	case "same", "changed", "unverifiable":
	default:
		return HistoricalReceiptProjection{}, invalid
	}
	return HistoricalReceiptProjection{
		Schema: HistoricalReceiptProjectionSchema, ReceiptSHA256: digest,
		ActionManifestSHA256: read.Receipt.ActionManifestSHA256, RegistrySnapshotSHA256: read.Receipt.RegistrySnapshotSHA256,
		HistoricalDecision: read.Receipt.Decision, EvaluatedAtUTC: read.Receipt.EvaluatedAtUTC, ReadAtUTC: read.ReadAtUTC,
		RegistryRelation: read.RegistryRelation, Freshness: "historical", ActionAuthorized: false, DetailsWithheld: true,
	}, nil
}
