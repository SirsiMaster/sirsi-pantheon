package setup

import (
	"context"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
)

// Surface is a user-facing way to drive Pantheon. The underlying capabilities
// are identical across every surface — one engine, swappable faces. A surface
// is only a front-end; switching surface never changes what Pantheon can do.
type Surface string

const (
	// SurfaceCLI is direct terminal commands (`sirsi scan`, ...). Always present
	// once the binary is installed.
	SurfaceCLI Surface = "cli"
	// SurfaceTUI is the full-screen terminal app.
	SurfaceTUI Surface = "tui"
	// SurfaceIDE is invisible programmatic access for AI IDEs via the MCP server.
	SurfaceIDE Surface = "ide"
	// SurfaceMenubar is the macOS menu bar app. Installed by default on macOS,
	// not part of the opt-in selection.
	SurfaceMenubar Surface = "menubar"
	// SurfaceGUI is the macOS native app (later-phase polish surface).
	SurfaceGUI Surface = "gui"
	// SurfaceSupervisor is the resident Horus agent-router LaunchAgent. Like the
	// menubar it is installed by default on macOS and is not part of the opt-in
	// set; it is not a user-facing surface but reuses InstallResult for a uniform
	// install report.
	SurfaceSupervisor Surface = "supervisor"
	// SurfaceMaatGate is the 𓆄 Ma'at pre-push gate (git core.hooksPath →
	// .githooks). Not a user-facing surface; reuses InstallResult for a uniform
	// install report. Armed only inside a Pantheon source clone (contributors).
	SurfaceMaatGate Surface = "maat-gate"
	// SurfaceRouterDaemons is the router background automation. Since the
	// single-backstop fold it means: the ONE resident supervisor carries the
	// dispatch, sweep, and registry-police duties, and any legacy per-duty
	// LaunchAgents are migrated away. Installed by default on macOS; reuses
	// InstallResult for a uniform install report. The constant keeps its
	// historical value for report/JSON stability.
	SurfaceRouterDaemons Surface = "router-daemons"
	// SurfaceGemmaBroker is the reboot-durable local model broker LaunchAgent
	// (ADR-045). Installed by default on macOS with the MLX runtime present;
	// reuses InstallResult for a uniform install report.
	SurfaceGemmaBroker Surface = "gemma-broker"
)

// Selectable returns the surfaces a user opts into at install time
// (multi-select). The menubar is installed by default on macOS and is not
// listed here; the GUI is a later-phase surface.
func Selectable() []Surface {
	return []Surface{SurfaceCLI, SurfaceTUI, SurfaceIDE}
}

// Title is the human label for a surface.
func (s Surface) Title() string {
	switch s {
	case SurfaceCLI:
		return "CLI"
	case SurfaceTUI:
		return "TUI"
	case SurfaceIDE:
		return "IDE (MCP)"
	case SurfaceMenubar:
		return "Menubar"
	case SurfaceGUI:
		return "GUI"
	case SurfaceSupervisor:
		return "Agent routing"
	case SurfaceMaatGate:
		return "Ma'at gate"
	case SurfaceRouterDaemons:
		return "Router automation"
	case SurfaceGemmaBroker:
		return "Local model"
	}
	return string(s)
}

// Detail describes what selecting the surface installs/enables.
func (s Surface) Detail() string {
	switch s {
	case SurfaceCLI:
		return "Direct terminal commands — the foundation, always installed"
	case SurfaceTUI:
		return "Full-screen terminal dashboard (launch with `sirsi surface use tui`)"
	case SurfaceIDE:
		return "Invisible access for AI IDEs (Claude, Cursor) via the MCP server"
	case SurfaceMenubar:
		return "macOS menu bar app — installed by default"
	case SurfaceGUI:
		return "macOS native app"
	case SurfaceSupervisor:
		return "Resident Horus agent-router supervisor — installed by default"
	case SurfaceMaatGate:
		return "𓆄 Ma'at pre-push gate — gofmt + vet + golangci-lint + tests before push"
	case SurfaceRouterDaemons:
		return "Background router automation, folded into the one resident supervisor"
	case SurfaceGemmaBroker:
		return "On-device AI model, kept alive across crashes and reboots"
	}
	return ""
}

