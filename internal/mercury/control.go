package mercury

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// StartRequest is one explicit, one-way Mercury cable run. The monitor is the
// authority on current topology and admission; this type never implies a run.
type StartRequest struct {
	From, To  string
	Cables    []string
	Seconds   int
	Transport string
}

type StartResult struct {
	State   string `json:"state"` // accepted, refused, invalid, or unknown
	Message string `json:"message"`
	JobID   string `json:"job_id,omitempty"`
}

var runToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,39}$`)
var runID = regexp.MustCompile(`^[0-9a-z]{1,16}$`)

// Start sends exactly one request. A lost or malformed response has an
// unknown outcome: callers must not automatically retry it.
func (c *Client) Start(ctx context.Context, spec StartRequest) StartResult {
	invalid := StartResult{State: "invalid", Message: "Choose two Macs, at least one cable, and a valid duration."}
	if !runToken.MatchString(spec.From) || !runToken.MatchString(spec.To) || strings.EqualFold(spec.From, spec.To) || spec.Seconds < 10 || spec.Seconds > 3600 || (spec.Transport != "tcp" && spec.Transport != "rdma") || len(spec.Cables) == 0 || len(spec.Cables) > 8 {
		return invalid
	}
	seen := map[string]bool{}
	for _, cable := range spec.Cables {
		if !runToken.MatchString(cable) || seen[cable] {
			return invalid
		}
		seen[cable] = true
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "/api/v1/dashboard" || (net.ParseIP(u.Hostname()) != nil && !privateIP(net.ParseIP(u.Hostname()))) {
		return StartResult{State: "invalid", Message: "Mercury monitor configuration is invalid."}
	}
	u.Path = "/api/run"
	body, err := json.Marshal(map[string]any{"kind": "mercury", "trip": "oneway", "legs": []any{map[string]any{"path": []string{spec.From, spec.To}, "hops": []any{map[string]any{"cables": spec.Cables}}}}, "seconds": spec.Seconds, "transport": spec.Transport, "engine": "mercury", "decode": "cpu"})
	if err != nil {
		return invalid
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return invalid
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Mercury-Run", "1")
	req.Header.Set("Origin", u.Scheme+"://"+u.Host)
	unknown := StartResult{State: "unknown", Message: "The request outcome is unknown. Check Mercury before trying again."}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return unknown
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		return StartResult{State: "refused", Message: "Mercury refused the run. Refresh the route and check its availability."}
	}
	if resp.StatusCode != http.StatusAccepted {
		return unknown
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxBytes+1))
	if err != nil || len(b) > MaxBytes {
		return unknown
	}
	var accepted struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(b, &accepted) != nil || !runID.MatchString(accepted.ID) {
		return unknown
	}
	return StartResult{State: "accepted", Message: "Mercury accepted the run; it may wait in the queue.", JobID: accepted.ID}
}

// NewConfiguredControl keeps the reader's private-address and no-redirect
// transport while allowing the monitor's bounded peer handoff time.
func NewConfiguredControl() *Client {
	c := NewConfigured()
	if client, ok := c.HTTP.(*http.Client); ok {
		copy := *client
		copy.Timeout = 12 * time.Second
		c.HTTP = &copy
	}
	return c
}
