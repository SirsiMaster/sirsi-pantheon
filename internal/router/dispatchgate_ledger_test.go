package router

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// The hourly ceiling is a backstop, so it must fail CLOSED: only a missing ledger
// is "no dispatches". Anything unreadable or malformed holds the gate, and a held
// read never rewrites or removes the file (compaction would erase the evidence
// and any entries the read could not see).

func ledgerEnv(t *testing.T, agent string) string {
	t.Helper()
	old := getDispatchDir()
	dir := t.TempDir()
	SetDispatchDir(dir)
	t.Cleanup(func() { SetDispatchDir(old) })
	return filepath.Join(dir, agent+".log")
}

func TestSpawnCeilingMissingLedgerIsZero(t *testing.T) {
	p := ledgerEnv(t, "ledger-missing")
	if over, n := spawnCeilingReached("ledger-missing", "wake-loop "+"ledger-missing", time.Now()); over || n != 0 {
		t.Fatalf("missing ledger: over=%v n=%d, want open/0", over, n)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("a missing ledger must stay missing: %v", err)
	}
}

func TestSpawnCeilingHoldsClosedOnBadLedger(t *testing.T) {
	now := time.Now()
	recent := []byte(strconvTS(now) + "\n")
	cases := []struct {
		name  string
		setup func(t *testing.T, p string)
		file  bool // the path is a regular file whose bytes must survive untouched
	}{
		{"malformed line among valid entries", func(t *testing.T, p string) {
			if err := os.WriteFile(p, append(append([]byte{}, recent...), []byte("garbage\n")...), 0o644); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"line longer than the scanner buffer (partial read)", func(t *testing.T, p string) {
			if err := os.WriteFile(p, append(append([]byte{}, recent...), bytes.Repeat([]byte("9"), 200<<10)...), 0o644); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"path is a directory (read error)", func(t *testing.T, p string) {
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := ledgerEnv(t, "ledger-bad")
			tc.setup(t, p)
			var before []byte
			if tc.file {
				before, _ = os.ReadFile(p)
			}
			if over, _ := spawnCeilingReached("ledger-bad", "wake-loop "+"ledger-bad", now); !over {
				t.Fatal("bad ledger read the gate OPEN — the ceiling failed open")
			}
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatalf("held read removed the ledger: %v", err)
			}
			if tc.file {
				after, _ := os.ReadFile(p)
				if !bytes.Equal(before, after) {
					t.Fatal("held read rewrote the ledger (compaction after an incomplete/malformed read)")
				}
			} else if !fi.IsDir() {
				t.Fatal("ledger path replaced")
			}
		})
	}
}

// A permanently corrupt ledger recovers without a human: every append refreshes
// the file's mtime, so a file untouched for a whole window cannot hold an entry
// inside it. It is moved aside (kept as evidence), not deleted, and the lane resumes.
func TestSpawnCeilingCorruptLedgerAgesOutByMtime(t *testing.T) {
	p := ledgerEnv(t, "ledger-aged")
	if err := os.WriteFile(p, []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if over, _ := spawnCeilingReached("ledger-aged", "wake-loop "+"ledger-aged", now); !over {
		t.Fatal("fresh corrupt ledger must hold the gate")
	}
	old := now.Add(-2 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	if over, n := spawnCeilingReached("ledger-aged", "wake-loop "+"ledger-aged", now); over || n != 0 {
		t.Fatalf("corrupt ledger older than the window still holds the lane: over=%v n=%d", over, n)
	}
	if _, err := os.Stat(p + ".corrupt"); err != nil {
		t.Fatalf("corrupt ledger not preserved as evidence: %v", err)
	}
	if err := recordDispatch("ledger-aged", now); err != nil {
		t.Fatal(err)
	}
	if over, n := spawnCeilingReached("ledger-aged", "wake-loop "+"ledger-aged", now); over || n != 1 {
		t.Fatalf("after recovery: over=%v n=%d, want open/1", over, n)
	}
}

// The gate itself closes at the spawn-ceiling gate on a bad ledger.
func TestDispatchGateClosesOnBadLedger(t *testing.T) {
	root := openGateEnv(t)
	p := ledgerEnv(t, "gate-agent")
	if err := os.WriteFile(p, []byte("garbage\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := dispatchGatesOpen(baseGateInput(root), &dispatchGateLatch{})
	if d.Open || d.Gate != gateSpawnCeiling {
		t.Fatalf("gate open=%v gate=%q on a corrupt ledger, want closed at %q", d.Open, d.Gate, gateSpawnCeiling)
	}
}

func strconvTS(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }
