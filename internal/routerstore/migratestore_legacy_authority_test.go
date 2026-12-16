package routerstore

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func authorityMigrationStore(t *testing.T, name string) *SQLiteStore {
	t.Helper()
	s, err := OpenPath(filepath.Join(t.TempDir(), name+".sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func setMigrationAuthority(t *testing.T, s *SQLiteStore, mode string) {
	t.Helper()
	if mode == "absent" {
		return
	}
	if _, err := s.db.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, legacyAuthorityKey, mode); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateStoreLegacyAuthorityMatrix(t *testing.T) {
	tests := []struct {
		source, destination string
		refused             bool
	}{
		{"absent", "absent", false}, {legacyFiles, "absent", false}, {legacyStore, "absent", false},
		{legacyFiles, legacyFiles, false}, {legacyStore, legacyFiles, false}, {legacyStore, legacyStore, false},
		{legacyFiles, legacyStore, true}, {"absent", legacyFiles, true}, {"absent", legacyStore, true},
		{"invalid", "absent", true}, {"invalid", legacyStore, true}, {legacyStore, "invalid", true},
	}
	for _, tc := range tests {
		t.Run(tc.source+"-to-"+tc.destination, func(t *testing.T) {
			src := authorityMigrationStore(t, "src")
			dst := authorityMigrationStore(t, "dst")
			setMigrationAuthority(t, src, tc.source)
			setMigrationAuthority(t, dst, tc.destination)
			if err := src.SetState("ordinary", "source"); err != nil {
				t.Fatal(err)
			}
			if err := dst.SetState("ordinary", "destination"); err != nil {
				t.Fatal(err)
			}
			before, err := CanonicalDump(dst)
			if err != nil {
				t.Fatal(err)
			}
			for _, dry := range []bool{true, false} {
				rep, err := MigrateStore(src, dst, MigrateOptions{DryRun: dry})
				if tc.refused {
					if !errors.Is(err, ErrLegacyAuthority) {
						t.Fatalf("dry=%v expected refusal, got %+v %v", dry, rep, err)
					}
					if rep.Destination.SHA256 != "" {
						t.Fatalf("refusal falsely reported destination proof: %+v", rep)
					}
				} else if err != nil {
					t.Fatalf("dry=%v migration: %+v %v", dry, rep, err)
				}
				after, err := CanonicalDump(dst)
				if err != nil {
					t.Fatal(err)
				}
				if (dry || tc.refused) && after.SHA256 != before.SHA256 {
					t.Fatalf("dry=%v refused=%v changed destination", dry, tc.refused)
				}
				if !dry && !tc.refused {
					if after.SHA256 != rep.Source.SHA256 || rep.Destination.SHA256 != rep.Source.SHA256 {
						t.Fatal("source fidelity not proved")
					}
					if got, _, err := dst.GetState("ordinary"); err != nil || got != "source" {
						t.Fatalf("ordinary state: %q %v", got, err)
					}
				}
			}
		})
	}
}

func TestMigrateStoreLegacyAuthoritySecondImportHasNoWrites(t *testing.T) {
	src := authorityMigrationStore(t, "src")
	dst := authorityMigrationStore(t, "dst")
	setMigrationAuthority(t, src, legacyStore)
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err != nil {
		t.Fatalf("first import: %v", err)
	}
	rep, err := MigrateStore(src, dst, MigrateOptions{})
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if len(rep.Wrote) != 0 {
		t.Fatalf("second import must report no writes, got %+v", rep.Wrote)
	}
	if rep.Destination.SHA256 != rep.Source.SHA256 {
		t.Fatal("second import did not prove destination matches source")
	}
}

func TestMigrateStoreLegacyAuthorityFailureRollsBackPriorRows(t *testing.T) {
	src := authorityMigrationStore(t, "src")
	dst := authorityMigrationStore(t, "dst")
	setMigrationAuthority(t, src, legacyStore)
	setMigrationAuthority(t, dst, legacyFiles)
	if err := src.Put(Item{ID: "inserted-before-state", Status: StatusOpen}); err != nil {
		t.Fatal(err)
	}
	if _, err := dst.db.Exec(`CREATE TRIGGER reject_fixture_promotion BEFORE UPDATE ON state WHEN NEW.key='router-import-receipt:local-legacy-authority-v1' AND NEW.value='store' BEGIN SELECT RAISE(ABORT, 'fixture failure'); END`); err != nil {
		t.Fatal(err)
	}
	before, err := CanonicalDump(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err == nil {
		t.Fatal("expected forced transactional failure")
	}
	after, err := CanonicalDump(dst)
	if err != nil {
		t.Fatal(err)
	}
	if before.SHA256 != after.SHA256 {
		t.Fatal("failed migration left destination changes")
	}
	if _, err := dst.Get("inserted-before-state"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("earlier item survived rollback: %v", err)
	}
}

func TestMigrateStoreLegacyAuthorityRejectsScrubbedInvalidValue(t *testing.T) {
	src := authorityMigrationStore(t, "src")
	dst := authorityMigrationStore(t, "dst")
	setMigrationAuthority(t, src, "sto\x00re")
	for _, dry := range []bool{true, false} {
		if _, err := MigrateStore(src, dst, MigrateOptions{DryRun: dry, ScrubNUL: true}); !errors.Is(err, ErrLegacyAuthority) {
			t.Fatalf("dry=%v: invalid raw authority accepted: %v", dry, err)
		}
	}
}

func TestMigrateStoreLegacyAuthorityRejectsScrubbedReservedKey(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "no-original", true: "with-original"}[existing], func(t *testing.T) {
			src := authorityMigrationStore(t, "src")
			dst := authorityMigrationStore(t, "dst")
			if existing {
				setMigrationAuthority(t, src, legacyStore)
			}
			if _, err := src.db.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, legacyAuthorityKey+"\x00", legacyFiles); err != nil {
				t.Fatal(err)
			}
			before, err := CanonicalDump(dst)
			if err != nil {
				t.Fatal(err)
			}
			for _, dry := range []bool{true, false} {
				rep, err := MigrateStore(src, dst, MigrateOptions{DryRun: dry, ScrubNUL: true})
				if !errors.Is(err, ErrLegacyAuthority) {
					t.Fatalf("dry=%v: scrubbed reserved key accepted: %+v %v", dry, rep, err)
				}
				after, err := CanonicalDump(dst)
				if err != nil || after.SHA256 != before.SHA256 {
					t.Fatalf("dry=%v changed destination: %v", dry, err)
				}
			}
		})
	}
}

