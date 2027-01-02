package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/SirsiMaster/sirsi-pantheon/internal/ka"
)

// The review ID is a comparison token, not an authenticated receipt. It binds
// all findings and their observed top-level identities; it cannot make a
// path-based rename atomic against a hostile concurrent same-user writer.
const ghostReviewMaxEntries = 1024
const ghostReviewMaxTextBytes = 256 * 1024

type ghostIdentity struct {
	Device  uint64
	Inode   uint64
	UID     uint32
	Mode    uint32
	Size    int64
	MtimeNS int64
	CtimeNS int64
}
type ghostReviewMember struct {
	Path     string
	Identity ghostIdentity
}
type ghostPathSnapshot struct {
	Identity ghostIdentity
	Members  []ghostReviewMember
}
type ghostReviewResidual struct {
	Path         string
	Type         string
	SizeBytes    int64
	FileCount    int
	RequiresSudo bool
	Snapshot     ghostPathSnapshot
}
type ghostReviewItem struct {
	AppName          string
	BundleID         string
	TotalSize        int64
	TotalFiles       int
	InLaunchServices bool
	DetectionMethod  string
	Residuals        []ghostReviewResidual
}

func validGhostReviewID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Snapshot the entire displayed report, independent of iteration order. No
// accepted finding is silently dropped; malformed or oversized input refuses.
func ghostReview(ghosts []ka.Ghost, scope string, lstat func(string) (os.FileInfo, error)) (string, map[string]ghostPathSnapshot, error) {
	records := make([]string, 0, len(ghosts))
	snapshots := make(map[string]ghostPathSnapshot)
	totalText, count := 0, 0
	validText := func(s string) bool {
		if !utf8.ValidString(s) || len(s) > 8192 || len(s) > ghostReviewMaxTextBytes-totalText {
			return false
		}
		for _, r := range s {
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
				return false
			}
		}
		totalText += len(s)
		return true
	}
	if !validText(scope) {
		return "", nil, fmt.Errorf("invalid ghost review scope")
	}
	for _, g := range ghosts {
		if scope != "" && !strings.EqualFold(g.AppName, scope) {
			continue
		}
		count++
		if count > ghostReviewMaxEntries {
			return "", nil, fmt.Errorf("ghost review exceeds finding limit")
		}
		if !validText(g.AppName) || !validText(g.BundleID) || !validText(g.DetectionMethod) || g.TotalSize < 0 || g.TotalFiles < 0 {
			return "", nil, fmt.Errorf("invalid ghost finding")
		}
		if len(g.Residuals) > ghostReviewMaxEntries-count {
			return "", nil, fmt.Errorf("ghost review exceeds finding limit")
		}
		count += len(g.Residuals)
		item := ghostReviewItem{AppName: g.AppName, BundleID: g.BundleID, TotalSize: g.TotalSize, TotalFiles: g.TotalFiles, InLaunchServices: g.InLaunchServices, DetectionMethod: g.DetectionMethod, Residuals: make([]ghostReviewResidual, 0, len(g.Residuals))}
		var totalSize int64
		var totalFiles int
		for _, r := range g.Residuals {
			if !validText(r.Path) || !validText(string(r.Type)) || !filepath.IsAbs(r.Path) || r.Path == string(filepath.Separator) || filepath.Clean(r.Path) != r.Path || r.SizeBytes < 0 || r.FileCount < 0 {
				return "", nil, fmt.Errorf("invalid ghost residual")
			}
			if r.SizeBytes > math.MaxInt64-totalSize || r.FileCount > int(^uint(0)>>1)-totalFiles {
				return "", nil, fmt.Errorf("ghost finding totals overflow")
			}
			totalSize += r.SizeBytes
			totalFiles += r.FileCount
			if _, exists := snapshots[r.Path]; exists {
				return "", nil, fmt.Errorf("duplicate ghost residual path")
			}
			snapshot, err := ghostSnapshotPath(r.Path, lstat, ghostReviewMaxEntries-count, validText)
			if err != nil {
				return "", nil, err
			}
			count += len(snapshot.Members)
			snapshots[r.Path] = snapshot
			item.Residuals = append(item.Residuals, ghostReviewResidual{Path: r.Path, Type: string(r.Type), SizeBytes: r.SizeBytes, FileCount: r.FileCount, RequiresSudo: r.RequiresSudo, Snapshot: snapshot})
		}
		if totalSize != g.TotalSize || totalFiles != g.TotalFiles {
			return "", nil, fmt.Errorf("inconsistent ghost finding totals")
		}
		sort.Slice(item.Residuals, func(i, j int) bool { return item.Residuals[i].Path < item.Residuals[j].Path })
		encoded, err := json.Marshal(item)
		if err != nil {
			return "", nil, fmt.Errorf("encode ghost review: %w", err)
		}
		records = append(records, string(encoded))
	}
	for p := range snapshots {
		for parent := filepath.Dir(p); parent != p; parent = filepath.Dir(parent) {
			if _, exists := snapshots[parent]; exists {
				return "", nil, fmt.Errorf("overlapping ghost residual paths")
			}
			if parent == string(filepath.Separator) {
				break
			}
		}
	}
	sort.Strings(records)
	encoded, err := json.Marshal(struct {
		Scope   string
		Records []string
	}{scope, records})
	if err != nil {
		return "", nil, fmt.Errorf("encode ghost review: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), snapshots, nil
}

// Snapshot a root and every bounded descendant without following child links.
func ghostSnapshotPath(path string, lstat func(string) (os.FileInfo, error), limit int, validText func(string) bool) (ghostPathSnapshot, error) {
	info, err := lstat(path)
	if err != nil {
		return ghostPathSnapshot{}, fmt.Errorf("ghost residual unavailable: %w", err)
	}
	identity, err := ghostIdentityOf(info)
	if err != nil {
		return ghostPathSnapshot{}, err
	}
	if identity.UID != uint32(os.Geteuid()) {
		return ghostPathSnapshot{}, fmt.Errorf("unowned ghost residual")
	}
	mode := info.Mode()
	if !mode.IsRegular() && !mode.IsDir() && mode&os.ModeSymlink == 0 {
		return ghostPathSnapshot{}, fmt.Errorf("unsupported ghost residual type")
	}
	members := []ghostReviewMember{}
	if mode.IsDir() {
		members, err = ghostDescendants(path, identity, limit, validText)
		if err != nil {
			return ghostPathSnapshot{}, err
		}
	}
	return ghostPathSnapshot{Identity: identity, Members: members}, nil
}

func ghostRecheckPath(path string, lstat func(string) (os.FileInfo, error)) (ghostPathSnapshot, error) {
	total := 0
	validText := func(s string) bool {
		if !utf8.ValidString(s) || len(s) > 8192 || len(s) > ghostReviewMaxTextBytes-total {
			return false
		}
		for _, r := range s {
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
				return false
			}
		}
		total += len(s)
		return true
	}
	if !validText(path) {
		return ghostPathSnapshot{}, fmt.Errorf("invalid ghost residual path")
	}
	return ghostSnapshotPath(path, lstat, ghostReviewMaxEntries, validText)
}
