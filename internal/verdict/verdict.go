// Package verdict is Anubis's go/no-go judge for one path (ADR-121).
//
// A verdict is reached in two stages, in this order:
//
//  1. A deterministic floor that nothing learned can override: protected
//     system paths, the user's personal folders, the never list, recent
//     writes, git-tracked files, and open handles. Any hit is NoGo.
//  2. Authority learned from earlier verdicts by the owner and the owning
//     lanes or applications on the same path pattern (see learn.go). Enough
//     consistent "go" answers make a pattern authorized; one "no-go" stops it.
//
// The package decides and records. It never deletes, moves or runs a cleaner:
// execution stays with the existing cleaner (trash-first) or the owning tool's
// tool-wide commands require separate scope verification and authorization.
package verdict

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Action is the outcome of weighing one path.
type Action string

const (
	Go    Action = "go"    // authorized: may be cleaned
	NoGo  Action = "nogo"  // refused: the floor or a recorded no-go
	Ask   Action = "ask"   // not enough authority yet: ask the owner or owning app
	Defer Action = "defer" // authorized, but its tool is busy right now; retry later
)

// Confidence thresholds (owner mandate 2026-12-19, Ma'at System One shape).
const (
	Threshold          = 0.90
	SensitiveThreshold = 0.98
	RecentWindow       = 24 * time.Hour
)

// personal are $HOME-relative folders that hold the user's own files. Anubis
// never judges anything under them as cleanable, whatever was learned.
var personal = []string{
	"Desktop", "Documents", "Downloads", "Pictures", "Music", "Movies",
	"Library/Mobile Documents", "Library/Mail", "Library/Messages", ".Trash",
	// Shared build state and Sirsi's own state: a recorded go must never reach them.
	"go/pkg/mod", ".sirsi",
}

// Verdict is the judgment on one path, with the reason that decided it.
type Verdict struct {
	Path       string  `json:"path"`
	Action     Action  `json:"action"`
	Reason     string  `json:"reason"`
	Pattern    string  `json:"pattern,omitempty"`
	Owner      string  `json:"owner,omitempty"`
	Confidence float64 `json:"confidence"`
	Threshold  float64 `json:"threshold"`
	Native     string  `json:"native,omitempty"` // reserved; no tool-wide command is authorized
	Advisory   string  `json:"advisory,omitempty"`
}

// Probe holds every host read Weigh performs (Rule A16). Fields are per
// instance, so tests inject fakes without package-level state (Rule A21).
type Probe struct {
	Home        string
	Now         func() time.Time
	Validate    func(path string) error              // protected-path check
	Resolve     func(path string) (string, error)    // symlink-resolved real path
	Contains    func(path string) error              // error if anything under path is protected
	NewestWrite func(path string) (time.Time, error) // newest mtime, or error if traversal incomplete
	GitTracked  func(path string) bool               // any tracked file at or under path
	InUse       func(path string) bool               // open handle at or anywhere under the path
	Running     func(pattern string) bool            // a process matching pattern is running
}

