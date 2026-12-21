package casebook

import (
	"context"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
)

// ReadHistoricalReceipt reads only existing default custody and requires the
// receipt and initialized store to match the selected case's retained binding.
// The returned projection withholds private text and never grants authority.
func ReadHistoricalReceipt(ctx context.Context, c Case) (maat.HistoricalReceiptProjection, error) {
	ref := c.FailureMemoryReceipt
	if ref == nil || ref.StoreBinding.State != "initialized" || ref.StoreBinding.StoreUUID == "" {
		return maat.HistoricalReceiptProjection{}, maat.ErrHistoricalProjectionUnavailable
	}
	read, err := maat.ReadHistoricalReceipt(ctx, ref.ReceiptSHA256, func() (maat.HistoricalReceiptReader, error) {
		return maat.TryOpenDefaultStore()
	})
	if err != nil || read.StoreBinding != ref.StoreBinding || read.Receipt.ActionManifestSHA256 != ref.ActionSHA256 || read.Receipt.RegistrySnapshotSHA256 != ref.RegistrySHA256 || read.Receipt.RegistrySnapshotVersion != ref.RegistrySnapshotVersion || read.Receipt.Action != ref.Action || read.Receipt.Action.Component != c.Resource || read.Receipt.Action.Profile != c.Affected || read.Receipt.Action.Operation != c.Assessed || string(read.Receipt.Decision) != c.Determination {
		return maat.HistoricalReceiptProjection{}, maat.ErrHistoricalProjectionUnavailable
	}
	return maat.ProjectHistoricalReceipt(read, ref.ReceiptSHA256)
}
