package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
)

// MenubarProbeRunner must honor ctx and write only command stdout to out. It must
// stop on a writer error. ObserveMenubarLifecycle supplies the local runner.
type MenubarProbeRunner func(ctx context.Context, out io.Writer, args ...string) error

type MenubarLaunchState struct {
	// Loaded is absent, stopped, or running. Disabled is true, false, or unset;
	// unset means launchd reported no override, not that the service is enabled.
	Loaded          string `json:"loaded"`
	PID             int    `json:"pid,omitempty"`
	LastExitStatus  *int64 `json:"last_exit_status,omitempty"`
	Disabled        string `json:"disabled_override"`
	PlistPresent    bool   `json:"plist_present"`
	LoadedPlistPath string `json:"loaded_plist_path,omitempty"`
	LoadedProgram   string `json:"loaded_program,omitempty"`
}
type MenubarLifecycleState struct {
	Canonical   MenubarLaunchState `json:"canonical"`
	Legacy      MenubarLaunchState `json:"legacy"`
	Quarantined bool               `json:"quarantined"`
}

const menubarProbeLimit = 1 << 20
const menubarLegacyLabel = "ai.sirsi.pantheon-menubar"

var menubarDisabledRow = regexp.MustCompile(`^\s*"([^"\\\r\n]+)"\s*=>\s*(true|false|enabled|disabled)\s*$`)
var menubarTargetLike = regexp.MustCompile(`(^|[^A-Za-z0-9_.-])ai\.sirsi\.pantheon(-menubar)?($|[^A-Za-z0-9_.-])`)

type menubarBoundedOutput struct {
	buffer   bytes.Buffer
	overflow bool
}

func (b *menubarBoundedOutput) Write(p []byte) (int, error) {
	if len(p) > menubarProbeLimit-b.buffer.Len() {
		b.overflow = true
		return 0, errors.New("launchctl output exceeds limit")
	}
	return b.buffer.Write(p)
}

// InspectMenubarLifecycle reads a point-in-time, non-atomic observation. home
// must be an absolute path with no symlink components. uid is the GUI domain
// owner. The caller supplies a context-aware runner and must bind home to uid;
// this injected API checks that home exists but does not verify account identity.
// No commands run implicitly.
func InspectMenubarLifecycle(ctx context.Context, home string, uid int, run MenubarProbeRunner) (MenubarLifecycleState, error) {
	var result MenubarLifecycleState
	if run == nil || uid < 0 || !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return result, errors.New("invalid menubar probe arguments")
	}
	if err := validateMenubarAccountHome(home, home); err != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	read := func(args ...string) (string, error) {
		var out menubarBoundedOutput
		err := run(ctx, &out, args...)
		if out.overflow {
			return "", errors.New("launchctl output exceeds limit")
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", errors.New("launchctl observation timed out")
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return "", errors.New("launchctl observation canceled")
		}
		if err != nil {
			return "", errors.New("launchctl observation unavailable")
		}
		return out.buffer.String(), nil
	}
	domain := "gui/" + strconv.Itoa(uid)
	list, err := read("print", domain)
	if err != nil {
		return result, err
	}
	disabled, err := read("print-disabled", domain)
	if err != nil {
		return result, err
	}
	states, err := parseMenubarDomain(list, domain)
	if err != nil {
		return result, err
	}
	overrides, err := parseMenubarDisabled(disabled)
	if err != nil {
		return result, err
	}
	for _, item := range []struct {
		label string
		state *MenubarLaunchState
	}{{menubarPlistLabel, &result.Canonical}, {menubarLegacyLabel, &result.Legacy}} {
		*item.state = states[item.label]
		if item.state.Loaded == "" {
			item.state.Loaded = "absent"
		}
		if item.state.Loaded != "absent" {
			detail, detailErr := read("print", domain+"/"+item.label)
			if detailErr != nil {
				return MenubarLifecycleState{}, detailErr
			}
			item.state.LoadedPlistPath, item.state.LoadedProgram, detailErr = parseMenubarServiceDetail(detail, domain+"/"+item.label)
			if detailErr != nil {
				return MenubarLifecycleState{}, detailErr
			}
		}
		item.state.Disabled = overrides[item.label]
		if item.state.Disabled == "" {
			item.state.Disabled = "unset"
		}
		item.state.PlistPresent, err = menubarProbePresence(filepath.Join(home, "Library", "LaunchAgents", item.label+".plist"))
		if err != nil {
			return MenubarLifecycleState{}, err
		}
	}
	result.Quarantined, err = menubarProbePresence(liveness.MenubarQuarantineMarkerPath(home))
	if err != nil {
		return MenubarLifecycleState{}, err
	}
	return result, nil
}