// InstallResult reports the outcome of enabling one surface.
type InstallResult struct {
	Surface         Surface
	Status          Status
	Message         string
	IntentionalSkip bool // observed user stop intent; not a generic preserved/unknown state
}

// ── Menubar ────────────────────────────────────────────────────────────────

// menubarPlistLabel is the LaunchAgent label for the menu bar app.
const menubarPlistLabel = "ai.sirsi.pantheon"

// menubarPlistContent renders the LaunchAgent for a known absolute binary path.
//
// Register the executable directly, without shell interpolation. PATH keeps
// absolute installer entries first, then adds standard user and Homebrew paths.
// It is captured at installation and does not evaluate later login-shell changes.
func menubarPlistContent(binPath string) (string, error) {
	if !filepath.IsAbs(binPath) || filepath.Clean(binPath) != binPath || !menubarXMLSafe(binPath) {
		return "", fmt.Errorf("invalid menubar executable path")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve menubar home: %w", err)
	}
	path, err := menubarSearchPath(os.Getenv("PATH"), home)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>ai.sirsi.pantheon</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>%s</string>
	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
	<string>/tmp/sirsi-menubar.log</string>
	<key>StandardErrorPath</key>
	<string>/tmp/sirsi-menubar.err</string>
	<key>ProcessType</key>
	<string>Interactive</string>
</dict>
</plist>
`, html.EscapeString(binPath), html.EscapeString(path)), nil
}

func menubarXMLSafe(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r&0xffff == 0xfffe || r&0xffff == 0xffff {
			return false
		}
	}
	return true
}

func menubarSearchPath(raw, home string) (string, error) {
	if !menubarXMLSafe(raw) || !menubarXMLSafe(home) {
		return "", fmt.Errorf("invalid character in menubar PATH")
	}
	parts := strings.Split(raw, string(os.PathListSeparator))
	if filepath.IsAbs(home) && !strings.ContainsRune(home, os.PathListSeparator) {
		parts = append(parts, filepath.Join(home, ".local", "bin"))
	}
	parts = append(parts, "/opt/homebrew/bin", "/usr/local/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin")
	seen := make(map[string]bool)
	var paths []string
	for _, part := range parts {
		if !filepath.IsAbs(part) || seen[part] {
			continue
		}
		seen[part] = true
		paths = append(paths, part)
	}
	return strings.Join(paths, string(os.PathListSeparator)), nil
}

// MenubarBinaryPath returns the resolved path to the sirsi-menubar binary, or
// empty if it is not installed. It looks on PATH and next to the running sirsi
// binary (the release archive ships them side by side).
func MenubarBinaryPath() string {
	if p, err := exec.LookPath("sirsi-menubar"); err == nil {
		return p
	}
	if sibling := filepath.Join(filepath.Dir(BinaryPath()), "sirsi-menubar"); fileExists(sibling) {
		return sibling
	}
	return ""
}

// SirsiBinaryPath resolves the `sirsi` binary without depending on $PATH —
// LaunchAgent children inherit a stripped PATH that excludes ~/.local/bin.
// Order: $SIRSI_BINARY env → sibling of os.Executable() → LookPath →
// well-known install dirs → bare "sirsi" fallback. All bare-sirsi callers
// MUST use this (cmd/sirsi-menubar, cmd/sirsi-gui, internal/selfupdate,
// internal/ra).
func SirsiBinaryPath() string {
	if env := strings.TrimSpace(os.Getenv("SIRSI_BINARY")); env != "" {
		return env
	}
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		if sibling := filepath.Join(filepath.Dir(exe), "sirsi"); fileExists(sibling) {
			return sibling
		}
	}
	if p, err := exec.LookPath("sirsi"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, c := range []string{
		filepath.Join(home, ".local", "bin", "sirsi"),
		"/opt/homebrew/bin/sirsi",
		"/usr/local/bin/sirsi",
	} {
		if fileExists(c) {
			return c
		}
	}
	return "sirsi"
}

// GUIBinaryPath returns the resolved path to the sirsi-gui binary (the macOS
// GUI surface), or empty if it is not installed. Looks on PATH and next to the
// running sirsi binary.
func GUIBinaryPath() string {
	if p, err := exec.LookPath("sirsi-gui"); err == nil {
		return p
	}
	if sibling := filepath.Join(filepath.Dir(BinaryPath()), "sirsi-gui"); fileExists(sibling) {
		return sibling
	}
	return ""
}

// menubarPlistPath is where the LaunchAgent is written.
func menubarPlistPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", menubarPlistLabel+".plist")
}

// MenubarInstalled reports whether the LaunchAgent is in place.
func MenubarInstalled() bool {
	return runtime.GOOS == "darwin" && fileExists(menubarPlistPath())
}

func menubarQuarantined() (bool, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return false, err
	}
	_, err = os.Lstat(liveness.MenubarQuarantineMarkerPath(home))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

// InstallMenubar writes the LaunchAgent and loads it so the menu bar app starts
// now and at every login. macOS only.
func InstallMenubar() InstallResult {
	res := InstallResult{Surface: SurfaceMenubar}
	if runtime.GOOS != "darwin" {
		res.Status, res.Message = StatusSkipped, "menubar is macOS only"
		return res
	}
	home, err := CurrentMenubarAccountHome()
	if err != nil {
		res.Status, res.Message = StatusFailed, "menubar home unavailable"
		return res
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = liveness.WithMenubarLifecycleLock(ctx, home, func() error {
		res = installMenubar(inspectCurrentMenubarLifecycle, bootstrapCurrentMenubar)
		return nil
	})
	if err != nil {
		res.Status, res.Message = StatusFailed, "menubar lifecycle lock unavailable: "+err.Error()
	}
	return res
}

func bootstrapCurrentMenubar(path string) error {
	uid := os.Getuid()
	if uid <= 0 || os.Geteuid() != uid {
		return fmt.Errorf("menubar launch requires the current GUI user")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "/bin/launchctl", "bootstrap", fmt.Sprintf("gui/%d", uid), path).Run()
}

func installMenubar(inspect func() (MenubarLifecycleState, error), bootstrap func(string) error) InstallResult {
	return installMenubarWithPublisher(inspect, bootstrap, publishFreshMenubarPlistWithIdentity)
}

func installMenubarWithPublisher(inspect func() (MenubarLifecycleState, error), bootstrap func(string) error, publish func(string, []byte) (*os.File, error)) InstallResult {
	res := InstallResult{Surface: SurfaceMenubar}
	if runtime.GOOS != "darwin" {
		res.Status, res.Message = StatusSkipped, "menubar is macOS only"
		return res
	}
	quarantined, err := menubarQuarantined()
	if err != nil {
		res.Status, res.Message = StatusFailed, "menubar quarantine state unavailable"
		return res
	}
	if quarantined {
		res.Status, res.Message = StatusSkipped, "menubar is quarantined; existing stop intent was preserved"
		res.IntentionalSkip = true
		return res
	}
	// Prefer the installer-owned app. Selection checks the executable path, not
	// its signature. A standalone fallback is used as-is: setup must not rewrite
	// or re-sign a user binary or application bundle.
	target := installerMenubarExec(installerAppsDir)
	bin := ""
	if target == "" {
		bin = MenubarBinaryPath()
		if bin == "" {
			res.Status = StatusFailed
			res.Message = "sirsi-menubar binary not found in Pantheon.app, on PATH or beside sirsi"
			return res
		}
	}
	if inspect == nil || bootstrap == nil || publish == nil {
		res.Status, res.Message = StatusFailed, "menubar lifecycle operation unavailable"
		return res
	}
	state, err := inspect()
	if err != nil {
		res.Status, res.Message = StatusFailed, "menubar state inspection unavailable"
		return res
	}
	if err := menubarFreshInstallDecision(state); err != nil {
		res.Status, res.Message = StatusSkipped, err.Error()
		res.IntentionalSkip = state.Quarantined
		return res
	}
	if bin != "" {
		target = bin
	}

	path := menubarPlistPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		res.Status, res.Message = StatusFailed, err.Error()
		return res
	}
	state, err = inspect()
	if err != nil {
		res.Status, res.Message = StatusFailed, "menubar state inspection unavailable before install"
		return res
	}
	if err := menubarFreshInstallDecision(state); err != nil {
		res.Status, res.Message = StatusSkipped, err.Error()
		res.IntentionalSkip = state.Quarantined
		return res
	}
	content, err := menubarPlistContent(target)
	if err != nil {
		res.Status, res.Message = StatusFailed, err.Error()
		return res
	}
	identity, err := publish(path, []byte(content))
	if err != nil {
		if identity != nil {
			_ = identity.Close()
		}
		res.Status, res.Message = StatusFailed, "menubar agent publication failed: "+err.Error()
		return res
	}
	if identity == nil {
		res.Status, res.Message = StatusFailed, "menubar agent publication identity unavailable; no load attempted"
		return res
	}
	defer func() { _ = identity.Close() }()
	quarantined, err = menubarQuarantined()
	if err != nil {
		res.Status, res.Message = StatusFailed, "menubar quarantine state unavailable after install; no load attempted"
		return res
	}
	if quarantined {
		res.Status, res.Message = StatusSkipped, "menubar was quarantined during setup; no load attempted"
		// Publication has already occurred, so this is a partial outcome even
		// though the newly observed stop intent is respected. Keep it distinct
		// from a quarantine observed before any publication.
		return res
	}
	if err := verifyPublishedMenubarPlist(path, identity, []byte(content)); err != nil {
		res.Status, res.Message = StatusFailed, "menubar agent changed after publication; no load attempted: "+err.Error()
		return res
	}
	if err := bootstrap(path); err != nil {
		res.Status = StatusFailed
		res.Message = "menubar launch outcome unknown; inspect the existing agent before retrying"
		return res
	}
	state, err = inspect()
	if err != nil || state.Quarantined || !state.Canonical.PlistPresent ||
		(state.Canonical.Loaded != "running" && state.Canonical.Loaded != "stopped") ||
		state.Canonical.LoadedPlistPath != path || state.Canonical.LoadedProgram != target ||
		(state.Canonical.Disabled != "false" && state.Canonical.Disabled != "unset") ||
		state.Legacy.Loaded != "absent" || state.Legacy.PlistPresent ||
		(state.Legacy.Disabled != "false" && state.Legacy.Disabled != "unset") {
		res.Status, res.Message = StatusFailed, "menubar agent registration could not be verified; inspect before retrying"
		return res
	}
	if state.Canonical.Loaded != "running" {
		res.Status, res.Message = StatusFailed, "menubar agent registered but is not running; inspect before retrying"
		return res
	}
	res.Status, res.Message = StatusOK, "menu bar agent registered; UI launch requested"
	return res
}

// menubarTCCIdentifier is the stable code-signing identifier the menubar binary
// must carry so macOS TCC (Full Disk Access et al.) treats every rebuild as the
// SAME application instead of re-prompting. It matches the Pantheon.app bundle id
// so the dev binary (~/.local/bin/sirsi-menubar) and the bundled app share one
// TCC identity rather than accreting a new grant per build.
const menubarTCCIdentifier = "ai.sirsi.pantheon"

// menubarAppName is the .app bundle the menubar installs into.
const menubarAppName = "Sirsi Menubar.app"

// menubarAppBundlePath is the .app bundle install location (~/Applications). A
// real bundle with a stable CFBundleIdentifier is what lets macOS TCC treat the
// menubar as the SAME app across reinstalls; an unbundled Mach-O has only a
// content-hash identity, so every rebuild re-prompts for Full Disk Access.
func menubarAppBundlePath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Applications", menubarAppName)
}

// installerAppsDir is where the .pkg installs Pantheon.app (a var so tests can use a temp dir).
var installerAppsDir = "/Applications"

// installerMenubarExec returns the installer-owned menubar executable under appsDir, or "" when
// Pantheon.app is absent or its sirsi-menubar is not an executable regular file.
func installerMenubarExec(appsDir string) string {
	p := filepath.Join(appsDir, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if info, err := os.Stat(p); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return ""
	}
	return p
}

// menubarAppInfoPlist is the bundle Info.plist. CFBundleIdentifier is the stable
// TCC key; LSUIElement=true marks it an agent (menubar) app with no Dock icon.
func menubarAppInfoPlist() string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleIdentifier</key>
	<string>` + menubarTCCIdentifier + `</string>
	<key>CFBundleName</key>
	<string>Sirsi Menubar</string>
	<key>CFBundleExecutable</key>
	<string>sirsi-menubar</string>
	<key>CFBundlePackageType</key>
	<string>APPL</string>
	<key>CFBundleInfoDictionaryVersion</key>
	<string>6.0</string>
	<key>CFBundleShortVersionString</key>
	<string>1.0</string>
	<key>CFBundleVersion</key>
	<string>1</string>
	<key>LSUIElement</key>
	<true/>
	<key>LSMinimumSystemVersion</key>
	<string>11.0</string>
</dict>
</plist>
`
}

