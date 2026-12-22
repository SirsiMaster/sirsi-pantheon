//go:build darwin || linux

package routerstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// A frontier directory belongs to one lane and must already exist, be private
// to the relay UID and remain under its custody. Its ancestors must also be
// protected from rename/replacement by noncooperating writers; opening without
// symlinks is not a substitute for trusted ancestry. All participants must
// lock this same directory through the attempt and settlement; neither flock
// nor mode bits protect against its owner or legacy writers. This store does
// not classify old queue files or grant permission to retry. Fsync durability
// is subject to the filesystem and hardware's guarantees; Darwin uses fsync,
// not F_FULLFSYNC. ACL inspection fails closed when unavailable (including
// Darwin builds without cgo). Evidence strings must not contain secrets.
var (
	errFrontierAbsent    = errors.New("frontier absent")
	errFrontierOccupied  = errors.New("frontier occupied")
	errFrontierInvalid   = errors.New("frontier invalid or unsafe")
	errFrontierExclusive = errors.New("frontier exclusive lock required")
)

const frontierName = "frontier.json"
const frontierLimit = 4096

var frontierID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var frontierDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

type spoolFrontierRecord struct {
	Version int    `json:"version"`
	ID      string `json:"request_id"`
	Digest  string `json:"envelope_sha256"`
	Attempt string `json:"attempt_id"` // unique per attempt, chosen before Begin
}

type spoolFrontierResolution struct {
	Version  int                 `json:"version"`
	Original spoolFrontierRecord `json:"original"`
	Outcome  string              `json:"outcome"`
	Evidence string              `json:"evidence"`
}

type spoolFrontierStore struct {
	dir       int
	exclusive bool
	// Instance-local seams permit deterministic I/O failure tests without
	// changing package-global functions while other goroutines are running.
	sync func(int) error
	read func(int, []byte) (int, error)
}

func validFrontier(r spoolFrontierRecord) bool {
	return r.Version == 1 && frontierID.MatchString(r.ID) && frontierDigest.MatchString(r.Digest) && frontierDigest.MatchString(r.Attempt)
}

func frontierAuditName(r spoolFrontierRecord) string {
	b, _ := json.Marshal(r)
	h := sha256.Sum256(b)
	return "audit-" + hex.EncodeToString(h[:]) + ".json"
}

// lockSpoolFrontier acquires the directory itself, so deleting a lock-file
// cannot split the lock. Path must be absolute and canonical (on macOS use
// /private/var rather than /var); symlink components are rejected. Close is
// mandatory and the lock must cover all attempt and resolution transitions.
func lockSpoolFrontier(ctx context.Context, path string) (*spoolFrontierStore, error) {
	return acquireSpoolFrontier(ctx, path, true)
}

// lockSpoolFrontierShared guards a fresh mutation from its marker check until
// response settlement. It cannot create or resolve a frontier. Pure reads need
// no lock. All upgraded participants must use this same lane directory.
func lockSpoolFrontierShared(ctx context.Context, path string) (*spoolFrontierStore, error) {
	return acquireSpoolFrontier(ctx, path, false)
}

func acquireSpoolFrontier(ctx context.Context, path string, exclusive bool) (*spoolFrontierStore, error) {
	fd, err := openAbsoluteDirectoryNoFollow(path)
	if err != nil {
		return nil, fmt.Errorf("frontier directory: %w", err)
	}
	if err := frontierPrivate(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	mode := unix.LOCK_SH
	if exclusive {
		mode = unix.LOCK_EX
	}
	for {
		if err := ctx.Err(); err != nil {
			_ = unix.Close(fd)
			return nil, err
		}
		err = unix.Flock(fd, mode|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			_ = unix.Close(fd)
			return nil, fmt.Errorf("frontier lock: %w", err)
		}
		t := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			_ = unix.Close(fd)
			return nil, ctx.Err()
		case <-t.C:
		}
	}
	if err := frontierPrivate(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return &spoolFrontierStore{dir: fd, exclusive: exclusive, sync: unix.Fsync, read: unix.Read}, nil
}

// A handle is single-owner and is not safe for concurrent use or Close.
func (s *spoolFrontierStore) Close() error {
	if s.dir < 0 {
		return os.ErrClosed
	}
	fd := s.dir
	s.dir = -1
	return unix.Close(fd)
}

func frontierPrivate(fd int, directory bool) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("frontier stat: %w", err)
	}
	typ := uint32(unix.S_IFREG)
	mode := uint32(0600)
	if directory {
		typ = unix.S_IFDIR
		mode = 0700
	}
	if uint32(st.Mode)&unix.S_IFMT != typ || uint32(st.Mode)&07777 != mode || st.Uid != uint32(os.Geteuid()) || (!directory && st.Nlink != 1) || !relayObservationNoACL(fd) {
		return fmt.Errorf("%w: ownership, mode, type, links or ACL", errFrontierInvalid)
	}
	return nil
}