func parseMenubarServiceDetail(s, service string) (string, string, error) {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != service+" = {" {
		return "", "", errors.New("malformed launchctl service header")
	}
	var path, program string
	depth := 1
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if depth == 0 {
			if trimmed != "" {
				return "", "", errors.New("trailing launchctl service output")
			}
			continue
		}
		if trimmed == "}" {
			depth--
			continue
		}
		if depth == 1 && trimmed != "" && (!strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "\t\t") || (!strings.Contains(trimmed, " = ") && !strings.Contains(trimmed, " => "))) {
			return "", "", errors.New("unrecognized launchctl service field")
		}
		// Only the top-level fields are authoritative. Ignore nested environment
		// and argument fields, which may contain user data.
		if depth == 1 && strings.HasPrefix(line, "\tpath = ") {
			if path != "" {
				return "", "", errors.New("duplicate launchctl path")
			}
			path = strings.TrimPrefix(line, "\tpath = ")
			if path != strings.TrimSpace(path) {
				return "", "", errors.New("ambiguous launchctl path whitespace")
			}
		}
		if depth == 1 && strings.HasPrefix(line, "\tprogram = ") {
			if program != "" {
				return "", "", errors.New("duplicate launchctl program")
			}
			program = strings.TrimPrefix(line, "\tprogram = ")
			if program != strings.TrimSpace(program) {
				return "", "", errors.New("ambiguous launchctl program whitespace")
			}
		}
		if menubarSectionOpens(trimmed) {
			depth++
		}
	}
	if depth != 0 || !filepath.IsAbs(path) || filepath.Clean(path) != path || !filepath.IsAbs(program) || filepath.Clean(program) != program {
		return "", "", errors.New("launchctl service identity unavailable")
	}
	return path, program, nil
}

func menubarSectionOpens(line string) bool {
	return strings.HasSuffix(line, " = {") || strings.HasSuffix(line, " => {")
}

// menubarFreshInstallDecision refuses to replace or restart either known job.
// An unset override is acceptable only for a genuinely absent job and plist;
// it is not evidence that an existing service is enabled.
func menubarFreshInstallDecision(state MenubarLifecycleState) error {
	if state.Quarantined {
		return errors.New("menubar is quarantined")
	}
	for _, job := range []MenubarLaunchState{state.Canonical, state.Legacy} {
		if job.Loaded != "absent" || job.PlistPresent {
			return errors.New("existing menubar configuration must be preserved")
		}
		if job.Disabled != "false" && job.Disabled != "unset" {
			return errors.New("menubar is disabled or its disabled state is unknown")
		}
	}
	return nil
}

// menubarDirectLaunchDecision preserves explicit stops and refuses to open a
// second app alongside an unrelated or legacy launcher. A running result is
// launchd's observation, not evidence that the UI is visible.
func menubarDirectLaunchDecision(state MenubarLifecycleState, plist, program string) (bool, error) {
	if state.Quarantined {
		return false, errors.New("menubar is quarantined")
	}
	for _, job := range []MenubarLaunchState{state.Canonical, state.Legacy} {
		if job.Disabled != "false" && job.Disabled != "unset" {
			return false, errors.New("menubar is disabled or its disabled state is unknown")
		}
	}
	if state.Legacy.Loaded != "absent" || state.Legacy.PlistPresent {
		return false, errors.New("existing legacy menubar configuration must be preserved")
	}
	switch state.Canonical.Loaded {
	case "absent":
		if state.Canonical.PlistPresent {
			return false, errors.New("existing stopped menubar configuration must be preserved")
		}
		return false, nil
	case "running":
		if state.Canonical.PlistPresent && program != "" && state.Canonical.LoadedPlistPath == plist && state.Canonical.LoadedProgram == program {
			return true, nil
		}
		return false, errors.New("running menubar identity is different or unknown")
	default:
		return false, errors.New("existing stopped or unknown menubar state must be preserved")
	}
}

// The launchd GUI domain belongs to the real account, not an arbitrary HOME.
// This does not make the following filesystem reads atomic with this check.
func validateMenubarAccountHome(home, accountHome string) error {
	if !filepath.IsAbs(home) || filepath.Clean(home) != home || home != accountHome {
		return errors.New("menubar account home is unavailable or mismatched")
	}
	info, err := os.Lstat(home)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("menubar account home is unavailable or not a directory")
	}
	return nil
}

