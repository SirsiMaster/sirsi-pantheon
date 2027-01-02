// Package ka implements the Ghost Hunter module for Sirsi Anubis.
//
// ⚠️ Ka — the spiritual double that persists after the body dies.
// In Egyptian belief, the Ka remains after death and needs sustenance.
// An uninstalled app's remnants ARE its Ka — the spirit lingers on
// your filesystem, consuming resources, polluting Spotlight, and
// haunting your system. Ka Detection finds these spirits and releases them.
//
// This module is a CENTRAL TENET of Sirsi Anubis — not a feature,
// but a foundational capability that distinguishes Anubis from every
// other cleaning tool.
package ka

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/cleaner"
	"github.com/SirsiMaster/sirsi-pantheon/internal/logging"
	"github.com/SirsiMaster/sirsi-pantheon/internal/stele"
)

// Ghost represents a detected Ka — the spirit of a dead application.
type Ghost struct {
	// The name of the dead application
	AppName string

	// The bundle identifier (e.g., "com.parallels.desktop.console")
	BundleID string

	// All residual paths found for this ghost
	Residuals []Residual

	// Total size of all residuals in bytes
	TotalSize int64

	// Total number of files across all residuals
	TotalFiles int

	// Whether this ghost is registered in Launch Services
	InLaunchServices bool

	// How it was detected
	DetectionMethod string
}

// Residual represents a single residual path left by a dead app.
type Residual struct {
	// Absolute path to the residual
	Path string

	// What type of residual this is
	Type ResidualType

	// Size in bytes
	SizeBytes int64

	// Number of files (if directory)
	FileCount int

	// Whether this requires sudo to remove
	RequiresSudo bool
}

// ResidualType categorizes what kind of residual was found.
type ResidualType string

const (
	ResidualPreferences     ResidualType = "Preferences"
	ResidualAppSupport      ResidualType = "Application Support"
	ResidualCaches          ResidualType = "Caches"
	ResidualContainers      ResidualType = "Containers"
	ResidualGroupContainers ResidualType = "Group Containers"
	ResidualSavedState      ResidualType = "Saved State"
	ResidualHTTPStorages    ResidualType = "HTTP Storages"
	ResidualWebKit          ResidualType = "WebKit Data"
	ResidualCookies         ResidualType = "Cookies"
	ResidualAppScripts      ResidualType = "Application Scripts"
	ResidualLogs            ResidualType = "Logs"
	ResidualLaunchAgent     ResidualType = "Launch Agent"
	ResidualLaunchDaemon    ResidualType = "Launch Daemon"
	ResidualReceipts        ResidualType = "Package Receipts"
	ResidualLoginItems      ResidualType = "Login Items"
	ResidualCrashReports    ResidualType = "Crash Reports"
	ResidualGhostApp        ResidualType = "Ghost App (Spotlight)"
)

// residualLocation defines where to search for a specific type of residual.
type residualLocation struct {
	Type         ResidualType
	Dir          string // Parent directory (supports ~)
	RequiresSudo bool
}

// HorusManifest is the interface for the shared filesystem index.
type HorusManifest interface {
	DirSizeAndCount(dir string) (int64, int)
	Exists(path string) bool
}

// Scanner is the Ka ghost detection engine.
type Scanner struct {
	homeDir            string
	appDirs            []string          // Directories to scan for .app bundles
	installedApps      map[string]bool   // Bundle IDs of currently installed apps
	installedNames     map[string]bool   // Names of currently installed apps (lowercase)
	knownBundleIDs     map[string]string // Bundle ID → app name mapping
	DirReader          func(string) ([]os.DirEntry, error)
	ExecCommand        func(context.Context, string, ...string) *exec.Cmd
	ReadBundleIDFn     func(context.Context, string) (string, error)
	SkipLaunchServices bool
	SkipBrew           bool
	Manifest           HorusManifest
	Provider           GhostProvider // Platform-specific detection strategy
}

// NewScanner creates a new Ka scanner with the appropriate platform provider.
func NewScanner() *Scanner {
	homeDir, _ := os.UserHomeDir()
	s := &Scanner{
		homeDir: homeDir,
		appDirs: []string{
			"/Applications",
			filepath.Join(homeDir, "Applications"),
		},
		installedApps:  make(map[string]bool),
		installedNames: make(map[string]bool),
		knownBundleIDs: make(map[string]string),
		DirReader:      os.ReadDir,          // Default implementation
		ExecCommand:    exec.CommandContext, // Default implementation
		ReadBundleIDFn: readBundleIDDefault, // Default implementation
	}

	// Select platform provider
	switch runtime.GOOS {
	case "linux":
		s.Provider = &LinuxProvider{}
	case "windows":
		s.Provider = &WindowsProvider{}
	default:
		s.Provider = &DarwinProvider{}
	}

	return s
}