// writeMenubarAppBundle scaffolds a .app bundle at bundleDir around srcBin and
// returns the path to the bundled executable. Pure filesystem work (no signing)
// so it is unit-testable with temp dirs.
func writeMenubarAppBundle(bundleDir, srcBin string) (string, error) {
	macOSDir := filepath.Join(bundleDir, "Contents", "MacOS")
	if err := os.MkdirAll(macOSDir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "Contents", "Info.plist"),
		[]byte(menubarAppInfoPlist()), 0o644); err != nil {
		return "", err
	}
	data, err := os.ReadFile(srcBin)
	if err != nil {
		return "", err
	}
	execPath := filepath.Join(macOSDir, "sirsi-menubar")
	// Remove any existing file FIRST so the new write lands on a fresh inode.
	// Writing over an existing executable's inode (O_TRUNC) leaves a stale
	// code-signing cdhash bound to that inode → macOS AMFI SIGKILL-137 on the
	// next exec — the exact class Rail A's SafeReplace (PR #19) eliminates, and
	// the reason `sirsi` is its own top crasher. os.Remove + WriteFile +
	// codesign is the canonical AMFI-safe idiom for any binary-install path.
	_ = os.Remove(execPath) // ignore not-exist (first install)
	if err := os.WriteFile(execPath, data, 0o755); err != nil {
		return "", err
	}
	return execPath, nil
}

