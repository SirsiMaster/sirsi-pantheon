package router

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

type afterThreadReadStore struct {
	routerstore.Store
	once  sync.Once
	after func()
}

type afterEmptyThreadListStore struct {
	routerstore.Store
	once  sync.Once
	after func()
}

func (s *afterEmptyThreadListStore) ListNonTerminalThreads() ([]routerstore.ThreadRecord, error) {
	records, err := s.Store.ListNonTerminalThreads()
	if err == nil && len(records) == 0 {
		s.once.Do(s.after)
	}
	return records, err
}

func TestLegacyRegistryIORejectsModeChangeBeforeReadAndWrite(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "0")
	th := quarThread("legacy-bound", "quarantined", time.Hour)
	root := writeThreads(t, th)
	before, err := os.ReadFile(threadsPath(root))
	if err != nil {
		t.Fatal(err)
	}
	load, save := legacyThreadRegistryIO()
	if err := os.Setenv(routercfg.StoreWakeEnv, "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := load(root, th.ThreadID); err == nil {
		t.Fatal("legacy read accepted changed mode")
	}
	if err := save(root, &ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}}); err == nil {
		t.Fatal("legacy write accepted changed mode")
	}
	after, err := os.ReadFile(threadsPath(root))
	if err != nil || string(after) != string(before) {
		t.Fatalf("legacy file changed: %v", err)
	}
}

func TestCompatibleRegistrationDoesNotSwitchToLegacy(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "0")
	th := quarThread("compatible-mode", "active", time.Hour)
	th.EnsureCompatible = true
	root := writeThreads(t, th)
	before, err := os.ReadFile(threadsPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registerThreadInMode(root, th, true); err == nil {
		t.Fatal("compatible registration accepted changed mode")
	}
	after, err := os.ReadFile(threadsPath(root))
	if err != nil || string(after) != string(before) {
		t.Fatalf("legacy file changed: %v", err)
	}
}

func TestCompatibleRegistrationRejectsModeChangeDuringBoundRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "r.db"))
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	th := &Thread{ThreadID: "compatible-bound", AgentID: "ra", Host: host, MachineID: "machine", Surface: "codex", SessionID: "session", PID: 9000, StartTime: "start", Status: ThreadStatusActive, StartedAt: time.Now().UTC()}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}})
	if err != nil {
		t.Fatal(err)
	}
	store, err := openThreadStore()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.UpsertThreadCAS(recs[0]); err != nil {
		t.Fatal(err)
	}
	input := *th
	input.EnsureCompatible = true
	bound := &afterThreadReadStore{Store: store, after: func() { _ = os.Setenv(routercfg.StoreWakeEnv, "0") }}
	if _, err := registerThreadWithStore(t.TempDir(), &input, bound); err == nil {
		t.Fatal("compatible registration accepted mode change during read")
	}
	stored, err := store.GetThreadRecord(th.ThreadID)
	if err != nil || stored.Status != string(ThreadStatusActive) {
		t.Fatalf("stored status=%s err=%v", stored.Status, err)
	}
}

func TestRegistrationRejectsModeChangeBeforeLegacyImport(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "0")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "r.db"))
	th := quarThread("legacy-import", "active", time.Hour)
	root := writeThreads(t, th)
	if err := os.Setenv(routercfg.StoreWakeEnv, "1"); err != nil {
		t.Fatal(err)
	}
	store, err := openThreadStore()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bound := &afterEmptyThreadListStore{Store: store, after: func() { _ = os.Setenv(routercfg.StoreWakeEnv, "0") }}
	input := *th
	input.ThreadID = ""
	if _, err := registerThreadWithStore(root, &input, bound); err == nil {
		t.Fatal("registration accepted mode change")
	}
	records, err := store.ListThreads()
	if err != nil || len(records) != 0 {
		t.Fatalf("legacy rows imported after mode change: %d, %v", len(records), err)
	}
}

func (s *afterThreadReadStore) GetThreadRecord(id string) (routerstore.ThreadRecord, error) {
	record, err := s.Store.GetThreadRecord(id)
	if err == nil {
		s.once.Do(s.after)
	}
	return record, err
}

