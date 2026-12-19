// Package buildrules is Ma'at's WARN-ONLY check of the three build rules the owner set on
// 2026-12-19: (1) reuse first, (2) a builder model writes and a different agent reviews,
// (3) one build folder per line of work. It reads git history and directory metadata, never
// file contents; it never blocks, deletes or moves anything; every result is recorded as one
// JSON line in a bounded local evidence file (see evidence.go).
package buildrules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

// Rule names, as written to the evidence file and the summary.
const (
	RuleReuse    = "reuse-first"
	RuleBuilder  = "builder-model"
	RuleReviewer = "independent-review"
	RuleFolders  = "one-build-folder"
)

// Result values. "exempt" means the rule did not apply to this range.
const (
	ResultOK      = "ok"
	ResultWarn    = "warn"
	ResultExempt  = "exempt"
	ResultPending = "pending" // review not yet possible (the range is being pushed)
)

// Finding is one evidence line. Found never carries file contents or commit text: only
// counts and at most three file names.
type Finding struct {
	TS         string `json:"ts"`
	Repo       string `json:"repo"`
	Range      string `json:"range,omitempty"`
	Agent      string `json:"agent,omitempty"`
	Rule       string `json:"rule"`
	Result     string `json:"result"`
	Found      string `json:"found"`
	WouldBlock bool   `json:"would_block"`
	Count      int    `json:"count,omitempty"`
	Bytes      int64  `json:"bytes,omitempty"`
	// Key names WHAT was found, stably across re-runs: the range tip, the new-file set, or the
	// duplicate-folder group (never its size). --summary counts distinct rule+repo+key.
	Key string `json:"key,omitempty"`
}

func shortKey(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:6])
}

type commit struct {
	author, email, subject, body string
	files                        []change
}

type change struct{ status, path string }

// The exemption list is deliberately short and explicit. Nothing else is exempt.
var (
	sourceExts = map[string]bool{
		".go": true, ".sh": true, ".bash": true, ".zsh": true, ".py": true, ".js": true, ".mjs": true,
		".ts": true, ".tsx": true, ".jsx": true, ".swift": true, ".rs": true, ".rb": true,
		".java": true, ".kt": true, ".c": true, ".h": true, ".cpp": true, ".m": true,
	}
	// release-prep commits: nothing to reuse, nobody to review the version bump separately.
	releasePrep = regexp.MustCompile(`(?i)^(chore\(release\)|release[:( ]|chore: release|chore: bump version)`)
)

// exemptPath: docs, changelog fragments and CHANGELOG/VERSION, generated files, test data and tests.
func exemptPath(p string) bool {
	base := p[strings.LastIndex(p, "/")+1:]
	switch {
	case strings.HasSuffix(p, ".md"), strings.HasPrefix(p, "docs/"), strings.HasPrefix(p, "changelog.d/"),
		base == "VERSION", strings.HasSuffix(p, ".pb.go"), strings.HasSuffix(p, "_gen.go"),
		strings.Contains(p, "zz_generated"), strings.Contains(base, ".generated."),
		strings.HasPrefix(p, "testdata/"), strings.Contains(p, "/testdata/"), strings.HasSuffix(p, "_test.go"):
		return true
	}
	return false
}

func isSource(p string) bool {
	if strings.HasPrefix(p, ".githooks/") {
		return true
	}
	if i := strings.LastIndex(p, "."); i > strings.LastIndex(p, "/") {
		return sourceExts[p[i:]]
	}
	return false
}

// exemptCommit: a release-prep commit, or one that touches only exempt paths.
func exemptCommit(c commit) bool {
	if releasePrep.MatchString(c.subject) {
		return true
	}
	for _, f := range c.files {
		if !exemptPath(f.path) {
			return false
		}
	}
	return true
}