// readBundleIDDefault reads the CFBundleIdentifier from an app's Info.plist.
func readBundleIDDefault(ctx context.Context, appPath string) (string, error) {
	plistPath := filepath.Join(appPath, "Contents", "Info.plist")

	cmd := exec.CommandContext(ctx, "defaults", "read", plistPath, "CFBundleIdentifier")
	output, err := cmd.Output()
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(output)), nil
}

// Scan discovers all ghosts (Kas) on the system.
// This method has ZERO side effects — it only reads.
func (s *Scanner) Scan(ctx context.Context, includeSudo bool) ([]Ghost, error) {
	logging.Info("Ka: starting ghost scan", "sudo", includeSudo)
	start := time.Now()

	// Step 1: Build inventory of currently installed apps
	logging.Debug("ka scan starting", "includeSudo", includeSudo)
	if err := s.Provider.BuildInstalledIndex(ctx, s); err != nil {
		return nil, fmt.Errorf("failed to index installed apps: %w", err)
	}
	logging.Debug("installed apps indexed", "bundleIDs", len(s.installedApps), "names", len(s.installedNames))

	// Step 2+3: Run filesystem scan and Launch Services scan in parallel.
	// lsregister -dump takes ~5s alone — don't block the filesystem scan.
	var orphans map[string][]Residual
	var lsGhosts map[string]bool

	if s.SkipLaunchServices {
		// Fast path: filesystem-only scan (finds 95%+ of ghosts).
		orphans = s.scanForOrphans(ctx, includeSudo)
		lsGhosts = make(map[string]bool)
	} else {
		// Full path: parallel filesystem + registry scan.
		type scanResult struct {
			ghosts map[string]bool
		}
		resChan := make(chan scanResult, 1)

		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			ghosts := s.Provider.ScanRegistry(ctx, s)
			resChan <- scanResult{ghosts: ghosts}
		}()

		orphans = s.scanForOrphans(ctx, includeSudo)

		select {
		case res := <-resChan:
			lsGhosts = res.ghosts
		case <-ctx.Done():
			logging.Warn("ka: Launch Services scan timed out or canceled")
			lsGhosts = make(map[string]bool)
		}
	}

	// A canceled scan is not an authoritative empty or partial result.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ghost scan interrupted: %w", err)
	}

	// Step 4: Merge orphans into Ghost structures
	ghosts := s.mergeOrphans(orphans, lsGhosts)
	logging.Debug("ka scan complete", "ghosts", len(ghosts), "orphans", len(orphans), "lsGhosts", len(lsGhosts))

	logging.Info("Ka: scan complete", "ghosts", len(ghosts), "duration", time.Since(start))

	stele.Inscribe("ka", stele.TypeKaHunt, "", map[string]string{
		"ghosts":   fmt.Sprintf("%d", len(ghosts)),
		"duration": time.Since(start).String(),
	})
	return ghosts, nil
}

// Clean removes all residuals for a specific ghost.
func (s *Scanner) Clean(ghost Ghost, dryRun bool, useTrash bool) (int64, int, error) {
	var totalFreed int64
	var totalCleaned int

	for _, r := range ghost.Residuals {
		freed, err := cleaner.DeleteFile(r.Path, dryRun, useTrash)
		if err != nil {
			continue // Skip protected paths, log elsewhere
		}
		totalFreed += freed
		totalCleaned++
	}

	if !dryRun {
		stele.Inscribe("ka", stele.TypeKaClean, "", map[string]string{
			"ghost":   ghost.AppName,
			"cleaned": fmt.Sprintf("%d", totalCleaned),
			"freed":   fmt.Sprintf("%d", totalFreed),
		})
	}
	return totalFreed, totalCleaned, nil
}

