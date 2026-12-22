package routerstore

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// itemTask adds a task for lane commissioned by req and claims it.
func itemTask(t *testing.T, s *SQLiteStore, id string) string {
	t.Helper()
	if err := s.AddTask(Task{Agent: "lane", TaskID: id, Subject: "review " + id, CommissionedBy: "req"}); err != nil {
		t.Fatal(err)
	}
	l, err := s.ClaimTask("lane", id, "w", "thr-"+id, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return l.Token
}

func send(t *testing.T, s *SQLiteStore, from, to, title, typ, body string) string {
	t.Helper()
	id, err := s.Send(from, to, title, typ, body)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRouterItemReceipt(t *testing.T) {
	for _, tc := range []struct {
		name string
		item func(*SQLiteStore) string // returns the item id
		want error                     // nil = completes
		msg  string                    // substring the refusal must carry
	}{
		{"response to the requester", func(s *SQLiteStore) string {
			return send(t, s, "lane", "req", "RESPONSE: review", "decision", "RESPONSE to your request (your item x1, closed)")
		}, nil, ""},
		{"item from another agent", func(s *SQLiteStore) string {
			return send(t, s, "someone-else", "req", "RESPONSE: review", "decision", "x")
		}, ErrReceiptInvalid, "is from someone-else, not lane"},
		{"nonexistent item", func(*SQLiteStore) string { return "20200101-000000" }, ErrReceiptInvalid, "no router item"},
		{"still-open plain request", func(s *SQLiteStore) string {
			return send(t, s, "lane", "req", "please look", "proposal", "x")
		}, ErrReceiptInvalid, "not a response"},
		{"dead-lettered response", func(s *SQLiteStore) string {
			id := send(t, s, "lane", "req", "RESPONSE: review", "decision", "x")
			it, _ := s.Get(id)
			it.Status = StatusDeadLetter
			if err := s.Put(it); err != nil {
				t.Fatal(err)
			}
			return id
		}, ErrReceiptInvalid, "dead letter"},
		{"response unrelated to the task", func(s *SQLiteStore) string {
			return send(t, s, "lane", "stranger", "RESPONSE: other", "decision", "RESPONSE to your request (your item nope, closed)")
		}, ErrReceiptInvalid, "not tied to task"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			tok := itemTask(t, s, "t")
			id := tc.item(s)
			err := s.CompleteTaskLease("lane", "t", tok, "router:"+id)
			got, _ := s.GetTask("lane", "t")
			if tc.want != nil {
				if !errors.Is(err, tc.want) || got.Status == "done" || !strings.Contains(err.Error(), tc.msg) {
					t.Fatalf("err=%v status=%s, want %v containing %q and not done", err, got.Status, tc.want, tc.msg)
				}
				return
			}
			if err != nil || got.Status != "done" || got.ResultRef != "router:"+id {
				t.Fatalf("err=%v status=%s ref=%q", err, got.Status, got.ResultRef)
			}
		})
	}
}

// The strongest link: the response names a request the router itself converted
// into this very task, even though it is addressed to a third party.
func TestRouterItemReceiptViaConvertLink(t *testing.T) {
	s := openTestStore(t)
	req := send(t, s, "req", "lane", "review please", "proposal", "read only")
	if _, err := s.ConvertItemToTask(req, "lane", "conv", "lane@m1"); err != nil {
		t.Fatal(err)
	}
	// Move commissioned_by away so only the convert link can tie the item.
	if _, err := s.exec(`UPDATE tasks SET commissioned_by='lane' WHERE agent='lane' AND task_id='conv';`); err != nil {
		t.Fatal(err)
	}
	tok, err := s.ClaimTask("lane", "conv", "w", "thr-conv", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resp := send(t, s, "lane", "other", "RESPONSE: review", "decision", "RESPONSE to your request (your item "+req+", closed with this as the Result).")
	if err := s.CompleteTaskLease("lane", "conv", tok.Token, "router:"+resp); err != nil {
		t.Fatal(err)
	}
	// One receipt proves one task.
	tok2 := itemTask(t, s, "second")
	if err := s.CompleteTaskLease("lane", "second", tok2, "router:"+resp); !errors.Is(err, ErrReceiptInvalid) {
		t.Fatalf("reuse: %v", err)
	}
}

// A lane that ADDED the task by hand (task id == the request id) after it had
// already answered: tied by the answered request, which must be addressed to the lane.
func TestRouterItemReceiptViaAnsweredRequestManualTask(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reqTo    string
		respBody func(req string) string
		noReq    bool
		wantErr  bool
	}{
		{"request addressed to the lane", "lane", func(r string) string { return "RESPONSE (your item " + r + ", closed)" }, false, false},
		{"request addressed to another agent", "other", func(r string) string { return "RESPONSE (your item " + r + ", closed)" }, false, true},
		{"response names a different item", "lane", func(string) string { return "RESPONSE (your item some-other-item, closed)" }, false, true},
		{"request does not exist", "lane", func(r string) string { return "RESPONSE (your item " + r + ", closed)" }, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			req := "20261222-020612-req-lane-x"
			if !tc.noReq {
				req = send(t, s, "req", tc.reqTo, "review please", "proposal", "read only")
			}
			// manual task: id == request id, commissioned by the lane itself, no convert link
			if err := s.AddTask(Task{Agent: "lane", TaskID: req, Subject: "review", CommissionedBy: "lane"}); err != nil {
				t.Fatal(err)
			}
			tok, err := s.ClaimTask("lane", req, "w", "thr-m", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			resp := send(t, s, "lane", "stranger", "RESPONSE: review", "decision", tc.respBody(req))
			err = s.CompleteTaskLease("lane", req, tok.Token, "router:"+resp)
			if tc.wantErr {
				if !errors.Is(err, ErrReceiptInvalid) || !strings.Contains(err.Error(), "not tied to task") {
					t.Fatalf("err=%v, want ErrReceiptInvalid not tied", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A manual task named by the SHORT tail of the request id is tied only at a "-"
// boundary, only when the request is addressed to the lane, and never for a tiny id.
func TestRouterItemReceiptViaAnsweredRequestShortSuffixTask(t *testing.T) {
	for _, tc := range []struct {
		name, reqID, reqTo, task string
		wantErr                  bool
	}{
		{"short suffix id", "20261221-100000-sirsi-hardware-admin-rpa-links-81c89808", "lane", "rpa-links-81c89808", false},
		{"suffix but request to another agent", "20261221-100000-sirsi-hardware-admin-rpa-links-81c89808", "other", "rpa-links-81c89808", true},
		{"suffix not at a dash boundary", "20261221-100000-xrpa-links-81c89808", "lane", "rpa-links-81c89808", true},
		{"too short task id", "20261221-100000-x-a-b", "lane", "x-a-b", true},
		{"long id without a dash", "20261221-100000-abcdefghijklmnop", "lane", "abcdefghijklmnop", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			if err := s.Put(Item{ID: tc.reqID, From: "req", To: tc.reqTo, Title: "review please", Type: "proposal", Status: "open", Opened: time.Now().UTC().Format(time.RFC3339)}); err != nil {
				t.Fatal(err)
			}
			if err := s.AddTask(Task{Agent: "lane", TaskID: tc.task, Subject: "review", CommissionedBy: "lane"}); err != nil {
				t.Fatal(err)
			}
			tok, err := s.ClaimTask("lane", tc.task, "w", "thr-s", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			resp := send(t, s, "lane", "stranger", "RESPONSE: review", "decision", "RESPONSE (your item "+tc.reqID+", closed)")
			err = s.CompleteTaskLease("lane", tc.task, tok.Token, "router:"+resp)
			if tc.wantErr {
				if !errors.Is(err, ErrReceiptInvalid) || !strings.Contains(err.Error(), "not tied to task") {
					t.Fatalf("err=%v, want ErrReceiptInvalid not tied", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRecheckReopensWhenRouterItemReceiptIsFalse(t *testing.T) {
	s := openTestStore(t)
	tok := itemTask(t, s, "t")
	id := send(t, s, "lane", "req", "RESPONSE: review", "decision", "x")
	if err := s.CompleteTaskLease("lane", "t", tok, "router:"+id); err != nil {
		t.Fatal(err)
	}
	if out, err := s.RecheckTaskReceipts(0); err != nil || len(out) != 1 || out[0].Reopened {
		t.Fatalf("clean recheck: %+v %v", out, err)
	}
	it, _ := s.Get(id)
	it.From = "someone-else"
	if err := s.Put(it); err != nil {
		t.Fatal(err)
	}
	out, err := s.RecheckTaskReceipts(0)
	if err != nil || len(out) != 1 || !out[0].Reopened {
		t.Fatalf("false recheck: %+v %v", out, err)
	}
	if got, _ := s.GetTask("lane", "t"); got.Status != "pending" {
		t.Fatalf("status %s, want pending", got.Status)
	}
}
