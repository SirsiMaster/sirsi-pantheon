package dashboard

import (
	"os/exec"
	"testing"
)

func TestWallChart(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	if out, err := exec.Command(node, "ui/wall.test.js").CombinedOutput(); err != nil {
		t.Fatalf("wall chart: %v\n%s", err, out)
	}
}