// scanForOrphans scans residual locations for entries that don't match installed apps.
func (s *Scanner) scanForOrphans(ctx context.Context, includeSudo bool) map[string][]Residual {
	orphans := make(map[string][]Residual)

	locations := s.Provider.ResidualLocations(includeSudo)

	for _, loc := range locations {
		select {
		case <-ctx.Done():
			return orphans
		default:
		}

		dir := expandPath(loc.Dir, s.homeDir)
		entries, err := s.DirReader(dir)
		if err != nil {
			continue
		}

		for _, entry := range entries {
			name := entry.Name()
			appID := s.Provider.ExtractAppID(name)

			if appID == "" {
				continue // Can't identify — skip
			}

			// Skip known system/platform IDs — these are NOT ghosts
			if s.Provider.IsSystemID(appID) {
				continue
			}

			// Is this app still installed?
			if s.isInstalled(appID, name) {
				continue // Not a ghost
			}

			path := filepath.Join(dir, name)
			size := int64(0)
			fileCount := 1

			info, err := os.Lstat(path)
			if err != nil {
				continue
			}
			if info.IsDir() {
				if s.Manifest != nil {
					// Horus: O(1) hash lookup
					size, fileCount = s.Manifest.DirSizeAndCount(path)
				} else {
					// Fallback: combined walk
					size, fileCount = dirSizeAndCount(path)
				}
			} else {
				size = info.Size()
			}

			if size == 0 {
				continue
			}

			residual := Residual{
				Path:         path,
				Type:         loc.Type,
				SizeBytes:    size,
				FileCount:    fileCount,
				RequiresSudo: loc.RequiresSudo,
			}

			// Group by app ID
			orphans[appID] = append(orphans[appID], residual)
		}
	}

	return orphans
}

// mergeOrphans combines filesystem orphans and Launch Services ghosts into Ghost structs.
func (s *Scanner) mergeOrphans(orphans map[string][]Residual, lsGhosts map[string]bool) []Ghost {
	var ghosts []Ghost

	// Create ghost for each orphan group
	seen := make(map[string]bool)
	for bundleID, residuals := range orphans {
		ghost := Ghost{
			AppName:          guessAppName(bundleID),
			BundleID:         bundleID,
			Residuals:        residuals,
			InLaunchServices: lsGhosts[bundleID],
			DetectionMethod:  "filesystem",
		}

		for _, r := range residuals {
			ghost.TotalSize += r.SizeBytes
			ghost.TotalFiles += r.FileCount
		}

		ghosts = append(ghosts, ghost)
		seen[bundleID] = true
	}

	// Add Launch Services ghosts that weren't found via filesystem
	for bundleID := range lsGhosts {
		if seen[bundleID] {
			continue
		}
		ghosts = append(ghosts, Ghost{
			AppName:          guessAppName(bundleID),
			BundleID:         bundleID,
			InLaunchServices: true,
			DetectionMethod:  "launch_services",
		})
	}

	return ghosts
}

// isInstalled checks if a bundle ID or name matches an installed app.
//
// Four resolution strategies, in order of confidence:
//
//  1. Exact bundle-id match against the enumerated app registry.
//  2. Parent-bundle walk: a residual id like "com.openai.chat.Widgets" is a
//     widget/extension whose owner is "com.openai.chat" — if the parent is
//     installed, the child residual belongs to a live app, not a ghost.
//     We strip dot-suffixes one at a time until we hit a 2-segment minimum
//     (so "com.openai" stays a real probe but "com." does not match a TLD).
//  3. Group container ownership: "group.X.Y..." container ids are shared
//     state between siblings of an installed app (e.g. group.com.facebook.family
//     is co-owned by an installed WhatsApp). If ANY installed bundle id has
//     a matching prefix once "group." is stripped, the container is live.
//  4. Name fuzzy match (legacy behavior, kept for entries without a usable id).
func (s *Scanner) isInstalled(bundleID, fileName string) bool {
	if bundleID != "" {
		if s.installedApps[bundleID] {
			return true
		}
		for parent := parentBundleID(bundleID); parent != ""; parent = parentBundleID(parent) {
			if s.installedApps[parent] {
				return true
			}
		}
		if strings.HasPrefix(bundleID, "group.") {
			needle := strings.TrimPrefix(bundleID, "group.")
			for installed := range s.installedApps {
				if installed == needle || hasBundlePrefix(installed, needle) || hasBundlePrefix(needle, installed) {
					return true
				}
			}
		}
	}

	if fileName != "" {
		nameLower := strings.ToLower(fileName)
		for installed := range s.installedNames {
			if strings.Contains(nameLower, installed) {
				return true
			}
		}
	}

	return false
}

