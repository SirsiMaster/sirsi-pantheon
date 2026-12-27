package router

// A session that put a question card on screen does nothing until a person
// answers it, and fires no hook or heartbeat meanwhile. The lane's wake loop, on
// the same Mac, sees it in the session transcript. Only the fact, the lane and
// the time ever leave: the transcript types below have no field for any text.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
)

const (
	askWaitAfter = 5 * time.Minute
	// An older card was left on screen by an app that has since been closed.
	askForgetAfter = 24 * time.Hour
	askCheckEvery  = time.Minute
	askTailBytes   = 1 << 20
	// routerAuthority receives the notice.
	routerAuthority = "ra"
)

// pendingAsk returns the id and time of a question card that is still on screen
// according to the last askTailBytes of the transcript. Anything unreadable or
// unexpected yields no claim.
func pendingAsk(path string) (id string, since time.Time) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", time.Time{}
	}
	f, err := os.Open(path)
	if err != nil {
		return "", time.Time{}
	}
	defer f.Close()
	if _, err := f.Seek(max(0, info.Size()-askTailBytes), io.SeekStart); err != nil {
		return "", time.Time{}
	}
	tail, err := io.ReadAll(io.LimitReader(f, askTailBytes))
	if err != nil || !bytes.Contains(tail, []byte("AskUserQuestion")) {
		return "", time.Time{}
	}
	var message string // the assistant message that holds the card
	for _, raw := range bytes.Split(tail, []byte("\n")) {
		var line struct {
			Type      string    `json:"type"`
			Sidechain bool      `json:"isSidechain"`
			Timestamp time.Time `json:"timestamp"`
			Message   struct {
				ID      string          `json:"id"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &line) != nil || line.Sidechain {
			continue
		}
		if line.Type == "assistant" && line.Message.ID != message {
			id = "" // the conversation moved on, so no card is on screen
		}
		var blocks []struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			Name      string `json:"name"`
			ToolUseID string `json:"tool_use_id"`
		}
		if json.Unmarshal(line.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch {
			case line.Type == "assistant" && b.Type == "tool_use" && b.Name == "AskUserQuestion":
				id, since, message = b.ID, line.Timestamp, line.Message.ID
			case b.Type == "tool_result" && b.ToolUseID == id:
				id = ""
			}
		}
	}
	if id == "" || since.IsZero() {
		return "", time.Time{}
	}
	return id, since
}

type askCardSeen struct {
	id    string
	since time.Time
}

// tailRead is what one transcript said when it last had this size and time.
type tailRead struct {
	size  int64
	mod   time.Time
	id    string
	since time.Time
}

// waitingCards returns, by session id, the cards that this Mac's transcripts
// have had on screen long enough to report. The transcript, not the thread
// registry, says whether a session is still there.
// read carries each transcript's answer between calls: only a changed file is
// read again. Parsing every recent one on every pass was most of a wake loop's
// CPU and memory.
func waitingCards(home string, now time.Time, read map[string]tailRead) map[string]askCardSeen {
	paths, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", "*.jsonl"))
	out := map[string]askCardSeen{}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || now.Sub(info.ModTime()) >= askForgetAfter {
			continue
		}
		r, ok := read[path]
		if !ok || r.size != info.Size() || !r.mod.Equal(info.ModTime()) {
			r = tailRead{size: info.Size(), mod: info.ModTime()}
			r.id, r.since = pendingAsk(path)
			read[path] = r
		}
		id, since := r.id, r.since
		if age := now.Sub(since); id == "" || age <= askWaitAfter || age >= askForgetAfter {
			continue
		}
		session := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		if seen, ok := out[session]; !ok || since.After(seen.since) {
			out[session] = askCardSeen{id, since}
		}
	}
	return out
}

// laneSessions says which of the sessions were ever registered for agentID on
// this machine, whatever became of the registration. A quarantined one is not.
func laneSessions(reg *ThreadRegistry, agentID string, sessions map[string]askCardSeen) map[string]bool {
	mine, parked := map[string]bool{}, map[string]bool{}
	for session := range sessions {
		mine[session] = false
	}
	for _, t := range reg.SortedThreads() {
		if _, ok := sessions[t.SessionID]; !ok || t.AgentID != agentID || t.Surface != surfaceClaude || !SameMachine(t.MachineID, MachineID()) {
			continue
		}
		if t.Status == ThreadStatusQuarantined {
			parked[t.SessionID] = true
		}
		mine[t.SessionID] = !parked[t.SessionID]
	}
	return mine
}

// askWatch is one wake loop's view of its lane's question cards.
type askWatch struct {
	checked time.Time
	since   time.Time       // oldest reportable card; zero if none
	mine    map[string]bool // sessions with a card, and whether they are this lane's
	read    map[string]tailRead
}

// look refreshes the view at most once a minute, sends one notice per card and
// returns since when the lane has been waiting.
func (w *askWatch) look(b wakeLaneBinding, now time.Time) time.Time {
	if now.Sub(w.checked) < askCheckEvery {
		return w.since
	}
	w.checked, w.since = now, time.Time{}
	home, err := os.UserHomeDir()
	if err != nil {
		return w.since
	}
	if w.read == nil {
		w.read = map[string]tailRead{}
	}
	cards := waitingCards(home, now, w.read)
	if len(cards) == 0 {
		w.mine = nil
		return w.since
	}
	// The whole registry history is large, so it is read only when a session
	// has a card that has not been looked up yet.
	for session := range cards {
		if _, known := w.mine[session]; known {
			continue
		}
		var reg *ThreadRegistry
		if b.store == nil {
			reg, err = LoadThreadRegistryReadOnly(b.root)
		} else {
			reg, err = loadThreadRegistryStoreContextWithImport(context.Background(), b.root, b.store, false)
		}
		if err != nil {
			return w.since
		}
		w.mine = laneSessions(reg, b.thread.AgentID, cards)
		break
	}
	for session, card := range cards {
		if !w.mine[session] {
			continue
		}
		if w.since.IsZero() || card.since.Before(w.since) {
			w.since = card.since
		}
		if err := notifyAsk(b, card.id, card.since); err != nil {
			log.Printf("wake-loop %s: question-card notice not sent: %v", b.thread.AgentID, err)
		}
	}
	return w.since
}

// notifyAsk sends the notice for one card once, also across loop restarts.
func notifyAsk(b wakeLaneBinding, card string, since time.Time) error {
	agent := b.thread.AgentID
	stamp := filepath.Join(b.root, "logs", "asked-"+agent+".stamp")
	sent, err := os.ReadFile(stamp)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if strings.Contains("\n"+string(sent), "\n"+card+"\n") {
		return nil
	}
	var f *dispatch.Facade
	if b.store != nil {
		f = dispatch.New(b.root, b.store)
	} else {
		if f, err = dispatch.OpenRoot(b.root); err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
	}
	at := since.UTC().Format(time.RFC3339)
	if _, err := f.Send(agent, routerAuthority, "Waiting for an answer on screen: "+agent+" since "+at, "decision",
		fmt.Sprintf("A session of %s has had a question on screen since %s with no answer. It can only be answered on that screen.", agent, at)); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(stamp), 0o755); err != nil {
		return err
	}
	return os.WriteFile(stamp, append(sent, card+"\n"...), 0o600)
}

// waitingLabel is the lane state text of a lane whose session waits on a card,
// from what the lane's fresh wake loop published.
func waitingLabel(reg *ThreadRegistry, agentID string, now time.Time) string {
	if reg == nil {
		return ""
	}
	var since time.Time
	for _, t := range reg.SortedThreads() {
		if t.AgentID != agentID || t.Lane == nil || t.Lane.AskedSince.IsZero() ||
			t.Status.IsTerminal() || t.Status.IsParked() || now.Sub(t.LastSeenAt) > DefaultThreadStaleAfter {
			continue
		}
		if since.IsZero() || t.Lane.AskedSince.Before(since) {
			since = t.Lane.AskedSince
		}
	}
	if since.IsZero() {
		return ""
	}
	return "WAITING FOR AN ANSWER ON SCREEN since " + since.Local().Format("15:04")
}
