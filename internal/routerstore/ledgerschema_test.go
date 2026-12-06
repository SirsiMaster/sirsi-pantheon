package routerstore

import "testing"

func TestLedgerSchemaVersionServed(t *testing.T) {
	// A disconnected backend must not report a stale cached schema.
	if v, err := (&SQLiteStore{d: postgresDialect, schemaVersion: postgresSchemaVersion}).LedgerSchemaVersion(); err == nil {
		t.Fatalf("disconnected backend returned %d, nil; want an error", v)
	}
	// Over the wire, through a lane-scoped token (laneAPI + Rule-of-Ra exemption).
	f := newScopedFixture(t, []string{"ra"})
	v, err := f.client("ra").LedgerSchemaVersion()
	if err != nil {
		t.Fatalf("LedgerSchemaVersion over the wire: %v", err)
	}
	if v != MaxSupportedSchemaVersion() {
		t.Fatalf("wire version = %d, want %d", v, MaxSupportedSchemaVersion())
	}
}
