package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/ka"
	"github.com/spf13/cobra"
)

func ghostFixture(t *testing.T) ([]ka.Ghost, string, string) {
	t.Helper()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "reviewed"), filepath.Join(dir, "new")
	if err := os.WriteFile(a, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("two"), 0600); err != nil {
		t.Fatal(err)
	}
	g := []ka.Ghost{{AppName: "Reviewed", BundleID: "com.synthetic.reviewed", TotalSize: 3, TotalFiles: 1,
		Residuals: []ka.Residual{{Path: a, Type: ka.ResidualPreferences, SizeBytes: 3, FileCount: 1}}}}
	return g, a, b
}

func TestGhostReviewCausalRescanAndScope(t *testing.T) {
	original, a, b := ghostFixture(t)
	id, _, err := ghostReview(original, "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	if !validGhostReviewID(id) {
		t.Fatalf("invalid ID %q", id)
	}
	oldConfirm, oldID, oldApp, oldJSON := ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp, JsonOutput
	defer func() {
		ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp, JsonOutput = oldConfirm, oldID, oldApp, oldJSON
	}()
	ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp, JsonOutput = true, id, "", true
	var moved []string
	mover := func(p string) error { moved = append(moved, p); return nil }
	changed := []ka.Ghost{{AppName: "New", BundleID: "com.synthetic.new", TotalSize: 3, TotalFiles: 1,
		Residuals: []ka.Residual{{Path: b, Type: ka.ResidualPreferences, SizeBytes: 3, FileCount: 1}}}}
	err = runGhostsCleanWith(&cobra.Command{}, func(context.Context, bool) ([]ka.Ghost, error) { return changed, nil }, mover)
	if err == nil || !strings.Contains(err.Error(), "review changed") || len(moved) != 0 {
		t.Fatalf("changed rescan err=%v moves=%v", err, moved)
	}
	ghostsCleanApp = "Reviewed"
	err = runGhostsCleanWith(&cobra.Command{}, func(context.Context, bool) ([]ka.Ghost, error) { return original, nil }, mover)
	if err == nil || !strings.Contains(err.Error(), "review changed") || len(moved) != 0 {
		t.Fatalf("scope reuse err=%v moves=%v", err, moved)
	}
	ghostsCleanApp = ""
	err = runGhostsCleanWith(&cobra.Command{}, func(context.Context, bool) ([]ka.Ghost, error) { return original, nil }, mover)
	if err != nil || len(moved) != 1 || moved[0] != a {
		t.Fatalf("same review err=%v moves=%v", err, moved)
	}
}

