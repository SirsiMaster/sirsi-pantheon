package routerstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Late delivery of a SendGuarded the relay held past its signature window.
//
// When the relay answers a SendGuarded with QUEUED_FOR_RETRY the lane keeps its
// OWN copy of the request arguments (never a signature, session or token) under
// ~/.sirsi/held-sends/<agent>/. If the relay later reports that same id refused
// with 401 (the signature expired, so the service provably did not accept it),
// the lane re-sends the copy ONCE, as itself, with a fresh signature. The relay
// never signs or re-sends; the notice is only the trigger.
//
// A copy is one file whose extension is its state:
//
//	<id>.json     held: saved when queued; the only state that is ever sent
//	<id>.claimed  claimed by exactly one process (hard-link, no replace); a crash
//	              or an unknown outcome leaves it here and it is NEVER auto-sent
//	<id>.done     delivered late, or re-queued under a new id; suppresses repeats
//	              of the same notice
//	<id>.refused  the service refused the re-send; kept for inspection, not retried
//	<id>.expired  older than heldTTL when its notice arrived; not sent
//
// A copy whose request was delivered by the relay's ordinary retry produces no
// notice and is never sent; sweepHeld removes it once it is heldTTL old.
const (
	heldTTL      = undeliveredTTL // matches the relay's notice lifetime
	heldMax      = 20             // files kept per agent
	heldMaxBytes = 1 << 20        // a larger request is not saved
	heldResends  = 5              // re-sends one process attempts
)

var (
	heldIDRe   = regexp.MustCompile(`^[0-9]+-[0-9]+-[0-9a-f]+$`) // spoolTransport.nextID
	queuedIDRe = regexp.MustCompile(`relay: (\S+) QUEUED_FOR_RETRY`)
	refusedRe  = regexp.MustCompile(`HTTP 4\d\d`)
)

type heldSend struct {
	ID    string    `json:"id"`
	Agent string    `json:"agent"`
	Saved time.Time `json:"saved"`
	Req   SendReq   `json:"req"`
	NewID string    `json:"new_id,omitempty"` // .done only
}

