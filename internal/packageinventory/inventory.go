// Package packageinventory verifies the final Pantheon.app payload without
// executing anything inside the bundle. It is deliberately descriptor-rooted:
// every directory and regular file is opened relative to a retained parent
// descriptor with O_NOFOLLOW, then revalidated before acceptance.
package packageinventory

import (
	"bytes"
	"crypto/sha256"
	"debug/macho"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

const Schema = "pantheon.package-inventory/v1"

const (
	ApolloCapabilityInfoKey           = "SirsiApolloNativeCapability"
	ApolloCapabilityEnabled           = "enabled"
	ApolloCapabilityDisabled          = "disabled"
	ApolloCapabilityLegacyDevelopment = "legacy-development"
)

// maxPayloadFileSize bounds one regular file admitted to the signed Pantheon
// app. The Go CLI is a real native executable and currently exceeds 32 MiB;
// the previous 32 MiB parser cap made the verifier reject the product it is
// meant to attest. 256 MiB keeps the reader bounded while leaving deliberate
// room for the two canonical native engines without accepting an unbounded
// payload.
const maxPayloadFileSize = 256 << 20

type Expectations struct {
	Version              string
	Build                string
	InfoPlist            []byte
	PkgInfo              []byte
	LaunchAgent          []byte
	BrandLogo            []byte
	ThirdPartyNotices    []byte
	ApolloCapability     string
	ApolloProfile        []byte
	RequireCodeSignature bool
}

type Entry struct {
	Path   string `json:"path"`
	Type   string `json:"type"`
	Dev    uint64 `json:"dev"`
	Ino    uint64 `json:"ino"`
	Mode   uint32 `json:"mode"`
	Nlink  uint64 `json:"nlink"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
}

type Report struct {
	Schema      string  `json:"schema"`
	Version     string  `json:"version"`
	Build       string  `json:"build"`
	Entries     []Entry `json:"entries"`
	PythonFree  bool    `json:"python_free"`
	EngineCount int     `json:"engine_count"`
	RootMode    uint32  `json:"root_mode"`
}

var allowed = map[string]string{
	"Contents":                                      "directory",
	"Contents/Info.plist":                           "regular",
	"Contents/PkgInfo":                              "regular",
	"Contents/MacOS":                                "directory",
	"Contents/MacOS/sirsi":                          "regular",
	"Contents/MacOS/sirsi-menubar":                  "regular",
	"Contents/Resources":                            "directory",
	"Contents/Resources/ai.sirsi.pantheon.plist":    "regular",
	"Contents/Resources/sirsi-logo-white.png":       "regular",
	"Contents/Resources/THIRD-PARTY-NOTICES.txt":    "regular",
	"Contents/Resources/Apollo":                     "directory",
	"Contents/Resources/Apollo/native-profile.json": "regular",
	// Stack Lab is shipped inside the app as the versioned, inspectable
	// methodology contract. Keep this allowlist exact: a new recipe is a
	// deliberate payload and verifier change, never ambient bundle content.
	"Contents/Resources/StackLab":                                              "directory",
	"Contents/Resources/StackLab/anubis-trash-receipt-v1.json":                 "regular",
	"Contents/Resources/StackLab/apollo-sne-telemetry-v1.json":                 "regular",
	"Contents/Resources/StackLab/maat-system-one-recipe-v1.json":               "regular",
	"Contents/Resources/StackLab/maat-pod-authority-service-recipe-v1.json":    "regular",
	"Contents/Resources/StackLab/maat-wing-v1.json":                            "regular",
	"Contents/Resources/StackLab/mercury-consumer-recipe-v1.json":              "regular",
	"Contents/Resources/StackLab/model-router-generation-requirements-v1.json": "regular",
	"Contents/Resources/StackLab/model-router-v1-recipe-v1.json":               "regular",
	"Contents/Resources/StackLab/native-stacklab-surface-recipe-v1.json":       "regular",
	"Contents/Resources/StackLab/pantheon-native-workspace-v1.json":            "regular",
	"Contents/Resources/StackLab/pantheon.pt-wing-001-wing-v1.json":            "regular",
	"Contents/Resources/StackLab/pantheon-release-artifact-recipe-v1.json":     "regular",
	"Contents/Resources/StackLab/ra-horus-fabric-recipe-v1.json":               "regular",
	"Contents/Resources/StackLab/ra-horus-fabric-wing-v1.json":                 "regular",
	"Contents/Resources/StackLab/v2":                                           "directory",
	"Contents/Resources/StackLab/v2/PROVENANCE.md":                             "regular",
	"Contents/Resources/StackLab/v2/wing.schema.json":                          "regular",
	"Contents/_CodeSignature":                                                  "directory",
	"Contents/_CodeSignature/CodeResources":                                    "regular",
	// macOS can emit CodeResources directly under Contents as well as under
	// _CodeSignature when the bundle is re-signed by the enrolled service. Both
	// locations are legitimate and are retained in the signed bundle.
	"Contents/CodeResources": "regular",
}

// Verify returns a deterministic, non-executing inventory. The bundle root,
// all directories, and all leaves are opened through retained descriptors.
func Verify(appPath string, expected Expectations) (Report, error) {
	if strings.TrimSpace(appPath) == "" {
		return Report{}, errors.New("package inventory: app path is required")
	}
	rootFD, err := unix.Open(appPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return Report{}, fmt.Errorf("package inventory: open app root: %w", err)
	}
	defer unix.Close(rootFD)
	var rootBefore unix.Stat_t
	if err := unix.Fstat(rootFD, &rootBefore); err != nil {
		return Report{}, fmt.Errorf("package inventory: fstat app root: %w", err)
	}
	if err := validatePublicMode(".", "directory", uint32(rootBefore.Mode)); err != nil {
		return Report{}, err
	}

	snapshot := &scanSnapshot{entries: make(map[string]Entry), bytes: make(map[string][]byte)}
	if err := scanDir(rootFD, "", snapshot); err != nil {
		return Report{}, err
	}
	if err := finalNamespaceRescan(rootFD, snapshot); err != nil {
		return Report{}, err
	}
	var rootAfter unix.Stat_t
	if err := unix.Fstat(rootFD, &rootAfter); err != nil {
		return Report{}, fmt.Errorf("package inventory: final fstat app root: %w", err)
	}
	if rootAfter.Dev != rootBefore.Dev || rootAfter.Ino != rootBefore.Ino || rootAfter.Mode != rootBefore.Mode {
		return Report{}, errors.New("package inventory: app root identity/mode changed")
	}

	entries := make([]Entry, 0, len(snapshot.entries))
	for _, entry := range snapshot.entries {
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	report := Report{Schema: Schema, Version: expected.Version, Build: expected.Build, Entries: entries, PythonFree: true, RootMode: uint32(rootBefore.Mode)}
	for _, entry := range entries {
		if entry.Path == "Contents/MacOS/sirsi" || entry.Path == "Contents/MacOS/sirsi-menubar" {
			report.EngineCount++
		}
	}
	if err := validateReport(report, snapshot.bytes, expected); err != nil {
		return Report{}, err
	}
	return report, nil
}

type scanSnapshot struct {
	entries map[string]Entry
	bytes   map[string][]byte
}

func scanDir(fd int, parent string, snapshot *scanSnapshot) error {
	return scanDirOwned(fd, parent, snapshot, false)
}

func scanDirOwned(fd int, parent string, snapshot *scanSnapshot, closeFD bool) error {
	if closeFD {
		defer unix.Close(fd)
	}
	names, err := directoryNames(fd, parent)
	if err != nil {
		return fmt.Errorf("package inventory: enumerate %q: %w", parent, err)
	}
	sort.Strings(names)
	for _, name := range names {
		rel := name
		if parent != "" {
			rel = parent + "/" + name
		}
		if _, ok := allowed[rel]; !ok {
			return fmt.Errorf("package inventory: unexpected entry %q", rel)
		}
		var before unix.Stat_t
		if err := unix.Fstatat(fd, name, &before, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("package inventory: stat %q: %w", rel, err)
		}
		if before.Mode&unix.S_IFMT == unix.S_IFLNK {
			return fmt.Errorf("package inventory: symlink rejected at %q", rel)
		}
		wantType, ok := allowed[rel]
		if !ok || statType(uint32(before.Mode)) != wantType {
			return fmt.Errorf("package inventory: type mismatch at %q", rel)
		}
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if wantType == "directory" {
			flags |= unix.O_DIRECTORY
		}
		childFD, err := unix.Openat(fd, name, flags, 0)
		if err != nil {
			return fmt.Errorf("package inventory: open %q: %w", rel, err)
		}
		var opened unix.Stat_t
		if err := unix.Fstat(childFD, &opened); err != nil {
			unix.Close(childFD)
			return fmt.Errorf("package inventory: fstat %q: %w", rel, err)
		}
		if !sameIdentity(before, opened) {
			unix.Close(childFD)
			return fmt.Errorf("package inventory: substitution detected before visit %q", rel)
		}
		if err := validatePublicMode(rel, wantType, uint32(opened.Mode)); err != nil {
			unix.Close(childFD)
			return err
		}

		entry := Entry{Path: rel, Type: wantType, Dev: uint64(opened.Dev), Ino: uint64(opened.Ino), Mode: uint32(opened.Mode), Nlink: uint64(opened.Nlink), Size: opened.Size}
		if wantType == "directory" {
			snapshot.entries[rel] = entry
			if err := scanDirOwned(childFD, rel, snapshot, true); err != nil {
				return err
			}
		} else {
			content, digest, err := readStable(childFD, opened, rel)
			unix.Close(childFD)
			if err != nil {
				return err
			}
			entry.SHA256 = digest
			snapshot.entries[rel] = entry
			snapshot.bytes[rel] = content
		}
		var after unix.Stat_t
		if err := unix.Fstatat(fd, name, &after, unix.AT_SYMLINK_NOFOLLOW); err != nil || !sameIdentity(opened, after) {
			if err != nil {
				return fmt.Errorf("package inventory: parent continuity failed at %q: %w", rel, err)
			}
			return fmt.Errorf("package inventory: parent continuity failed at %q", rel)
		}
	}
	return nil
}

// Public modes are part of the artifact contract, not os.access by the builder
// UID. Exact masks reject set-ID/sticky bits, writable resources and executable
// promotion, including validly signed but unreadable CodeResources metadata.
func validatePublicMode(rel, kind string, mode uint32) error {
	want := uint32(0o644)
	if kind == "directory" || rel == "Contents/MacOS/sirsi" || rel == "Contents/MacOS/sirsi-menubar" {
		want = 0o755
	}
	if mode&0o7777 != want {
		return fmt.Errorf("package inventory: public mode mismatch at %q: got %04o want %04o", rel, mode&0o7777, want)
	}
	return nil
}

func finalNamespaceRescan(rootFD int, snapshot *scanSnapshot) error {
	current := &scanSnapshot{entries: make(map[string]Entry), bytes: make(map[string][]byte)}
	if err := rescanDir(rootFD, "", current); err != nil {
		return err
	}
	if len(current.entries) != len(snapshot.entries) {
		return fmt.Errorf("package inventory: namespace changed after file read")
	}
	for rel, expected := range snapshot.entries {
		actual, ok := current.entries[rel]
		if !ok {
			return fmt.Errorf("package inventory: namespace changed after file read at %q", rel)
		}
		if !sameEntryIdentity(expected, actual) {
			return fmt.Errorf("package inventory: entry identity changed after file read at %q", rel)
		}
		if expected.Type == "regular" && expected.SHA256 != actual.SHA256 {
			return fmt.Errorf("package inventory: content changed after file read at %q", rel)
		}
	}
	return nil
}

func rescanDir(fd int, parent string, snapshot *scanSnapshot) error {
	names, err := directoryNames(fd, parent)
	if err != nil {
		return fmt.Errorf("package inventory: rescan directory %q: %w", parent, err)
	}
	sort.Strings(names)
	for _, name := range names {
		rel := name
		if parent != "" {
			rel = parent + "/" + name
		}
		if _, ok := allowed[rel]; !ok {
			return fmt.Errorf("package inventory: late unexpected entry %q", rel)
		}
		var st unix.Stat_t
		if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("package inventory: rescan stat %q: %w", rel, err)
		}
		if st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return fmt.Errorf("package inventory: late symlink at %q", rel)
		}
		wantType := statType(uint32(st.Mode))
		if wantType != allowed[rel] {
			return fmt.Errorf("package inventory: rescan type mismatch at %q", rel)
		}
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if wantType == "directory" {
			flags |= unix.O_DIRECTORY
		}
		childFD, err := unix.Openat(fd, name, flags, 0)
		if err != nil {
			return fmt.Errorf("package inventory: rescan open %q: %w", rel, err)
		}
		var opened unix.Stat_t
		if err := unix.Fstat(childFD, &opened); err != nil {
			unix.Close(childFD)
			return fmt.Errorf("package inventory: rescan fstat %q: %w", rel, err)
		}
		if !sameIdentity(st, opened) {
			unix.Close(childFD)
			return fmt.Errorf("package inventory: rescan substitution at %q", rel)
		}
		entry := Entry{Path: rel, Type: wantType, Dev: uint64(opened.Dev), Ino: uint64(opened.Ino), Mode: uint32(opened.Mode), Nlink: uint64(opened.Nlink), Size: opened.Size}
		if wantType == "directory" {
			if err := rescanDir(childFD, rel, snapshot); err != nil {
				unix.Close(childFD)
				return err
			}
			unix.Close(childFD)
		} else {
			content, digest, err := readStable(childFD, opened, rel)
			unix.Close(childFD)
			if err != nil {
				return err
			}
			entry.SHA256 = digest
			snapshot.bytes[rel] = content
		}
		snapshot.entries[rel] = entry
		var after unix.Stat_t
		if err := unix.Fstatat(fd, name, &after, unix.AT_SYMLINK_NOFOLLOW); err != nil || !sameIdentity(opened, after) {
			if err != nil {
				return fmt.Errorf("package inventory: rescan parent continuity failed at %q: %w", rel, err)
			}
			return fmt.Errorf("package inventory: rescan parent continuity failed at %q", rel)
		}
	}
	return nil
}

func sameEntryIdentity(a, b Entry) bool {
	return a.Path == b.Path && a.Type == b.Type && a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Nlink == b.Nlink && a.Size == b.Size
}

func directoryNames(fd int, parent string) ([]string, error) {
	dupFD, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(dupFD), parent)
	if file == nil {
		unix.Close(dupFD)
		return nil, fmt.Errorf("open directory %q", parent)
	}
	names, readErr := file.Readdirnames(-1)
	closeErr := file.Close()
	if readErr != nil {
		return nil, readErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return names, nil
}

func readStable(fd int, opened unix.Stat_t, rel string) ([]byte, string, error) {
	first, readErr := readOnce(fd, opened.Size)
	if readErr != nil {
		return nil, "", fmt.Errorf("package inventory: read %q: %w", rel, readErr)
	}
	if _, seekErr := unix.Seek(fd, 0, 0); seekErr != nil {
		return nil, "", fmt.Errorf("package inventory: rewind %q: %w", rel, seekErr)
	}
	second, confirmErr := readOnce(fd, opened.Size)
	if confirmErr != nil || string(first) != string(second) {
		return nil, "", fmt.Errorf("package inventory: content changed during read %q", rel)
	}
	var after unix.Stat_t
	if statErr := unix.Fstat(fd, &after); statErr != nil || !sameIdentity(opened, after) {
		return nil, "", fmt.Errorf("package inventory: identity changed during read %q", rel)
	}
	sum := sha256.Sum256(first)
	return first, hex.EncodeToString(sum[:]), nil
}

func readOnce(fd int, size int64) ([]byte, error) {
	if size < 0 || size > maxPayloadFileSize {
		return nil, fmt.Errorf("invalid file size %d", size)
	}
	data := make([]byte, 0, size)
	buf := make([]byte, 32<<10)
	for {
		n, err := unix.Read(fd, buf)
		if n > 0 {
			data = append(data, buf[:n]...)
		}
		if err == io.EOF || n == 0 {
			return data, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func validateReport(report Report, contents map[string][]byte, expected Expectations) error {
	if report.Schema != Schema || !report.PythonFree || report.EngineCount != 2 {
		return errors.New("package inventory: malformed report")
	}
	switch expected.ApolloCapability {
	case ApolloCapabilityEnabled:
		if len(expected.ApolloProfile) == 0 {
			return errors.New("package inventory: enabled Apollo capability requires an explicit profile")
		}
	case ApolloCapabilityDisabled:
		if len(expected.ApolloProfile) != 0 {
			return errors.New("package inventory: disabled Apollo capability forbids a profile")
		}
	case ApolloCapabilityLegacyDevelopment:
	default:
		return errors.New("package inventory: explicit Apollo capability is required")
	}
	if len(expected.ThirdPartyNotices) == 0 || !hasExact(report, "Contents/Resources/THIRD-PARTY-NOTICES.txt", expected.ThirdPartyNotices) {
		return errors.New("package inventory: canonical third-party notices mismatch")
	}
	if !hasExact(report, "Contents/Info.plist", expected.InfoPlist) || !hasExact(report, "Contents/PkgInfo", expected.PkgInfo) || !hasExact(report, "Contents/Resources/ai.sirsi.pantheon.plist", expected.LaunchAgent) || !hasExact(report, "Contents/Resources/sirsi-logo-white.png", expected.BrandLogo) {
		return errors.New("package inventory: canonical payload bytes mismatch")
	}
	const apolloProfilePath = "Contents/Resources/Apollo/native-profile.json"
	_, hasApollo := contents[apolloProfilePath]
	if len(expected.ApolloProfile) != 0 {
		if len(expected.ApolloProfile) > 64<<10 || !hasExact(report, apolloProfilePath, expected.ApolloProfile) {
			return errors.New("package inventory: canonical Apollo profile mismatch")
		}
	} else if hasApollo {
		return errors.New("package inventory: Apollo profile requires explicit canonical input")
	}
	previous := ""
	seen := make(map[string]struct{}, len(report.Entries))
	for _, entry := range report.Entries {
		if entry.Path == "" || path.IsAbs(entry.Path) || strings.Contains(entry.Path, "..") || entry.Path <= previous {
			return errors.New("package inventory: entries are not a deterministic relative sequence")
		}
		previous = entry.Path
		if _, duplicate := seen[entry.Path]; duplicate {
			return fmt.Errorf("package inventory: duplicate entry %q", entry.Path)
		}
		seen[entry.Path] = struct{}{}
		if expectedType, ok := allowed[entry.Path]; !ok || expectedType != entry.Type {
			return fmt.Errorf("package inventory: malformed entry %q", entry.Path)
		}
		if entry.Type == "regular" && len(entry.SHA256) != 64 {
			return fmt.Errorf("package inventory: missing digest %q", entry.Path)
		}
		if strings.Contains(strings.ToLower(entry.Path), "python") || strings.Contains(strings.ToLower(entry.Path), ".py") {
			return fmt.Errorf("package inventory: Python payload rejected at %q", entry.Path)
		}
		if data, ok := contents[entry.Path]; ok && expected.RequireCodeSignature && (entry.Path == "Contents/MacOS/sirsi" || entry.Path == "Contents/MacOS/sirsi-menubar") {
			if err := validateMachOLinkage(entry.Path, data); err != nil {
				return err
			}
		}
	}
	signatureLayouts := 0
	for _, signaturePath := range []string{"Contents/_CodeSignature/CodeResources", "Contents/CodeResources"} {
		if _, ok := seen[signaturePath]; ok {
			signatureLayouts++
		}
	}
	if expected.RequireCodeSignature {
		if signatureLayouts == 0 {
			return errors.New("package inventory: missing CodeResources signature layout")
		}
	}
	for required := range allowed {
		if strings.HasPrefix(required, "Contents/Resources/Apollo") && len(expected.ApolloProfile) == 0 {
			if _, present := seen[required]; present {
				return errors.New("package inventory: unexpected unbound Apollo resource")
			}
			continue
		}
		if strings.HasPrefix(required, "Contents/_CodeSignature") || required == "Contents/CodeResources" {
			continue
		}
		if _, ok := seen[required]; !ok {
			return fmt.Errorf("package inventory: missing required entry %q", required)
		}
	}
	return nil
}

// validateMachOLinkage checks actual Mach-O load commands. A production Go
// binary naturally contains words such as "python" in user-facing help and
// diagnostics; those bytes are not a linked interpreter. The release
// invariant is about shipped frameworks and dynamic dependencies, which are
// represented by LC_LOAD_DYLIB records.
func validateMachOLinkage(path string, data []byte) error {
	file, err := macho.NewFile(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("package inventory: expected Mach-O executable at %q: %w", path, err)
	}
	defer file.Close()
	for _, load := range file.Loads {
		dylib, ok := load.(*macho.Dylib)
		if !ok {
			continue
		}
		name := strings.ToLower(dylib.Name)
		if strings.Contains(name, "libpython") || strings.Contains(name, "python.framework") {
			return fmt.Errorf("package inventory: Python linkage rejected at %q", path)
		}
	}
	return nil
}

func hasExact(report Report, rel string, want []byte) bool {
	for _, entry := range report.Entries {
		if entry.Path == rel {
			return entry.SHA256 == digest(want)
		}
	}
	return false
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func statType(mode uint32) string {
	switch mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return "directory"
	case unix.S_IFREG:
		return "regular"
	default:
		return "other"
	}
}

func sameIdentity(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Nlink == b.Nlink && a.Size == b.Size
}
