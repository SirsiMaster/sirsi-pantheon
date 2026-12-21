package dashboard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/casebook"
)

const maatHistoricalReceiptPath = "/api/maat/historical-receipt"

// The endpoint resolves an exact case from the selected journal snapshot
// before reading its bound default-store receipt. A digest alone is not a
// case authorization. Partial, ambiguous or damaged history fails closed.
func (s *Server) apiMaatHistoricalReceipt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		maatReadError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	// The custom header requires a same-origin fetch: browsers must preflight
	// cross-origin requests with it, and this endpoint never allows OPTIONS.
	// Explicit cross-site fetch metadata or a mismatched Origin is also refused.
	if !s.localReceiptAuthority(r.Host) || len(r.Header.Values("X-Sirsi-Receipt-Read")) != 1 || r.Header.Get("X-Sirsi-Receipt-Read") != "1" || (r.Header.Get("Sec-Fetch-Site") != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin") || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+r.Host) {
		maatReadError(w, http.StatusForbidden, "receipt_request_forbidden")
		return
	}
	args, err := maatHTTPArgs(r)
	if err != nil || knownMaatArgs(args, "evidence snapshot") != nil || len(args) != 2 {
		maatReadError(w, http.StatusBadRequest, "invalid_query")
		return
	}
	evidence, ok := args["evidence"].(string)
	snapshot, snapshotOK := args["snapshot"].(string)
	if !ok || !snapshotOK || len(snapshot) == 0 || len(snapshot) > 256 || !validReceiptEvidence(evidence) {
		maatReadError(w, http.StatusBadRequest, "invalid_query")
		return
	}
	if s.cfg.MaatHistoryFn == nil || s.cfg.MaatReceiptFn == nil {
		maatReadError(w, http.StatusServiceUnavailable, "receipt_unavailable")
		return
	}
	if r.Context().Err() != nil {
		maatReadError(w, http.StatusServiceUnavailable, "receipt_unavailable")
		return
	}
	select {
	case s.receiptReadGate <- struct{}{}:
		defer func() { <-s.receiptReadGate }()
	default:
		maatReadError(w, http.StatusTooManyRequests, "receipt_busy")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	query := casebook.HistoryQuery{Query: casebook.Query{Limit: 2}, Scope: maat.HistoryScopeAll, Evidence: evidence}
	var page casebook.HistorySearchResult
	for n := 0; n < 128; n++ {
		page, err = s.cfg.MaatHistoryFn(ctx, query)
		if errors.Is(err, maat.ErrHistorySnapshotChanged) {
			maatReadError(w, http.StatusConflict, "snapshot_changed")
			return
		}
		if err != nil || ctx.Err() != nil {
			maatReadError(w, http.StatusServiceUnavailable, "receipt_unavailable")
			return
		}
		if page.Window.Snapshot != snapshot {
			maatReadError(w, http.StatusConflict, "snapshot_changed")
			return
		}
		if page.Window.Coverage != maat.HistoryCoveragePartial {
			break
		}
		if page.Window.NextCursor == "" || page.Window.NextCursor == query.Cursor {
			maatReadError(w, http.StatusServiceUnavailable, "receipt_unavailable")
			return
		}
		query.Cursor = page.Window.NextCursor
	}
	if page.Window.Coverage != maat.HistoryCoverageComplete || page.Integrity.InvalidCount != 0 || page.Integrity.CountIsLowerBound || !page.Window.EvidenceMatchesComplete || page.Window.EvidenceMatches == nil || *page.Window.EvidenceMatches != 1 || len(page.View.Cases) != 1 {
		maatReadError(w, http.StatusServiceUnavailable, "receipt_unavailable")
		return
	}
	c := page.View.Cases[0]
	ref := c.FailureMemoryReceipt
	if c.Evidence != evidence || c.Kind != "failure memory preflight" || ref == nil || ref.StoreBinding.State != "initialized" || ref.StoreBinding.StoreUUID == "" || receiptEvidence(ref) != evidence {
		maatReadError(w, http.StatusServiceUnavailable, "receipt_unavailable")
		return
	}
	projection, err := s.cfg.MaatReceiptFn(ctx, c)
	if err != nil || ctx.Err() != nil || projection.Schema != maat.HistoricalReceiptProjectionSchema || projection.ReceiptSHA256 != ref.ReceiptSHA256 || projection.ActionManifestSHA256 != ref.ActionSHA256 || projection.RegistrySnapshotSHA256 != ref.RegistrySHA256 || string(projection.HistoricalDecision) != c.Determination || projection.Freshness != "historical" || projection.ActionAuthorized || !projection.DetailsWithheld || projection.ReadAtUTC.IsZero() || projection.EvaluatedAtUTC.IsZero() || (projection.RegistryRelation != "same" && projection.RegistryRelation != "changed" && projection.RegistryRelation != "unverifiable") {
		maatReadError(w, http.StatusServiceUnavailable, "receipt_unavailable")
		return
	}
	writeJSON(w, projection)
}

func (s *Server) localReceiptAuthority(authority string) bool {
	host, portString, err := net.SplitHostPort(authority)
	if err != nil {
		// Browsers omit the default HTTP port from Host, even when the
		// workstation dashboard is explicitly configured to listen on 80.
		switch {
		case strings.HasPrefix(authority, "[") && strings.HasSuffix(authority, "]"):
			host = strings.TrimSuffix(strings.TrimPrefix(authority, "["), "]")
		case !strings.ContainsAny(authority, ":[]"):
			host = authority
		default:
			return false
		}
		portString = "80"
	}
	ip := net.ParseIP(host)
	if strings.ToLower(host) != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return false
	}
	port, err := strconv.Atoi(portString)
	if err != nil || port < 1 || port > 65535 {
		return false
	}
	if port == s.cfg.Port {
		return true
	}
	for _, p := range s.cfg.AltPorts {
		if port == p {
			return true
		}
	}
	return false
}

func validReceiptEvidence(evidence string) bool {
	parts := strings.Split(evidence, ";")
	if len(parts) != 3 || !strings.HasPrefix(parts[0], "maat-failure-memory:receipt-sha256=") || !strings.HasPrefix(parts[1], "action-sha256=") || !strings.HasPrefix(parts[2], "registry-sha256=") {
		return false
	}
	return maat.ValidReceiptDigest(strings.TrimPrefix(parts[0], "maat-failure-memory:receipt-sha256=")) && maat.ValidReceiptDigest(strings.TrimPrefix(parts[1], "action-sha256=")) && maat.ValidReceiptDigest(strings.TrimPrefix(parts[2], "registry-sha256="))
}

func receiptEvidence(ref *maat.PreflightReceiptReference) string {
	return "maat-failure-memory:receipt-sha256=" + ref.ReceiptSHA256 + ";action-sha256=" + ref.ActionSHA256 + ";registry-sha256=" + ref.RegistrySHA256
}
