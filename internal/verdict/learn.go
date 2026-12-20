package verdict

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// OwnerWeight is how many lane answers one owner answer counts for. One owner
// "go" on a pattern lifts it to 11/12 ≈ 0.92 (past the 0.90 threshold); a
// sensitive pattern (0.98) needs five consistent owner answers. A lane alone
// needs 8 consistent answers to reach 0.90.
const OwnerWeight = 10

// Pattern is what Anubis has learned about one path pattern in this
// environment: who owns it and how it has been judged.
type Pattern struct {
	Glob       string    `json:"glob"`
	Owner      string    `json:"owner,omitempty"`
	GoWeight   int       `json:"go_weight"`
	NoGoWeight int       `json:"nogo_weight"`
	LastAction Action    `json:"last_action"`
	LastBy     string    `json:"last_by"`
	Updated    time.Time `json:"updated"`
	// OwnerNoGo is set by an owner refusal and survives every lane answer;
	// only a later owner "go" (with a decision reference) clears it.
	OwnerNoGo bool   `json:"owner_nogo,omitempty"`
	OwnerRef  string `json:"owner_ref,omitempty"` // router item or decision id behind the last owner answer
}

// Confidence is the Laplace-smoothed share of weighted "go" answers.
func (p Pattern) Confidence() float64 {
	return float64(p.GoWeight+1) / float64(p.GoWeight+p.NoGoWeight+2)
}

// Store is the local, never-uploaded record of learned authority (Rule A11).
type Store struct {
	Patterns []Pattern `json:"patterns"`
	Never    []string  `json:"never"`
	path     string
}

// DefaultStorePath is ~/.config/anubis/learned/authority.json.
func DefaultStorePath(home string) string {
	return filepath.Join(home, ".config", "anubis", "learned", "authority.json")
}

// Load reads a store; a missing file is an empty store.
func Load(path string) (*Store, error) {
	s := &Store{path: path}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read authority store: %w", err)
	}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("parse authority store %s: %w", path, err)
	}
	return s, nil
}

// Save writes the store atomically, private to the user.
func (s *Store) Save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create authority dir: %w", err)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".authority-*.tmp")
	if err != nil {
		return fmt.Errorf("write authority store: %w", err)
	}
	defer os.Remove(f.Name()) // no-op after a successful rename
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write authority store: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path) // CreateTemp files are 0600
}

// Mutate runs the whole read-modify-write under an exclusive lock, so two
// concurrent recorders cannot lose each other's decisions.
func Mutate(path string, fn func(*Store) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create authority dir: %w", err)
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open authority lock: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock authority store: %w", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) //nolint:errcheck
	s, err := Load(path)
	if err != nil {
		return err
	}
	if err := fn(s); err != nil {
		return err
	}
	return s.Save()
}

// Record learns one verdict. by is "owner" or the answering lane/app id; owner
// names who the path belongs to (kept when empty). generalize opts into the
// dated/hashed-sibling pattern; the default is the exact path. ref is the
// decision reference an owner answer must carry (verified by the caller).
// Returns the updated pattern.
func (s *Store) Record(norm string, a Action, by, owner, ref string, generalize bool, now time.Time) (Pattern, error) {
	if a != Go && a != NoGo {
		return Pattern{}, fmt.Errorf("only go or nogo can be recorded, got %q", a)
	}
	if by == "" {
		return Pattern{}, fmt.Errorf("a verdict needs who gave it (--by)")
	}
	if by == "owner" && ref == "" {
		return Pattern{}, fmt.Errorf("an owner verdict needs its decision reference (--owner-ref)")
	}
	glob := escapeGlob(norm)
	if generalize {
		glob = Generalize(norm)
	}
	if by == "owner" {
		for _, q := range s.Patterns {
			if q.OwnerRef == ref && q.Glob != glob {
				return Pattern{}, fmt.Errorf("owner decision %s already authorizes %s; each pattern needs its own", ref, q.Glob)
			}
		}
	}
	i := s.index(glob)
	if i < 0 {
		s.Patterns = append(s.Patterns, Pattern{Glob: glob})
		i = len(s.Patterns) - 1
	}
	p := &s.Patterns[i]
	if p.OwnerNoGo && !(by == "owner" && a == Go) {
		return *p, fmt.Errorf("the owner refused %s (%s); only an owner go with a decision reference reverses it", p.Glob, p.OwnerRef)
	}
	w := 1
	if by == "owner" {
		w = OwnerWeight
		p.OwnerRef = ref
		if p.OwnerNoGo && a == Go {
			p.NoGoWeight = 0 // an authorized reversal retires the refusal it reverses
		}
		p.OwnerNoGo = a == NoGo
	}
	if a == Go {
		p.GoWeight += w
	} else {
		p.NoGoWeight += w
	}
	if owner != "" {
		p.Owner = owner
	}
	p.LastAction, p.LastBy, p.Updated = a, by, now.UTC()
	return *p, nil
}

