package buildrules

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// protectedNames are never entered, whether named as a root's child or as a root itself
// under $HOME. (cleaner.ValidatePath guards deletes and probes live engines; this check
// only needs to stay out of the user's own folders.)
var protectedNames = map[string]bool{
	"Library": true, "Photos Library.photoslibrary": true, "Pictures": true, "Downloads": true,
	"Desktop": true, "Documents": true, "Music": true, "Movies": true, ".Trash": true,
}

const (
	maxChildren = 2000    // directory entries read per root
	maxWalk     = 400_000 // file entries walked for sizing, across the whole check
)

func protectedRoot(root string) bool {
	home, _ := os.UserHomeDir()
	if home != "" {
		if root == home {
			return true
		}
		if rel, err := filepath.Rel(home, root); err == nil && !strings.HasPrefix(rel, "..") {
			if protectedNames[strings.Split(rel, string(filepath.Separator))[0]] {
				return true
			}
		}
	}
	return false
}

type checkout struct {
	name, key string
	mtime     int64
}

// identity returns "<repo identity>\x00<HEAD>" for a git checkout directory, reading .git
// metadata only: linked worktrees and independent clones of one origin share the identity,
// so two folders on the same branch or detached commit are the same line of work.
func identity(dir string) (string, bool) {
	gitPath := filepath.Join(dir, ".git")
	st, err := os.Lstat(gitPath)
	if err != nil {
		return "", false
	}
	gitDir, common := gitPath, gitPath
	if !st.IsDir() {
		b, err := os.ReadFile(gitPath)
		if err != nil || !strings.HasPrefix(string(b), "gitdir:") {
			return "", false
		}
		gitDir = strings.TrimSpace(strings.TrimPrefix(string(b), "gitdir:"))
		common = gitDir
		if c, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
			common = filepath.Join(gitDir, strings.TrimSpace(string(c)))
		}
	}
	head, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return "", false
	}
	repo := filepath.Clean(common)
	if cfg, err := os.ReadFile(filepath.Join(common, "config")); err == nil {
		inOrigin := false
		for _, l := range strings.Split(string(cfg), "\n") {
			l = strings.TrimSpace(l)
			if strings.HasPrefix(l, "[") {
				inOrigin = l == `[remote "origin"]`
			} else if k, v, ok := strings.Cut(l, "="); ok && inOrigin && strings.TrimSpace(k) == "url" {
				repo = strings.TrimSpace(v)
				break
			}
		}
	}
	return repo + "\x00" + strings.TrimSpace(string(head)), true
}

// sizeOf sums regular-file bytes under dir without following symlinks, stopping at the
// context deadline or the shared entry budget; the second result reports truncation.
func sizeOf(ctx context.Context, dir string, budget *int) (int64, bool) {
	var n int64
	truncated := false
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil || *budget <= 0 {
			truncated = true
			return fs.SkipAll
		}
		*budget--
		if d.Type().IsRegular() {
			if info, e := d.Info(); e == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n, truncated
}

// CheckFolders reports, per line of work, git checkouts under the given roots that share
// one repository and HEAD. It reports only. Count is the number of checkouts; Bytes is the
// size of all but the newest.
func CheckFolders(ctx context.Context, repo string, roots []string) []Finding {
	var out []Finding
	budget := maxWalk
	dups := 0
	for _, root := range roots {
		root, err := filepath.Abs(root)
		if err != nil || protectedRoot(root) {
			out = append(out, Finding{Repo: repo, Rule: RuleFolders, Result: ResultExempt, Found: "root skipped (protected folder): " + filepath.Base(root)})
			continue
		}
		ents, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		if len(ents) > maxChildren {
			ents = ents[:maxChildren]
		}
		groups := map[string][]checkout{}
		for _, e := range ents {
			if !e.IsDir() || protectedNames[e.Name()] || ctx.Err() != nil {
				continue
			}
			dir := filepath.Join(root, e.Name())
			if key, ok := identity(dir); ok {
				info, _ := e.Info()
				var mt int64
				if info != nil {
					mt = info.ModTime().UnixNano()
				}
				groups[key] = append(groups[key], checkout{name: e.Name(), key: key, mtime: mt})
			}
		}
		for key, g := range groups {
			if len(g) < 2 {
				continue
			}
			sort.Slice(g, func(i, j int) bool { return g[i].mtime > g[j].mtime }) // newest first
			var bytes int64
			trunc := false
			for _, c := range g[1:] {
				n, t := sizeOf(ctx, filepath.Join(root, c.name), &budget)
				bytes, trunc = bytes+n, trunc || t
			}
			names := make([]string, len(g))
			for i, c := range g {
				names[i] = c.name
			}
			ref := key[strings.Index(key, "\x00")+1:]
			ref = strings.TrimPrefix(ref, "ref: refs/heads/")
			if len(ref) > 12 && !strings.Contains(ref, "/") && !strings.ContainsAny(ref, " ") {
				ref = ref[:12]
			}
			note := ""
			if trunc {
				note = " (size truncated by the time/entry bound)"
			}
			out = append(out, Finding{Repo: repo, Rule: RuleFolders, Result: ResultWarn, WouldBlock: true, Count: len(g), Bytes: bytes, Key: shortKey(key), // group, never size
				Found: fmt.Sprintf("%d checkouts on %s: %s; older copies hold %d bytes%s", len(g), ref, firstN(names, 4), bytes, note)})
			dups++
		}
	}
	if dups == 0 {
		out = append(out, Finding{Repo: repo, Rule: RuleFolders, Result: ResultOK, Key: "none", Found: "no duplicate build folders in the folders checked"})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	return out
}