func TestMigrateStoreLegacyAuthorityPostgresPreviewAndLockFailure(t *testing.T) {
	src := authorityMigrationStore(t, "src")
	dst := authorityMigrationStore(t, "dst")
	before, err := CanonicalDump(dst)
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the backend decision with disposable SQLite handles; no claim of
	// PostgreSQL lock behavior is made by this test.
	dst.d = postgresDialect
	if _, err := MigrateStore(src, dst, MigrateOptions{DryRun: true}); err != nil {
		t.Fatalf("unlocked absent-authority preview: %v", err)
	}
	// The SQLite handle cannot execute PostgreSQL LOCK TABLE; the failure proves
	// the real-run path attempted the lock and stopped, not that PG supports it.
	if _, err := MigrateStore(src, dst, MigrateOptions{}); err == nil || !strings.Contains(err.Error(), "lock destination legacy authority") {
		t.Fatalf("expected lock failure from SQLite stand-in: %v", err)
	}
	dst.d = sqliteDialect
	after, err := CanonicalDump(dst)
	if err != nil || after.SHA256 != before.SHA256 {
		t.Fatalf("refusal changed destination: %v", err)
	}
}

func TestMigrateStoreLegacyAuthorityScrubUsesCapturedRows(t *testing.T) {
	src := authorityMigrationStore(t, "src")
	if _, err := src.db.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, "ordinary\x00key", "val\x00ue"); err != nil {
		t.Fatal(err)
	}
	raw, err := CanonicalDump(src)
	if err != nil {
		t.Fatal(err)
	}
	clean, err := scrubMigrationDump(raw)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := canonicalDump(src, true)
	if err != nil || clean.SHA256 != direct.SHA256 {
		t.Fatalf("scrubbed hash mismatch: %v", err)
	}
	if _, err := src.db.Exec(`INSERT INTO state(key,value) VALUES(?,?)`, legacyAuthorityKey+"\x00", legacyFiles); err != nil {
		t.Fatal(err)
	}
	// A later crafted insert cannot enter the derived snapshot; the raw re-dump
	// identifies this change and a fresh snapshot rejects the transformed key.
	again, err := scrubMigrationDump(raw)
	if err != nil || again.SHA256 != clean.SHA256 {
		t.Fatalf("captured rows changed: %v", err)
	}
	changed, err := CanonicalDump(src)
	if err != nil || changed.SHA256 == raw.SHA256 {
		t.Fatalf("source movement not detected: %v", err)
	}
	if _, _, err := legacyMigrationAuthority(changed, true); !errors.Is(err, ErrLegacyAuthority) {
		t.Fatalf("crafted key accepted: %v", err)
	}
}

func TestMigrateStoreLegacyAuthorityConcurrentPromotion(t *testing.T) {
	for i := 0; i < 8; i++ {
		src := authorityMigrationStore(t, "src")
		dst := authorityMigrationStore(t, "dst")
		setMigrationAuthority(t, src, legacyFiles)
		setMigrationAuthority(t, dst, legacyFiles)
		start := make(chan struct{})
		migration := make(chan error, 1)
		promotion := make(chan error, 1)
		go func() { <-start; _, err := MigrateStore(src, dst, MigrateOptions{}); migration <- err }()
		go func() { <-start; promotion <- dst.PromoteLegacyStoreAuthority() }()
		close(start)
		if err := <-promotion; err != nil {
			t.Fatal(err)
		}
		if err := <-migration; err != nil && !errors.Is(err, ErrLegacyAuthority) {
			t.Fatal(err)
		}
		if value, found, err := dst.GetState(legacyAuthorityKey); err != nil || !found || value != legacyStore {
			t.Fatalf("promotion overwritten: %q %v %v", value, found, err)
		}
	}
}