func (s *afterThreadReadStore) ListNonTerminalThreads() ([]routerstore.ThreadRecord, error) {
	records, err := s.Store.ListNonTerminalThreads()
	if err == nil && len(records) > 0 {
		s.once.Do(s.after)
	}
	return records, err
}

// A retry derives from fresh state each time. No attempt may advertise release
// before its save succeeds, and exhaustion must not advertise a release at all.
func TestLivenessReleaseMessageFollowsSave(t *testing.T) {
	for _, op := range []string{"heartbeat", "register"} {
		for _, exhausted := range []bool{false, true} {
			t.Run(op+"/exhausted="+map[bool]string{false: "false", true: "true"}[exhausted], func(t *testing.T) {
				t.Setenv(routercfg.StoreWakeEnv, "0")
				thread := &Thread{ThreadID: "own", AgentID: "ra", Host: "host", MachineID: "machine", Surface: "codex", SessionID: "session", PID: 9000, StartTime: "start", Status: ThreadStatusQuarantined, StartedAt: time.Now().UTC(), Quarantine: &ThreadQuarantine{PriorStatus: ThreadStatusActive}}
				state := &ThreadRegistry{Threads: map[string]*Thread{"own": thread}}
				path := filepath.Join(t.TempDir(), "stderr")
				w, err := os.Create(path)
				if err != nil {
					t.Fatal(err)
				}
				old := os.Stderr
				os.Stderr = w
				t.Cleanup(func() { os.Stderr = old; _ = w.Close() })
				calls := 0
				early := false
				load := func() *ThreadRegistry {
					b, _ := json.Marshal(state)
					var copy ThreadRegistry
					_ = json.Unmarshal(b, &copy)
					return &copy
				}
				save := func(_ string, reg *ThreadRegistry) error {
					calls++
					b, readErr := os.ReadFile(path)
					if readErr != nil {
						t.Fatal(readErr)
					}
					early = early || strings.Contains(string(b), "released from quarantine")
					if calls < 3 || exhausted {
						return ErrLostLifecycleFence
					}
					state = reg
					return nil
				}
				var result *Thread
				if op == "heartbeat" {
					result, err = heartbeatWithRegistry("", "own", HeartbeatUpdate{}, func(string, string) (*ThreadRegistry, error) { return load(), nil }, save)
				} else {
					input := *thread
					input.ThreadID = ""
					result, err = registerThreadRetry("", &input, func(string) (*ThreadRegistry, error) { return load(), nil }, save)
				}
				_ = w.Close()
				os.Stderr = old
				out, readErr := os.ReadFile(path)
				if readErr != nil || calls != 3 || early {
					t.Fatalf("read=%v saves=%d early=%v output=%q", readErr, calls, early, out)
				}
				if exhausted {
					if !errors.Is(err, ErrLostLifecycleFence) || strings.Contains(string(out), "released from quarantine") || state.Threads["own"].Status != ThreadStatusQuarantined {
						t.Fatalf("exhausted: result=%+v err=%v output=%q", result, err, out)
					}
				} else if err != nil || result == nil || strings.Count(string(out), "released from quarantine") != 1 || state.Threads["own"].Status != ThreadStatusActive {
					t.Fatalf("recovered: result=%+v err=%v output=%q", result, err, out)
				}
			})
		}
	}
}

func TestHeartbeatDoesNotReportForeignSkippedRelease(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "r.db"))
	th := quarThread("foreign-hb", "quarantined", time.Hour)
	th.Host = "some-other-host-zz"
	th.Quarantine = &ThreadQuarantine{PriorStatus: ThreadStatusActive}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}})
	if err != nil {
		t.Fatal(err)
	}
	store, err := openThreadStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertThreadCAS(recs[0]); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	path := filepath.Join(t.TempDir(), "stderr")
	w, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = old; _ = w.Close() })
	root := t.TempDir()
	_, heartbeatErr := Heartbeat(root, th.ThreadID, HeartbeatUpdate{})
	_ = w.Close()
	os.Stderr = old
	out, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if heartbeatErr == nil || strings.Contains(string(out), "released from quarantine") {
		t.Fatalf("foreign heartbeat: err=%v output=%q", heartbeatErr, out)
	}
	if got := statusOf(t, root, th.ThreadID).Status; got != ThreadStatusQuarantined {
		t.Fatalf("stored status = %s, want quarantined", got)
	}
}

func TestHeartbeatReportsOwnedStoredRelease(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "r.db"))
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	th := quarThread("owned-hb", "quarantined", time.Hour)
	th.Host = host
	th.Quarantine = &ThreadQuarantine{PriorStatus: ThreadStatusActive}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}})
	if err != nil {
		t.Fatal(err)
	}
	store, err := openThreadStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertThreadCAS(recs[0]); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	path := filepath.Join(t.TempDir(), "stderr")
	w, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = old; _ = w.Close() })
	root := t.TempDir()
	_, heartbeatErr := Heartbeat(root, th.ThreadID, HeartbeatUpdate{})
	_ = w.Close()
	os.Stderr = old
	out, err := os.ReadFile(path)
	if err != nil || heartbeatErr != nil || strings.Count(string(out), "released from quarantine") != 1 {
		t.Fatalf("owned heartbeat: read=%v err=%v output=%q", err, heartbeatErr, out)
	}
	if got := statusOf(t, root, th.ThreadID).Status; got != ThreadStatusActive {
		t.Fatalf("stored status = %s, want active", got)
	}
}

func TestForeignQuarantinedRegistrationDoesNotReportRelease(t *testing.T) {
	for _, mode := range []string{"compatible", "session", "pid", "pinned"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv(routercfg.StoreWakeEnv, "1")
			t.Setenv(routerstore.EnvCloudHost, "")
			thread := &Thread{ThreadID: "own", AgentID: "ra", Host: "some-other-host-zz", MachineID: "machine", Surface: "codex", SessionID: "session", PID: 9000, StartTime: "start", Status: ThreadStatusQuarantined, StartedAt: time.Now().UTC(), Quarantine: &ThreadQuarantine{PriorStatus: ThreadStatusActive}}
			input := *thread
			if mode == "session" || mode == "pid" {
				input.ThreadID = ""
			}
			if mode == "pid" {
				thread.SessionID, input.SessionID = "", ""
			}
			input.EnsureCompatible = mode == "compatible"
			state := &ThreadRegistry{Threads: map[string]*Thread{"own": thread}}
			loads := func(string) (*ThreadRegistry, error) {
				b, _ := json.Marshal(state)
				var copy ThreadRegistry
				_ = json.Unmarshal(b, &copy)
				return &copy, nil
			}
			writes := 0
			_, err := registerThreadRetry("", &input, loads, func(string, *ThreadRegistry) error { writes++; return nil })
			if err == nil || !strings.Contains(err.Error(), "some-other-host-zz") || writes != 0 {
				t.Fatalf("mode=%s err=%v saves=%d", mode, err, writes)
			}
		})
	}
}

