// Package updater provides version checking and advisory notifications.
// "Phone home" — checks GitHub Releases API for new versions and advisories.
// Rule A11: NO telemetry. NO tracking. Only checks public GitHub API.
package updater

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrNoCompleteCommercialRelease means the fetched release records contain no
// valid-version release with the exact unified Pantheon DMG and PKG pair.
// It does not describe release records outside that response.
var ErrNoCompleteCommercialRelease = errors.New("no eligible commercial release in response")

const (
	// GitHubReleasesAPI is the endpoint for listing all releases.
	GitHubReleasesAPI = "https://api.github.com/repos/SirsiMaster/sirsi-pantheon/releases?per_page=10"

	// AdvisoryURL is checked for post-release roadblocks and known issues.
	AdvisoryURL = "https://raw.githubusercontent.com/SirsiMaster/sirsi-pantheon/main/ADVISORY.json"

	// checkTimeout is the maximum time to wait for a response.
	checkTimeout = 3 * time.Second
)

// Release represents a GitHub release.
type Release struct {
	TagName     string  `json:"tag_name"`
	Name        string  `json:"name"`
	Body        string  `json:"body"`
	HTMLURL     string  `json:"html_url"`
	PublishedAt string  `json:"published_at"`
	Assets      []Asset `json:"assets"`
}

// Asset is a downloadable binary attached to a release.
type Asset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
	Digest             string `json:"digest,omitempty"`
}

// Advisory represents a post-release notice (roadblocks, critical bugs, etc).
type Advisory struct {
	Version  string   `json:"version"`
	Severity string   `json:"severity"` // "info", "warning", "critical"
	Message  string   `json:"message"`
	Details  string   `json:"details,omitempty"`
	URL      string   `json:"url,omitempty"`
	Affects  []string `json:"affects,omitempty"` // versions affected
}

// AdvisoryFile is the structure of ADVISORY.json in the repo root.
type AdvisoryFile struct {
	Advisories []Advisory `json:"advisories"`
}

// UpdateResult contains the result of a version + advisory check.
type UpdateResult struct {
	CurrentVersion  string
	LatestVersion   string
	UpdateAvailable bool
	ComparisonKnown bool
	ReleaseURL      string
	DownloadURL     string // Platform-specific binary URL
	Advisories      []Advisory
	AdvisoryStatus  string // checked, unavailable, or not_checked
	Error           error
}

type Client struct {
	ReleasesURL string
	AdvisoryURL string
	HTTPClient  *http.Client
}

func NewClient() *Client {
	return &Client{
		ReleasesURL: GitHubReleasesAPI,
		AdvisoryURL: AdvisoryURL,
		HTTPClient:  &http.Client{Timeout: checkTimeout},
	}
}

// Check performs a non-blocking version and advisory check.
// It contacts only public GitHub APIs — no telemetry, no tracking.
// Times out after 3 seconds to never slow down the CLI.
func Check(currentVersion string) *UpdateResult {
	return NewClient().Check(currentVersion)
}

func (c *Client) Check(currentVersion string) *UpdateResult {
	result := &UpdateResult{
		CurrentVersion: currentVersion,
		AdvisoryStatus: "not_checked",
	}

	// Fetch all releases and find the newest one
	release, err := c.fetchNewestRelease()
	if err != nil {
		result.Error = err
		return result
	}

	result.LatestVersion = strings.TrimPrefix(release.TagName, "v")
	result.ReleaseURL = release.HTMLURL

	// Only signal update if the remote version is actually newer
	if normalized, ok := comparableVersion(currentVersion); ok {
		result.ComparisonKnown = true
		result.UpdateAvailable = compareVersions(result.LatestVersion, normalized) > 0
	}

	// A commercial Pantheon update is one unified macOS payload. The release
	// selector below admits only an exact DMG+PKG pair, never a tag alone.
	if dmg := CommercialDMGAsset(release); dmg != nil {
		result.DownloadURL = dmg.BrowserDownloadURL
	}

	// Check advisories
	advisories, advisoryErr := c.fetchAdvisories(currentVersion)
	result.Advisories = advisories
	if advisoryErr != nil {
		result.AdvisoryStatus = "unavailable"
	} else {
		result.AdvisoryStatus = "checked"
	}

	return result
}

// fetchNewestRelease fetches all releases and returns the highest-version
// complete commercial payload. GitHub tags and manually created release records
// are not installable proof: each selected release must expose exactly one
// tag-bound arm64 DMG and PKG with nonempty download URLs and positive sizes.
// This keeps an assetless or partial record from becoming a user-visible update.
func (c *Client) fetchNewestRelease() (*Release, error) {
	resp, err := c.HTTPClient.Get(c.ReleasesURL)
	if err != nil {
		return nil, fmt.Errorf("fetch releases: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub API returned %d", resp.StatusCode)
	}

	var releases []Release
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return nil, fmt.Errorf("decode releases: %w", err)
	}

	if len(releases) == 0 {
		return nil, fmt.Errorf("no releases found")
	}

	var best *Release
	for i := range releases {
		r := &releases[i]
		if _, ok := comparableVersion(r.TagName); !ok || !IsCompleteCommercialRelease(r) {
			continue
		}
		if best == nil {
			best = r
			continue
		}
		rVer := strings.TrimPrefix(r.TagName, "v")
		bVer := strings.TrimPrefix(best.TagName, "v")
		if compareVersions(rVer, bVer) > 0 {
			best = r
		}
	}
	if best == nil {
		return nil, fmt.Errorf("%w: a release requires a valid version and the exact tag-bound Pantheon DMG and PKG pair", ErrNoCompleteCommercialRelease)
	}

	return best, nil
}

