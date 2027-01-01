//go:build darwin

package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	retireSaved         = "saved"
	retireStopUnknown   = "stop-unknown"
	retireStopped       = "stopped"
	retireRetired       = "retired"
	retireCameBack      = "came-back"
	retireRestoreFailed = "restore-failed"
	retireRestored      = "restored"

	launchctlNotFound = 113
	retireStopPolls   = 20
)

// retireRecord is the retained fact sheet beside the saved plist.
type retireRecord struct {
	Label   string      `json:"label"`
	Owner   string      `json:"owner"`
	SHA256  string      `json:"plist_sha256"`
	Mode    os.FileMode `json:"plist_mode"`
	PID     int         `json:"pid,omitempty"`
	Loaded  bool        `json:"was_loaded"`
	Program string      `json:"program,omitempty"`
	State   string      `json:"state"`
}

// NativeServiceRetirer acts on the calling user's own launchd domain only.
func NativeServiceRetirer(machine string) (ServiceRetirer, error) {
	if os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		return ServiceRetirer{}, errors.New("retire service: run as the unprivileged owner, never with sudo")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ServiceRetirer{}, err
	}
	return ServiceRetirer{
		LaunchAgents: filepath.Join(home, "Library", "LaunchAgents"),
		Evidence:     filepath.Join(home, ".sirsi", "evidence", "retired-services"),
		UID:          os.Getuid(),
		Machine:      machine,
		Settle:       5 * time.Second,
		Launchctl: func(args ...string) ([]byte, error) {
			return serviceRead(context.Background(), "/bin/launchctl", args...)
		},
	}, nil
}

// loaded reads the job once. Any answer but success or "not found" is an error:
// unknown is never "gone".
func (r ServiceRetirer) loaded(label string) (bool, int, error) {
	out, err := r.Launchctl("print", r.target(label))
	if err != nil {
		var exit interface{ ExitCode() int }
		if errors.As(err, &exit) && exit.ExitCode() == launchctlNotFound {
			return false, 0, nil
		}
		return false, 0, fmt.Errorf("retire service: launchctl gave no usable answer, state unknown: %w", err)
	}
	pid := 0
	if m := regexp.MustCompile(`(?m)^\s*pid = ([0-9]+)\s*$`).FindSubmatch(out); len(m) == 2 {
		pid, _ = strconv.Atoi(string(m[1]))
	}
	return true, pid, nil
}

// loadedPlistGone passes only when launchd names the plist the job came from
// and that file no longer exists.
func (r ServiceRetirer) loadedPlistGone(label string) error {
	out, err := r.Launchctl("print", r.target(label))
	if err != nil {
		return fmt.Errorf("retire service: cannot read where the job was loaded from: %w", err)
	}
	m := regexp.MustCompile(`(?m)^\tpath = (.+)$`).FindSubmatch(out)
	if m == nil {
		return errors.New("retire service: launchctl does not say where the job was loaded from; refusing")
	}
	if _, err := os.Stat(string(m[1])); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(fmt.Errorf("retire service: the job was loaded from %s, which is not proven gone; refusing", m[1]), err)
	}
	return nil
}

func (r ServiceRetirer) target(label string) string {
	return "gui/" + strconv.Itoa(r.UID) + "/" + label
}

// Run previews when binding is empty and otherwise acts, only if the binding
// still matches what is there now. owner must already be proven by the caller.
func (r ServiceRetirer) Run(ctx context.Context, label, owner, binding string, restore bool) (RetireReport, error) {
	if err := RetirableLabel(label); err != nil {
		return RetireReport{}, err
	}
	plan := r.planRetire
	if restore {
		plan = r.planRestore
	}
	rep, rec, err := plan(ctx, label, owner)
	if err != nil || binding == "" {
		return rep, err
	}
	err = withServiceLock(rep.Plist, func() error {
		if rep, rec, err = plan(ctx, label, owner); err != nil {
			return err
		}
		if rep.Binding != binding {
			return errors.New("retire service: the service changed since the preview; nothing was done, preview again")
		}
		rep.Applied = true
		if restore {
			return r.restore(&rep, rec)
		}
		return r.retire(&rep, rec)
	})
	rep.Next = retireNext(rep)
	return rep, err
}