func TestHeartbeatReleaseRequiresTargetWrite(t *testing.T) {
	for _, mode := range []string{"owner-changed", "store-mode-changed", "store-changed", "store-changed-same-row", "row-deleted"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv(routercfg.StoreWakeEnv, "1")
			t.Setenv("SIRSI_ROUTER_URL", "")
			t.Setenv(routerstore.EnvCloudHost, "")
			dbPath := filepath.Join(t.TempDir(), "r.db")
			t.Setenv("SIRSI_ROUTER_DB", dbPath)
			host, err := routerstore.ThreadOwnerHost()
			if err != nil {
				t.Fatal(err)
			}
			th := quarThread("changed-hb", "quarantined", time.Hour)
			th.Host = host
			th.Quarantine = &ThreadQuarantine{PriorStatus: ThreadStatusActive}
			recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}})
			if err != nil {
				t.Fatal(err)
			}
			store, err := openThreadStore()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.UpsertThreadCAS(recs[0]); err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			otherDB := filepath.Join(t.TempDir(), "other.db")
			if mode == "store-changed-same-row" {
				if err := os.Setenv("SIRSI_ROUTER_DB", otherDB); err != nil {
					t.Fatal(err)
				}
				other, err := openThreadStore()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := other.UpsertThreadCAS(recs[0]); err != nil {
					t.Fatal(err)
				}
				_ = other.Close()
				if err := os.Setenv("SIRSI_ROUTER_DB", dbPath); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(t.TempDir(), "stderr")
			w, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			old := os.Stderr
			os.Stderr = w
			t.Cleanup(func() { os.Stderr = old; _ = w.Close() })
			root := t.TempDir()
			bound := &afterThreadReadStore{Store: store, after: func() {
				if mode == "owner-changed" {
					_ = os.Setenv(routerstore.EnvCloudHost, "cloud-fixture")
				} else if mode == "store-mode-changed" {
					_ = os.Setenv(routercfg.StoreWakeEnv, "0")
				} else if mode == "store-changed" || mode == "store-changed-same-row" {
					_ = os.Setenv("SIRSI_ROUTER_DB", otherDB)
				} else {
					db, err := sql.Open("sqlite", dbPath)
					if err != nil {
						t.Fatal(err)
					}
					_, err = db.Exec("DELETE FROM threads WHERE thread_id = ?", th.ThreadID)
					_ = db.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
			}}
			_, heartbeatErr := heartbeatWithStore(root, th.ThreadID, HeartbeatUpdate{}, bound)
			_ = os.Setenv(routerstore.EnvCloudHost, "")
			_ = os.Setenv(routercfg.StoreWakeEnv, "1")
			_ = os.Setenv("SIRSI_ROUTER_DB", dbPath)
			_ = w.Close()
			os.Stderr = old
			out, err := os.ReadFile(path)
			storeSwitched := mode == "store-changed" || mode == "store-changed-same-row"
			if err != nil || (heartbeatErr == nil) != storeSwitched || (strings.Count(string(out), "released from quarantine") == 1) != storeSwitched {
				t.Fatalf("mode=%s read=%v err=%v output=%q", mode, err, heartbeatErr, out)
			}
			if mode == "row-deleted" {
				reg, err := loadThreadRegistryOne(root, th.ThreadID)
				if err != nil || reg.Threads[th.ThreadID] != nil {
					t.Fatalf("deleted row reappeared: reg=%+v err=%v", reg, err)
				}
				return
			}
			wantStatus := ThreadStatusQuarantined
			if storeSwitched {
				wantStatus = ThreadStatusActive
			}
			if got := statusOf(t, root, th.ThreadID).Status; got != wantStatus {
				t.Fatalf("stored status = %s, want %s", got, wantStatus)
			}
			if mode == "store-changed" {
				if _, err := os.Stat(otherDB); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("replacement store unexpectedly opened: %v", err)
				}
			}
			if mode == "store-changed-same-row" {
				if err := os.Setenv("SIRSI_ROUTER_DB", otherDB); err != nil {
					t.Fatal(err)
				}
				if got := statusOf(t, root, th.ThreadID).Status; got != ThreadStatusQuarantined {
					t.Fatalf("replacement-store status = %s, want quarantined", got)
				}
			}
		})
	}
}

func TestRequiredReleaseWriteRejectsUnchangedStoreRow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "r.db"))
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	th := quarThread("unchanged", "quarantined", time.Hour)
	th.Host = host
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}})
	if err != nil {
		t.Fatal(err)
	}
	store, err := openThreadStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertThreadCAS(recs[0]); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	root := t.TempDir()
	reg, err := loadThreadRegistryOne(root, th.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	reg.requiredWrite = th.ThreadID
	if err := SaveThreadRegistry(root, reg); err == nil || !strings.Contains(err.Error(), "skipped or unchanged") {
		t.Fatalf("unchanged required write error = %v", err)
	}
	if got := statusOf(t, root, th.ThreadID).Status; got != ThreadStatusQuarantined {
		t.Fatalf("stored status = %s, want quarantined", got)
	}
}