// fetchAdvisories checks for post-release roadblocks and known issues.
func (c *Client) fetchAdvisories(currentVersion string) ([]Advisory, error) {
	resp, err := c.HTTPClient.Get(c.AdvisoryURL)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("advisories returned HTTP %d", resp.StatusCode)
	}

	var file struct {
		Advisories json.RawMessage `json:"advisories"`
	}
	decoder := json.NewDecoder(resp.Body)
	if err := decoder.Decode(&file); err != nil {
		return nil, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, errors.New("advisories response contains trailing data")
	}
	if len(file.Advisories) == 0 || string(file.Advisories) == "null" {
		return nil, errors.New("advisories list missing")
	}
	var list []Advisory
	if err := json.Unmarshal(file.Advisories, &list); err != nil {
		return nil, fmt.Errorf("decode advisories list: %w", err)
	}

	// Filter advisories that affect the current version
	var relevant []Advisory
	for _, a := range list {
		if len(a.Affects) == 0 {
			relevant = append(relevant, a) // Affects all versions
			continue
		}
		for _, v := range a.Affects {
			current, currentOK := comparableVersion(currentVersion)
			affected, affectedOK := comparableVersion(v)
			if v == currentVersion || v == "*" || (currentOK && affectedOK && current == affected) {
				relevant = append(relevant, a)
				break
			}
		}
	}

	return relevant, nil
}

// comparableVersion rejects malformed or overflowing versions before any
// numeric comparison. A leading v is the normal build/tag spelling.
func comparableVersion(raw string) (string, bool) {
	v := strings.TrimPrefix(raw, "v")
	if !updateVersionPattern.MatchString(v) {
		return "", false
	}
	core := strings.SplitN(v, "-", 2)[0]
	for _, part := range strings.Split(core, ".") {
		if _, err := strconv.Atoi(part); err != nil {
			return "", false
		}
	}
	if i := strings.IndexByte(v, '-'); i >= 0 {
		for _, part := range strings.Split(v[i+1:], ".") {
			if part == "" || (numericIdentifier(part) && len(part) > 1 && part[0] == '0') {
				return "", false
			}
		}
	}
	return v, true
}

func numericIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// FormatUpdateNotice returns a styled string for CLI display.
func FormatUpdateNotice(result *UpdateResult) string {
	if result.Error != nil || !result.UpdateAvailable {
		return ""
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("\n  𓁢 Update available: %s → %s\n", result.CurrentVersion, result.LatestVersion))
	if result.DownloadURL != "" {
		sb.WriteString(fmt.Sprintf("     Download: %s\n", result.DownloadURL))
	}
	sb.WriteString(fmt.Sprintf("     Release:  %s\n", result.ReleaseURL))

	return sb.String()
}

// FormatAdvisories returns styled advisory notices.
func FormatAdvisories(advisories []Advisory) string {
	if len(advisories) == 0 {
		return ""
	}

	var sb strings.Builder
	for _, a := range advisories {
		icon := "ℹ️"
		switch a.Severity {
		case "warning":
			icon = "⚠️"
		case "critical":
			icon = "🚨"
		}
		sb.WriteString(fmt.Sprintf("\n  %s [%s] %s\n", icon, a.Severity, a.Message))
		if a.Details != "" {
			sb.WriteString(fmt.Sprintf("     %s\n", a.Details))
		}
		if a.URL != "" {
			sb.WriteString(fmt.Sprintf("     More info: %s\n", a.URL))
		}
	}
	return sb.String()
}

// compareVersions compares two semver-like version strings (e.g., "0.4.0-alpha").
// Returns: positive if a > b, negative if a < b, 0 if equal.
// Handles major.minor.patch and optional pre-release suffix.
func compareVersions(a, b string) int {
	aParts, aPre := parseVersion(a)
	bParts, bPre := parseVersion(b)

	// Compare numeric parts (major, minor, patch)
	for i := 0; i < 3; i++ {
		av, bv := 0, 0
		if i < len(aParts) {
			av = aParts[i]
		}
		if i < len(bParts) {
			bv = bParts[i]
		}
		if av != bv {
			return av - bv
		}
	}

	// Numeric parts are equal — compare pre-release.
	// No pre-release > any pre-release (1.0.0 > 1.0.0-alpha).
	if aPre == "" && bPre == "" {
		return 0
	}
	if aPre == "" {
		return 1 // a is stable, b is pre-release
	}
	if bPre == "" {
		return -1 // b is stable, a is pre-release
	}

	// SemVer compares dot-separated prerelease identifiers one by one;
	// numeric identifiers sort numerically and before nonnumeric identifiers.
	aIDs, bIDs := strings.Split(aPre, "."), strings.Split(bPre, ".")
	for i := 0; i < len(aIDs) && i < len(bIDs); i++ {
		av, bv := aIDs[i], bIDs[i]
		an, bn := numericIdentifier(av), numericIdentifier(bv)
		if an && bn && len(av) != len(bv) {
			return len(av) - len(bv)
		}
		if an != bn {
			if an {
				return -1
			}
			return 1
		}
		if cmp := strings.Compare(av, bv); cmp != 0 {
			return cmp
		}
	}
	return len(aIDs) - len(bIDs)
}

// parseVersion splits "0.4.0-alpha" into ([0, 4, 0], "alpha").
func parseVersion(v string) ([]int, string) {
	v = strings.TrimPrefix(v, "v")
	preRelease := ""
	if idx := strings.IndexByte(v, '-'); idx != -1 {
		preRelease = v[idx+1:]
		v = v[:idx]
	}

	parts := strings.Split(v, ".")
	nums := make([]int, len(parts))
	for i, p := range parts {
		n, _ := strconv.Atoi(p)
		nums[i] = n
	}
	return nums, preRelease
}