func (r ServiceRetirer) report(action, label, owner string) (RetireReport, error) {
	rep := RetireReport{Action: action, Label: label, Owner: owner, Plist: filepath.Join(r.LaunchAgents, label+".plist")}
	var err error
	rep.Loaded, rep.PID, err = r.loaded(label)
	return rep, err
}

func (rep *RetireReport) bind(machine string) {
	sum := sha256.Sum256([]byte(strings.Join([]string{rep.Action, rep.Label, rep.Owner, rep.PlistSHA256,
		strconv.FormatBool(rep.PlistPresent), strconv.FormatBool(rep.Loaded), strconv.Itoa(rep.PID), rep.State, machine}, "\x00")))
	rep.Binding = hex.EncodeToString(sum[:])
	rep.Next = retireNext(*rep)
}

func retireNext(rep RetireReport) []string {
	retire := "sirsi maat repair retire-service " + rep.Label
	confirm := " --confirm --binding <binding of a fresh preview>"
	// No hash means there was never a plist to save, so there is no way back.
	if rep.PlistSHA256 == "" {
		if rep.State == retireRetired {
			return []string{"no way back: no plist was saved", "evidence stays until deleted by hand: " + rep.Evidence}
		}
		return []string{"to retire (no plist to save, so no way back): " + retire + confirm}
	}
	switch rep.State {
	case retireRestored:
		return nil
	case retireRetired:
		return []string{"way back: " + retire + " --restore", "evidence stays until deleted by hand: " + rep.Evidence}
	case "":
		return []string{"to retire: " + retire + confirm}
	default:
		return []string{"to finish: " + retire + confirm, "to undo: " + retire + " --restore" + confirm}
	}
}

// planRetire looks, and changes nothing.
func (r ServiceRetirer) planRetire(ctx context.Context, label, owner string) (RetireReport, retireRecord, error) {
	rep, err := r.report("retire", label, owner)
	if err != nil {
		return rep, retireRecord{}, err
	}
	var rec retireRecord
	if _, statErr := os.Lstat(rep.Plist); errors.Is(statErr, os.ErrNotExist) {
		// Already moved, or never there: a record of our own continues. With no
		// record, only a loaded job is left to stop; the caller has proven the
		// owner from the registry, and launchctl names the job by its label.
		rec, rep.Evidence, err = r.openRecord(label)
		if errors.Is(err, errNoOpenRecord) && rep.Loaded {
			rep.Evidence, err = filepath.Join(r.Evidence, label, "no-plist"), nil
		}
		if err != nil {
			return rep, rec, err
		}
		rep.PlistSHA256, rep.Program, rep.State = rec.SHA256, rec.Program, rec.State
		// Nothing saved: never stop a job whose plist may live somewhere else.
		if rec.SHA256 == "" && rep.Loaded {
			if err := r.loadedPlistGone(label); err != nil {
				return rep, rec, err
			}
		}
	} else {
		data, sum, err := serviceArtifact(rep.Plist, true)
		if err != nil {
			return rep, rec, err
		}
		rep.PlistPresent, rep.PlistSHA256 = true, sum
		if rep.Program, err = retirePlistProgram(ctx, data, label); err != nil {
			return rep, rec, err
		}
		rep.Evidence = filepath.Join(r.Evidence, label, sum[:16])
		if old, err := readRetireRecord(rep.Evidence); err == nil && old.State != retireRestored {
			rec, rep.State = old, old.State
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return rep, rec, err
		}
	}
	rep.bind(r.Machine)
	return rep, rec, nil
}

func (r ServiceRetirer) planRestore(_ context.Context, label, owner string) (RetireReport, retireRecord, error) {
	rep, err := r.report("restore", label, owner)
	if err != nil {
		return rep, retireRecord{}, err
	}
	rec, dir, err := r.openRecord(label)
	if err != nil {
		return rep, rec, err
	}
	rep.Evidence, rep.PlistSHA256, rep.Program, rep.State = dir, rec.SHA256, rec.Program, rec.State
	if rec.SHA256 == "" {
		return rep, rec, errors.New("retire service: this job was retired with no plist on disk, so nothing was saved and there is nothing to restore")
	}
	if _, err := os.Lstat(rep.Plist); err == nil {
		sum, err := serviceFileHash(rep.Plist)
		if err != nil {
			return rep, rec, err
		}
		if sum != rec.SHA256 {
			return rep, rec, errors.New("retire service: a different plist is at the service path; restore will not overwrite it")
		}
		rep.PlistPresent = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return rep, rec, err
	}
	rep.bind(r.Machine)
	rep.Next = []string{"to restore: sirsi maat repair retire-service " + label + " --restore --confirm --binding <this binding>"}
	return rep, rec, nil
}