func TestManualReleaseUsesBoundStore(t *testing.T) {
	for _, mode := range []string{"store-changed-same-row", "cloud-mode-changed", "row-deleted"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv(routercfg.StoreWakeEnv, "1")
			t.Setenv("SIRSI_ROUTER_URL", "")
			t.Setenv(routerstore.EnvCloudHost, "")
			dbPath := filepath.Join(t.TempDir(), "original.db")
			otherDB := filepath.Join(t.TempDir(), "other.db")
			t.Setenv("SIRSI_ROUTER_DB", dbPath)
			host, err := routerstore.ThreadOwnerHost()
			if err != nil {
				t.Fatal(err)
			}
			if mode == "cloud-mode-changed" {
				host = "cloud-fixture"
			}
			th := quarThread("manual-bound", "quarantined", time.Hour)
			th.Host = host
			th.Quarantine = &ThreadQuarantine{PriorStatus: ThreadStatusActive}
			recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}})
			if err != nil {
				t.Fatal(err)
			}
			store, err := openThreadStore()
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if _, err := store.UpsertThreadCAS(recs[0]); err != nil {
				t.Fatal(err)
			}
			if mode == "store-changed-same-row" {
				if err := os.Setenv("SIRSI_ROUTER_DB", otherDB); err != nil {
					t.Fatal(err)
				}
				other, err := openThreadStore()
				if err != nil {
					t.Fatal(err)
				}
				if _, err := other.UpsertThreadCAS(recs[0]); err != nil {
					t.Fatal(err)
				}
				_ = other.Close()
				if err := os.Setenv("SIRSI_ROUTER_DB", dbPath); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(t.TempDir(), "stderr")
			w, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			old := os.Stderr
			os.Stderr = w
			t.Cleanup(func() { os.Stderr = old; _ = w.Close() })
			bound := &afterThreadReadStore{Store: store, after: func() {
				switch mode {
				case "store-changed-same-row":
					_ = os.Setenv("SIRSI_ROUTER_DB", otherDB)
				case "cloud-mode-changed":
					_ = os.Setenv(routercfg.StoreWakeEnv, "0")
				case "row-deleted":
					db, err := sql.Open("sqlite", dbPath)
					if err != nil {
						t.Fatal(err)
					}
					_, err = db.Exec("DELETE FROM threads WHERE thread_id = ?", th.ThreadID)
					_ = db.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
			}}
			root := t.TempDir()
			_, releaseErr := unquarantineWithStore(root, th.ThreadID, bound)
			_ = os.Setenv("SIRSI_ROUTER_DB", dbPath)
			_ = os.Setenv(routercfg.StoreWakeEnv, "1")
			_ = w.Close()
			os.Stderr = old
			out, err := os.ReadFile(path)
			switched := mode == "store-changed-same-row"
			if err != nil || (releaseErr == nil) != switched || (strings.Count(string(out), "released from quarantine") == 1) != switched {
				t.Fatalf("mode=%s read=%v err=%v output=%q", mode, err, releaseErr, out)
			}
			if mode == "row-deleted" {
				reg, err := loadThreadRegistryOne(root, th.ThreadID)
				if err != nil || reg.Threads[th.ThreadID] != nil {
					t.Fatalf("deleted row reappeared: %+v %v", reg, err)
				}
				return
			}
			want := ThreadStatusQuarantined
			if switched {
				want = ThreadStatusActive
			}
			if got := statusOf(t, root, th.ThreadID).Status; got != want {
				t.Fatalf("original status=%s want=%s", got, want)
			}
			if switched {
				if err := os.Setenv("SIRSI_ROUTER_DB", otherDB); err != nil {
					t.Fatal(err)
				}
				if got := statusOf(t, root, th.ThreadID).Status; got != ThreadStatusQuarantined {
					t.Fatalf("replacement status=%s", got)
				}
			}
		})
	}
}