// installMenubarAppBundle packages the menubar as a .app bundle at
// ~/Applications and ad-hoc-signs the bundle with the stable identifier so TCC
// keys on it across reinstalls. Returns the bundled executable path (the
// LaunchAgent target), or "" + error so the caller can fall back to the bare
// binary. Best-effort signing (failure non-fatal).
func installMenubarAppBundle(srcBin string) (string, error) {
	execPath, err := writeMenubarAppBundle(menubarAppBundlePath(), srcBin)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "darwin" {
		_ = exec.Command("codesign", "--force", "--deep", "--sign", "-",
			"--identifier", menubarTCCIdentifier, menubarAppBundlePath()).Run()
	}
	return execPath, nil
}

// ── IDE (MCP) ──────────────────────────────────────────────────────────────

// MCPConfigSnippet is the canonical MCP server entry IDEs need.
func MCPConfigSnippet() string {
	return fmt.Sprintf(`{ "mcpServers": { "sirsi": { "command": %q, "args": ["mcp"] } } }`, BinaryPath())
}

// claudeCLIAvailable reports whether the Claude Code CLI is installed (the most
// reliable way to register an MCP server, since it owns its own config).
func claudeCLIAvailable() bool {
	_, err := exec.LookPath("claude")
	return err == nil
}