func (s *spoolFrontierStore) readFile(name string) ([]byte, error) {
	fd, err := unix.Openat(s.dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, errFrontierAbsent
	}
	if err != nil {
		return nil, fmt.Errorf("frontier open %s: %w", name, err)
	}
	defer unix.Close(fd)
	if err := frontierPrivate(fd, false); err != nil {
		return nil, err
	}
	var data []byte
	buf := make([]byte, 1024)
	for {
		n, e := s.read(fd, buf)
		if n > 0 {
			data = append(data, buf[:n]...)
			if len(data) > frontierLimit {
				return nil, fmt.Errorf("%w: oversized", errFrontierInvalid)
			}
		}
		if e != nil {
			return nil, fmt.Errorf("frontier read: %w", e)
		}
		if n == 0 {
			break
		}
	}
	return data, nil
}

func decodeFrontier(data []byte, target any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(target); err != nil {
		return fmt.Errorf("%w: %v", errFrontierInvalid, err)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return fmt.Errorf("%w: trailing content", errFrontierInvalid)
	}
	// Canonical encoding rejects duplicate keys and alternate representations.
	want, err := json.Marshal(target)
	if err != nil || !bytes.Equal(data, want) {
		return fmt.Errorf("%w: noncanonical record", errFrontierInvalid)
	}
	return nil
}

func (s *spoolFrontierStore) Load() (spoolFrontierRecord, error) {
	var r spoolFrontierRecord
	b, err := s.readFile(frontierName)
	if err != nil {
		return r, err
	}
	if err = decodeFrontier(b, &r); err != nil {
		return r, err
	}
	if !validFrontier(r) {
		return r, fmt.Errorf("%w: record fields", errFrontierInvalid)
	}
	return r, nil
}

// createDurable never replaces an occupied name. A failure leaves any partial
// file in place: the next reader must refuse it rather than treat it as absent.
func (s *spoolFrontierStore) createDurable(name string, data []byte) error {
	fd, err := unix.Openat(s.dir, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if errors.Is(err, unix.EEXIST) {
		return errFrontierOccupied
	}
	if err != nil {
		return fmt.Errorf("frontier create: %w", err)
	}
	defer unix.Close(fd)
	if err := frontierPrivate(fd, false); err != nil {
		return err
	}
	for len(data) > 0 {
		n, e := unix.Write(fd, data)
		if e != nil {
			return fmt.Errorf("frontier write: %w", e)
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	if err := s.sync(fd); err != nil {
		return fmt.Errorf("frontier file sync: %w", err)
	}
	if err := s.sync(s.dir); err != nil {
		return fmt.Errorf("frontier directory sync: %w", err)
	}
	return nil
}

func (s *spoolFrontierStore) Begin(r spoolFrontierRecord) error {
	if !s.exclusive {
		return errFrontierExclusive
	}
	if !validFrontier(r) {
		return fmt.Errorf("%w: record fields", errFrontierInvalid)
	}
	// Reusing an attempt identity would conflate distinct historical outcomes.
	if _, err := s.readFile(frontierAuditName(r)); err == nil {
		return errFrontierOccupied
	} else if !errors.Is(err, errFrontierAbsent) {
		return err
	}
	b, _ := json.Marshal(r)
	return s.createDurable(frontierName, b)
}

// Resolve requires caller-provided outcome evidence; the caller must first
// durably settle/park the queue item, including an unknown outcome, so clearing
// this marker cannot authorize replay. It archives the complete original record
// before unlinking the frontier. Audit is create-only and an identical existing
// audit permits recovery after a crash; conflicting or partial audit blocks.
func (s *spoolFrontierStore) Resolve(expected spoolFrontierRecord, outcome, evidence string) error {
	if !s.exclusive {
		return errFrontierExclusive
	}
	if !validFrontier(expected) || (outcome != "delivered" && outcome != "rejected" && outcome != "never-reached" && outcome != "unknown") || len(evidence) == 0 || len(evidence) > 1024 || strings.TrimSpace(evidence) != evidence {
		return fmt.Errorf("%w: resolution fields", errFrontierInvalid)
	}
	actual, err := s.Load()
	if err != nil {
		return err
	}
	if actual != expected {
		return fmt.Errorf("%w: frontier changed", errFrontierInvalid)
	}
	name := frontierAuditName(actual)
	audit, _ := json.Marshal(spoolFrontierResolution{Version: 1, Original: actual, Outcome: outcome, Evidence: evidence})
	if len(audit) > frontierLimit {
		return fmt.Errorf("%w: audit too large", errFrontierInvalid)
	}
	err = s.createDurable(name, audit)
	if errors.Is(err, errFrontierOccupied) {
		var existing []byte
		existing, err = s.readFile(name)
		if err == nil && !bytes.Equal(existing, audit) {
			err = fmt.Errorf("%w: conflicting audit", errFrontierInvalid)
		}
		// The preceding process may have crashed after writing but before sync.
		if err == nil {
			var fd int
			fd, err = unix.Openat(s.dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if err == nil {
				err = frontierPrivate(fd, false)
				if err == nil {
					err = s.sync(fd)
				}
				_ = unix.Close(fd)
			}
		}
		if err == nil {
			err = s.sync(s.dir)
		}
	}
	if err != nil {
		return fmt.Errorf("frontier audit: %w", err)
	}
	if err = unix.Unlinkat(s.dir, frontierName, 0); err != nil {
		return fmt.Errorf("frontier unlink: %w", err)
	}
	if err = s.sync(s.dir); err != nil {
		return fmt.Errorf("frontier cleanup sync: %w", err)
	}
	return nil
}