func TestRegistrationReleaseUsesBoundStore(t *testing.T) {
	for _, mode := range []string{"session", "pinned"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv(routercfg.StoreWakeEnv, "1")
			t.Setenv("SIRSI_ROUTER_URL", "")
			t.Setenv(routerstore.EnvCloudHost, "")
			dbPath, otherDB := filepath.Join(t.TempDir(), "original.db"), filepath.Join(t.TempDir(), "other.db")
			t.Setenv("SIRSI_ROUTER_DB", dbPath)
			host, err := routerstore.ThreadOwnerHost()
			if err != nil {
				t.Fatal(err)
			}
			th := &Thread{ThreadID: "register-bound", AgentID: "ra", Host: host, MachineID: "machine", Surface: "codex", SessionID: "session", PID: 9000, StartTime: "start", Status: ThreadStatusQuarantined, StartedAt: time.Now().UTC(), Quarantine: &ThreadQuarantine{PriorStatus: ThreadStatusActive}}
			recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}})
			if err != nil {
				t.Fatal(err)
			}
			store, err := openThreadStore()
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if _, err := store.UpsertThreadCAS(recs[0]); err != nil {
				t.Fatal(err)
			}
			if err := os.Setenv("SIRSI_ROUTER_DB", otherDB); err != nil {
				t.Fatal(err)
			}
			other, err := openThreadStore()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := other.UpsertThreadCAS(recs[0]); err != nil {
				t.Fatal(err)
			}
			_ = other.Close()
			if err := os.Setenv("SIRSI_ROUTER_DB", dbPath); err != nil {
				t.Fatal(err)
			}
			input := *th
			input.Status, input.Quarantine = ThreadStatusActive, nil
			if mode == "session" {
				input.ThreadID = ""
			}
			bound := &afterThreadReadStore{Store: store, after: func() { _ = os.Setenv("SIRSI_ROUTER_DB", otherDB) }}
			root := t.TempDir()
			result, err := registerThreadWithStore(root, &input, bound)
			_ = os.Setenv("SIRSI_ROUTER_DB", dbPath)
			if err != nil || result == nil || result.Status != ThreadStatusActive {
				t.Fatalf("registration: %+v %v", result, err)
			}
			if got := statusOf(t, root, th.ThreadID).Status; got != ThreadStatusActive {
				t.Fatalf("original status=%s", got)
			}
			if err := os.Setenv("SIRSI_ROUTER_DB", otherDB); err != nil {
				t.Fatal(err)
			}
			if got := statusOf(t, root, th.ThreadID).Status; got != ThreadStatusQuarantined {
				t.Fatalf("replacement status=%s", got)
			}
		})
	}
}

type committedReleaseLostReplyStore struct {
	routerstore.Store
	writes   int
	attempts int
}

func (s *committedReleaseLostReplyStore) UpsertThreadCAS(record routerstore.ThreadRecord) (bool, error) {
	if record.ReleaseExpected != nil {
		s.attempts++
	}
	ok, err := s.Store.UpsertThreadCAS(record)
	if record.ReleaseExpected != nil && ok && err == nil {
		s.writes++
		return false, errors.Join(ErrLostLifecycleFence, errors.New("synthetic transport response lost after commit"))
	}
	return ok, err
}

func TestManualReleaseLostReplyDoesNotReportSuccessOrRetry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "r.db"))
	host, err := routerstore.ThreadOwnerHost()
	if err != nil {
		t.Fatal(err)
	}
	th := quarThread("lost-reply", "quarantined", time.Hour)
	th.Host = host
	th.Quarantine = &ThreadQuarantine{PriorStatus: ThreadStatusActive}
	recs, err := threadRecords(&ThreadRegistry{Threads: map[string]*Thread{th.ThreadID: th}})
	if err != nil {
		t.Fatal(err)
	}
	store, err := openThreadStore()
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if ok, err := store.UpsertThreadCAS(recs[0]); err != nil || !ok {
		t.Fatal(ok, err)
	}
	path := filepath.Join(t.TempDir(), "stderr")
	w, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = old; _ = w.Close() })
	bound := &committedReleaseLostReplyStore{Store: store}
	_, releaseErr := unquarantineWithStore(t.TempDir(), th.ThreadID, bound)
	_ = w.Close()
	os.Stderr = old
	output, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if releaseErr == nil || !errors.Is(releaseErr, ErrReleaseOutcomeUnknown) || errors.Is(releaseErr, ErrLostLifecycleFence) || !strings.Contains(releaseErr.Error(), "response lost after commit") || !strings.Contains(releaseErr.Error(), "write may have applied") || bound.writes != 1 || bound.attempts != 1 || strings.Contains(string(output), "released from quarantine") {
		t.Fatalf("err=%v writes=%d attempts=%d output=%q", releaseErr, bound.writes, bound.attempts, output)
	}
	got, err := store.GetThreadRecord(th.ThreadID)
	if err != nil || got.Status != string(ThreadStatusActive) {
		t.Fatalf("committed row: %+v %v", got, err)
	}
}
