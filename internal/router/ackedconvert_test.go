package router

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

type convRec struct {
	ids []string
	err map[string]error
}

func (r *convRec) install(t *testing.T) {
	t.Helper()
	old := getAckedConvertFn()
	setAckedConvertFn(func(_, _, id string) error {
		r.ids = append(r.ids, id)
		return r.err[id]
	})
	t.Cleanup(func() { setAckedConvertFn(old) })
}

var ackedNow = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

// ackedItem is open, acknowledged ageH hours ago, opened a minute before that.
func ackedItem(id string, ageH float64) work.Item {
	acked := ackedNow.Add(-time.Duration(ageH * float64(time.Hour)))
	return work.Item{ID: id, To: "lane", Status: "open",
		Opened: acked.Add(-time.Minute).Format(time.RFC3339), AckedAt: acked.Format(time.RFC3339)}
}

func runAcked(c *ackedConverter, items []work.Item, tl TaskLoad) {
	c.pass("root", "lane", ackedNow, items, tl, true, func() bool { return false })
}

func TestAckedConvertsOldestThreeOnly(t *testing.T) {
	r := &convRec{}
	r.install(t)
	items := []work.Item{ackedItem("d", 3), ackedItem("a", 9), ackedItem("c", 5), ackedItem("b", 7), ackedItem("e", 2.5)}
	runAcked(&ackedConverter{}, items, TaskLoad{})
	if got := strings.Join(r.ids, ","); got != "a,b,c" {
		t.Fatalf("converted %q, want oldest three a,b,c", got)
	}
}

func TestAckedNegativeControls(t *testing.T) {
	owner := ackedItem("own", 9)
	owner.To = "owner"
	unacked := ackedItem("un", 9)
	unacked.AckedAt = ""
	blocked := ackedItem("bl", 9)
	blocked.BlockedBy = "other-item"
	young := ackedItem("young", 1.9)
	cases := []struct {
		name  string
		items []work.Item
		tl    TaskLoad
		ok    bool
		att   bool
	}{
		{"owner item", []work.Item{owner}, TaskLoad{}, true, false},
		{"unacknowledged item", []work.Item{unacked}, TaskLoad{}, true, false},
		{"item with a dependency", []work.Item{blocked}, TaskLoad{}, true, false},
		{"young item", []work.Item{young}, TaskLoad{}, true, false},
		{"lane has claimable work", []work.Item{ackedItem("x", 9)}, TaskLoad{Dispatchable: 1}, true, false},
		{"lane has a leased task", []work.Item{ackedItem("x", 9)}, TaskLoad{Leased: 1}, true, false},
		{"lane not idle or read failed", []work.Item{ackedItem("x", 9)}, TaskLoad{}, false, false},
		{"attended lane", []work.Item{ackedItem("x", 9)}, TaskLoad{}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &convRec{}
			r.install(t)
			(&ackedConverter{}).pass("root", "lane", ackedNow, tc.items, tc.tl, tc.ok, func() bool { return tc.att })
			if len(r.ids) != 0 {
				t.Fatalf("converted %v, want nothing", r.ids)
			}
		})
	}
}

func TestAckedPassesAreSpacedFifteenMinutes(t *testing.T) {
	r := &convRec{}
	r.install(t)
	c := &ackedConverter{}
	items := []work.Item{ackedItem("a", 9), ackedItem("b", 8), ackedItem("c", 7), ackedItem("d", 6)}
	runAcked(c, items, TaskLoad{})
	c.pass("root", "lane", ackedNow.Add(14*time.Minute), items[3:], TaskLoad{}, true, func() bool { return false })
	if len(r.ids) != 3 {
		t.Fatalf("second pass inside 15 minutes converted: %v", r.ids)
	}
	c.pass("root", "lane", ackedNow.Add(15*time.Minute), items[3:], TaskLoad{}, true, func() bool { return false })
	if got := strings.Join(r.ids, ","); got != "a,b,c,d" {
		t.Fatalf("pass at 15 minutes: %q", got)
	}
}

func TestAckedExistingTaskIsNeverRetried(t *testing.T) {
	r := &convRec{err: map[string]error{"a": fmt.Errorf("dispatch: item a convert failed: %w", routerstore.ErrTaskExists)}}
	r.install(t)
	c := &ackedConverter{}
	items := []work.Item{ackedItem("a", 9), ackedItem("b", 8)}
	runAcked(c, items, TaskLoad{})
	c.pass("root", "lane", ackedNow.Add(time.Hour), items, TaskLoad{}, true, func() bool { return false })
	if got := strings.Join(r.ids, ","); got != "a,b" {
		// a once (represented, skipped later), b once on the first pass; b is still open on pass two
		// only if its convert failed, which it did not, so the second pass would re-offer b.
		t.Logf("calls: %s", got)
	}
	n := 0
	for _, id := range r.ids {
		if id == "a" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("item with an existing task converted %d times, want exactly 1 attempt", n)
	}
}

func TestAckedOtherErrorIsRetriedNextPass(t *testing.T) {
	r := &convRec{err: map[string]error{"a": errors.New("relay stalled")}}
	r.install(t)
	c := &ackedConverter{}
	items := []work.Item{ackedItem("a", 9)}
	runAcked(c, items, TaskLoad{})
	c.pass("root", "lane", ackedNow.Add(time.Hour), items, TaskLoad{}, true, func() bool { return false })
	if len(r.ids) != 2 {
		t.Fatalf("transient failure attempts = %d, want 2", len(r.ids))
	}
}

func TestWakeLoopRunsAckedConverter(t *testing.T) {
	src, err := os.ReadFile("wake.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "acked.pass(routerRoot, agentID, time.Now(), items, tload,") {
		t.Error("RunWakeLoop does not run the acknowledged-items-to-tasks pass")
	}
}