func (r ServiceRetirer) retire(rep *RetireReport, rec retireRecord) error {
	if !rep.PlistPresent {
		// No plist and no record: write the facts before anything is stopped.
		if rec.State == "" {
			rec = retireRecord{Label: rep.Label, Owner: rep.Owner, PID: rep.PID, Loaded: rep.Loaded, State: retireSaved}
			rep.State = rec.State
			if err := writeRetireRecord(rep.Evidence, rec); err != nil {
				return err
			}
		}
		// The plist already moved; a parent may have loaded the job again.
		if rep.Loaded {
			if state, err := r.stop(rep); err != nil {
				if state != "" {
					rec.State, rep.State = state, state
					err = errors.Join(err, writeRetireRecord(rep.Evidence, rec))
				}
				return err
			}
		}
		rec.State = retireRetired
		rep.State = rec.State
		return writeRetireRecord(rep.Evidence, rec)
	}
	info, err := os.Lstat(rep.Plist)
	if err != nil {
		return err
	}
	// 1. saved: the copy and the facts are on disk before anything is touched.
	if rec.State == "" {
		rec = retireRecord{Label: rep.Label, Owner: rep.Owner, SHA256: rep.PlistSHA256, Mode: info.Mode().Perm(),
			PID: rep.PID, Loaded: rep.Loaded, Program: rep.Program}
	}
	step := func(state string) error {
		rec.State, rep.State = state, state
		return writeRetireRecord(rep.Evidence, rec)
	}
	data, sum, err := serviceArtifact(rep.Plist, true)
	if err != nil || sum != rep.PlistSHA256 {
		return errors.Join(errors.New("retire service: plist changed; nothing was stopped"), err)
	}
	if err := writePrivate(rep.Evidence, "saved.plist", data); err != nil {
		return err
	}
	if err := step(retireSaved); err != nil {
		return err
	}
	// 2. stopped: only "not found" proves it.
	if rep.Loaded {
		if state, err := r.stop(rep); err != nil {
			if state != "" {
				err = errors.Join(err, step(state))
			}
			return err
		}
	}
	if err := step(retireStopped); err != nil {
		return err
	}
	// 3. retired: the plist leaves LaunchAgents.
	moved := filepath.Join(rep.Evidence, "retired.plist")
	if err := os.Rename(rep.Plist, moved); err != nil {
		return fmt.Errorf("retire service: stopped, but the plist could not be moved: %w", err)
	}
	if err := os.Chmod(moved, 0o600); err != nil {
		return err
	}
	rep.PlistPresent = false
	if sum, err := serviceFileHash(moved); err != nil || sum != rec.SHA256 {
		return errors.Join(errors.New("retire service: the moved plist differs from the saved one; restore uses the saved copy"), err)
	}
	if err := step(retireRetired); err != nil {
		return err
	}
	// An installer or a parent process may put it back.
	time.Sleep(r.Settle)
	back, pid, err := r.loaded(rep.Label)
	if err != nil {
		return errors.Join(err, step(retireStopUnknown))
	}
	_, statErr := os.Lstat(rep.Plist)
	written := statErr == nil
	if back || written {
		rep.Loaded, rep.PID, rep.PlistPresent = back, pid, written
		return errors.Join(fmt.Errorf("retire service: came back: job loaded=%t, plist written again=%t", back, written), step(retireCameBack))
	}
	return nil
}

