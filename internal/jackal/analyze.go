// Package jackal — directory discovery with explicit incomplete results.
package jackal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/SirsiMaster/sirsi-pantheon/internal/machineid"
)

// DirEntry is a top-level entry and its observed recursive sizes.
// Size is logical bytes; AllocatedBytes is an estimate from filesystem blocks.
type DirEntry struct {
	Name           string
	Path           string
	Size           int64
	AllocatedBytes int64
	IsDir          bool
	ModTime        time.Time
	Children       []DirEntry // populated on drill-down
}

// AnalyzeIssue describes a path omitted or not fully inspected.
type AnalyzeIssue struct {
	Path   string
	Reason string
}

// AnalyzeResult distinguishes measured sizes from an incomplete traversal.
// Allocated bytes count hard-linked files once; copy-on-write sharing and
// filesystem snapshots can still make this differ from space actually freed.
type AnalyzeResult struct {
	Path                  string
	SnapshotVersion       int
	RootIdentity          string // local fingerprint; empty when identity is unavailable
	MaxDepth              int
	TotalSize             int64 // logical bytes observed
	AllocatedBytes        int64 // observed filesystem blocks, including root directory
	AllocationAvailable   bool
	DeviceBoundaryChecked bool
	VolumeAvailableBytes  int64 // free blocks available to the current user
	VolumeAvailableKnown  bool
	Complete              bool     // all of the root was observed
	ScopeComplete         bool     // all non-excluded paths were observed
	ExcludedPaths         []string // requested root-relative exclusions
	ExcludedCount         int      // exclusions actually encountered
	ExcludedMatches       []string // actual root-relative paths omitted
	TerminationReason     string
	IssueCount            int
	Issues                []AnalyzeIssue
	Entries               []DirEntry
	StartedAt             time.Time
	FinishedAt            time.Time
	ScanTime              time.Duration
}

const maxAnalyzeIssues = 50

// Analyze scans a directory with a 30-second deadline. A partial scan is
// returned with Complete=false rather than being presented as a complete total.
func Analyze(path string, maxDepth int) (*AnalyzeResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return AnalyzeCtx(ctx, path, maxDepth)
}

// AnalyzeCtx scans every top-level entry, including hidden files. It does not
// follow symlinks or descend into a different filesystem. maxDepth=0 means no
// depth limit. A depth limit, cancellation, mount boundary, or read error is
// reported as incomplete. No files are modified.
func AnalyzeCtx(ctx context.Context, path string, maxDepth int) (*AnalyzeResult, error) {
	return analyzeCtx(ctx, path, maxDepth, os.ReadDir)
}

// AnalyzeExcluding scans the root while omitting exact root-relative paths.
// Exclusions are lexical and are not a security boundary against concurrent
// filesystem changes. Descendant symlinks are not intentionally followed.
func AnalyzeExcluding(ctx context.Context, path string, maxDepth int, exclude []string) (*AnalyzeResult, error) {
	return analyzeWithExclusions(ctx, path, maxDepth, exclude, os.ReadDir, filepath.WalkDir)
}

func analyzeCtx(ctx context.Context, path string, maxDepth int, readRoot func(string) ([]os.DirEntry, error)) (*AnalyzeResult, error) {
	return analyzeWithExclusions(ctx, path, maxDepth, nil, readRoot, filepath.WalkDir)
}

func analyzeWithExclusions(ctx context.Context, path string, maxDepth int, exclude []string, readRoot func(string) ([]os.DirEntry, error), walk func(string, fs.WalkDirFunc) error) (*AnalyzeResult, error) {
	return analyzeWithDependencies(ctx, path, maxDepth, exclude, readRoot, walk, machineid.ProbeContext)
}

