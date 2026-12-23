package guard

import "testing"

// The self-restart waits on Holding: it must be true from a suspend to its resume.
func TestHoldingFromSuspendToResume(t *testing.T) {
	withSeams(t, map[int]string{30: "python"}, func(c *seamCalls) {
		og := hapiSampleFn
		defer setHapiSampleFn(og)
		free := 6.0
		setHapiSampleFn(func() (MemSample, error) {
			return sampleAt(free, MemProc{PID: 30, Name: "python", RSS: 40 * gb}), nil
		})
		g := DefaultMemGovernor()
		g.Govern = true
		if g.Holding() {
			t.Fatal("holding before anything was paused")
		}
		if _, err := g.GovernOnce(); err != nil {
			t.Fatal(err)
		}
		if len(c.suspended) != 1 || !g.Holding() {
			t.Fatalf("want a paused process to be held: suspended=%v holding=%v", c.suspended, g.Holding())
		}
		free = 60
		if _, err := g.GovernOnce(); err != nil {
			t.Fatal(err)
		}
		if len(c.resumed) != 1 || g.Holding() {
			t.Fatalf("want nothing held after resume: resumed=%v holding=%v", c.resumed, g.Holding())
		}
	})
}