// stop boots the job out and reads until it is not found. The state it returns
// with an error is what to record; empty leaves the record as it was.
func (r ServiceRetirer) stop(rep *RetireReport) (string, error) {
	_, stopErr := r.Launchctl("bootout", r.target(rep.Label))
	for i := 0; ; i++ {
		loaded, pid, err := r.loaded(rep.Label)
		if err != nil {
			return retireStopUnknown, errors.Join(err, stopErr)
		}
		if !loaded {
			rep.Loaded, rep.PID = false, 0
			return "", nil
		}
		if i == retireStopPolls {
			rep.PID = pid
			return "", errors.Join(errors.New("retire service: the job is still loaded after bootout; plist left in place"), stopErr)
		}
		time.Sleep(r.Settle / retireStopPolls)
	}
}

func (r ServiceRetirer) restore(rep *RetireReport, rec retireRecord) error {
	step := func(state string) error {
		rec.State, rep.State = state, state
		return writeRetireRecord(rep.Evidence, rec)
	}
	data, sum, err := serviceArtifact(filepath.Join(rep.Evidence, "saved.plist"), true)
	if err != nil || sum != rec.SHA256 {
		return errors.Join(errors.New("retire service: the saved plist is missing or changed; nothing was restored"), err)
	}
	if !rep.PlistPresent {
		// O_EXCL: a plist that appeared since the preview is never overwritten.
		f, err := os.OpenFile(rep.Plist, os.O_WRONLY|os.O_CREATE|os.O_EXCL, rec.Mode)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		if err = errors.Join(err, f.Chmod(rec.Mode), f.Close()); err != nil {
			return err
		}
		rep.PlistPresent = true
	}
	if rec.Loaded && !rep.Loaded {
		_, loadErr := r.Launchctl("bootstrap", "gui/"+strconv.Itoa(r.UID), rep.Plist)
		up, pid, err := r.loaded(rep.Label)
		if err != nil || !up {
			return errors.Join(errors.New("retire service: plist is back but the job is not shown as loaded"), err, loadErr, step(retireRestoreFailed))
		}
		rep.Loaded, rep.PID = up, pid
	}
	return step(retireRestored)
}

var errNoOpenRecord = errors.New("no open record")

// openRecord returns the label's newest record that was not restored.
func (r ServiceRetirer) openRecord(label string) (retireRecord, string, error) {
	dirs, err := filepath.Glob(filepath.Join(r.Evidence, label, "*"))
	if err != nil {
		return retireRecord{}, "", err
	}
	var found retireRecord
	var at string
	var newest time.Time
	for _, dir := range dirs {
		rec, err := readRetireRecord(dir)
		if err != nil {
			return retireRecord{}, "", fmt.Errorf("retire service: unreadable record in %s: %w", dir, err)
		}
		info, err := os.Stat(filepath.Join(dir, "record.json"))
		if err != nil {
			return retireRecord{}, "", err
		}
		// A service written again and retired again leaves two; the newest wins.
		if rec.State != retireRestored && rec.Label == label && info.ModTime().After(newest) {
			found, at, newest = rec, dir, info.ModTime()
		}
	}
	if at == "" {
		return retireRecord{}, "", fmt.Errorf("retire service: %w for %s", errNoOpenRecord, label)
	}
	return found, at, nil
}

func readRetireRecord(dir string) (retireRecord, error) {
	var rec retireRecord
	b, err := os.ReadFile(filepath.Join(dir, "record.json"))
	if err != nil {
		return rec, err
	}
	return rec, json.Unmarshal(b, &rec)
}

func writeRetireRecord(dir string, rec retireRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(dir, "record.json", b)
}

// writePrivate keeps folder 0700 and file 0600: a plist can hold secrets.
func writePrivate(dir, name string, data []byte) error {
	for _, d := range []string{filepath.Dir(filepath.Dir(dir)), filepath.Dir(dir), dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(dir, ".new-*") // CreateTemp files are 0600
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

// retirePlistProgram reads only the label and the program path.
func retirePlistProgram(ctx context.Context, data []byte, label string) (string, error) {
	// ponytail: one key at a time, so a plist with dates or data still reads.
	get := func(key string) string {
		out, err := serviceReadInput(ctx, data, "/usr/bin/plutil", "-extract", key, "raw", "-o", "-", "-")
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	if get("Label") != label {
		return "", errors.New("retire service: the plist's Label does not match the file name")
	}
	if p := get("Program"); p != "" {
		return p, nil
	}
	return get("ProgramArguments.0"), nil
}
