//go:build darwin || linux

// Package routeroutcome stores one worker's bounded, fenced outcome receipt.
// See README.md for the API, trust assumptions, and durability limits.
package routeroutcome

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"

	"golang.org/x/sys/unix"
)

type State string

const (
	Prepared  State = "prepared"
	Running   State = "running"
	Completed State = "completed"
	Unknown   State = "unknown"
	Consumed  State = "consumed"
)

var (
	ErrStale          = errors.New("generation or expected state is stale")
	ErrGenerationUsed = errors.New("generation ID already used")
	ErrNotConsumed    = errors.New("current outcome has not been consumed")
	// ErrUncertain means rename failed or the published directory could not be
	// synced. Read back; visibility alone is not proof of crash durability.
	ErrUncertain = errors.New("publication durability uncertain")
)

// Receipt deliberately contains no output, command, credentials or free text.
type Receipt struct {
	Generation string `json:"generation"`
	Sequence   uint64 `json:"sequence"`
	State      State  `json:"state"`
	ExitCode   *int   `json:"exit_code,omitempty"`
}

// Store owns an open descriptor to an existing, private directory. Do not copy it.
type Store struct {
	dir       *os.File
	syncFile  func(*os.File) error
	writeFile func(*os.File, []byte) (int, error)
	rename    func(int, string, int, string) error
}

var validID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

// Open opens an existing 0700 directory owned by the effective user. The caller
// must keep its ancestors and the directory protected from replacement.
func Open(path string) (*Store, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	f := os.NewFile(uintptr(fd), "outcome-dir")
	if err = private(f, true); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Store{dir: f, syncFile: func(f *os.File) error { return f.Sync() }, writeFile: (*os.File).Write, rename: unix.Renameat}, nil
}

// Close releases the directory descriptor; callers must stop concurrent use first.
func (s *Store) Close() error { return s.dir.Close() }

func private(f *os.File, dir bool) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	want := uint32(unix.S_IFREG)
	if dir {
		want = unix.S_IFDIR
	}
	mode := uint32(st.Mode)
	if mode&unix.S_IFMT != want || st.Uid != uint32(os.Geteuid()) || mode&0777 != map[bool]uint32{true: 0700, false: 0600}[dir] || mode&07000 != 0 || (!dir && st.Nlink != 1) {
		return fmt.Errorf("store entry is not private and owned (mode %#o, uid %d, links %d)", mode, st.Uid, st.Nlink)
	}
	return nil
}

