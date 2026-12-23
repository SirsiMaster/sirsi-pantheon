package guard

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestEmergencyKillContinuesOnlyWhatHapiPaused(t *testing.T) {
	for _, tc := range []struct {
		name       string
		suspendErr error
		resumeErr  error
		want       []string
		held       bool
	}{
		{name: "paused: CONT then TERM", want: []string{"cont tok", "term"}},
		{name: "not paused: TERM only", suspendErr: errors.New("fixture"), want: []string{"term"}},
		{name: "CONT fails: stays held", resumeErr: errors.New("fixture"), want: []string{"cont tok", "term"}, held: true},
		{name: "gone: forgotten", resumeErr: fmt.Errorf("%w: fixture", errHapiIncarnation), want: []string{"cont tok", "term"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withSeams(t, map[int]string{30: "python"}, func(*seamCalls) {
				og := hapiSampleFn
				defer setHapiSampleFn(og)
				setHapiSampleFn(func() (MemSample, error) {
					return sampleAt(2, MemProc{PID: 30, Name: "python", RSS: 40 * gb}), nil
				})
				var signals []string
				setSuspendFn(func(int, string, string) error { return tc.suspendErr })
				setKillFn(func(int, string, string) error { signals = append(signals, "term"); return nil })
				setResumeFn(func(_ int, start string) error {
					signals = append(signals, "cont "+start)
					return tc.resumeErr
				})
				g := DefaultMemGovernor()
				g.Govern = true
				if _, err := g.GovernOnce(); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(signals, tc.want) || g.Holding() != tc.held {
					t.Fatalf("signals=%v holding=%v, want %v %v", signals, g.Holding(), tc.want, tc.held)
				}
			})
		})
	}
}
