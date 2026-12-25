package router

// A session that put a question card on screen does nothing until a person
// answers it, and fires no hook or heartbeat meanwhile. The lane's wake loop, on
// the same Mac, sees it in the session transcript. Only the fact, the lane and
// the time ever leave: the transcript types below have no field for any text.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
)

const (
	askWaitAfter  = 5 * time.Minute
	askCheckEvery = time.Minute
	askTailBytes  = 1 << 20
	// routerAuthority receives the notice.
	routerAuthority = "ra"
)

var askSessionID = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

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
	var message string // the assistant message that holds the card
	lines := bufio.NewScanner(io.LimitReader(f, askTailBytes))
	lines.Buffer(nil, askTailBytes+1)
	for lines.Scan() {
		var line struct {
			Type      string    `json:"type"`
			Sidechain bool      `json:"isSidechain"`
			Timestamp time.Time `json:"timestamp"`
			Message   struct {
				ID      string          `json:"id"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(lines.Bytes(), &line) != nil || line.Sidechain {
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
			case b.Type == "tool_use" && b.Name == "AskUserQuestion":
				id, since, message = b.ID, line.Timestamp, line.Message.ID
			case b.Type == "tool_result" && b.ToolUseID == id:
				id = ""
			}
		}
	}
	if lines.Err() != nil || id == "" || since.IsZero() {
		return "", time.Time{}
	}
	return id, since
}

// askWatch is one wake loop's view of its lane's question cards.
type askWatch struct {
	checked time.Time
	since   time.Time // oldest card waiting longer than askWaitAfter; zero if none
}

// look refreshes the view at most once a minute, sends one notice per card and
// returns since when the lane has been waiting.
func (w *askWatch) look(b wakeLaneBinding, now time.Time) time.Time {
	if now.Sub(w.checked) < askCheckEvery {
		return w.since
	}
	w.checked, w.since = now, time.Time{}
	var reg *ThreadRegistry
	var err error
	if b.store == nil {
		reg, err = LoadLiveThreadRegistry(b.root)
	} else {
		reg, err = loadThreadRegistryStoreContextWithImport(context.Background(), b.root, b.store, false)
	}
	home, herr := os.UserHomeDir()
	if err != nil || herr != nil {
		return w.since
	}
	for _, t := range reg.SortedThreads() {
		if t.AgentID != b.thread.AgentID || t.Surface != surfaceClaude || t.Status.IsTerminal() || t.Status.IsParked() ||
			!askSessionID.MatchString(t.SessionID) || !SameMachine(t.MachineID, MachineID()) ||
			(t.PID > 0 && t.StartTime != "" && PIDStartTimeOf(t.PID) != t.StartTime) {
			continue
		}
		found, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", t.SessionID+".jsonl"))
		for _, path := range found {
			id, since := pendingAsk(path)
			if id == "" || now.Sub(since) <= askWaitAfter {
				continue
			}
			if w.since.IsZero() || since.Before(w.since) {
				w.since = since
			}
			if err := notifyAsk(b, id, since); err != nil {
				log.Printf("wake-loop %s: question-card notice not sent: %v", b.thread.AgentID, err)
			}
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
