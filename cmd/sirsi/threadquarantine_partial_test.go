package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
)

func TestQuarantinePartialResultIsVisibleAndReturnsError(t *testing.T) {
	old := JsonOutput
	t.Cleanup(func() { JsonOutput = old })
	cause := errors.New("second row failed")
	rows := []router.QuarantineChange{{ThreadID: "confirmed-a", AgentID: "fixture", Action: router.QuarantineActionQuarantined}}
	for _, jsonMode := range []bool{false, true} {
		JsonOutput = jsonMode
		var out bytes.Buffer
		err := renderQuarantineResult(&out, rows, false, cause)
		if !errors.Is(err, cause) {
			t.Fatalf("mode %v: lost original error: %v", jsonMode, err)
		}
		if !strings.Contains(out.String(), "confirmed-a") {
			t.Fatalf("mode %v: missing committed row: %q", jsonMode, out.String())
		}
		if jsonMode {
			var value struct {
				Error   string                    `json:"error"`
				Changes []router.QuarantineChange `json:"changes"`
			}
			if err := json.Unmarshal(out.Bytes(), &value); err != nil || value.Error != cause.Error() || len(value.Changes) != 1 {
				t.Fatalf("JSON: %+v %v", value, err)
			}
		}
	}
	JsonOutput = false
	var out bytes.Buffer
	if err := renderQuarantineResult(&out, nil, false, cause); !errors.Is(err, cause) || strings.Contains(out.String(), "No stale") {
		t.Fatalf("empty error must not imply complete: %q %v", out.String(), err)
	}
}

type quarantineFailingWriter struct{}

func (quarantineFailingWriter) Write([]byte) (int, error) {
	return 0, errors.New("fixture output failure")
}
func TestQuarantinePartialResultReportsWriterFailure(t *testing.T) {
	old := JsonOutput
	t.Cleanup(func() { JsonOutput = old })
	JsonOutput = true
	cause := errors.New("row failure")
	err := renderQuarantineResult(quarantineFailingWriter{}, []router.QuarantineChange{{ThreadID: "a"}}, false, cause)
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "fixture output failure") {
		t.Fatalf("lost error: %v", err)
	}
}