// parentBundleID strips the trailing dot-segment from a bundle id, returning
// "" once stripping would leave fewer than two segments. "com.openai.chat.Widgets"
// → "com.openai.chat" → "com.openai" → "" (refuse to strip down to "com.").
func parentBundleID(id string) string {
	idx := strings.LastIndex(id, ".")
	if idx <= 0 {
		return ""
	}
	parent := id[:idx]
	if strings.Count(parent, ".") < 1 {
		return ""
	}
	return parent
}

// hasBundlePrefix reports whether child's bundle id is a dot-segment-aligned
// child of parent (so "com.foo.bar" startsWith "com.foo" returns true but
// "com.foobar" does NOT).
func hasBundlePrefix(child, parent string) bool {
	if parent == "" || child == "" {
		return false
	}
	if child == parent {
		return true
	}
	return strings.HasPrefix(child, parent+".")
}

// indexHomebrewCasks adds Homebrew cask apps to the installed app index.
func (s *Scanner) indexHomebrewCasks(ctx context.Context) (map[string]bool, error) {
	casks := make(map[string]bool)

	if s.SkipBrew {
		return casks, nil
	}

	command := s.ExecCommand(ctx, "brew", "list", "--cask", "-1")
	output, err := command.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return casks, nil
		}
		return nil, err
	}

	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		cask := strings.TrimSpace(scanner.Text())
		if cask != "" {
			casks[cask] = true
			s.installedNames[strings.ToLower(cask)] = true
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return casks, nil
}

// isSystemBundleID returns true if the bundle ID belongs to a macOS system
// component or known platform service that should NOT be flagged as a ghost.
// These are system services, not user-installed apps.
func isSystemBundleID(bundleID string) bool {
	// Apple system components (macOS, iCloud, Siri, etc.)
	if strings.HasPrefix(bundleID, "com.apple.") {
		return true
	}

	// Known system/platform prefixes that create preferences but
	// are not traditional "apps" in /Applications
	systemPrefixes := []string{
		"com.google.drivefs",       // Google Drive File Stream (background service)
		"com.google.keystone",      // Google update agent
		"com.microsoft.OneDrive",   // OneDrive extension services
		"com.microsoft.autoupdate", // Microsoft AutoUpdate
	}

	for _, prefix := range systemPrefixes {
		if strings.HasPrefix(bundleID, prefix) {
			return true
		}
	}

	return false
}

// extractBundleID attempts to extract a bundle ID from a filename.
// Handles patterns like:
//   - com.parallels.desktop.console.plist → com.parallels.desktop.console
//   - com.parallels.desktop.console (directory name)
//   - group.com.docker → com.docker
func extractBundleID(name string) string {
	// Strip common extensions
	name = strings.TrimSuffix(name, ".plist")
	name = strings.TrimSuffix(name, ".savedState")

	// Must look like a bundle ID (contains dots)
	if !strings.Contains(name, ".") {
		return ""
	}

	// Strip "group." prefix
	name = strings.TrimPrefix(name, "group.")

	// Must start with com., org., net., io., etc.
	parts := strings.Split(name, ".")
	if len(parts) < 2 {
		return ""
	}

	// Common TLD prefixes for bundle IDs
	validPrefixes := []string{"com", "org", "net", "io", "dev", "me", "co", "app", "de", "uk", "fr", "jp", "br", "au", "edu"}
	for _, prefix := range validPrefixes {
		if parts[0] == prefix {
			// Ensure there's a non-empty part after the prefix
			if len(parts) > 1 && parts[1] != "" {
				return name
			}
		}
	}

	return ""
}

// guessAppName tries to derive a human-readable app name from a bundle ID.
func guessAppName(bundleID string) string {
	parts := strings.Split(bundleID, ".")
	if len(parts) < 3 {
		return bundleID
	}

	// Take the third part as the app name, capitalize it
	name := parts[2]

	// Handle common patterns
	name = strings.ReplaceAll(name, "-", " ")

	// Capitalize first letter
	if len(name) > 0 {
		name = strings.ToUpper(name[:1]) + name[1:]
	}

	return name
}

func expandPath(path string, homeDir string) string {
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(homeDir, path[2:])
	}
	return path
}

// dirSizeAndCount walks a directory once and returns total size and file count.
func dirSizeAndCount(dir string) (int64, int) {
	var totalSize int64
	count := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			count++
			if info, err := d.Info(); err == nil {
				totalSize += info.Size()
			}
		}
		return nil
	})
	return totalSize, count
}