func analyzeWithDependencies(ctx context.Context, path string, maxDepth int, exclude []string, readRoot func(string) ([]os.DirEntry, error), walk func(string, fs.WalkDirFunc) error, identity func(context.Context) string) (*AnalyzeResult, error) {
	// Validate before inspecting even the root.
	exclusions := make([]string, 0, len(exclude))
	seenExclusions := make(map[string]bool)
	for _, name := range exclude {
		if name == "" || strings.ContainsRune(name, 0) || !filepath.IsLocal(name) || filepath.Clean(name) == "." {
			return nil, fmt.Errorf("analyze: exclusion must be a nonempty path below the root: %q", name)
		}
		clean := filepath.Clean(name)
		if !seenExclusions[clean] {
			seenExclusions[clean] = true
			exclusions = append(exclusions, clean)
		}
	}
	matches := func(relative string) (int, bool) {
		for i, name := range exclusions {
			if relative == name {
				return i, true
			}
		}
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			for i, name := range exclusions {
				a, b := relative, name
				if runtime.GOOS == "darwin" {
					a, b = norm.NFD.String(a), norm.NFD.String(b)
				}
				if strings.EqualFold(a, b) {
					return i, true
				}
			}
		}
		return 0, false
	}
	start := time.Now()
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("analyze: stat %s: %w", path, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("analyze: %s is not a directory", path)
	}
	if maxDepth < 0 {
		return nil, fmt.Errorf("analyze: depth must not be negative")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, rootReadErr := readRoot(path)

	result := &AnalyzeResult{Path: path, SnapshotVersion: 1, MaxDepth: maxDepth, Complete: true, ScopeComplete: true, ExcludedPaths: exclusions, StartedAt: start.UTC()}
	result.VolumeAvailableBytes, result.VolumeAvailableKnown = analyzeVolumeAvailable(path)
	rootMeta, ok := analyzeFileMetadata(info)
	result.AllocationAvailable = ok
	result.DeviceBoundaryChecked = ok
	if ok {
		result.AllocatedBytes = rootMeta.allocated
		probeCtx, cancelProbe := context.WithTimeout(ctx, 2*time.Second)
		machine := identity(probeCtx)
		cancelProbe()
		validIdentityScope := utf8.ValidString(path)
		for _, name := range exclusions {
			validIdentityScope = validIdentityScope && utf8.ValidString(name)
		}
		if machine != "" && rootMeta.id.inode != 0 && validIdentityScope {
			digest := sha256.Sum256([]byte(fmt.Sprintf("sirsi-disk-root-v1\x00%s\x00%d\x00%d", machine, rootMeta.id.device, rootMeta.id.inode)))
			result.RootIdentity = hex.EncodeToString(digest[:])
		}
	}
	seen := make(map[analyzeFileID]struct{})
	addIssue := func(p, reason string) {
		result.Complete = false
		result.ScopeComplete = false
		result.IssueCount++
		if len(result.Issues) < maxAnalyzeIssues {
			result.Issues = append(result.Issues, AnalyzeIssue{Path: p, Reason: reason})
		}
	}
	matched := make([]bool, len(exclusions))
	skip := func(relative string, isDir bool) bool {
		i, found := matches(relative)
		if !found {
			return false
		}
		matched[i] = true
		// A skipped parent also covers explicitly named descendants.
		for j, name := range exclusions {
			if isDir && strings.HasPrefix(name, relative+string(filepath.Separator)) {
				matched[j] = true
			}
		}
		result.Complete = false
		result.ExcludedCount++
		result.ExcludedMatches = append(result.ExcludedMatches, relative)
		if relative != exclusions[i] {
			addIssue(relative, "excluded spelling differs from requested path; verify scope")
		}
		return true
	}
	addSize := func(dst *int64, amount int64, p string) {
		if amount < 0 || *dst > math.MaxInt64-amount {
			addIssue(p, "size is out of range")
			return
		}
		*dst += amount
	}
	if rootReadErr != nil {
		addIssue(path, rootReadErr.Error())
	}
	cancellationReported := false
	reportCancellation := func(p string, err error) {
		result.TerminationReason = err.Error()
		addIssue(p, err.Error())
		cancellationReported = true
	}

	for _, de := range entries {
		if err := ctx.Err(); err != nil {
			reportCancellation(path, err)
			break
		}
		entryPath := filepath.Join(path, de.Name())
		if skip(de.Name(), de.IsDir()) {
			continue // Do not stat the excluded top-level entry.
		}
		entry := DirEntry{Name: de.Name(), Path: entryPath, IsDir: de.IsDir()}
		walkErr := walk(entryPath, func(p string, d os.DirEntry, visitErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			relative, relErr := filepath.Rel(path, p)
			if relErr != nil {
				return relErr
			}
			if skip(relative, d != nil && d.IsDir()) {
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if visitErr != nil {
				addIssue(p, visitErr.Error())
				return nil
			}
			info, err := d.Info() // Lstat semantics: do not follow a symlink.
			if err != nil {
				addIssue(p, err.Error())
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if p == entryPath {
				entry.ModTime = info.ModTime()
			}
			meta, haveMeta := analyzeFileMetadata(info)
			if ok && !haveMeta {
				result.AllocationAvailable = false
				addIssue(p, "filesystem identity or allocation unavailable")
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if ok && haveMeta && meta.id.device != rootMeta.id.device {
				addIssue(p, "different filesystem omitted")
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if maxDepth > 0 {
				rel, err := filepath.Rel(path, p)
				if err != nil {
					addIssue(p, err.Error())
					return nil
				}
				depth := 1
				for _, r := range rel {
					if r == filepath.Separator {
						depth++
					}
				}
				// A directory at the limit is read, including its direct files;
				// only deeper directories are omitted, as in the original API.
				if d.IsDir() && depth > maxDepth {
					addIssue(p, "depth limit omitted content")
					return filepath.SkipDir
				}
			}
			if !info.IsDir() {
				addSize(&entry.Size, info.Size(), p)
			}
			if !haveMeta {
				result.AllocationAvailable = false
				return nil
			}
			if info.Mode().IsRegular() && meta.links > 1 {
				if _, exists := seen[meta.id]; exists {
					return nil
				}
				seen[meta.id] = struct{}{}
			}
			addSize(&entry.AllocatedBytes, meta.allocated, p)
			return nil
		})
		result.Entries = append(result.Entries, entry)
		addSize(&result.TotalSize, entry.Size, entryPath)
		addSize(&result.AllocatedBytes, entry.AllocatedBytes, entryPath)
		if walkErr != nil {
			if errors.Is(walkErr, context.Canceled) || errors.Is(walkErr, context.DeadlineExceeded) {
				reportCancellation(entryPath, walkErr)
				break
			}
			addIssue(entryPath, walkErr.Error())
		}
	}
	for i, name := range exclusions {
		if !matched[i] {
			addIssue(name, "requested exclusion not encountered; verify scope")
		}
	}
	if err := ctx.Err(); err != nil && !cancellationReported {
		reportCancellation(path, err)
	}
	sort.SliceStable(result.Entries, func(i, j int) bool {
		if result.AllocationAvailable {
			return result.Entries[i].AllocatedBytes > result.Entries[j].AllocatedBytes
		}
		return result.Entries[i].Size > result.Entries[j].Size
	})
	result.ScanTime = time.Since(start)
	result.FinishedAt = time.Now().UTC()
	return result, nil
}
