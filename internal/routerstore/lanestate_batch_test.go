package routerstore

import (
	"context"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestClassifyLanesMatchesPerLaneClassify(t *testing.T) {
	s := newTestStore(t)
	for _, a := range []string{"lane-complete", "lane-idle", "lane-blocked", "lane-working"} {
		if err := s.MarkRequirementAudit(a, "audit://complete"); err != nil {
			t.Fatal(err)
		}
	}
	for _, task := range []Task{
		{Agent: "lane-idle", TaskID: "I", Subject: "work"},
		{Agent: "lane-blocked", TaskID: "B", Subject: "blocked", BlockedBy: "security-review"},
		{Agent: "lane-working", TaskID: "W", Subject: "work"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ClaimNextTask("lane-working", "worker", "thread", 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	reqs := []LaneClassifyReq{
		{"lane-complete", true}, {"lane-idle", true}, {"lane-idle", false},
		{"lane-blocked", true}, {"lane-working", true}, {"lane-never-seen", false},
	}
	got, err := s.ClassifyLanes(reqs, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(reqs) {
		t.Fatalf("batch returned %d results for %d lanes", len(got), len(reqs))
	}
	seen := map[string]bool{}
	for i, r := range reqs {
		want, err := s.ClassifyLane(r.Agent, r.WakeRoutable, 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got[i], want) {
			t.Fatalf("lane %d %s: batch=%+v single=%+v", i, r.Agent, got[i], want)
		}
		seen[got[i].Classification] = true
	}
	if len(seen) < 3 {
		t.Fatalf("fixture exercised only %v classifications", seen)
	}
	if _, err := s.ClassifyLanes([]LaneClassifyReq{{"lane-idle", true}, {" ", true}}, 0); err == nil {
		t.Fatal("an invalid lane must fail the batch like ClassifyLane does")
	}
}

func TestClassifyLanesContextDetectsOlderService(t *testing.T) {
	rs := fabricRemoteClient(fabricRoundTrip(func(r *http.Request) (*http.Response, error) {
		body := `{"error":{"message":"no such store method: ClassifyLanes"}}`
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	}))
	rs.session = Session{ID: "fixture-session", Secret: strings.Repeat("b", 64)}
	_, err := rs.ClassifyLanesContext(context.Background(), []LaneClassifyReq{{"a", true}}, time.Minute)
	if !IsUnsupportedMethod(err) {
		t.Fatalf("404 from an older service not recognized: %v", err)
	}
	if IsUnsupportedMethod(nil) || IsUnsupportedMethod(context.Canceled) {
		t.Fatal("unrelated errors must not read as unsupported")
	}
}
