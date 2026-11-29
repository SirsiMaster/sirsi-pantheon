package routerstore

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func transferAudits(t *testing.T, s *SQLiteStore) []map[string]any {
	t.Helper()
	rows, err := s.TaskLeaseEventsSince("", "", "2000-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, r := range rows {
		if r.Op != TaskTransferOp {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(r.Reason), &m); err != nil {
			t.Fatalf("audit reason is not JSON: %q", r.Reason)
		}
		if r.Agent != m["to_agent"] || r.TaskID != m["to_task_id"] {
			t.Fatalf("audit row keyed %s/%s, body %v", r.Agent, r.TaskID, m)
		}
		out = append(out, m)
	}
	return out
}

func TestTransferAliasTasksMovesEveryRowAndKeepsHistory(t *testing.T) {
	s := openTestStore(t)
	for _, tk := range []Task{
		{Agent: "old", TaskID: "a", Subject: "a", ResponsibleParty: "old"},
		{Agent: "old", TaskID: "b", Subject: "b", BlockedBy: "a"},
		{Agent: "old", TaskID: "c", Subject: "c", Status: "blocked", ResponsibleParty: "owner"},
		{Agent: "bystander", TaskID: "z", Subject: "z"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	// A done row with a receipt and attempts: all of it must travel unchanged.
	if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:1',attempts=2 WHERE agent='old' AND task_id='a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, receiptKey("old", "a"), `{"kind":"pr"}`); err != nil {
		t.Fatal(err)
	}

	dry, err := s.TransferAliasTasks("old", "new", "m5@host", "owner transfer", true)
	if err != nil || dry.WouldMove != 3 || dry.Moved != 0 {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	if left, _ := s.ListTasks("old"); len(left) != 3 {
		t.Fatalf("dry run moved rows: %d left", len(left))
	}
	if n := len(transferAudits(t, s)); n != 0 {
		t.Fatalf("dry run wrote %d audit rows", n)
	}

	rep, err := s.TransferAliasTasks("old", "new", "m5@host", "owner transfer", false)
	if err != nil || rep.Moved != 3 || rep.Skipped != 0 || rep.Collisions != 0 {
		t.Fatalf("transfer = %+v, %v", rep, err)
	}
	if left, _ := s.ListTasks("old"); len(left) != 0 {
		t.Fatalf("%d rows left under the alias", len(left))
	}
	a, err := s.GetTask("new", "a")
	if err != nil {
		t.Fatal(err)
	}
	var attempts int
	_ = s.db.QueryRow(`SELECT attempts FROM tasks WHERE agent='new' AND task_id='a'`).Scan(&attempts)
	if a.Status != "done" || a.ResultRef != "pr:1" || attempts != 2 || a.ResponsibleParty != "new" {
		t.Fatalf("a = status %s ref %q attempts %d responsible %s", a.Status, a.ResultRef, attempts, a.ResponsibleParty)
	}
	last := a.Timeline[len(a.Timeline)-1]
	if !strings.Contains(last.Label, "transferredFrom old/a") || last.Owner != "m5@host" || !strings.Contains(last.Label, "owner transfer") {
		t.Fatalf("no transferredFrom entry: %+v", a.Timeline)
	}
	if _, ok, _ := s.GetState(receiptKey("new", "a")); !ok {
		t.Fatal("receipt did not follow the row")
	}
	if _, ok, _ := s.GetState(receiptKey("old", "a")); ok {
		t.Fatal("receipt left under the alias")
	}
	if b, _ := s.GetTask("new", "b"); b.Status != "pending" || b.BlockedBy != "a" {
		t.Fatalf("b = %s blocked_by %q", b.Status, b.BlockedBy)
	}
	if c, _ := s.GetTask("new", "c"); c.Status != "blocked" || c.ResponsibleParty != "owner" {
		t.Fatalf("c = %s responsible %s", c.Status, c.ResponsibleParty)
	}
	if z, _ := s.GetTask("bystander", "z"); z.Status != "pending" {
		t.Fatal("a bystander row was touched")
	}
	audits := transferAudits(t, s)
	if len(audits) != 3 {
		t.Fatalf("%d audit rows, want 3", len(audits))
	}
	for _, m := range audits {
		if m["from_agent"] != "old" || m["to_agent"] != "new" || m["actor"] != "m5@host" || m["reason"] != "owner transfer" || m["from_task_id"] == "" || m["status"] == "" {
			t.Fatalf("audit row incomplete: %v", m)
		}
	}

	again, err := s.TransferAliasTasks("old", "new", "m5@host", "owner transfer", false)
	if err != nil || again.Moved != 0 || len(again.Transfers) != 0 {
		t.Fatalf("second run = %+v, %v", again, err)
	}
	if n := len(transferAudits(t, s)); n != 3 {
		t.Fatalf("second run wrote audit rows: %d", n)
	}
	if _, err := s.TransferAliasTasks("old", "new", "m5@host", "", false); err == nil {
		t.Fatal("transfer without a reason allowed")
	}
}

func TestTransferAliasTasksDurablyWakesSuccessorForNonterminalRows(t *testing.T) {
	s := openTestStore(t)
	for _, task := range []Task{
		{Agent: "old", TaskID: "pending", Subject: "pending work"},
		{Agent: "old", TaskID: "blocked", Subject: "blocked work", Status: "blocked"},
		{Agent: "old", TaskID: "dependency-held", Subject: "unresolved dependency", BlockedBy: "missing"},
		{Agent: "old", TaskID: "finished", Subject: "finished work"},
		{Agent: "old", TaskID: "expired-wake", Subject: "expired wake work"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`UPDATE tasks SET status='done',result_ref='pr:9' WHERE agent='old' AND task_id='finished'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(`UPDATE wake_events SET status='leased',lease_token='expired-token',lease_expires='2000-01-01T00:00:00Z' WHERE agent='old' AND source_kind='ledger_task' AND source_id='expired-wake' AND status='pending'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferAliasTasks("old", "new", "m5@host", "retired lane", false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"pending", "expired-wake"} {
		var count int
		if err := s.db.QueryRow(`SELECT count(*) FROM wake_events WHERE agent='new' AND source_kind='ledger_task' AND source_id=? AND status='pending'`, id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("successor pending wake count for %s = %d, want 1", id, count)
		}
	}
	var blockedWakes int
	if err := s.db.QueryRow(`SELECT count(*) FROM wake_events WHERE agent='new' AND source_kind='ledger_task' AND source_id IN ('blocked','dependency-held')`).Scan(&blockedWakes); err != nil {
		t.Fatal(err)
	}
	if blockedWakes != 0 {
		t.Fatalf("blocked task received %d successor wakes", blockedWakes)
	}
	var doneWakes int
	if err := s.db.QueryRow(`SELECT count(*) FROM wake_events WHERE agent='new' AND source_kind='ledger_task' AND source_id='finished'`).Scan(&doneWakes); err != nil {
		t.Fatal(err)
	}
	if doneWakes != 0 {
		t.Fatalf("terminal task received %d successor wakes", doneWakes)
	}
	var oldPending, oldDone int
	if err := s.db.QueryRow(`SELECT count(*) FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='pending' AND status='superseded' AND ack_ref='superseded:alias-transferred:new/pending'`).Scan(&oldPending); err != nil {
		t.Fatal(err)
	}
	if oldPending != 1 {
		t.Fatalf("old pending wake disposition count = %d, want exactly one superseded history row", oldPending)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='finished' AND status='superseded'`).Scan(&oldDone); err != nil {
		t.Fatal(err)
	}
	if oldDone != 1 {
		t.Fatalf("old completed-task wake disposition count = %d, want one preserved superseded row", oldDone)
	}
	var oldExpired int
	if err := s.db.QueryRow(`SELECT count(*) FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='expired-wake' AND status='superseded' AND ack_ref='superseded:alias-transferred:new/expired-wake'`).Scan(&oldExpired); err != nil {
		t.Fatal(err)
	}
	if oldExpired != 1 {
		t.Fatalf("expired old wake disposition count = %d, want one preserved superseded row", oldExpired)
	}
}

func TestTransferAliasTasksDefersForLiveWakeLease(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddTask(Task{Agent: "old", TaskID: "pending", Subject: "pending work"}); err != nil {
		t.Fatal(err)
	}
	var eventID string
	if err := s.db.QueryRow(`SELECT event_id FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='pending' AND status='pending' LIMIT 1`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	leaseUntil := s.clock().UTC().Add(time.Minute).Format(time.RFC3339)
	if _, err := s.db.Exec(`UPDATE wake_events SET status='leased',lease_token='wake-token',lease_expires=? WHERE event_id=?`, leaseUntil, eventID); err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		rep, err := s.TransferAliasTasks("old", "new", "m5@host", "retired lane", dryRun)
		if err != nil || rep.Skipped != 1 {
			t.Fatalf("dry_run=%v transfer with live wake lease = %+v, %v", dryRun, rep, err)
		}
		if len(rep.Transfers) != 1 || rep.Transfers[0].Outcome != "skipped-leased" {
			t.Fatalf("dry_run=%v live wake disposition = %+v", dryRun, rep.Transfers)
		}
	}
	if got, err := s.GetTask("old", "pending"); err != nil || got.TaskID != "pending" {
		t.Fatalf("task moved during live wake delivery: %+v %v", got, err)
	}
	var status, token string
	if err := s.db.QueryRow(`SELECT status,lease_token FROM wake_events WHERE event_id=?`, eventID).Scan(&status, &token); err != nil {
		t.Fatal(err)
	}
	if status != "leased" || token != "wake-token" {
		t.Fatalf("live wake evidence changed: status=%q token=%q", status, token)
	}
}

func TestTransferAliasTasksHoldsWakeLeasedDependencyComponent(t *testing.T) {
	s := openTestStore(t)
	for _, id := range []string{"blocker", "child", "independent"} {
		if err := s.AddTask(Task{Agent: "old", TaskID: id, Subject: id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE tasks SET blocked_by='blocker' WHERE agent='old' AND task_id='child'`); err != nil {
		t.Fatal(err)
	}
	until := s.clock().UTC().Add(time.Minute).Format(time.RFC3339)
	if _, err := s.db.Exec(`UPDATE wake_events SET status='leased',lease_token='wake-token',lease_expires=? WHERE agent='old' AND source_kind='ledger_task' AND source_id='blocker'`, until); err != nil {
		t.Fatal(err)
	}
	for _, preview := range []bool{true, false} {
		rep, err := s.TransferAliasTasks("old", "new", "m5@host", "retired lane", preview)
		if err != nil || rep.Skipped != 2 {
			t.Fatalf("preview=%v: report=%+v error=%v", preview, rep, err)
		}
	}
	for _, id := range []string{"blocker", "child"} {
		if _, err := s.GetTask("old", id); err != nil {
			t.Fatalf("held task %s: %v", id, err)
		}
	}
	if _, err := s.GetTask("new", "independent"); err != nil {
		t.Fatalf("independent task did not move: %v", err)
	}
}

func TestTransferAliasTasksSkipsLiveLeases(t *testing.T) {
	s := openTestStore(t)
	for _, id := range []string{"busy", "free"} {
		if err := s.AddTask(Task{Agent: "old", TaskID: id, Subject: id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ClaimTask("old", "busy", "worker-1", "thr-1", 20*time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		rep, err := s.TransferAliasTasks("old", "new", "m5@host", "drain", dry)
		if err != nil || rep.Skipped != 1 {
			t.Fatalf("dry=%v: %+v, %v", dry, rep, err)
		}
		for _, tr := range rep.Transfers {
			if tr.FromTaskID == "busy" && tr.Outcome != "skipped-leased" {
				t.Fatalf("dry=%v: leased row outcome %q", dry, tr.Outcome)
			}
		}
	}
	if busy, err := s.GetTask("old", "busy"); err != nil || busy.Status != "in-progress" {
		t.Fatalf("leased row moved or changed: %+v %v", busy, err)
	}
	// The fence is in the UPDATE itself: a lease landing after the listing read still holds.
	if tr, err := s.transferTask("old", "busy", "new", "m5@host", "drain"); err != nil || tr.Outcome != "skipped-leased" {
		t.Fatalf("fenced move of a leased row = %+v, %v", tr, err)
	}
	if n := len(transferAudits(t, s)); n != 1 {
		t.Fatalf("%d audit rows, want 1 (the free row only)", n)
	}
	past := s.clock().UTC().Add(-time.Minute).Format(time.RFC3339)
	if _, err := s.exec(`UPDATE tasks SET lease_expires=? WHERE agent='old' AND task_id='busy'`, past); err != nil {
		t.Fatal(err)
	}
	rep, err := s.TransferAliasTasks("old", "new", "m5@host", "drain", false)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("expired lease run = %+v, %v", rep, err)
	}
	if busy, err := s.GetTask("new", "busy"); err != nil || busy.Status != "in-progress" {
		t.Fatalf("expired-lease row = %+v %v; status must not change", busy, err)
	}
}

func TestTransferAliasTasksKeepsBothOnIDCollision(t *testing.T) {
	s := openTestStore(t)
	for _, tk := range []Task{
		{Agent: "new", TaskID: "dup", Subject: "successor's own"},
		{Agent: "new", TaskID: "dup--from-old", Subject: "already suffixed"},
		{Agent: "old", TaskID: "dup", Subject: "alias's"},
		{Agent: "old", TaskID: "child", Subject: "child", BlockedBy: "dup"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	dry, err := s.TransferAliasTasks("old", "new", "m5@host", "drain", true)
	if err != nil || dry.Collisions != 1 {
		t.Fatalf("dry = %+v, %v", dry, err)
	}
	rep, err := s.TransferAliasTasks("old", "new", "m5@host", "drain", false)
	if err != nil || rep.Moved != 2 || rep.Collisions != 1 {
		t.Fatalf("transfer = %+v, %v", rep, err)
	}
	if mine, _ := s.GetTask("new", "dup"); mine.Subject != "successor's own" {
		t.Fatalf("successor row overwritten: %q", mine.Subject)
	}
	if pre, _ := s.GetTask("new", "dup--from-old"); pre.Subject != "already suffixed" {
		t.Fatalf("suffixed row overwritten: %q", pre.Subject)
	}
	moved, err := s.GetTask("new", "dup--from-old-2")
	if err != nil || moved.Subject != "alias's" {
		t.Fatalf("moved collision row = %+v %v", moved, err)
	}
	if child, _ := s.GetTask("new", "child"); child.BlockedBy != "dup--from-old-2" {
		t.Fatalf("child blocked_by %q, want the moved blocker", child.BlockedBy)
	}
	for _, tr := range rep.Transfers {
		if tr.FromTaskID == "dup" && (!tr.Collision || tr.ToTaskID != "dup--from-old-2") {
			t.Fatalf("collision not reported: %+v", tr)
		}
	}
}

// aliasServe serves a backend whose service registry retires "old" into "new".
func aliasServe(t *testing.T) (*SQLiteStore, string) {
	t.Helper()
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	backend.notifyDir = t.TempDir()
	reg := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(reg, []byte(`{"agents":{"new":{},"other":{}},"aliases":{"old":"new"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := Handler(backend, ServerOptions{Token: "t0k", MaxWait: 3 * time.Second, RecipientRegistry: reg})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	for _, tk := range []Task{{Agent: "old", TaskID: "a", Subject: "a"}, {Agent: "other", TaskID: "o", Subject: "o"}} {
		if err := backend.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	return backend, srv.URL
}

func aliasClient(url, token, agent string) *RemoteStore {
	rs := NewRemoteStore(url, token)
	rs.sessionDir, rs.host, rs.agent, rs.threadID = "", "cloud-host", agent, ""
	return rs
}

func TestTransferAliasTasksOverTheWireNeedsSuccessorScope(t *testing.T) {
	backend, url := aliasServe(t)
	for name, scope := range map[string][]string{"alias only": {"old"}, "unrelated": {"other"}} {
		tok, _, err := backend.MintScopedHostToken("cloud-host", name, scope)
		if err != nil {
			t.Fatal(err)
		}
		_, err = aliasClient(url, tok, scope[0]).TransferAliasTasks("old", "new", "x", "drain", false)
		wantLaneScope(t, name, err)
	}
	if left, _ := backend.ListTasks("old"); len(left) != 1 {
		t.Fatal("a refused call moved rows")
	}
	tok, _, err := backend.MintScopedHostToken("cloud-host", "successor-only", []string{"new"})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := aliasClient(url, tok, "new").TransferAliasTasks("old", "new", "forged-actor", "drain", false)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("successor-only scoped session = %+v, %v", rep, err)
	}
	a, _ := backend.GetTask("new", "a")
	if owner := a.Timeline[len(a.Timeline)-1].Owner; owner != "new@cloud-host" {
		t.Fatalf("actor %q is not the authenticated session", owner)
	}
}

func TestTransferAliasTasksOverTheWireOnlyAlongTheServiceRegistry(t *testing.T) {
	backend, url := aliasServe(t)
	rs := aliasClient(url, "t0k", "new") // unscoped operator token
	if _, err := rs.TransferAliasTasks("other", "new", "x", "drain", false); err == nil || !strings.Contains(err.Error(), "not a retired alias") {
		t.Fatalf("non-alias pair: %v", err)
	}
	if o, _ := backend.GetTask("other", "o"); o.Agent != "other" {
		t.Fatal("non-alias row moved")
	}
	dry, err := rs.TransferAliasTasks("old", "new", "x", "drain", true)
	if err != nil || dry.WouldMove != 1 {
		t.Fatalf("operator dry run = %+v, %v", dry, err)
	}
	rep, err := rs.TransferAliasTasks("old", "new", "x", "drain", false)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("operator drain = %+v, %v", rep, err)
	}
}

// The checked-in registry must parse as retired aliases, and carries the codex-finalwishes retirement (#1506).
func TestRetiredAliasesReadsTheCheckedInRegistry(t *testing.T) {
	aliases, err := RetiredAliases(filepath.Join("..", "..", ".agents", "idea-router", "agents.json"))
	if err != nil {
		t.Fatal(err)
	}
	if aliases["codex-finalwishes"] != "claude-finalwishes-m5" {
		t.Fatalf("codex-finalwishes alias = %q", aliases["codex-finalwishes"])
	}
	if aliases["codex-finalwishes-web"] != "claude-finalwishes-m5" {
		t.Fatalf("codex-finalwishes-web alias = %q", aliases["codex-finalwishes-web"])
	}
	bad := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(bad, []byte(`{"agents":{"a":{}},"aliases":{"a":"a","x":"nobody"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RetiredAliases(bad); err == nil {
		t.Fatal("a defective alias map was accepted")
	}
	if _, err := RetiredAliases(""); err == nil {
		t.Fatal("no registry was accepted")
	}
}

// A colliding blocker that stays behind on a live lease holds its dependents back, so none lands
// pointing at the successor's own task of the same id; once the blocker moves, both follow correctly.
func TestTransferAliasTasksHoldsDependentsOfALeasedCollidingBlocker(t *testing.T) {
	s := openTestStore(t)
	for _, tk := range []Task{
		{Agent: "new", TaskID: "dup", Subject: "successor's own"},
		{Agent: "old", TaskID: "dup", Subject: "alias's"},
		{Agent: "old", TaskID: "child", Subject: "child", BlockedBy: "dup"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ClaimTask("old", "dup", "worker-1", "thr-1", 20*time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		rep, err := s.TransferAliasTasks("old", "new", "m5@host", "drain", dry)
		if err != nil || rep.Skipped != 2 || rep.Moved+rep.WouldMove != 0 {
			t.Fatalf("dry=%v: %+v, %v", dry, rep, err)
		}
	}
	if _, err := s.GetTask("new", "child"); err == nil {
		t.Fatal("dependent moved ahead of its leased colliding blocker")
	}
	past := s.clock().UTC().Add(-time.Minute).Format(time.RFC3339)
	if _, err := s.exec(`UPDATE tasks SET lease_expires=? WHERE agent='old' AND task_id='dup'`, past); err != nil {
		t.Fatal(err)
	}
	if rep, err := s.TransferAliasTasks("old", "new", "m5@host", "drain", false); err != nil || rep.Moved != 2 {
		t.Fatalf("after expiry = %+v, %v", rep, err)
	}
	if child, _ := s.GetTask("new", "child"); child.BlockedBy != "dup--from-old" {
		t.Fatalf("child blocked_by %q, want dup--from-old", child.BlockedBy)
	}
}

func TestReverseAliasTasksReturnsRowsFromTheAudit(t *testing.T) {
	s := openTestStore(t)
	for _, tk := range []Task{
		{Agent: "new", TaskID: "dup", Subject: "successor's own", ResponsibleParty: "new"},
		{Agent: "old", TaskID: "dup", Subject: "alias's", ResponsibleParty: "old"},
		{Agent: "old", TaskID: "child", Subject: "child", BlockedBy: "dup", ResponsibleParty: "owner"},
		{Agent: "old", TaskID: "busy", Subject: "busy"},
	} {
		if err := s.AddTask(tk); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.exec(`INSERT INTO state(key,value) VALUES(?,?)`, receiptKey("old", "dup"), `{"kind":"pr"}`); err != nil {
		t.Fatal(err)
	}
	if rep, err := s.TransferAliasTasks("old", "new", "m5@host", "drain", false); err != nil || rep.Moved != 3 {
		t.Fatalf("forward = %+v, %v", rep, err)
	}
	if _, err := s.ClaimTask("new", "busy", "worker-2", "thr-2", 20*time.Minute); err != nil {
		t.Fatal(err)
	}
	dry, err := s.ReverseAliasTasks("old", "new", "m5@host", "undo", true)
	if err != nil || dry.WouldMove != 2 || dry.Skipped != 1 {
		t.Fatalf("reverse dry run = %+v, %v", dry, err)
	}
	if left, _ := s.ListTasks("old"); len(left) != 0 {
		t.Fatal("reverse dry run moved rows")
	}
	rep, err := s.ReverseAliasTasks("old", "new", "m5@host", "undo", false)
	if err != nil || rep.Moved != 2 || rep.Skipped != 1 {
		t.Fatalf("reverse = %+v, %v", rep, err)
	}
	dup, err := s.GetTask("old", "dup")
	if err != nil || dup.Subject != "alias's" || dup.ResponsibleParty != "old" || dup.Status != "pending" {
		t.Fatalf("reversed collision row = %+v, %v", dup, err)
	}
	if !strings.HasPrefix(dup.Timeline[len(dup.Timeline)-1].Label, "transferredBack to old/dup") {
		t.Fatalf("no transferredBack entry: %+v", dup.Timeline)
	}
	if child, _ := s.GetTask("old", "child"); child.BlockedBy != "dup" || child.ResponsibleParty != "owner" {
		t.Fatalf("reversed child = blocked_by %q responsible %s", child.BlockedBy, child.ResponsibleParty)
	}
	if mine, _ := s.GetTask("new", "dup"); mine.Subject != "successor's own" || mine.ResponsibleParty != "new" {
		t.Fatalf("successor's own row touched: %+v", mine)
	}
	var restoredWake int
	if err := s.db.QueryRow(`SELECT count(*) FROM wake_events WHERE agent='old' AND source_kind='ledger_task' AND source_id='dup' AND status='pending' AND reason='retired-alias task transferred; inspect durable task row'`).Scan(&restoredWake); err != nil {
		t.Fatal(err)
	}
	if restoredWake != 1 {
		t.Fatalf("reverse transfer created %d durable wake(s) for restored open task, want 1", restoredWake)
	}
	if busy, err := s.GetTask("new", "busy"); err != nil || busy.Status != "in-progress" {
		t.Fatalf("leased row reversed: %+v %v", busy, err)
	}
	if _, ok, _ := s.GetState(receiptKey("old", "dup")); !ok {
		t.Fatal("receipt did not come back")
	}
	events, _ := s.TaskLeaseEventsSince("old", "", "2000-01-01T00:00:00Z")
	n := 0
	for _, e := range events {
		if e.Op == TaskTransferReverseOp {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d reverse audit rows, want 2", n)
	}
	// The successor reuses a freed id: a second reverse must not take its new row.
	if err := s.AddTask(Task{Agent: "new", TaskID: "child", Subject: "successor reused the id"}); err != nil {
		t.Fatal(err)
	}
	again, err := s.ReverseAliasTasks("old", "new", "m5@host", "undo", false)
	if err != nil || again.Moved != 0 || again.Skipped != 1 {
		t.Fatalf("second reverse = %+v, %v", again, err)
	}
	if reused, err := s.GetTask("new", "child"); err != nil || reused.Subject != "successor reused the id" {
		t.Fatalf("successor's reused id taken: %+v %v", reused, err)
	}
	// Forward again re-transfers, and a later reverse follows the newest audit.
	if rep, err := s.TransferAliasTasks("old", "new", "m5@host", "again", false); err != nil || rep.Moved != 2 {
		t.Fatalf("re-forward = %+v, %v", rep, err)
	}
}

func TestReverseAliasTasksOverTheWireNeedsScopeAndRegistry(t *testing.T) {
	backend, url := aliasServe(t)
	if _, err := aliasClient(url, "t0k", "new").TransferAliasTasks("old", "new", "x", "drain", false); err != nil {
		t.Fatal(err)
	}
	tok, _, err := backend.MintScopedHostToken("cloud-host", "successor only", []string{"new"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := aliasClient(url, "t0k", "new").ReverseAliasTasks("other", "new", "x", "undo", false); err == nil || !strings.Contains(err.Error(), "not a retired alias") {
		t.Fatalf("reverse off the registry: %v", err)
	}
	rep, err := aliasClient(url, tok, "new").ReverseAliasTasks("old", "new", "forged", "undo", false)
	if err != nil || rep.Moved != 1 {
		t.Fatalf("successor-scoped reverse = %+v, %v", rep, err)
	}
	a, _ := backend.GetTask("old", "a")
	if owner := a.Timeline[len(a.Timeline)-1].Owner; owner != "new@cloud-host" {
		t.Fatalf("reverse actor %q is not the authenticated session", owner)
	}
}
