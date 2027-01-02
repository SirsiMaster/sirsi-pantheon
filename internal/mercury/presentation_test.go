package mercury

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func fixtureFreshness(d Dashboard) freshnessAssessment {
	return assessFreshness(d, time.Unix(1792339200, 0))
}

func TestPublisherRunSurvivesPartialSnapshotWithoutConductor(t *testing.T) {
	var body map[string]any
	if err := json.Unmarshal(fixtureBodies["live"], &body); err != nil {
		t.Fatal(err)
	}
	body["schema_version"] = "1.2.0"
	body["run"] = map[string]any{
		"configured": false, "source": "publishers", "phase": "running",
		"kind": "mercury", "engine": "mercury", "transport": "rdma",
		"leg": 1, "legs": []any{map[string]any{"path": []string{"M5", "M5-Studio"}}},
		"elapsed": 0, "updated": body["generated_at"],
	}
	// An unrelated expired direction makes the aggregate partial; the producer
	// can also derive a run from old counters, so its freshness is not asserted.
	links := body["links"].([]any)
	links[0].(map[string]any)["directions"].([]any)[0].(map[string]any)["observed_at"] = 1792339180.0
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	read := fixtureClient(data).Read(context.Background())
	if read.State != "partial" || read.Snapshot == nil || read.Snapshot.Run.Source != "publishers" {
		t.Fatalf("publisher source or partial state lost: %+v", read)
	}
	want := "Reported run status (state freshness unverified): Publisher-reported activity · M5 → M5-Studio · sample freshness unverified"
	if read.Headline == nil || read.Headline.RunStatus != want || read.Total != nil {
		t.Fatalf("run/aggregate projection: %+v", read)
	}
	wire, err := json.Marshal(read)
	if err != nil || !strings.Contains(string(wire), `"source":"publishers"`) {
		t.Fatalf("source not retained in output: %v", err)
	}
}

func TestPublisherRunDoesNotInventConductorOrTimer(t *testing.T) {
	for _, configured := range []bool{false, true} {
		r := DashRun{Configured: configured, Source: "publishers", Phase: "running"}
		if got := runText(r); got != "Publisher-reported activity · sample freshness unverified" {
			t.Fatalf("configured=%v: %q", configured, got)
		}
		for _, phase := range []string{"idle", "done", "failed"} {
			r.Phase = phase
			if got := runText(r); got != "" {
				t.Fatalf("configured=%v phase=%s: %q", configured, phase, got)
			}
		}
	}
	for _, r := range []DashRun{{Phase: "running"}, {Source: "future", Phase: "running"}} {
		if got := runText(r); got != "" {
			t.Fatalf("unconfigured non-publisher run: %q", got)
		}
	}
}

func TestStaleReadWithholdsConductorRunStatus(t *testing.T) {
	client := fixtureClient(fixtureBodies["run-in-progress"])
	client.Now = func() time.Time { return time.Unix(1792339210, 0) }
	read := client.Read(context.Background())
	if read.State != "stale" || read.Headline == nil || read.Headline.RunStatus != "" {
		t.Fatalf("stale read exposed run status: %+v", read)
	}
	if read.Snapshot == nil || read.Snapshot.Run.Phase != "running" {
		t.Fatal("raw retained snapshot must remain available as historical data")
	}
}

