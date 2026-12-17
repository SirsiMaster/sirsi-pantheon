package routerstore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func seedSendGuarded(t *testing.T, lane, id, to, title string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(lane, "outbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"id": id, "args": []any{map[string]string{"To": to, "Title": title}}})
	if err := writeAtomic(filepath.Join(lane, "outbox", id+".json"), spoolRequest{Method: "SendGuarded", Body: args}, 0o600); err != nil {
		t.Fatal(err)
	}
}

func publishedResponse(t *testing.T, rl *Relay, lane, id string) spoolResponse {
	t.Helper()
	if err := rl.publish(lane, id, spoolResponse{Status: 200, Body: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(rl.Spool, lane, "res", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var sr spoolResponse
	if err := json.Unmarshal(data, &sr); err != nil {
		t.Fatal(err)
	}
	return sr
}

// A refused held SendGuarded is reported on the NEXT response to the same lane
// and never to another lane; delivered items produce no notice.
func TestRejectedHeldSendIsReportedToItsOwnLaneOnly(t *testing.T) {
	rt := &statusTransport{status: map[string]int{"001-x": 401}}
	rl, lane, _ := honestRelay(t, rt)
	seedSendGuarded(t, lane, "001-x", "codex-pantheon", "ship it")
	seedSendGuarded(t, lane, "002-x", "codex-pantheon", "delivered one")
	rl.drainOutbox(context.Background(), "x")

	sr := publishedResponse(t, rl, "x", "r1")
	if len(sr.Undelivered) != 1 {
		t.Fatalf("want exactly the refused item, got %+v", sr.Undelivered)
	}
	n := sr.Undelivered[0]
	if n.ID != "001-x" || n.Method != "SendGuarded" || n.Status != 401 || n.To != "codex-pantheon" || n.Title != "ship it" || n.At.IsZero() {
		t.Fatalf("notice wrong: %+v", n)
	}
	if other := publishedResponse(t, rl, "y", "r2"); len(other.Undelivered) != 0 {
		t.Fatalf("another lane must not see this lane's notices: %+v", other.Undelivered)
	}
	data, _ := os.ReadFile(filepath.Join(rl.Spool, "y", "res", "r2.json"))
	if strings.Contains(string(data), "undelivered") {
		t.Fatalf("field must be omitted when empty: %s", data)
	}
}

func TestDeliveredAndHeldItemsProduceNoNotice(t *testing.T) {
	rl, lane, _ := honestRelay(t, &statusTransport{})
	seedSendGuarded(t, lane, "001-x", "a", "b")
	rl.drainOutbox(context.Background(), "x")
	if got := rl.noticesFor("x"); len(got) != 0 {
		t.Fatalf("delivered item produced a notice: %+v", got)
	}
	held, laneH, _ := honestRelay(t, &dialFailTransport{})
	seedSendGuarded(t, laneH, "001-x", "a", "b")
	held.drainOutbox(context.Background(), "x")
	if got := held.noticesFor("x"); len(got) != 0 {
		t.Fatalf("held item produced a notice: %+v", got)
	}
}

func TestUndeliveredNoticesAreBoundedAndExpire(t *testing.T) {
	rl, _, _ := honestRelay(t, &statusTransport{})
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	rl.now = func() time.Time { return now }
	for i := 0; i < 25; i++ {
		rl.recordUndelivered("x", "id-"+string(rune('a'+i)), spoolRequest{Method: "SendGuarded"}, 401)
	}
	got := rl.noticesFor("x")
	if len(got) != 20 || got[0].ID != "id-f" || got[19].ID != "id-y" {
		t.Fatalf("want the 20 newest, got %d first=%s last=%s", len(got), got[0].ID, got[len(got)-1].ID)
	}
	now = now.Add(23 * time.Hour)
	if len(rl.noticesFor("x")) != 20 {
		t.Fatal("notices must live for 24 h")
	}
	now = now.Add(2 * time.Hour)
	if got := rl.noticesFor("x"); len(got) != 0 {
		t.Fatalf("notices must expire after 24 h: %+v", got)
	}
}

func TestUndeliveredNoticeTextIsSanitized(t *testing.T) {
	rl, _, _ := honestRelay(t, &statusTransport{})
	title := "\x1b[31mred\r\nline\x07" + strings.Repeat("é", 300)
	body, _ := json.Marshal(map[string]any{"args": []any{map[string]string{"To": "a\x1bb\u202e", "Title": title}}})
	rl.recordUndelivered("x", "id", spoolRequest{Method: "SendGuarded", Body: body}, 401)
	n := rl.noticesFor("x")[0]
	for _, s := range []string{n.To, n.Title} {
		for _, r := range s {
			if r < 0x20 || r == 0x7f || r == 0x202e {
				t.Fatalf("control/format char %U survived in %q", r, s)
			}
		}
	}
	if n.To != "ab" || len([]rune(n.Title)) != 120 || !strings.HasPrefix(n.Title, "[31mredline") {
		t.Fatalf("sanitized wrong: to=%q title=%q", n.To, n.Title)
	}
}

// A response from an old relay (no field) decodes; an old client's struct
// ignores the new field; the lane client reports each id once per process.
func TestUndeliveredFieldIsOptionalBothWays(t *testing.T) {
	var sr spoolResponse
	if err := json.Unmarshal([]byte(`{"status":200,"body":"e30="}`), &sr); err != nil || sr.Status != 200 || sr.Undelivered != nil {
		t.Fatalf("old-relay response: %+v %v", sr, err)
	}
	with, _ := json.Marshal(spoolResponse{Status: 200, Body: []byte(`{}`), Undelivered: []UndeliveredNotice{{ID: "z", Method: "Send", At: time.Now()}}})
	var legacy struct {
		Status int    `json:"status"`
		Body   []byte `json:"body"`
	}
	if err := json.Unmarshal(with, &legacy); err != nil || legacy.Status != 200 {
		t.Fatalf("old client must ignore the field: %v", err)
	}
	TakeUndeliveredNotices()
	n := UndeliveredNotice{ID: "dup-1", Method: "SendGuarded", At: time.Now(), To: "t", Title: "T\x1b"}
	NoteUndelivered([]UndeliveredNotice{n})
	NoteUndelivered([]UndeliveredNotice{n})
	got := TakeUndeliveredNotices()
	if len(got) != 1 || got[0].Title != "T" || len(TakeUndeliveredNotices()) != 0 {
		t.Fatalf("once per id per process: %+v", got)
	}
}
