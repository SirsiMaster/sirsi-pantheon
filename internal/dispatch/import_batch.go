package dispatch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

const importBatchDir = ".sirsi/router-import-batches"
const importBatchMaxBytes = 64 << 20

type retainedImportBatch struct {
	Version     int                `json:"version"`
	BatchID     string             `json:"batch_id"`
	AuthorityID string             `json:"authority_id"`
	Items       []routerstore.Item `json:"items"`
}

func writePrivateExclusive(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// RetainImportBatch persists the exact ordered input and a separate checksum
// before remote dispatch. Existing paths are never replaced. Both files are
// private; the checksum detects accidental replacement, not same-user forgery.
func RetainImportBatch(home, batchID, authorityID string, items []routerstore.Item) (string, error) {
	if err := routerstore.ValidateImportBatchID(batchID); err != nil {
		return "", err
	}
	if err := routerstore.ValidateImportBatchID(authorityID); err != nil {
		return "", err
	}
	raw, err := json.Marshal(retainedImportBatch{Version: 2, BatchID: batchID, AuthorityID: authorityID, Items: items})
	if err != nil {
		return "", fmt.Errorf("dispatch: encode import snapshot: %w", err)
	}
	if len(raw) > importBatchMaxBytes {
		return "", fmt.Errorf("dispatch: import snapshot exceeds size limit")
	}
	sum := sha256.Sum256(raw)
	commitment := []byte(hex.EncodeToString(sum[:]) + "\n")
	root, err := os.OpenRoot(home)
	if err != nil {
		return "", fmt.Errorf("dispatch: open home: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(importBatchDir, 0700); err != nil {
		return "", fmt.Errorf("dispatch: create import batch directory: %w", err)
	}
	name := filepath.Join(importBatchDir, batchID)
	if err := writePrivateExclusive(root, name, raw); err != nil {
		return "", fmt.Errorf("dispatch: persist import snapshot: %w", err)
	}
	if err := writePrivateExclusive(root, name+".sha256", commitment); err != nil {
		return "", fmt.Errorf("dispatch: persist import commitment: %w", err)
	}
	for _, parent := range []string{importBatchDir, ".sirsi", "."} {
		d, err := root.Open(parent)
		if err != nil {
			return "", fmt.Errorf("dispatch: open import batch directory: %w", err)
		}
		err = d.Sync()
		if closeErr := d.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return "", fmt.Errorf("dispatch: sync import batch directory: %w", err)
		}
	}
	return filepath.Join(home, name), nil
}

func readPrivate(root *os.Root, name string, limit int64) ([]byte, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("must be a private regular file")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) || !after.Mode().IsRegular() || after.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("exceeds size limit")
	}
	return raw, nil
}

// LoadImportBatch verifies the retained snapshot and its separate commitment;
// it never falls back to live files when either record is missing or changed.
func LoadImportBatch(home, batchID string) (string, []routerstore.Item, error) {
	if err := routerstore.ValidateImportBatchID(batchID); err != nil {
		return "", nil, err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return "", nil, fmt.Errorf("dispatch: open home: %w", err)
	}
	defer func() { _ = root.Close() }()
	name := filepath.Join(importBatchDir, batchID)
	raw, err := readPrivate(root, name, importBatchMaxBytes)
	if err != nil {
		return "", nil, fmt.Errorf("dispatch: read import snapshot: %w", err)
	}
	commitment, err := readPrivate(root, name+".sha256", 128)
	if err != nil {
		return "", nil, fmt.Errorf("dispatch: read import commitment: %w", err)
	}
	sum := sha256.Sum256(raw)
	if strings.TrimSpace(string(commitment)) != hex.EncodeToString(sum[:]) {
		return "", nil, fmt.Errorf("dispatch: import snapshot does not match retained commitment")
	}
	var batch retainedImportBatch
	if err := json.Unmarshal(raw, &batch); err != nil || batch.Version != 2 || batch.BatchID != batchID || routerstore.ValidateImportBatchID(batch.AuthorityID) != nil {
		return "", nil, fmt.Errorf("dispatch: invalid import snapshot")
	}
	return batch.AuthorityID, batch.Items, nil
}
