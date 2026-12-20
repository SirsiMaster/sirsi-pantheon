package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
)

// A timed-out wait holds nothing, so no "id" may appear for a script to take:
// the blocking lane's reservation id is only under holder_reservation_id.
func TestWaitTimeoutJSONHasNoReleasableID(t *testing.T) {
	res := schedule.ReserveResult{ReasonCode: schedule.ReasonWaitTimeout,
		Conflict: &schedule.Reservation{ID: "res-foreign", Holder: "claude-inference", Resource: "m5", EstEnd: "2026-12-20T00:00:00Z"}}
	raw, err := json.Marshal(waitTimeoutJSON(res, errors.New("maat: wait timed out")))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"id"`) {
		t.Fatalf("timeout JSON must carry no \"id\" key: %s", raw)
	}
	var out struct {
		ReasonCode string `json:"reason_code"`
		Error      string `json:"error"`
		Conflict   struct {
			Holder, Resource string
			HolderID         string `json:"holder_reservation_id"`
			EstEnd           string `json:"est_end"`
		} `json:"conflict"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.ReasonCode != schedule.ReasonWaitTimeout || out.Error == "" || out.Conflict.HolderID != "res-foreign" || out.Conflict.Holder != "claude-inference" || out.Conflict.EstEnd == "" {
		t.Fatalf("other fields must be unchanged: %s", raw)
	}
}
