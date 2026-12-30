package dashboard

import (
	"os/exec"
	"testing"
)

func TestWallChart(t *testing.T)   { runUITest(t, "ui/wall.test.js") }
func TestSummaryView(t *testing.T) { runUITest(t, "ui/summary.test.js") }

func runUITest(t *testing.T, script string) {
	t.Helper()
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	if out, err := exec.Command(node, script).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
}