// IDERegistered reports whether the sirsi MCP server is registered with the
// Claude Code CLI. Best-effort: false if the CLI is absent.
func IDERegistered() bool {
	if !claudeCLIAvailable() {
		return false
	}
	out, err := exec.Command("claude", "mcp", "list").Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "sirsi")
}

// RegisterIDE registers the sirsi MCP server so AI IDEs can call Pantheon's
// tools. It uses the Claude Code CLI when present; otherwise it returns a
// result instructing the caller to add MCPConfigSnippet manually.
func RegisterIDE() InstallResult {
	res := InstallResult{Surface: SurfaceIDE}
	if !claudeCLIAvailable() {
		res.Status = StatusMissing
		res.Message = "no `claude` CLI found — add to your IDE: " + MCPConfigSnippet()
		return res
	}
	if IDERegistered() {
		res.Status, res.Message = StatusOK, "MCP server already registered with Claude"
		return res
	}
	// `claude mcp add --scope user <name> <command> [args...]`
	cmd := exec.Command("claude", "mcp", "add", "--scope", "user", "sirsi", BinaryPath(), "mcp")
	if out, err := cmd.CombinedOutput(); err != nil {
		res.Status = StatusFailed
		res.Message = fmt.Sprintf("claude mcp add failed: %v — add manually: %s", strings.TrimSpace(string(out)), MCPConfigSnippet())
		return res
	}
	res.Status, res.Message = StatusOK, "registered sirsi MCP server with Claude (user scope)"
	return res
}

