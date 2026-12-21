package maat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// verifyWriteJournalStreamContext is an experimental read-only verifier. The
// caller must hold the store lock throughout, exactly as for the existing
// verifier. It retains one directory batch and the current pair and target
// while processing an entry; cumulative allocations and runtime GC are not
// bounded by this statement. It
// does not support the single-prepared-write recovery exception or produce
// journal digest lines. It is not yet used by the receipt path.
func (s *Store) verifyWriteJournalStreamContext(ctx context.Context) error {
	if s == nil || s.writesFD < 0 {
		return errors.New("maat memory: store is closed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fd, err := unix.Openat(s.writesFD, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), "maat-write-journal")
	if file == nil {
		_ = unix.Close(fd)
		return errors.New("maat memory: journal directory unavailable")
	}
	defer file.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, readErr := file.ReadDir(128)
		for _, entry := range entries {
			if err := s.verifyWriteJournalStreamEntry(ctx, entry.Name()); err != nil {
				return err
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return ctx.Err()
			}
			return readErr
		}
	}
}

func (s *Store) verifyWriteJournalStreamEntry(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	prepared := strings.HasSuffix(name, ".prepared.json")
	committed := strings.HasSuffix(name, ".committed.json")
	if !prepared && !committed {
		return errors.New("maat memory: unrecognized write journal record")
	}
	key := strings.TrimSuffix(name, ".prepared.json")
	if committed {
		key = strings.TrimSuffix(name, ".committed.json")
	}
	if !validDigest(key) {
		return errors.New("maat memory: malformed write journal record")
	}
	preparedData, err := readExactContext(ctx, s.writesFD, key+".prepared.json")
	if err != nil {
		if errors.Is(err, unix.ENOENT) && committed {
			return errors.New("maat memory: write commit has no intent")
		}
		return err
	}
	var intent writeIntent
	if err := json.Unmarshal(preparedData, &intent); err != nil || intent.Key != key || intent.validate() != nil {
		return errors.New("maat memory: invalid prepared write record")
	}
	commitData, err := readExactContext(ctx, s.writesFD, key+".committed.json")
	if err != nil {
		if errors.Is(err, unix.ENOENT) && prepared {
			return fmt.Errorf("maat memory: unresolved prepared write %s", key)
		}
		return err
	}
	var commit writeCommit
	if err := json.Unmarshal(commitData, &commit); err != nil || commit.Schema != MemorySchema || commit.IntentKey != key {
		return errors.New("maat memory: invalid committed write record")
	}
	targetFD, err := s.namespaceFD(intent.Namespace)
	if err != nil {
		return err
	}
	data, err := readExactContext(ctx, targetFD, intent.Leaf)
	if err != nil {
		return fmt.Errorf("maat memory: committed target unreadable: %w", err)
	}
	sum := sha256.Sum256(data)
	if len(data) != intent.ByteLength || hex.EncodeToString(sum[:]) != intent.SHA256 {
		return errors.New("maat memory: committed target differs from intent")
	}
	return ctx.Err()
}
