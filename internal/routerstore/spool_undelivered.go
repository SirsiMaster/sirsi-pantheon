package routerstore

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
)

// A held write the service refused is parked in failed/ (root/relay-owned) and
// the lane is never told. The relay therefore remembers a short notice per lane
// and attaches that lane's own notices to every response it publishes to it; the
// lane CLI prints them once per process to stderr. Notification only: the
// relay never re-signs or re-sends, and lanes get no access to failed/.
const (
	undeliveredMax = 20             // newest notices kept per lane
	undeliveredTTL = 24 * time.Hour // notices older than this are dropped
	noticeTextMax  = 120            // recipient/title are printed by the lane CLI
)

// UndeliveredNotice describes one held request the service refused on retry,
// or (Unknown, Status 0) one whose outcome on retry could not be established.
type UndeliveredNotice struct {
	ID     string    `json:"id"`
	Method string    `json:"method"`
	At     time.Time `json:"at"`
	Status int       `json:"status"`
	To     string    `json:"to,omitempty"`    // SendGuarded only
	Title  string    `json:"title,omitempty"` // SendGuarded only
	// Unknown notices are published as "unconfirmed", never "undelivered": an
	// older lane CLI would print them as NOT delivered.
	Unknown bool `json:"unknown,omitempty"`
}

// cleanNoticeText strips control and format characters (a terminal could act on
// them) and caps the text at noticeTextMax characters.
func cleanNoticeText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > noticeTextMax {
		s = string(r[:noticeTextMax])
	}
	return s
}

func (rl *Relay) clock() time.Time {
	if rl.now != nil {
		return rl.now()
	}
	return time.Now()
}

// recordUndelivered remembers that a held request was refused, or with status 0
// that its outcome is unknown. Callers run it only AFTER trying to park the
// envelope in failed/ (crash order: a crash between the two loses the notice,
// never invents one). The lane's live notices are then
// saved to disk (spool_undelivered_store.go); a failed save is logged only.
func (rl *Relay) recordUndelivered(agent, id string, req spoolRequest, status int) {
	n := UndeliveredNotice{ID: cleanNoticeText(id), Method: cleanNoticeText(req.Method), At: rl.clock().UTC(), Status: status, Unknown: status == 0}
	if req.Method == "SendGuarded" {
		var w wireRequest
		var a struct{ To, Title string }
		if json.Unmarshal(req.Body, &w) == nil && len(w.Args) > 0 && json.Unmarshal(w.Args[0], &a) == nil {
			n.To, n.Title = cleanNoticeText(a.To), cleanNoticeText(a.Title)
		}
	}
	rl.noticeMu.Lock()
	defer rl.noticeMu.Unlock()
	if rl.notices == nil {
		rl.notices = map[string][]UndeliveredNotice{}
	}
	list := append(rl.liveNoticesLocked(agent), n)
	if len(list) > undeliveredMax {
		list = list[len(list)-undeliveredMax:]
	}
	rl.notices[agent] = list
	if err := rl.saveNotices(agent, list); err != nil && rl.Log != nil {
		rl.Log.Warn("relay: undelivered notice kept in memory only; could not be saved", "lane", agent, "err", err)
	}
}

func (rl *Relay) liveNoticesLocked(agent string) []UndeliveredNotice {
	if len(rl.notices[agent]) == 0 {
		return nil
	}
	cutoff := rl.clock().Add(-undeliveredTTL)
	kept := rl.notices[agent][:0:0]
	for _, n := range rl.notices[agent] {
		if n.At.After(cutoff) {
			kept = append(kept, n)
		}
	}
	rl.notices[agent] = kept
	return kept
}

// noticesFor returns a copy of that lane's own live notices, never another lane's.
func (rl *Relay) noticesFor(agent string) []UndeliveredNotice {
	rl.noticeMu.Lock()
	defer rl.noticeMu.Unlock()
	return append([]UndeliveredNotice(nil), rl.liveNoticesLocked(agent)...)
}

// ---- lane (client) side: collected from responses, read by the CLI layer ----

var undeliveredSink struct {
	mu      sync.Mutex
	seen    map[string]bool
	pending []UndeliveredNotice
}

// NoteUndelivered queues notices from a response, once per id per process (the
// spool client calls it for every response; exported so CLI tests can seed it).
func NoteUndelivered(ns []UndeliveredNotice) {
	if len(ns) > undeliveredMax {
		ns = ns[len(ns)-undeliveredMax:]
	}
	undeliveredSink.mu.Lock()
	defer undeliveredSink.mu.Unlock()
	if undeliveredSink.seen == nil {
		undeliveredSink.seen = map[string]bool{}
	}
	for _, n := range ns {
		if n.ID == "" || undeliveredSink.seen[n.ID] {
			continue
		}
		undeliveredSink.seen[n.ID] = true
		n.ID, n.Method, n.To, n.Title = cleanNoticeText(n.ID), cleanNoticeText(n.Method), cleanNoticeText(n.To), cleanNoticeText(n.Title)
		undeliveredSink.pending = append(undeliveredSink.pending, n)
	}
}

// TakeUndeliveredNotices returns and clears the notices this process has not
// reported yet. It never changes a Store signature or any call's result.
func TakeUndeliveredNotices() []UndeliveredNotice {
	undeliveredSink.mu.Lock()
	defer undeliveredSink.mu.Unlock()
	out := undeliveredSink.pending
	undeliveredSink.pending = nil
	return out
}

// FormatUndelivered renders the warning the lane CLI prints to stderr.
func FormatUndelivered(ns []UndeliveredNotice) string {
	var refused, unknown []UndeliveredNotice
	for _, n := range ns {
		if n.Unknown {
			unknown = append(unknown, n)
		} else {
			refused = append(refused, n)
		}
	}
	var b strings.Builder
	section := func(head, tail string, list []UndeliveredNotice) {
		if len(list) == 0 {
			return
		}
		fmt.Fprintf(&b, head, len(list))
		for _, n := range list {
			fmt.Fprintf(&b, "  %s %s", n.At.Local().Format("2006-01-02 15:04"), n.Method)
			if n.To != "" || n.Title != "" {
				fmt.Fprintf(&b, " to %s %q", n.To, n.Title)
			}
			fmt.Fprintf(&b, " (id %s)", n.ID)
			if n.Status != 0 {
				fmt.Fprintf(&b, " refused with HTTP %d", n.Status)
			}
			b.WriteString("\n")
		}
		b.WriteString(tail)
	}
	section("⚠ %d message(s) from this lane were NOT delivered (the router was unreachable and the request expired):\n",
		"Check, then send again.\n", refused)
	section("⚠ %d message(s) from this lane have an UNKNOWN outcome: each may or may not have arrived.\n",
		"Check before sending again.\n", unknown)
	return b.String()
}