// ── Orchestration ──────────────────────────────────────────────────────────

// Install enables a single selected surface and returns its result. CLI is a
// no-op (the binary being run is the CLI). On macOS the menubar is installed
// separately and unconditionally by the caller.
func Install(s Surface) InstallResult {
	switch s {
	case SurfaceCLI:
		return InstallResult{Surface: SurfaceCLI, Status: StatusOK, Message: "CLI ready (this binary)"}
	case SurfaceTUI:
		// The full-screen TUI is a real runnable app (`sirsi tui`).
		return InstallResult{Surface: SurfaceTUI, Status: StatusOK, Message: "TUI ready (sirsi tui)"}
	case SurfaceIDE:
		return RegisterIDE()
	case SurfaceMenubar:
		return InstallMenubar()
	}
	return InstallResult{Surface: s, Status: StatusSkipped, Message: "unknown surface"}
}

// ── Switching (the swappable face) ─────────────────────────────────────────

// surfacePrefPath is where the user's active-surface preference is recorded.
func surfacePrefPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "sirsi", "surface")
}

// ActiveSurface returns the user's preferred surface, defaulting to CLI.
func ActiveSurface() Surface {
	b, err := os.ReadFile(surfacePrefPath())
	if err != nil {
		return SurfaceCLI
	}
	s := Surface(strings.TrimSpace(string(b)))
	switch s {
	case SurfaceCLI, SurfaceTUI, SurfaceIDE, SurfaceMenubar, SurfaceGUI:
		return s
	}
	return SurfaceCLI
}

// SaveActiveSurface records the user's preferred surface.
func SaveActiveSurface(s Surface) error {
	path := surfacePrefPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(string(s)+"\n"), 0o644)
}