func (s *Store) lock() (*os.File, error) {
	fd, err := unix.Openat(int(s.dir.Fd()), ".lock", unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "outcome-lock")
	if err = private(f, false); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err = unix.Flock(fd, unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func unlock(f *os.File) { _ = unix.Flock(int(f.Fd()), unix.LOCK_UN); _ = f.Close() }

func (s *Store) read() (Receipt, error) {
	var r Receipt
	fd, err := unix.Openat(int(s.dir.Fd()), "current.json", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return r, err
	}
	f := os.NewFile(uintptr(fd), "outcome-current")
	defer f.Close()
	if err = private(f, false); err != nil {
		return r, err
	}
	b, err := io.ReadAll(io.LimitReader(f, 1025))
	if err != nil {
		return r, err
	}
	if len(b) > 1024 {
		return r, errors.New("receipt too large")
	}
	if err = json.Unmarshal(b, &r); err != nil {
		return r, err
	}
	if !validID.MatchString(r.Generation) || r.Sequence == 0 || !validReceipt(r) {
		return Receipt{}, errors.New("invalid receipt")
	}
	return r, nil
}

func validReceipt(r Receipt) bool {
	switch r.State {
	case Prepared, Running, Unknown:
		return r.ExitCode == nil
	case Completed, Consumed:
		return r.ExitCode != nil
	default:
		return false
	}
}

// Read returns the latest receipt, or an error including os.ErrNotExist.
func (s *Store) Read() (Receipt, error) {
	l, err := s.lock()
	if err != nil {
		return Receipt{}, err
	}
	defer unlock(l)
	return s.read()
}

// Prepare reserves a never-reusable generation ID and replaces expected, or
// creates the first receipt when expected is empty. A previous generation must
// be consumed. A failed attempt can burn ID.
func (s *Store) Prepare(id, expected string) (Receipt, error) {
	if !validID.MatchString(id) {
		return Receipt{}, errors.New("invalid generation ID")
	}
	l, err := s.lock()
	if err != nil {
		return Receipt{}, err
	}
	defer unlock(l)
	old, err := s.read()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Receipt{}, err
	}
	if old.Generation != expected {
		return Receipt{}, ErrStale
	}
	if old.Generation != "" {
		if old.State != Consumed {
			return Receipt{}, ErrNotConsumed
		}
		// A previous transition may have returned ErrUncertain after rename.
		// Confirm the visible consumed directory entry before replacing it.
		if err = s.syncFile(s.dir); err != nil {
			return Receipt{}, fmt.Errorf("sync consumed receipt directory: %w", err)
		}
	}
	if old.Sequence == ^uint64(0) {
		return Receipt{}, errors.New("sequence exhausted")
	}
	fd, err := unix.Openat(int(s.dir.Fd()), ".generation-"+id, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if errors.Is(err, unix.EEXIST) {
		return Receipt{}, ErrGenerationUsed
	}
	if err != nil {
		return Receipt{}, err
	}
	f := os.NewFile(uintptr(fd), "generation-marker")
	err = s.syncFile(f)
	closeErr := f.Close()
	if err != nil {
		return Receipt{}, fmt.Errorf("sync generation: %w", err)
	}
	if closeErr != nil {
		return Receipt{}, closeErr
	}
	if err = s.syncFile(s.dir); err != nil {
		return Receipt{}, fmt.Errorf("sync generation directory: %w", err)
	}
	r := Receipt{Generation: id, Sequence: old.Sequence + 1, State: Prepared}
	return r, s.publish(r)
}

// Transition changes only the named current generation in the expected state.
// Completed requires a caller-observed exit code; it is never inferred.
// Completed→Consumed requires nil exitCode and preserves the recorded code.
func (s *Store) Transition(id string, from, to State, exitCode *int) (Receipt, error) {
	consuming := from == Completed && to == Consumed && exitCode == nil
	allowed := (from == Prepared && (to == Running || to == Unknown)) || (from == Running && (to == Completed || to == Unknown)) || (from == Unknown && to == Completed)
	if !validID.MatchString(id) || (!consuming && (!allowed || !validReceipt(Receipt{State: to, ExitCode: exitCode}))) {
		return Receipt{}, errors.New("invalid transition")
	}
	l, err := s.lock()
	if err != nil {
		return Receipt{}, err
	}
	defer unlock(l)
	r, err := s.read()
	if err != nil {
		return Receipt{}, err
	}
	if r.Generation != id || r.State != from {
		return Receipt{}, ErrStale
	}
	r.State = to
	if !consuming {
		r.ExitCode = exitCode
	}
	return r, s.publish(r)
}

func (s *Store) publish(r Receipt) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	name := ".tmp-" + hex.EncodeToString(nonce[:])
	dir := int(s.dir.Fd())
	fd, err := unix.Openat(dir, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), "outcome-temp")
	defer func() { _ = unix.Unlinkat(dir, name, 0) }()
	n, err := s.writeFile(f, b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = s.syncFile(f)
	}
	closeErr := f.Close()
	if err != nil {
		return fmt.Errorf("write receipt: %w", err)
	}
	if closeErr != nil {
		return closeErr
	}
	if err = s.rename(dir, name, dir, "current.json"); err != nil {
		return fmt.Errorf("%w: rename: %w", ErrUncertain, err)
	}
	if err = s.syncFile(s.dir); err != nil {
		return fmt.Errorf("%w: %w", ErrUncertain, err)
	}
	return nil
}
