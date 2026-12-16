package apollo

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadTelemetryReturnsAwaitingWhenNoSessionExists(t *testing.T) {
	read, err := ReadTelemetry(t.TempDir())
	if err != nil {
		t.Fatalf("ReadTelemetry() error = %v", err)
	}
	if read.State != "awaiting_session" || read.Telemetry != nil {
		t.Fatalf("read = %+v", read)
	}
}

func TestReadTelemetryFallsBackToApolloRequestLog(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".sirsi", "apollo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	log := `{"id":"a1","phase":"done","output_tokens":120,"decode_tok_s":67.1,"ended_at":1795913543}
{"id":"a0","phase":"done","output_tokens":1,"decode_tok_s":0.97,"ended_at":1795913550}
{"id":"a2","phase":"failed","decode_tok_s":0,"ended_at":1795913600,"error":"model not installed"}
not json
`
	if err := os.WriteFile(filepath.Join(dir, "activity.jsonl"), []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	read, err := ReadTelemetry(home)
	if err != nil {
		t.Fatalf("ReadTelemetry() error = %v", err)
	}
	if read.State != "active" || read.Telemetry == nil || read.Telemetry.SessionID != "a1" ||
		read.Telemetry.EngineID != localEngineID || *read.Telemetry.TokensPerSec != 67.1 ||
		read.Telemetry.EmittedAt.Unix() != 1795913543 || validateTelemetry(*read.Telemetry) != nil {
		t.Fatalf("read = %+v", read)
	}
}

func TestReadTelemetryRejectsUnknownFieldsAndInvalidPercentage(t *testing.T) {
	home := t.TempDir()
	path := TelemetryPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	bad := `{"schema_version":"apollo-session-telemetry/v1","session_id":"s","engine_id":"apollo-local-sne","emitted_at":"2026-09-28T00:00:00Z","cpu_residency_percent":101}`
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTelemetry(home); err == nil {
		t.Fatal("ReadTelemetry() accepted invalid CPU residency")
	}
	bad = `{"schema_version":"apollo-session-telemetry/v1","session_id":"s","engine_id":"apollo-local-sne","emitted_at":"2026-09-28T00:00:00Z","invented":true}`
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTelemetry(home); err == nil {
		t.Fatal("ReadTelemetry() accepted an unknown field")
	}
}

func TestReadTelemetryRetainsOptionalMachineIdentityAndRejectsWhitespace(t *testing.T) {
	home := t.TempDir()
	path := TelemetryPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	valid := `{"schema_version":"apollo-session-telemetry/v1","session_id":"s","engine_id":"apollo-local-sne","machine_id":"horus-m1","emitted_at":"2026-09-28T00:00:00Z","chip_estates":[]}`
	if err := os.WriteFile(path, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	read, err := ReadTelemetry(home)
	if err != nil {
		t.Fatalf("ReadTelemetry() error = %v", err)
	}
	if got := read.Telemetry.MachineID; got != "horus-m1" {
		t.Fatalf("machine identity = %q, want horus-m1", got)
	}
	invalid := `{"schema_version":"apollo-session-telemetry/v1","session_id":"s","engine_id":"apollo-local-sne","machine_id":"  ","emitted_at":"2026-09-28T00:00:00Z","chip_estates":[]}`
	if err := os.WriteFile(path, []byte(invalid), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTelemetry(home); err == nil {
		t.Fatal("ReadTelemetry() accepted a whitespace machine identity")
	}
}