// gitEnv drops the hook-local repository variables: a hook runs with GIT_DIR set, and a
// fixture or a foreign -C path must not be redirected into the repo that is pushing.
func gitEnv() []string {
	drop := map[string]bool{
		"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_COMMON_DIR": true, "GIT_INDEX_FILE": true,
		"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_PREFIX": true,
		"GIT_NAMESPACE": true, "GIT_QUARANTINE_PATH": true, "GIT_CEILING_DIRECTORIES": true,
	}
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !drop[k] {
			env = append(env, kv)
		}
	}
	return append(env, "GIT_OPTIONAL_LOCKS=0") // reads never take a lock or refresh the index in the repo
}

func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	argv := append([]string{"-c", "core.fsmonitor=false", "-c", "core.quotepath=false", "-C", dir}, args...)
	c := exec.CommandContext(ctx, "git", argv...)
	if ctx.Value(niceKey{}) != nil { // the daily sweep runs at low priority
		c = exec.CommandContext(ctx, "nice", append([]string{"-n", "10", "git"}, argv...)...)
	}
	c.Env = gitEnv()
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

// DefaultRange is the pushed range when the caller names none: upstream, else origin/main.
func DefaultRange(ctx context.Context, dir string) (string, error) {
	for _, base := range []string{"@{upstream}", "origin/main"} {
		if _, err := git(ctx, dir, "rev-parse", "--verify", "-q", base); err == nil {
			return base + "..HEAD", nil
		}
	}
	return "", fmt.Errorf("no @{upstream} or origin/main to bound the commit range; pass --range")
}

func loadCommits(ctx context.Context, dir, rng string) ([]commit, error) {
	out, err := git(ctx, dir, "log", "--no-merges", "--no-renames", "--name-status",
		"--format=%x01%an%x1f%ae%x1f%s%x1f%B%x1e", rng)
	if err != nil {
		return nil, err
	}
	var cs []commit
	for _, chunk := range strings.Split(string(out), "\x01")[1:] {
		head, rest, _ := strings.Cut(chunk, "\x1e")
		f := strings.SplitN(head, "\x1f", 4)
		if len(f) < 4 {
			continue
		}
		c := commit{author: f[0], email: f[1], subject: f[2], body: f[3]}
		for _, l := range strings.Split(rest, "\n") {
			if st, p, ok := strings.Cut(l, "\t"); ok {
				c.files = append(c.files, change{st, p})
			}
		}
		cs = append(cs, c)
	}
	return cs, nil
}

// trailers collects the values of the named trailer keys (case-insensitive) from commit bodies.
func trailers(cs []commit, key string) []string {
	var vs []string
	for _, c := range cs {
		for _, l := range strings.Split(c.body, "\n") {
			if k, v, ok := strings.Cut(l, ":"); ok && strings.EqualFold(strings.TrimSpace(k), key) && strings.TrimSpace(v) != "" {
				vs = append(vs, strings.TrimSpace(v))
			}
		}
	}
	return vs
}

// identities reduces "Name <email>" to its lower-case name and email parts.
func identities(s string) []string {
	var ids []string
	if i := strings.Index(s, "<"); i >= 0 {
		if j := strings.Index(s[i:], ">"); j > 0 {
			ids = append(ids, strings.ToLower(strings.TrimSpace(s[i+1:i+j])))
		}
		s = s[:i]
	}
	if s = strings.ToLower(strings.TrimSpace(s)); s != "" {
		ids = append(ids, s)
	}
	return ids
}

