package routerstore

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
)

// failingReserve is a real store whose MaatReserve fails like a database does.
type failingReserve struct {
	Store
	err error
}

func (f failingReserve) MaatReserve(schedule.Reservation, bool) (schedule.ReserveResult, error) {
	return schedule.ReserveResult{}, f.err
}

// reserveHarness serves backend (or a wrapper of it) over HTTP, capturing the
// service log. Throwaway local store only; no SIRSI_* is read.
func reserveHarness(t *testing.T, wrap func(Store) Store) (*SQLiteStore, *RemoteStore, func() string) {
	t.Helper()
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	backend.notifyDir = t.TempDir()
	var st Store = backend
	if wrap != nil {
		st = wrap(backend)
	}
	var mu sync.Mutex
	var logs strings.Builder
	h, err := Handler(st, ServerOptions{Token: "t0k", MaxWait: 3 * time.Second, Log: func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs.WriteString(fmt.Sprintf(f, a...) + "\n")
	}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	rs := NewRemoteStore(srv.URL, "t0k")
	rs.sessionDir = ""
	return backend, rs, func() string { mu.Lock(); defer mu.Unlock(); return logs.String() }
}

func TestMaatReserveRefusalsAreClientErrorsOverHTTP(t *testing.T) {
	backend, rs, logs := reserveHarness(t, nil)
	good := maatRequest(backend, "", "m1", "holder-a")

	invalid := []struct {
		name string
		mut  func(*schedule.Reservation)
		text string
	}{
		{"resource", func(r *schedule.Reservation) { r.Resource = "BAD RES" }, `resource "BAD RES" invalid`},
		{"holder", func(r *schedule.Reservation) { r.Holder = " " }, "holder (agent id) required"},
		{"regime missing", func(r *schedule.Reservation) { r.Regime = "" }, "regime required"},
		{"regime bad", func(r *schedule.Reservation) { r.Regime = "nope" }, `regime "nope" invalid`},
		{"start", func(r *schedule.Reservation) { r.Start = "yesterday" }, `start "yesterday" is not RFC3339`},
		{"est_end", func(r *schedule.Reservation) { r.EstEnd = "soon" }, `est_end "soon" is not RFC3339`},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			r := good
			tc.mut(&r)
			_, err := rs.MaatReserve(r, false)
			if err == nil || !strings.Contains(err.Error(), "HTTP 400") || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("want HTTP 400 carrying %q, got %v", tc.text, err)
			}
		})
	}

	t.Run("multi resource listed twice", func(t *testing.T) {
		a, b := good, good
		_, err := rs.MaatReserveMulti([]schedule.Reservation{a, b})
		if err == nil || !strings.Contains(err.Error(), "HTTP 400") || !strings.Contains(err.Error(), "listed twice") {
			t.Fatalf("want HTTP 400 listed twice, got %v", err)
		}
	})
	t.Run("multi invalid member", func(t *testing.T) {
		bad := good
		bad.Resource, bad.Holder = "m2", ""
		_, err := rs.MaatReserveMulti([]schedule.Reservation{good, bad})
		if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
			t.Fatalf("want HTTP 400, got %v", err)
		}
	})

	t.Run("duplicate id with a different request is a 409 refusal", func(t *testing.T) {
		first := maatRequest(backend, "dup-1", "m3", "holder-a")
		if res, err := rs.MaatReserve(first, false); err != nil || !res.Granted {
			t.Fatal(res, err)
		}
		other := first
		other.Work = "something else"
		_, err := rs.MaatReserve(other, false)
		if !errors.Is(err, schedule.ErrReservationRefused) || !strings.Contains(err.Error(), "duplicate reservation id dup-1") {
			t.Fatalf("want ErrReservationRefused with the historical text, got %v", err)
		}
		other = first
		other.Holder = "holder-b"
		if _, err := rs.MaatReserve(other, false); !errors.Is(err, schedule.ErrReservationRefused) {
			t.Fatalf("different holder, same id must be refused: %v", err)
		}
	})

	if l := logs(); strings.Contains(l, "(500)") {
		t.Fatalf("client mistakes must not reach the 500 branch: %s", l)
	}
}

func TestMaatReserveExactRetryReturnsStoredResult(t *testing.T) {
	backend, rs, _ := reserveHarness(t, nil)
	req := maatRequest(backend, "retry-1", "m4", "holder-a")
	first, err := rs.MaatReserve(req, false)
	if err != nil || !first.Granted {
		t.Fatal(first, err)
	}
	time.Sleep(1100 * time.Millisecond) // a refreshed lease would show as a later heartbeat
	again, err := rs.MaatReserve(req, false)
	if err != nil || !again.Granted || again.Reservation == nil {
		t.Fatalf("exact retry must return the stored grant: %+v %v", again, err)
	}
	if !reflect.DeepEqual(again.Reservation, first.Reservation) {
		t.Fatalf("stored row changed:\n first %+v\n again %+v", first.Reservation, again.Reservation)
	}
	rows, _ := backend.MaatRead("status", "m4")
	if len(rows) != 1 || rows[0].HeartbeatAt != first.Reservation.HeartbeatAt {
		t.Fatalf("want one row with the original lease, got %+v", rows)
	}
}

func TestMaatReserveRealStoreFailureStays500AndIsLoggedWithoutSecrets(t *testing.T) {
	secret := fmt.Errorf("write tcp 10.1.2.3:5432: broken pipe; dsn postgres://admin:s3cret@db.internal:5432/ledger host=10.1.2.3 password=s3cret")
	_, rs, logs := reserveHarness(t, func(s Store) Store { return failingReserve{Store: s, err: secret} })
	_, err := rs.MaatReserve(schedule.Reservation{Resource: "m1", Holder: "a"}, false)
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("a store failure must stay 500: %v", err)
	}
	l := logs()
	if !strings.Contains(l, "MaatReserve") || !strings.Contains(l, "broken pipe") {
		t.Fatalf("500 must log method and error text: %q", l)
	}
	for _, leak := range []string{"s3cret", "admin", "db.internal", "10.1.2.3"} {
		if strings.Contains(l, leak) {
			t.Fatalf("log line leaks %q: %q", leak, l)
		}
	}
}