// AddNever puts a path on the never list (idempotent).
func (s *Store) AddNever(norm string) {
	for _, n := range s.Never {
		if n == norm {
			return
		}
	}
	s.Never = append(s.Never, norm)
}

// Match returns the pattern that governs norm. A refusal (no-go) matching norm
// or any ancestor always wins over a grant, whatever the insertion order or
// depth; otherwise the nearest matching pattern governs, and among equals the
// most confident.
func (s *Store) Match(norm string) *Pattern {
	var best *Pattern
	bestAt := ""
	for c := norm; c != "~" && c != "/" && c != "."; c = filepath.Dir(c) {
		for i := range s.Patterns {
			p := &s.Patterns[i]
			if ok, _ := filepath.Match(strings.ToLower(p.Glob), strings.ToLower(c)); !ok {
				continue
			}
			if p.LastAction == NoGo {
				return p
			}
			if best == nil || (c == bestAt && p.Confidence() > best.Confidence()) {
				best, bestAt = p, c
			}
		}
	}
	return best
}

// Refusal returns a no-go pattern that matches norm, an ancestor of it, or
// anything lying inside it (case-insensitive), or nil. Match only walks up;
// this also looks down, so a kept folder inside a granted one still refuses.
func (s *Store) Refusal(norm string) *Pattern {
	if p := s.Match(norm); p != nil && p.LastAction == NoGo {
		return p
	}
	low := strings.ToLower(norm)
	for i := range s.Patterns {
		p := &s.Patterns[i]
		if p.LastAction != NoGo {
			continue
		}
		g := strings.ToLower(p.Glob)
		for a := filepath.Dir(g); a != "~" && a != "/" && a != "."; a = filepath.Dir(a) {
			if ok, _ := filepath.Match(a, low); ok {
				return p
			}
		}
	}
	return nil
}

func (s *Store) index(glob string) int {
	for i, p := range s.Patterns {
		if p.Glob == glob {
			return i
		}
	}
	return -1
}

var (
	globMeta = regexp.MustCompile(`[*?\[\]\\]`)
	digitRun = regexp.MustCompile(`[0-9]{4,}`)
	hexRun   = regexp.MustCompile(`[0-9a-f]{12,}`)
)

// Generalize turns one concrete path into the pattern its siblings share:
// dates, build numbers and hashes inside a name become "*", so a verdict on
// ~/wt/fw-loadtest-20261208 also covers fw-loadtest-20261209. A component that
// is nothing but a number or hash is left exact (a bare "*" matches anything).
// Opt-in only: Record generalizes when asked.
func Generalize(norm string) string {
	parts := strings.Split(escapeGlob(norm), "/")
	for i, seg := range parts {
		g := digitRun.ReplaceAllString(hexRun.ReplaceAllString(seg, "*"), "*")
		if strings.Trim(g, "*") != "" { // a component that is only a number/hash stays exact
			parts[i] = g
		}
	}
	return strings.Join(parts, "/")
}

// CheckOwnerRef proves an owner answer: the router item must exist, come from
// the owner, and name the path it authorizes. show returns the item's text.
func CheckOwnerRef(show func(ref string) (string, error), ref string, paths ...string) error {
	out, err := show(ref)
	if err != nil {
		return fmt.Errorf("owner decision %q is not a router item: %w", ref, err)
	}
	from := ""
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "from:"); ok {
			from = strings.Trim(strings.TrimSpace(v), `"`)
			break
		}
	}
	if from != "owner" {
		return fmt.Errorf("router item %q is from %q, not the owner", ref, from)
	}
	for _, p := range paths {
		if p != "" && namesWhole(out, p) {
			return nil
		}
	}
	return fmt.Errorf("router item %q does not name %s", ref, strings.Join(paths, " or "))
}

// namesWhole reports whether text contains path as a whole path: neither the
// character before nor the one after may continue it. A closing "." only
// counts as continuing when more name follows it ("caches.bak", not "caches.").
func namesWhole(text, path string) bool {
	isName := func(b byte) bool {
		return b == '/' || b == '-' || b == '_' || b == '.' ||
			b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
	}
	for from := 0; ; {
		i := strings.Index(text[from:], path)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(path)
		before := i == 0 || !isName(text[i-1])
		after := end == len(text) || !isName(text[end])
		if !after && text[end] == '.' && (end+1 == len(text) || !isName(text[end+1])) {
			after = true // sentence-ending period
		}
		if before && after {
			return true
		}
		from = i + 1
	}
}

func escapeGlob(s string) string { return globMeta.ReplaceAllString(s, `\$0`) }