// evaluate applies the three commit rules. The writer is taken from Builder-Agent,
// Builder-Model and the commit author, never from Co-Authored-By (that line names the
// session's model even when a subagent wrote the code).
//
// pushing: the range is being pushed, before review, so a MISSING reviewer is "pending"
// (not a warning); a reviewer who is the writer still warns.
func evaluate(cs []commit, pushing bool) []Finding {
	var live []commit
	for _, c := range cs {
		if !exemptCommit(c) {
			live = append(live, c)
		}
	}
	var newSrc []string
	for _, c := range live {
		for _, f := range c.files {
			if f.status == "A" && isSource(f.path) && !exemptPath(f.path) {
				newSrc = append(newSrc, f.path)
			}
		}
	}
	f := func(rule, res, found string, n int) Finding {
		return Finding{Rule: rule, Result: res, Found: found, WouldBlock: res == ResultWarn, Count: n}
	}
	var out []Finding

	switch {
	case len(newSrc) == 0:
		out = append(out, f(RuleReuse, ResultExempt, "no new source or script files", 0))
	case len(trailers(live, "Reuses"))+len(trailers(live, "Evaluated-not-reused")) == 0:
		out = append(out, f(RuleReuse, ResultWarn, fmt.Sprintf("%d new source file(s) (%s) with no Reuses: or Evaluated-not-reused: trailer", len(newSrc), firstN(newSrc, 3)), len(newSrc)))
	default:
		out = append(out, f(RuleReuse, ResultOK, fmt.Sprintf("%d new source file(s), reuse trailer present", len(newSrc)), len(newSrc)))
	}

	if len(newSrc) > 0 { // the same new files re-pushed in a longer range are one finding
		sort.Strings(newSrc)
		out[0].Key = shortKey(newSrc...)
	}

	if len(live) == 0 {
		return append(out, f(RuleBuilder, ResultExempt, "range is docs/generated/release-prep only", 0),
			f(RuleReviewer, ResultExempt, "range is docs/generated/release-prep only", 0))
	}
	builders := trailers(live, "Builder-Model")
	if len(builders) == 0 {
		out = append(out, f(RuleBuilder, ResultWarn, "no Builder-Model: trailer in the range", len(live)))
	} else {
		out = append(out, f(RuleBuilder, ResultOK, "Builder-Model trailer present", len(live)))
	}

	reviewers := trailers(live, "Reviewed-by")
	if len(reviewers) == 0 {
		if pushing { // review happens after the push (PR, then squash merge keeps the PR's commit text)
			return append(out, f(RuleReviewer, ResultPending, "no Reviewed-by: yet; judged on the merged commits", len(live)))
		}
		return append(out, f(RuleReviewer, ResultWarn, "no Reviewed-by: trailer in the range", len(live)))
	}
	writers := map[string]bool{}
	for _, v := range append(append([]string{}, builders...), trailers(live, "Builder-Agent")...) {
		for _, id := range identities(v) {
			writers[id] = true
		}
	}
	for _, c := range live {
		writers[strings.ToLower(strings.TrimSpace(c.author))] = true
		writers[strings.ToLower(strings.TrimSpace(c.email))] = true
	}
	for _, r := range reviewers {
		for _, id := range identities(r) {
			if writers[id] {
				return append(out, f(RuleReviewer, ResultWarn, "reviewer is the same agent as the writer (builder trailer or commit author)", len(live)))
			}
		}
	}
	return append(out, f(RuleReviewer, ResultOK, "reviewer differs from the writer", len(live)))
}

func firstN(ss []string, n int) string {
	if len(ss) > n {
		return strings.Join(ss[:n], ", ") + ", …"
	}
	return strings.Join(ss, ", ")
}

// CheckRange evaluates the commit rules over a git range in the repo at dir.
func CheckRange(ctx context.Context, dir, rng string, pushing bool) ([]Finding, error) {
	if rng == "" {
		var err error
		if rng, err = DefaultRange(ctx, dir); err != nil {
			return nil, err
		}
	}
	cs, err := loadCommits(ctx, dir, rng)
	if err != nil {
		return nil, err
	}
	if len(cs) == 0 {
		return nil, nil
	}
	tip, err := git(ctx, dir, "rev-list", "-n1", rng)
	if err != nil {
		return nil, err
	}
	fs := evaluate(cs, pushing)
	for i := range fs {
		fs[i].Range = rng
		if fs[i].Key == "" {
			fs[i].Key = strings.TrimSpace(string(tip))[:12]
		}
	}
	return fs, nil
}