// LaunchSurface brings the given surface to the foreground. The underlying
// capabilities are identical across surfaces; this only changes the face. It
// records the choice as the new preference. CLI is a no-op (the caller is
// already the CLI). Returns a human message describing what happened.
func LaunchSurface(s Surface) (string, error) {
	guiBin := ""
	if s == SurfaceGUI && runtime.GOOS == "darwin" {
		guiBin = GUIBinaryPath()
	}
	install := func() InstallResult { return installMenubar(inspectCurrentMenubarLifecycle, bootstrapCurrentMenubar) }
	if runtime.GOOS == "darwin" && (s == SurfaceMenubar || (s == SurfaceGUI && guiBin == "")) {
		home, err := CurrentMenubarAccountHome()
		if err != nil {
			return "", fmt.Errorf("menubar home unavailable: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var message string
		err = liveness.WithMenubarLifecycleLock(ctx, home, func() error {
			var launchErr error
			message, launchErr = launchSurfaceResolved(s, inspectCurrentMenubarLifecycle, guiBin, install, launchMenubarOnce)
			return launchErr
		})
		return message, err
	}
	return launchSurfaceResolved(s, inspectCurrentMenubarLifecycle, guiBin, install, launchMenubarOnce)
}

func launchSurface(s Surface, inspect func() (MenubarLifecycleState, error)) (string, error) {
	return launchSurfaceWithInstall(s, inspect, nil)
}

func launchSurfaceWithInstall(s Surface, inspect func() (MenubarLifecycleState, error), install func() InstallResult) (string, error) {
	return launchSurfaceWithOperations(s, inspect, install, nil)
}

func launchSurfaceWithOperations(s Surface, inspect func() (MenubarLifecycleState, error), install func() InstallResult, launch func(string) error) (string, error) {
	var guiBin string
	if s == SurfaceGUI && runtime.GOOS == "darwin" {
		guiBin = GUIBinaryPath()
	}
	return launchSurfaceResolved(s, inspect, guiBin, install, launch)
}

func launchMenubarOnce(program string) error {
	if !filepath.IsAbs(program) || filepath.Clean(program) != program || !menubarXMLSafe(program) {
		return fmt.Errorf("invalid menubar executable path")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path, err := menubarSearchPath(os.Getenv("PATH"), home)
	if err != nil {
		return err
	}
	cmd := exec.Command(program)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "PATH=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "PATH="+path)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start menubar: %w", err)
	}
	if err := cmd.Process.Release(); err != nil {
		return fmt.Errorf("menubar started but process release failed; outcome unknown: %w", err)
	}
	return nil
}

// The public wrapper holds the lifecycle lock when this can touch menubar.
func launchSurfaceResolved(s Surface, inspect func() (MenubarLifecycleState, error), guiBin string, install func() InstallResult, launch func(string) error) (string, error) {
	// GUI falls back to the menubar when no separate GUI binary is available;
	// that fallback must honor the same stand-down as menubar.
	if runtime.GOOS == "darwin" && (s == SurfaceMenubar || (s == SurfaceGUI && guiBin == "")) {
		quarantined, err := menubarQuarantined()
		if err != nil {
			return "", fmt.Errorf("menubar quarantine state unavailable: %w", err)
		}
		if quarantined {
			return "", fmt.Errorf("menubar is quarantined; existing stop intent was preserved")
		}
		if inspect == nil {
			return "", fmt.Errorf("menubar state inspection unavailable")
		}
		state, err := inspect()
		if err != nil {
			return "", fmt.Errorf("menubar state inspection unavailable")
		}
		expectedProgram := installerMenubarExec(installerAppsDir)
		if expectedProgram == "" {
			expectedProgram = MenubarBinaryPath()
		}
		if !filepath.IsAbs(expectedProgram) || filepath.Clean(expectedProgram) != expectedProgram || !menubarXMLSafe(expectedProgram) {
			expectedProgram = ""
		}
		alreadyRunning, err := menubarDirectLaunchDecision(state, menubarPlistPath(), expectedProgram)
		if err != nil {
			return "", err
		}
		if alreadyRunning {
			if err := SaveActiveSurface(s); err != nil {
				return "", err
			}
			return "Menubar agent is already running; UI visibility has not been verified.", nil
		}
	}
	if s != SurfaceGUI && s != SurfaceMenubar {
		if err := SaveActiveSurface(s); err != nil {
			return "", err
		}
	}
	switch s {
	case SurfaceCLI:
		return "CLI is the active surface — run `sirsi <command>` directly.", nil
	case SurfaceTUI:
		return "TUI is the active surface — run `sirsi tui` or `sirsi surface use tui`.", nil
	case SurfaceIDE:
		if IDERegistered() {
			return "IDE surface active — Pantheon is reachable from your AI IDE via MCP.", nil
		}
		r := RegisterIDE()
		return r.Message, nil
	case SurfaceGUI:
		if runtime.GOOS != "darwin" {
			return "", fmt.Errorf("the GUI surface is macOS only")
		}
		if guiBin != "" {
			if err := exec.Command(guiBin).Start(); err != nil {
				return "", fmt.Errorf("launch sirsi-gui: %w", err)
			}
			if err := SaveActiveSurface(s); err != nil {
				return "", fmt.Errorf("GUI launch requested, but save preference: %w", err)
			}
			return "GUI surface launched — the Pantheon window is opening.", nil
		}
		// GUI fallback is one-time and does not install a persistent agent.
		program := installerMenubarExec(installerAppsDir)
		if program == "" {
			program = MenubarBinaryPath()
		}
		if program == "" || launch == nil {
			return "", fmt.Errorf("menubar executable or launch operation unavailable")
		}
		if err := launch(program); err != nil {
			return "", err
		}
		if err := SaveActiveSurface(s); err != nil {
			return "", fmt.Errorf("menubar launch requested, but save preference: %w", err)
		}
		return "sirsi-gui not installed — requested the menu bar app instead.", nil
	case SurfaceMenubar:
		if runtime.GOOS != "darwin" {
			return "", fmt.Errorf("the menubar surface is macOS only")
		}
		// Ensure it is installed, then it is already running via the LaunchAgent.
		if MenubarInstalled() {
			return "", fmt.Errorf("menubar configuration changed during inspection; inspect before retrying")
		}
		if install == nil {
			return "", fmt.Errorf("menubar install operation unavailable")
		}
		if r := install(); r.Status != StatusOK {
			return "", fmt.Errorf("%s", r.Message)
		}
		if err := SaveActiveSurface(s); err != nil {
			return "", fmt.Errorf("menubar launch requested, but save preference: %w", err)
		}
		return "Menubar launch requested — look for the Pantheon glyph in your menu bar.", nil
	}
	return "", fmt.Errorf("unknown surface %q", s)
}

// fileExists is a small helper.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