func TestApprovedHeadlineProjection(t *testing.T) {
	d, err := Decode(fixtureBodies["live"])
	if err != nil {
		t.Fatal(err)
	}
	h := projectHeadline(d, fixtureFreshness(d))
	if h.Wire.Number != "28.2" || h.Compressed.Number != "42.4" || h.Gain.Number != "1.51" {
		t.Fatalf("%+v", h)
	}
	if h.Cables != 3 || h.Context != "M5 → M5-Studio" || !reflect.DeepEqual(h.NodeOrder, []string{"M5", "M5-Studio", "M1"}) {
		t.Fatalf("%+v", h)
	}
	if h.Wire.Note != "TOTAL · 3 × 9.38 GB/s" {
		t.Fatal(h.Wire.Note)
	}
	for _, name := range []string{"idle", "offline-peer"} {
		d, _ = Decode(fixtureBodies[name])
		h = projectHeadline(d, fixtureFreshness(d))
		if h.Wire.Number != "—" || h.Compressed.Number != "—" || h.Gain.Number != "—" {
			t.Fatalf("%s %+v", name, h)
		}
	}
	h = projectHeadline(d, assessFreshness(d, time.Unix(1792339210, 0)))
	if h.Wire.Number != "—" || h.Context != "Rates paused · the samples are not fresh" {
		t.Fatal(h)
	}
	d, _ = Decode(fixtureBodies["run-in-progress"])
	h = projectHeadline(d, fixtureFreshness(d))
	if h.RunStatus != "Reported run status (state freshness unverified): Leg 1 of 1 · M5 → M5-Studio · 3 cables · 0:22 / 1:00 · leg 1 of 1" {
		t.Fatal(h.RunStatus)
	}
	for _, updated := range []float64{0, 1, 1792339200, 1792339203} {
		d.Run.Updated = updated
		h = projectHeadline(d, fixtureFreshness(d))
		if !strings.HasPrefix(h.RunStatus, "Reported run status (state freshness unverified): ") {
			t.Fatalf("updated=%v status=%q", updated, h.RunStatus)
		}
	}
	h = projectHeadline(d, assessFreshness(d, time.Unix(1792339210, 0)))
	if h.RunStatus != "" {
		t.Fatalf("stale snapshot retained run status: %q", h.RunStatus)
	}
}
func TestApprovedRateUnits(t *testing.T) {
	for _, tc := range []struct {
		v    float64
		n, u string
	}{{42.4, "42.4", "GB/s"}, {9.384, "9.38", "GB/s"}, {0.05, "50", "MB/s"}, {0.0001, "0.1", "MB/s"}} {
		c := rateCell(tc.v)
		if c.Number != tc.n || c.Unit != tc.u {
			t.Fatal(c)
		}
	}
}

func TestHeadlineReportsTopologySeparatelyFromActiveCableCount(t *testing.T) {
	d, err := Decode(fixtureBodies["idle"])
	if err != nil {
		t.Fatal(err)
	}
	h := projectHeadline(d, fixtureFreshness(d))
	if len(d.Links) == 0 || h.Wire.Number != "—" || h.Cables != 0 || h.ReportedLinks != len(d.Links) {
		t.Fatalf("idle topology and rate count: links=%d headline=%+v", len(d.Links), h)
	}
	b, err := json.Marshal(h)
	if err != nil || !strings.Contains(string(b), `"reported_links":`) {
		t.Fatalf("reported link count missing from wire: %s %v", b, err)
	}
}

// The RDMA pool reports phase "running" with no live cable list; the counted
// active links must survive (live M5 11-28: 3 cables up, headline said 0).
func TestRunningRunWithoutLiveListKeepsCountedCables(t *testing.T) {
	d, err := Decode(fixtureBodies["live"])
	if err != nil {
		t.Fatal(err)
	}
	d.Run.Phase = "running"
	d.Run.Transport = "rdma"
	d.Run.Live = nil
	if h := projectHeadline(d, fixtureFreshness(d)); h.Cables != 3 {
		t.Fatalf("cables = %d, want 3", h.Cables)
	}
}

func TestQuietRunningJobStillHasAuthoritativeRunLamps(t *testing.T) {
	d, _ := Decode(fixtureBodies["idle"])
	d.Run.Phase = "running"
	d.Run.Transport = "rdma"
	d.Run.Engine = "mercury"
	d.Run.Decode = "gpu"
	d.Run.Live = []Cable{{N: 1}, {N: 2}}
	h := projectHeadline(d, fixtureFreshness(d))
	if h.Wire.Number != "—" || h.Cables != 2 || len(h.Lamps) != 5 || !h.Lamps[1].On || !h.Lamps[4].On {
		t.Fatalf("%+v", h)
	}
}