// CurrentMenubarAccountHome binds lifecycle mutations to the real account home.
// It does not establish an active GUI session or fence later filesystem changes.
func CurrentMenubarAccountHome() (string, error) {
	if runtime.GOOS != "darwin" {
		return "", errors.New("menubar lifecycle is macOS only")
	}
	uid := os.Getuid()
	if uid <= 0 || os.Geteuid() != uid {
		return "", errors.New("menubar lifecycle requires a non-root user with matching real and effective IDs")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	account, err := user.LookupId(strconv.Itoa(uid))
	if err != nil || account == nil {
		return "", errors.New("menubar account home lookup unavailable")
	}
	if err := validateMenubarAccountHome(home, account.HomeDir); err != nil {
		return "", err
	}
	return home, nil
}

func inspectCurrentMenubarLifecycle() (MenubarLifecycleState, error) {
	home, err := CurrentMenubarAccountHome()
	if err != nil {
		return MenubarLifecycleState{}, err
	}
	run := func(ctx context.Context, out io.Writer, args ...string) error {
		cmd := exec.CommandContext(ctx, "/bin/launchctl", args...)
		cmd.Stdout = out
		return cmd.Run()
	}
	return InspectMenubarLifecycle(context.Background(), home, os.Getuid(), run)
}

// ObserveMenubarLifecycle reads the current user's local launchd metadata. The
// returned observation is not atomic and does not prove UI responsiveness.
func ObserveMenubarLifecycle() (MenubarLifecycleState, error) {
	return inspectCurrentMenubarLifecycle()
}

func parseMenubarDomain(s, domain string) (map[string]MenubarLaunchState, error) {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != domain+" = {" {
		return nil, errors.New("malformed launchctl domain header")
	}
	states := make(map[string]MenubarLaunchState)
	inServices, foundServices, closedServices := false, false, false
	depth := 1
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if depth == 0 {
			if trimmed != "" {
				return nil, errors.New("trailing launchctl domain output")
			}
			continue
		}
		if trimmed == "}" {
			if inServices && depth == 2 {
				inServices, closedServices = false, true
			}
			depth--
			continue
		}
		if !inServices {
			if depth == 1 && trimmed == "services = {" {
				if foundServices {
					return nil, errors.New("duplicate launchctl services section")
				}
				foundServices, inServices = true, true
			}
			if menubarSectionOpens(trimmed) {
				depth++
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			return nil, errors.New("malformed launchctl service entry")
		}
		label := strings.Join(fields[2:], " ")
		if label != menubarPlistLabel && label != menubarLegacyLabel {
			if menubarTargetLike.MatchString(line) {
				return nil, errors.New("ambiguous launchctl menubar service entry")
			}
			continue
		}
		if _, exists := states[label]; exists {
			return nil, errors.New("duplicate launchctl menubar service")
		}
		pid, err := strconv.ParseInt(fields[0], 10, 32)
		if err != nil || pid < 0 {
			return nil, errors.New("malformed launchctl pid")
		}
		state := MenubarLaunchState{Loaded: "stopped"}
		if pid > 0 {
			state.PID = int(pid)
			state.Loaded = "running"
		}
		if fields[1] != "-" {
			status, err := strconv.ParseInt(fields[1], 10, 32)
			if err != nil {
				return nil, errors.New("unknown launchctl menubar status")
			}
			state.LastExitStatus = &status
		}
		states[label] = state
	}
	if depth != 0 || !foundServices || !closedServices {
		return nil, errors.New("incomplete launchctl services section")
	}
	return states, nil
}
func parseMenubarDisabled(s string) (map[string]string, error) {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "disabled services = {" || strings.TrimSpace(lines[len(lines)-1]) != "}" {
		return nil, errors.New("malformed launchctl disabled output")
	}
	values := make(map[string]string)
	grouped := make(map[string]string)
	for _, line := range lines[1 : len(lines)-1] {
		m := menubarDisabledRow.FindStringSubmatch(line)
		if m == nil || len(strings.Fields(m[1])) == 0 {
			return nil, errors.New("malformed or duplicate disabled entry")
		}
		value := m[2]
		if value == "enabled" {
			value = "false"
		}
		if value == "disabled" {
			value = "true"
		}
		// A quoted key containing spaces might be one foreign label. Only an
		// exact key can establish a target's override; a group is ambiguous.
		for _, label := range strings.Fields(m[1]) {
			if label != menubarPlistLabel && label != menubarLegacyLabel {
				if menubarTargetLike.MatchString(label) {
					return nil, errors.New("ambiguous disabled menubar entry")
				}
				continue
			}
			destination := values
			if m[1] != label {
				destination = grouped
			}
			if destination[label] != "" && destination[label] != value {
				return nil, errors.New("conflicting disabled entry")
			}
			destination[label] = value
		}
	}
	for label, value := range grouped {
		if values[label] == "" || values[label] != value {
			return nil, errors.New("ambiguous grouped disabled entry")
		}
	}
	return values, nil
}

// Lstat each component: a symlink is unknown, never evidence of presence or absence.
// This is an observational check, not a defense against concurrent path replacement.
func menubarProbePresence(path string) (bool, error) {
	current := string(filepath.Separator)
	parts := strings.Split(strings.TrimPrefix(filepath.Clean(path), current), current)
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			return false, nil
		}
		if err != nil {
			return false, errors.New("menubar path observation unavailable")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false, errors.New("menubar path contains symlink")
		}
		if i < len(parts)-1 && !info.IsDir() {
			return false, errors.New("menubar path ancestor is not a directory")
		}
		if i == len(parts)-1 && !info.Mode().IsRegular() {
			return false, errors.New("menubar path is not a regular file")
		}
	}
	return true, nil
}