func TestGhostReviewRejectsReplacedIdentityAndInvalidID(t *testing.T) {
	original, a, _ := ghostFixture(t)
	id, _, err := ghostReview(original, "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(filepath.Dir(a), "replacement")
	if err := os.WriteFile(replacement, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, a); err != nil {
		t.Fatal(err)
	}
	oldConfirm, oldID, oldApp := ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp
	defer func() { ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp = oldConfirm, oldID, oldApp }()
	ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp = true, id, ""
	calls := 0
	scan := func(context.Context, bool) ([]ka.Ghost, error) { return original, nil }
	move := func(string) error { calls++; return nil }
	if err := runGhostsCleanWith(&cobra.Command{}, scan, move); err == nil || !strings.Contains(err.Error(), "review changed") || calls != 0 {
		t.Fatalf("replacement err=%v calls=%d", err, calls)
	}
	for _, bad := range []string{"", strings.Repeat("A", 64), strings.Repeat("0", 63)} {
		ghostsCleanReviewID = bad
		if err := runGhostsCleanWith(&cobra.Command{}, scan, move); err == nil || !strings.Contains(err.Error(), "review required") || calls != 0 {
			t.Fatalf("invalid ID err=%v calls=%d", err, calls)
		}
	}
}

func TestGhostReviewStableAndRejectsDuplicate(t *testing.T) {
	original, _, b := ghostFixture(t)
	other := ka.Ghost{AppName: "Other", BundleID: "com.synthetic.other", TotalSize: 3, TotalFiles: 1, Residuals: []ka.Residual{{Path: b, Type: ka.ResidualCaches, SizeBytes: 3, FileCount: 1}}}
	one, _, err := ghostReview(append(original, other), "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	two, _, err := ghostReview(append([]ka.Ghost{other}, original...), "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	if one != two {
		t.Fatal("reordering changed review")
	}
	if _, _, err := ghostReview(append(original, original...), "", os.Lstat); err == nil {
		t.Fatal("duplicate path accepted")
	}
}

func TestGhostJSONReturnsActualReviewID(t *testing.T) {
	original, _, _ := ghostFixture(t)
	expected, _, err := ghostReview(original, "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	oldJSON, oldSudo, oldOut := JsonOutput, anubisSudo, os.Stdout
	defer func() { JsonOutput, anubisSudo, os.Stdout = oldJSON, oldSudo, oldOut }()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	JsonOutput, anubisSudo, os.Stdout = true, false, w
	err = runKaWith(context.Background(), func(context.Context, bool) ([]ka.Ghost, error) { return original, nil })
	_ = w.Close()
	os.Stdout = oldOut
	data, readErr := io.ReadAll(r)
	_ = r.Close()
	if err != nil || readErr != nil {
		t.Fatalf("scan err=%v read=%v", err, readErr)
	}
	var report ghostReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.ReviewID != expected || len(report.Ghosts) != 1 || len(report.Ghosts[0].Residuals) != 1 {
		t.Fatalf("report mismatch: %+v", report)
	}
}

func TestGhostReviewStopsOnMidApplyReplacement(t *testing.T) {
	original, a, b := ghostFixture(t)
	original[0].TotalSize = 6
	original[0].TotalFiles = 2
	original[0].Residuals = append(original[0].Residuals, ka.Residual{Path: b, Type: ka.ResidualCaches, SizeBytes: 3, FileCount: 1})
	id, _, err := ghostReview(original, "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	oldConfirm, oldID, oldApp := ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp
	defer func() { ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp = oldConfirm, oldID, oldApp }()
	ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp = true, id, ""
	var calls []string
	move := func(p string) error {
		calls = append(calls, p)
		if p == a {
			replacement := filepath.Join(filepath.Dir(b), "replacement")
			if err := os.WriteFile(replacement, []byte("two"), 0600); err != nil {
				return err
			}
			return os.Rename(replacement, b)
		}
		return nil
	}
	err = runGhostsCleanWith(&cobra.Command{}, func(context.Context, bool) ([]ka.Ghost, error) { return original, nil }, move)
	if err == nil || !strings.Contains(err.Error(), "incomplete") || len(calls) != 1 || calls[0] != a {
		t.Fatalf("mid-apply err=%v calls=%v", err, calls)
	}
}

func TestGhostReviewRejectsUnrenderableAndOversizedFindings(t *testing.T) {
	original, _, _ := ghostFixture(t)
	original[0].Residuals[0].Path = "/synthetic/invisible\u202eitem"
	if _, _, err := ghostReview(original, "", os.Lstat); err == nil {
		t.Fatal("unrenderable path accepted")
	}
	tooMany := make([]ka.Ghost, ghostReviewMaxEntries+1)
	if _, _, err := ghostReview(tooMany, "", os.Lstat); err == nil {
		t.Fatal("oversized finding set accepted")
	}
}

func TestGhostReviewFlagRegistered(t *testing.T) {
	if ghostsCleanCmd.Flags().Lookup("review-id") == nil {
		t.Fatal("review-id flag not registered")
	}
}

func TestGhostReviewDetectsNestedChangeWithUnchangedRootAndTotals(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "residual")
	nested := filepath.Join(folder, "nested")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	oldPath, newPath := filepath.Join(nested, "old"), filepath.Join(nested, "new")
	if err := os.WriteFile(oldPath, []byte("same"), 0600); err != nil {
		t.Fatal(err)
	}
	ghosts := []ka.Ghost{{AppName: "Synthetic", BundleID: "com.synthetic", TotalSize: 4, TotalFiles: 1, Residuals: []ka.Residual{{Path: folder, Type: ka.ResidualAppSupport, SizeBytes: 4, FileCount: 1}}}}
	beforeInfo, err := os.Lstat(folder)
	if err != nil {
		t.Fatal(err)
	}
	beforeRoot, err := ghostIdentityOf(beforeInfo)
	if err != nil {
		t.Fatal(err)
	}
	reviewed, snapshots, err := ghostReview(ghosts, "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshots[folder].Members) != 2 || snapshots[folder].Members[1].Path != oldPath {
		t.Fatalf("review does not include full tree: %+v", snapshots[folder].Members)
	}
	if err := os.Rename(oldPath, newPath); err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Lstat(folder)
	if err != nil {
		t.Fatal(err)
	}
	afterRoot, err := ghostIdentityOf(afterInfo)
	if err != nil {
		t.Fatal(err)
	}
	if beforeRoot != afterRoot {
		t.Fatalf("negative control: top-level identity changed: before=%+v after=%+v", beforeRoot, afterRoot)
	}
	refreshed, newSnapshots, err := ghostReview(ghosts, "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	if reviewed == refreshed || len(newSnapshots[folder].Members) != 2 || newSnapshots[folder].Members[1].Path != newPath {
		t.Fatal("new nested path was not detected and surfaced")
	}
	oldConfirm, oldID, oldApp := ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp
	defer func() { ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp = oldConfirm, oldID, oldApp }()
	ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp = true, reviewed, ""
	calls := 0
	err = runGhostsCleanWith(&cobra.Command{}, func(context.Context, bool) ([]ka.Ghost, error) { return ghosts, nil }, func(string) error { calls++; return nil })
	if err == nil || !strings.Contains(err.Error(), "review changed") || calls != 0 {
		t.Fatalf("nested change err=%v calls=%d", err, calls)
	}
}

func TestGhostReviewDoesNotFollowNestedSymlink(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "residual")
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "not-reviewed"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(folder, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	ghosts := []ka.Ghost{{AppName: "Synthetic", BundleID: "com.synthetic", TotalSize: 1, TotalFiles: 1, Residuals: []ka.Residual{{Path: folder, Type: ka.ResidualAppSupport, SizeBytes: 1, FileCount: 1}}}}
	_, snapshots, err := ghostReview(ghosts, "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshots[folder].Members; len(got) != 1 || got[0].Path != link {
		t.Fatalf("symlink traversal: %+v", got)
	}
}

func TestGhostReviewRejectsNestedEntryLimit(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "residual")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < ghostReviewMaxEntries; i++ {
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("entry-%04d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ghosts := []ka.Ghost{{AppName: "Synthetic", BundleID: "com.synthetic", Residuals: []ka.Residual{{Path: folder, Type: ka.ResidualAppSupport}}}}
	if _, _, err := ghostReview(ghosts, "", os.Lstat); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected limit refusal: %v", err)
	}
}

func TestGhostJSONShowsReviewedNestedPaths(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "residual")
	nested := filepath.Join(folder, "nested")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(nested, "shown")
	if err := os.WriteFile(child, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	ghosts := []ka.Ghost{{AppName: "Synthetic", BundleID: "com.synthetic", TotalSize: 4, TotalFiles: 1, Residuals: []ka.Residual{{Path: folder, Type: ka.ResidualAppSupport, SizeBytes: 4, FileCount: 1}}}}
	oldJSON, oldSudo, oldOut := JsonOutput, anubisSudo, os.Stdout
	defer func() { JsonOutput, anubisSudo, os.Stdout = oldJSON, oldSudo, oldOut }()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	JsonOutput, anubisSudo, os.Stdout = true, false, w
	err = runKaWith(context.Background(), func(context.Context, bool) ([]ka.Ghost, error) { return ghosts, nil })
	_ = w.Close()
	os.Stdout = oldOut
	data, readErr := io.ReadAll(r)
	_ = r.Close()
	if err != nil || readErr != nil {
		t.Fatalf("scan err=%v read=%v", err, readErr)
	}
	var report ghostReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if !validGhostReviewID(report.ReviewID) || len(report.Ghosts) != 1 || len(report.Ghosts[0].Residuals) != 1 {
		t.Fatalf("invalid report: %+v", report)
	}
	members := report.Ghosts[0].Residuals[0].Members
	if len(members) != 2 || members[0] != nested || members[1] != child {
		t.Fatalf("nested paths not surfaced: %v", members)
	}
}

func TestGhostReviewRejectsInconsistentAndOverflowingTotals(t *testing.T) {
	original, _, b := ghostFixture(t)
	original[0].TotalSize = 2
	if _, _, err := ghostReview(original, "", os.Lstat); err == nil || !strings.Contains(err.Error(), "totals") {
		t.Fatalf("inconsistent totals: %v", err)
	}
	original[0].TotalSize = math.MaxInt64
	original[0].Residuals[0].SizeBytes = math.MaxInt64
	original[0].Residuals = append(original[0].Residuals, ka.Residual{Path: b, Type: ka.ResidualCaches, SizeBytes: 1, FileCount: 1})
	if _, _, err := ghostReview(original, "", os.Lstat); err == nil || !strings.Contains(err.Error(), "overflow") {
		t.Fatalf("overflowing totals: %v", err)
	}
}

func TestGhostReviewRejectsOverlappingResidualRoots(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "parent")
	nested := filepath.Join(folder, "nested")
	sibling := filepath.Join(root, "parent-other")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "file"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	ghosts := []ka.Ghost{{AppName: "Synthetic", BundleID: "com.synthetic", TotalSize: 3, TotalFiles: 3, Residuals: []ka.Residual{
		{Path: folder, Type: ka.ResidualAppSupport, SizeBytes: 1, FileCount: 1},
		{Path: sibling, Type: ka.ResidualCaches, SizeBytes: 1, FileCount: 1},
		{Path: nested, Type: ka.ResidualAppSupport, SizeBytes: 1, FileCount: 1},
	}}}
	if _, _, err := ghostReview(ghosts, "", os.Lstat); err == nil || !strings.Contains(err.Error(), "overlapping") {
		t.Fatalf("overlap not refused: %v", err)
	}
}

func TestGhostJSONPreservesUnreviewableFindingsWithoutAuthorization(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "disappeared")
	ghosts := []ka.Ghost{{AppName: "Synthetic", BundleID: "com.synthetic", TotalSize: 3, TotalFiles: 1, Residuals: []ka.Residual{{Path: missing, Type: ka.ResidualCaches, SizeBytes: 3, FileCount: 1}}}}
	oldJSON, oldSudo, oldOut := JsonOutput, anubisSudo, os.Stdout
	defer func() { JsonOutput, anubisSudo, os.Stdout = oldJSON, oldSudo, oldOut }()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	JsonOutput, anubisSudo, os.Stdout = true, false, w
	err = runKaWith(context.Background(), func(context.Context, bool) ([]ka.Ghost, error) { return ghosts, nil })
	_ = w.Close()
	os.Stdout = oldOut
	data, readErr := io.ReadAll(r)
	_ = r.Close()
	if err != nil || readErr != nil {
		t.Fatalf("scan err=%v read=%v", err, readErr)
	}
	var report ghostReport
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.ReviewID != "" || len(report.Warnings) != 1 || len(report.Ghosts) != 1 || report.Ghosts[0].Residuals[0].Path != missing {
		t.Fatalf("unreviewable report: %+v", report)
	}
}

func TestGhostProtectedSymlinkAncestor(t *testing.T) {
	base := t.TempDir()
	protected := filepath.Join(base, "protected")
	if err := os.Mkdir(protected, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(protected, "data")
	if err := os.WriteFile(target, []byte("owned"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(protected, alias); err != nil {
		t.Fatal(err)
	}
	if !ghostUnderProtected(filepath.Join(alias, "data"), []string{protected + "/"}) {
		t.Fatal("symlinked ancestor escaped protected prefix")
	}
	if !ghostUnderProtected(protected, []string{protected + "/"}) {
		t.Fatal("protected root escaped trailing-slash prefix")
	}
	if ghostUnderProtected(filepath.Join(base, "unrelated"), []string{protected + "/"}) {
		t.Fatal("unrelated missing path unexpectedly protected")
	}
}

func TestGhostCleanProtectedAliasAndMidApplyChange(t *testing.T) {
	base := t.TempDir()
	protected := filepath.Join(base, "protected")
	safeDir := filepath.Join(base, "safe")
	for _, dir := range []string{protected, safeDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "data"), []byte("one"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	first := filepath.Join(base, "first")
	if err := os.WriteFile(first, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(protected, alias); err != nil {
		t.Fatal(err)
	}
	aliasPath := filepath.Join(alias, "data")
	ghosts := []ka.Ghost{{AppName: "Synthetic", BundleID: "com.synthetic", TotalSize: 6, TotalFiles: 2, Residuals: []ka.Residual{
		{Path: first, Type: ka.ResidualPreferences, SizeBytes: 3, FileCount: 1},
		{Path: aliasPath, Type: ka.ResidualCaches, SizeBytes: 3, FileCount: 1},
	}}}
	oldConfirm, oldID, oldApp, oldJSON := ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp, JsonOutput
	defer func() {
		ghostsCleanConfirm, ghostsCleanReviewID, ghostsCleanApp, JsonOutput = oldConfirm, oldID, oldApp, oldJSON
	}()
	ghostsCleanConfirm, ghostsCleanApp, JsonOutput = true, "", true
	scan := func(context.Context, bool) ([]ka.Ghost, error) { return ghosts, nil }
	var moved []string
	mover := func(p string) error { moved = append(moved, p); return nil }
	id, _, err := ghostReview(ghosts, "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	ghostsCleanReviewID = id
	if err := runGhostsCleanWithPolicy(&cobra.Command{}, scan, mover, []string{protected + "/"}); err != nil || len(moved) != 1 || moved[0] != first {
		t.Fatalf("protected alias err=%v moves=%v", err, moved)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(safeDir, alias); err != nil {
		t.Fatal(err)
	}
	id, _, err = ghostReview(ghosts, "", os.Lstat)
	if err != nil {
		t.Fatal(err)
	}
	ghostsCleanReviewID = id
	moved = nil
	mover = func(p string) error {
		moved = append(moved, p)
		if len(moved) == 1 {
			if err := os.Remove(alias); err != nil {
				return err
			}
			if err := os.Symlink(protected, alias); err != nil {
				return err
			}
		}
		return nil
	}
	err = runGhostsCleanWithPolicy(&cobra.Command{}, scan, mover, []string{protected + "/"})
	if err == nil || len(moved) != 1 || moved[0] != first {
		t.Fatalf("changed alias err=%v moves=%v", err, moved)
	}
}
