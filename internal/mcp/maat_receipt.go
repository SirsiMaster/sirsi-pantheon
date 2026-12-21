package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
)

const maatReceiptProjectionSchema = "sirsi.maat.mcp-historical-receipt.v1"

// Bound cooperative scan work in the ordinary stdio server, whose connection
// context may otherwise be Background. A filesystem syscall can still block;
// this is not a hard wall-clock guarantee.
const maatReceiptReadBudget = 10 * time.Second

type maatReceiptReader interface {
	TryReadPreflightReceiptContext(context.Context, string) (maat.PreflightReceiptRead, error)
	Close() error
}

// This is a derived projection, not the complete retained receipt. Free-text
// scope, check outcomes, recovery instructions and store identity are withheld
// because the MCP recipient's authority to receive them is not established.
type maatHistoricalReceiptProjection struct {
	Schema                 string                 `json:"schema"`
	ReceiptSHA256          string                 `json:"receipt_sha256"`
	ActionManifestSHA256   string                 `json:"action_manifest_sha256"`
	RegistrySnapshotSHA256 string                 `json:"registry_snapshot_sha256"`
	HistoricalDecision     maat.PreflightDecision `json:"historical_decision"`
	EvaluatedAtUTC         time.Time              `json:"evaluated_at_utc"`
	ReadAtUTC              time.Time              `json:"read_at_utc"`
	RegistryRelation       string                 `json:"registry_relation"`
	Freshness              string                 `json:"freshness"`
	ActionAuthorized       bool                   `json:"action_authorized"`
	DetailsWithheld        bool                   `json:"details_withheld"`
}

func registerMaatHistoricalReceiptTool(s *Server) {
	additionalProperties := false
	s.RegisterContextTool(Tool{
		Name:        "maat_historical_receipt",
		Description: "Read a privacy-limited projection of one retained local Ma'at preflight by exact SHA-256. Free-text scope, findings and recovery details are withheld; the digest identifies the original receipt, not this projection. Historical results never authorize an action. The tool does not initialize or recover a store, refuses busy locks, and uses a cooperative 10-second scan budget; blocked filesystem calls can exceed it.",
		InputSchema: InputSchema{
			Type:                 "object",
			Properties:           map[string]SchemaField{"receipt_sha256": {Type: "string", Description: "Exact lowercase SHA-256 of the retained historical receipt."}},
			Required:             []string{"receipt_sha256"},
			AdditionalProperties: &additionalProperties,
		},
	}, handleMaatHistoricalReceipt)
}

func handleMaatHistoricalReceipt(ctx context.Context, args map[string]interface{}) (*ToolResult, error) {
	return handleMaatHistoricalReceiptWithOpen(ctx, args, func() (maatReceiptReader, error) {
		return maat.TryOpenDefaultStore()
	})
}

func handleMaatHistoricalReceiptWithOpen(ctx context.Context, args map[string]interface{}, open func() (maatReceiptReader, error)) (*ToolResult, error) {
	ctx, cancel := context.WithTimeout(ctx, maatReceiptReadBudget)
	defer cancel()
	return readMaatHistoricalReceiptContext(ctx, args, open)
}

func readMaatHistoricalReceipt(args map[string]interface{}, open func() (maatReceiptReader, error)) (*ToolResult, error) {
	return readMaatHistoricalReceiptContext(context.Background(), args, open)
}

func readMaatHistoricalReceiptContext(ctx context.Context, args map[string]interface{}, open func() (maatReceiptReader, error)) (*ToolResult, error) {
	digest, ok := args["receipt_sha256"].(string)
	if len(args) != 1 || !ok || !validMaatReceiptDigest(digest) {
		return textResult("Error: receipt_sha256 must be an exact lowercase SHA-256; no other arguments are accepted", true), nil
	}
	if open == nil {
		return nil, errors.New("Ma'at receipt reader unavailable")
	}
	if ctx.Err() != nil {
		return maatReceiptUnavailable(ctx), nil
	}
	store, err := open()
	if err != nil {
		return maatReceiptUnavailable(ctx), nil
	}
	read, readErr := store.TryReadPreflightReceiptContext(ctx, digest)
	closeErr := store.Close()
	if readErr != nil || closeErr != nil {
		return maatReceiptUnavailable(ctx), nil
	}
	if ctx.Err() != nil {
		return maatReceiptUnavailable(ctx), nil
	}
	actual, err := read.Receipt.Digest()
	if err != nil || actual != digest || read.ReceiptSHA256 != digest || read.Schema != maat.PreflightReceiptReadSchema || read.Freshness != "historical" || read.ActionAuthorized || read.ReadAtUTC.IsZero() {
		return textResult("Ma'at historical receipt unavailable or unverifiable", true), nil
	}
	switch read.RegistryRelation {
	case "same", "changed", "unverifiable":
	default:
		return textResult("Ma'at historical receipt unavailable or unverifiable", true), nil
	}
	projection := maatHistoricalReceiptProjection{
		Schema: maatReceiptProjectionSchema, ReceiptSHA256: digest,
		ActionManifestSHA256: read.Receipt.ActionManifestSHA256, RegistrySnapshotSHA256: read.Receipt.RegistrySnapshotSHA256,
		HistoricalDecision: read.Receipt.Decision, EvaluatedAtUTC: read.Receipt.EvaluatedAtUTC, ReadAtUTC: read.ReadAtUTC,
		RegistryRelation: read.RegistryRelation, Freshness: "historical", ActionAuthorized: false, DetailsWithheld: true,
	}
	raw, err := json.Marshal(projection)
	if err != nil {
		return nil, errors.New("encode Ma'at historical receipt projection")
	}
	if ctx.Err() != nil {
		return maatReceiptUnavailable(ctx), nil
	}
	return &ToolResult{Content: []ContentBlock{{Type: "text", MimeType: "application/json", Text: string(raw)}}}, nil
}

func maatReceiptUnavailable(ctx context.Context) *ToolResult {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return textResult("Ma'at historical receipt scan timed out; no receipt was returned", true)
	}
	return textResult("Ma'at historical receipt unavailable or unverifiable", true)
}

func validMaatReceiptDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	for _, c := range digest {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