func (rs *RemoteStore) heldDir() string {
	if rs.sessionDir == "" || rs.agent == "" {
		return ""
	}
	a := strings.NewReplacer("/", "_", `\`, "_").Replace(rs.agent)
	if a == "." || a == ".." {
		return ""
	}
	return filepath.Join(filepath.Dir(rs.sessionDir), "held-sends", a)
}

// holdCopy saves the lane's own copy of a queued SendGuarded. A failure only
// warns: the call behaves exactly as before.
func (rs *RemoteStore) holdCopy(args []any, msg string) {
	dir := rs.heldDir()
	m := queuedIDRe.FindStringSubmatch(msg)
	if len(args) != 1 || dir == "" || m == nil || !heldIDRe.MatchString(m[1]) {
		return
	}
	req, ok := args[0].(SendReq)
	if !ok {
		return
	}
	h := heldSend{ID: m[1], Agent: rs.agent, Saved: rs.now(), Req: req}
	b, _ := json.Marshal(h)
	err := errors.New("request too large to keep")
	if len(b) <= heldMaxBytes {
		if err = os.MkdirAll(dir, 0o700); err == nil {
			err = os.Chmod(dir, 0o700)
		}
		if err == nil {
			err = writeAtomic(filepath.Join(dir, h.ID+".json"), h, 0o600)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not keep a copy of held message %s for late delivery: %v\n", h.ID, err)
		return
	}
	sweepHeld(dir, rs.now())
}

// sweepHeld removes copies past their useful life and keeps at most heldMax files.
func sweepHeld(dir string, now time.Time) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type f struct {
		p string
		t time.Time
	}
	var keep []f
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil {
			continue
		}
		p := filepath.Join(dir, e.Name())
		ext := filepath.Ext(e.Name())
		age := now.Sub(fi.ModTime())
		switch {
		case ext == ".json" && age > heldTTL, ext == ".done" && age > heldTTL, ext == ".tmp" && age > time.Hour,
			(ext == ".refused" || ext == ".expired") && age > 7*heldTTL:
			_ = os.Remove(p)
		default:
			keep = append(keep, f{p, fi.ModTime()})
		}
	}
	sort.Slice(keep, func(i, j int) bool { return keep[i].t.After(keep[j].t) })
	for i := heldMax; i < len(keep); i++ {
		_ = os.Remove(keep[i].p)
	}
}

// ResendCandidate reports whether a notice may trigger a late re-send: a
// SendGuarded refused with 401, the only proof the service did not accept it.
func ResendCandidate(n UndeliveredNotice) bool {
	return n.Method == "SendGuarded" && n.Status == http.StatusUnauthorized && heldIDRe.MatchString(n.ID)
}

// ResendHeld re-sends this lane's own saved copies named by candidate notices,
// each at most once across processes. It returns the notices that still need the
// "NOT delivered" warning and the lines to print about what it did. It never
// returns an error: every outcome is a line.
func (rs *RemoteStore) ResendHeld(ctx context.Context, ns []UndeliveredNotice) (warn []UndeliveredNotice, lines []string) {
	dir := rs.heldDir()
	sent := 0
	for _, n := range ns {
		if !ResendCandidate(n) || dir == "" {
			warn = append(warn, n)
			continue
		}
		sweepHeld(dir, rs.now())
		base := filepath.Join(dir, n.ID)
		if _, err := os.Stat(base + ".done"); err == nil {
			continue // already delivered late, or re-queued: no repeat warning
		}
		if err := ctx.Err(); err != nil || sent >= heldResends {
			warn = append(warn, n)
			continue
		}
		// Claim: a hard link fails if the target exists, so exactly one process wins.
		if err := os.Link(base+".json", base+".claimed"); err != nil {
			warn = append(warn, n)
			if _, serr := os.Stat(base + ".claimed"); serr == nil {
				lines = append(lines, fmt.Sprintf("message %s was already claimed for re-sending; its outcome is unknown, so it is not re-sent: check before sending again (copy at %s.claimed)", n.ID, base))
			}
			continue
		}
		_ = os.Remove(base + ".json")
		var h heldSend
		b, err := os.ReadFile(base + ".claimed")
		if err != nil || json.Unmarshal(b, &h) != nil || h.ID != n.ID || h.Agent != rs.agent || h.Req.From != rs.agent {
			warn = append(warn, n)
			lines = append(lines, fmt.Sprintf("message %s: saved copy is unreadable or is not this lane's; not re-sent (kept %s.claimed)", n.ID, base))
			continue
		}
		if rs.now().Sub(h.Saved) > heldTTL {
			_ = os.Rename(base+".claimed", base+".expired")
			warn = append(warn, n)
			lines = append(lines, fmt.Sprintf("message %s is older than %s; not re-sent (kept %s.expired)", n.ID, heldTTL, base))
			continue
		}
		sent++
		id, deduped, err := rs.SendGuardedContext(ctx, h.Req)
		switch {
		case err == nil:
			h.NewID = id
			_ = writeAtomic(base+".done", h, 0o600)
			_ = os.Remove(base + ".claimed")
			how := "new item "
			if deduped {
				how = "already present as item "
			}
			lines = append(lines, fmt.Sprintf("delivered late: to %s %q, first sent %s (%s%s)", h.Req.To, h.Req.Title, h.Saved.Local().Format("2006-01-02 15:04"), how, id))
		case strings.Contains(err.Error(), "QUEUED_FOR_RETRY"):
			// do() saved a fresh copy under the relay's new id: recoverable there.
			_ = writeAtomic(base+".done", h, 0o600)
			_ = os.Remove(base + ".claimed")
			lines = append(lines, fmt.Sprintf("re-sent to %s %q; the router is unreachable again and the relay holds it as a new message", h.Req.To, h.Req.Title))
		case definiteRefusal(err):
			_ = os.Rename(base+".claimed", base+".refused")
			warn = append(warn, n)
			lines = append(lines, fmt.Sprintf("re-send of message %s refused: %v", n.ID, err))
		default:
			warn = append(warn, n)
			lines = append(lines, fmt.Sprintf("re-send of message %s: OUTCOME UNKNOWN (%v); it may have been delivered, so check before sending again (copy kept at %s.claimed)", n.ID, err, base))
		}
	}
	return warn, lines
}

// definiteRefusal is true only when the service itself answered no: a known
// refusal or a 4xx. A timeout, transport error or OUTCOME UNKNOWN is not one.
func definiteRefusal(err error) bool {
	for _, s := range sentinelErrors {
		if errors.Is(err, s) {
			return true
		}
	}
	return refusedRe.MatchString(err.Error()) && !strings.Contains(err.Error(), "OUTCOME UNKNOWN")
}