// Weigh judges one path. sensitive raises the threshold to 0.98.
func Weigh(path string, s *Store, p Probe, sensitive bool) Verdict {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Verdict{Path: path, Action: NoGo, Reason: "cannot resolve path: " + err.Error()}
	}
	norm := Normalize(abs, p.Home)
	v := Verdict{Path: abs, Threshold: Threshold}
	if sensitive {
		v.Threshold = SensitiveThreshold
	}
	var matchedTools []Native
	if native, ok := NativeFor(norm); ok {
		matchedTools = append(matchedTools, native)
		v.Advisory = "Tool cleaner scope is unverified and may extend beyond this path; this verdict does not authorize a tool-wide cleaner."
	}

	// Stage 1: the floor.
	if err := p.Validate(abs); err != nil {
		return refuse(v, "protected path: "+err.Error())
	}
	// The path as the filesystem sees it: a link to protected, personal or
	// never-listed material is judged by its target.
	real, err := p.Resolve(abs)
	if err != nil {
		return refuse(v, "cannot resolve path: "+err.Error())
	}
	resolvedNorm := Normalize(real, p.Home)
	if p.Home != "" && resolvedNorm != "~" && !strings.HasPrefix(resolvedNorm, "~/") {
		// The home path itself can be an alias. Resolve it before deciding that
		// a real path lies outside the known tool-cache roots.
		homeReal, err := p.Resolve(p.Home)
		if err != nil {
			return refuse(v, "cannot resolve home path: "+err.Error())
		}
		resolvedNorm = Normalize(real, homeReal)
	}
	// An alias to a known tool path needs the same scope warning and busy check.
	if native, ok := NativeFor(resolvedNorm); ok {
		if len(matchedTools) == 0 || matchedTools[0].Path != native.Path {
			matchedTools = append(matchedTools, native)
			v.Advisory = "Tool cleaner scope is unverified and may extend beyond this path; this verdict does not authorize a tool-wide cleaner."
		}
	}
	if err := p.Validate(real); err != nil {
		return refuse(v, "protected target: "+err.Error())
	}
	// Anything protected INSIDE the path (a parent of protected material, or a
	// link in the tree pointing at it) refuses the whole path.
	if err := p.Contains(real); err != nil {
		return refuse(v, "contains protected material: "+err.Error())
	}
	for _, n := range []string{norm, resolvedNorm} {
		for _, dir := range personal {
			if under(n, "~/"+dir) || under("~/"+dir, n) {
				return refuse(v, "personal folder ~/"+dir+" is out of scope")
			}
		}
		for _, never := range s.Never {
			if under(n, never) || under(never, n) {
				return refuse(v, "on the never list: "+never)
			}
		}
	}
	// A tool-managed cache is cleaned BY its tool, but the tool does not make
	// an actively written tree safe: the recent-write floor applies to all.
	newest, err := p.NewestWrite(real)
	if err != nil {
		return refuse(v, "cannot read modification times: "+err.Error())
	}
	if p.Now().Sub(newest) < RecentWindow {
		return refuse(v, "written in the last 24 hours ("+newest.Format(time.RFC3339)+")")
	}
	if p.GitTracked(real) { // probes get the real path: lsof reports real paths only
		return refuse(v, "holds git-tracked files (source or another lane's worktree)")
	}
	if p.InUse(real) {
		return refuse(v, "a process has a file open in it")
	}

	// Stage 2: learned authority. A refusal on the path, above it, or anywhere
	// inside it (by either spelling) wins over every grant.
	for _, n := range []string{norm, resolvedNorm} {
		if r := s.Refusal(n); r != nil {
			v.Pattern, v.Owner = r.Glob, r.Owner
			return refuse(v, "a refusal covers or lies inside this path: "+r.Glob)
		}
	}
	pat := s.Match(norm)
	if pat == nil {
		v.Action, v.Reason = Ask, "no verdict recorded for this pattern yet: ask its owner"
		return v
	}
	v.Pattern, v.Owner, v.Confidence = pat.Glob, pat.Owner, pat.Confidence()
	if pat.LastAction == NoGo {
		v.Action, v.Reason = NoGo, "last verdict on "+pat.Glob+" was no-go by "+pat.LastBy
		return v
	}
	if v.Confidence < v.Threshold {
		v.Action, v.Reason = Ask, "learned confidence below threshold"
		return v
	}
	for _, native := range matchedTools {
		if native.Busy != "" && p.Running(native.Busy) {
			v.Action, v.Reason = Defer, "authorized, but its tool is running now ("+native.Busy+")"
			return v
		}
	}
	v.Action, v.Reason = Go, "authorized by "+pat.LastBy+" on "+pat.Glob
	return v
}

func refuse(v Verdict, reason string) Verdict {
	v.Action, v.Reason = NoGo, reason
	return v
}

// Normalize rewrites an absolute path under home as "~/...". The home prefix
// is matched ignoring case, like under(): on the default macOS volume
// /USERS/me/Documents is ~/Documents, and leaving it absolute would let it
// slip past the floor.
func Normalize(abs, home string) string {
	abs = filepath.Clean(abs)
	if home != "" {
		home = filepath.Clean(home)
		if strings.EqualFold(abs, home) {
			return "~"
		}
		if len(abs) > len(home) && abs[len(home)] == os.PathSeparator && strings.EqualFold(abs[:len(home)], home) {
			return "~/" + abs[len(home)+1:]
		}
	}
	return abs
}

// under reports whether norm is dir or inside it, ignoring case: the default
// macOS volume treats ~/documents and ~/Documents as one folder, and
// EvalSymlinks does not correct the spelling.
func under(norm, dir string) bool {
	norm, dir = strings.ToLower(norm), strings.ToLower(dir)
	return norm == dir || strings.HasPrefix(norm, dir+"/")
}
