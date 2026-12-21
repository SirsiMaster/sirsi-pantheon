package router

import (
	"strings"
	"testing"
	"time"
)

// A consumer that fails must say WHY. Before this, dispatchConsumer left
// cmd.Stdout/cmd.Stderr nil, exec.Cmd wired both to /dev/null, and 94% of
// fleet-wide dispatches (3843/4082) exited 1 carrying no cause at all.
func TestDispatchConsumerCapturesOutputTail(t *testing.T) {
	run, err := dispatchConsumer(&ResolvedConsumer{
		// The lingering grandchild is the point: it inherits the output fd and
		// outlives the consumer. With an io.Writer sink, exec's copier goroutine
		// would hold cmd.Wait open until that grandchild died — running() would
		// stay true and re-dispatch would stop fleet-wide. An *os.File sink is
		// passed straight through and started no copier, so Wait is unaffected.
		Argv: []string{"/bin/sh", "-c", "sleep 30 & echo to-stdout; echo to-stderr >&2; exit 3"},
		Cwd:  t.TempDir(),
	})
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	select {
	case <-run.done:
	case <-time.After(10 * time.Second):
		t.Fatal("consumer never completed — Wait is blocked on an output pipe it must not own")
	}
	if run.err == nil {
		t.Fatal("want a non-nil exit error for exit 3")
	}
	// Both streams: the fatal line lands on either one depending on the consumer.
	// Exit is not ready for scoring until the output already written by the
	// consumer has reached the tail, even if a descendant still holds the pipe.
	got := run.tail.String()
	if !strings.Contains(got, "to-stdout") || !strings.Contains(got, "to-stderr") {
		t.Fatalf("captured tail missing output at completion: %q", got)
	}
}

func TestDispatchConsumerKeepsDrainingDescendantOutput(t *testing.T) {
	run, err := dispatchConsumer(&ResolvedConsumer{
		Argv: []string{"/bin/sh", "-c", "(sleep 0.5; echo descendant) & echo parent; exit 1"},
		Cwd:  t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-run.done:
	case <-time.After(2 * time.Second):
		t.Fatal("consumer completion waited for descendant")
	}
	if !run.outputIncomplete {
		t.Fatal("a pipe still held by the descendant must be reported incomplete")
	}
	if got := run.tail.String(); !strings.Contains(got, "parent") {
		t.Fatalf("parent output missing when completion published: %q", got)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(run.tail.String(), "descendant") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("descendant output not drained: %q", run.tail.String())
}

// The ring is what keeps a 1.4 MB transcript out of the log while keeping the
// end of it, which is where the fatal line lives.
func TestRingTailKeepsLastBytesAndNamesSilence(t *testing.T) {
	tail := &ringTail{max: 8}
	if got := tail.String(); got != "(no output)" {
		t.Fatalf("empty tail = %q, want the silence marker — silence is itself a finding", got)
	}
	if got := (*ringTail)(nil).String(); got != "(not captured)" {
		t.Fatalf("nil tail = %q", got)
	}
	for _, chunk := range []string{"aaaa", "bbbb", "cccc"} {
		if n, err := tail.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("Write(%q) = %d, %v", chunk, n, err)
		}
	}
	if got := tail.String(); got != "bbbbcccc" {
		t.Fatalf("tail = %q, want the LAST 8 bytes %q", got, "bbbbcccc")
	}
}
