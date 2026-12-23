package routerstore

import (
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// Auto-close of cited items (Ra, 2026-12-02). Lanes ANSWER messages but never
// close them, so inboxes saturate at RecipientHaltAt. When X sends a message
// that cites an open item addressed TO X, that item is closed as an ack
// ("auto-closed: answered by <new id>"; a later real answer replaces that
// note, see CloseItem). Runs inside SendGuarded, so the local
// SQLite store, the Postgres-backed service and every remote client share it;
// a service deploy activates it with no Mac release.
//
// Strong citation: the full item id, or its YYYYMMDD-HHMMSS prefix as a token.
// Weak citation: the bare HHMMSS stamp as a token (not inside a longer digit
// run), honored only when the new message is addressed to the item's sender
// (a reply) and the item opened before it.

// MaxAutoClosesPerSend bounds one send's closes.
const MaxAutoClosesPerSend = 50

// WeakCitationWindow bounds a bare-HHMMSS citation: only items opened within
// this long before the citing message match (HHMMSS repeats daily). Strong
// citations are unbounded.
const WeakCitationWindow = 72 * time.Hour

const idStampLayout = "20060102-150405"

// AutoCloseTypes are the item types an ack close is legitimate for. `router
// close --ack` skips the ADR-037 proof gate for ANY item (that gate is a
// per-repo contract, not a per-type rule), so the type list is our own line:
// conversational types only. An untyped item ("") is a plain work request that
// needs a completion record, so it is never auto-closed. Typed-only is also
// cheap: Ra measured only ~4% of items since 11-15 untyped (decision 4395,
// review 2993, proposal 475, untyped 325), so excluding them gives up little
// and is the safer default. A var so Ra can widen it in one line.
var AutoCloseTypes = map[string]bool{"proposal": true, "review": true, "decision": true}

var autoCloseLog = log.Printf

// An auto-close is the router's guess that a citing message answered the item,
// so a real answer may still replace the note, once. CloseItem and `router
// respond` share this rule.
const (
	autoClosedPrefix = "auto-closed: answered by "
	beforeAnswer     = "\n\nBefore this answer: "
)

// AutoClosed reports whether an item's result is still the auto-close note.
func AutoClosed(result string) bool { return strings.HasPrefix(result, autoClosedPrefix) }

// Answered reports whether a real result has already replaced an auto-close note.
func Answered(result string) bool { return strings.Contains(result, beforeAnswer+autoClosedPrefix) }

var (
	reStrong = regexp.MustCompile(`\d{8}-\d{6}`)
	reStamp  = regexp.MustCompile(`^\d{8}-\d{6}`)
	reWeak   = regexp.MustCompile(`(?:^|\D)(\d{6})(?:\D|$)`)
)

// citeToken reports whether text holds tok bounded by non-alphanumerics (a
// following '-' is allowed: "YYYYMMDD-HHMMSS-slug-prefix" still cites the stamp).
func citeToken(text, tok string) bool {
	for i := 0; ; {
		j := strings.Index(text[i:], tok)
		if j < 0 {
			return false
		}
		a, b := i+j, i+j+len(tok)
		if (a == 0 || !isAlnum(text[a-1])) && (b == len(text) || !isAlnum(text[b])) {
			return true
		}
		i = a + 1
	}
}

// autoCloseCited closes X's open items cited by the message newID (sent by
// r.From). Best-effort: it never returns an error and never panics out, because
// the send it follows has already committed.
func (s *SQLiteStore) autoCloseCited(r SendReq, newID string) {
	defer func() {
		if p := recover(); p != nil {
			autoCloseLog("routerstore: auto-close after %s panicked: %v", newID, p)
		}
	}()
	if work.IsOwnerRecipient(r.From) {
		return
	}
	text := r.Title + "\n" + r.Instructions
	if !reStrong.MatchString(text) && !reWeak.MatchString(text) {
		return // nothing that could cite an item; skip the query on the hot path
	}
	if !reStamp.MatchString(newID) {
		return
	}
	newStamp := newID[:15]
	items, err := s.Inbox(r.From)
	if err != nil {
		autoCloseLog("routerstore: auto-close after %s: inbox %s: %v", newID, r.From, err)
		return
	}
	// Strip full stamps so their HHMMSS half is not also read as a weak citation.
	weakText := reStrong.ReplaceAllString(text, " ")
	weak := map[string]bool{}
	for _, m := range reWeak.FindAllStringSubmatch(weakText, -1) {
		weak[m[1]] = true
	}
	closed := 0
	for _, it := range items {
		if closed >= MaxAutoClosesPerSend {
			break
		}
		if it.ID == newID || it.To != r.From || it.Status != "open" ||
			work.IsOwnerRecipient(it.To) || !AutoCloseTypes[it.Type] || !reStamp.MatchString(it.ID) {
			continue
		}
		stamp := it.ID[:15] // YYYYMMDD-HHMMSS
		cited := strings.Contains(text, it.ID) || citeToken(text, stamp)
		if !cited && r.To == it.From && weak[stamp[9:]] && stamp < newStamp {
			// Id stamps come from the one store clock and sort lexically: strictly
			// earlier than the reply, and within the weak window.
			o, e1 := time.Parse(idStampLayout, stamp)
			n, e2 := time.Parse(idStampLayout, newStamp)
			cited = e1 == nil && e2 == nil && n.Sub(o) <= WeakCitationWindow
		}
		if !cited {
			continue
		}
		if err := s.CloseItem(it.ID, autoClosedPrefix+newID); err != nil {
			autoCloseLog("routerstore: auto-close %s (answered by %s): %v", it.ID, newID, err)
			continue
		}
		closed++
	}
}
