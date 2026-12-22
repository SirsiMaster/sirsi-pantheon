package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
)

// Inform-only visibility of sibling sessions under one agent id. Several live
// sessions can share an id; each registers its own thread, and on 2026-12-21
// three lanes collided because none knew a sibling was doing related work.
// Every lookup here fails silently: any error means no line, never a changed
// exit code or normal output.

const sameIDCap = 5

// sameIDThreads returns the other live threads of agent plus the calling
// session's own thread id ("" when it cannot be resolved). Test seam.
var sameIDThreads = func(agent string) ([]*router.Thread, string, error) {
	repoRoot, err := router.FindRepoRoot()
	if err != nil {
		return nil, "", err
	}
	reg, err := router.LoadLiveThreadRegistry(filepath.Join(repoRoot, ".agents", "idea-router"))
	if err != nil {
		return nil, "", err
	}
	now := time.Now().UTC()
	var out []*router.Thread
	for _, t := range reg.SortedThreads() {
		if t.AgentID != agent || t.Status.IsTerminal() || t.Status == router.ThreadStatusQuarantined ||
			router.EffectiveStale(t, now, router.DefaultThreadStaleAfter) {
			continue
		}
		out = append(out, t)
	}
	return out, router.ReadSessionThreadMarker(router.CurrentSessionID()), nil
}

func capList(parts []string) string {
	if len(parts) > sameIDCap {
		return strings.Join(parts[:sameIDCap], ", ") + fmt.Sprintf(", +%d more", len(parts)-sameIDCap)
	}
	return strings.Join(parts, ", ")
}

func sameIDLine(agent string, ts []*router.Thread, self string) string {
	var parts []string
	for _, t := range ts {
		if t.ThreadID == self {
			continue
		}
		short := t.ThreadID
		if len(short) > 12 {
			short = short[:12]
		}
		ws, host := t.Workstream, t.Host
		if ws == "" {
			ws = "-"
		}
		if host == "" {
			host = "-"
		}
		parts = append(parts, fmt.Sprintf("%s (%s, host %s)", short, ws, host))
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("Also live as %s: %s\n", agent, capList(parts))
}

func printSameIDThreads(w io.Writer, agent string) {
	ts, self, err := sameIDThreads(agent)
	if err != nil {
		return
	}
	if line := sameIDLine(agent, ts, self); line != "" {
		_, _ = io.WriteString(w, line)
	}
}

// maatHolderReservations lists the holder's active reservations. Test seam.
var maatHolderReservations = func(l *schedule.Ledger, holder string) ([]schedule.Reservation, error) {
	rows, err := l.Status("")
	if err != nil {
		return nil, err
	}
	var out []schedule.Reservation
	for _, r := range rows {
		if r.Holder == holder && r.Status == schedule.StatusActive {
			out = append(out, r)
		}
	}
	return out, nil
}

func printOtherReservations(w io.Writer, l *schedule.Ledger, holder, selfID string) {
	rows, err := maatHolderReservations(l, holder)
	if err != nil {
		return
	}
	var parts []string
	for _, r := range rows {
		if r.ID == selfID {
			continue
		}
		work := r.Work
		if work == "" {
			work = "-"
		}
		parts = append(parts, fmt.Sprintf("%s (%s, %s)", r.ID, r.Resource, work))
	}
	if len(parts) > 0 {
		_, _ = fmt.Fprintf(w, "Also holding as %s: %s\n", holder, capList(parts))
	}
}
