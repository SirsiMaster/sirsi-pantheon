package dispatch

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// A single published envelope avoids a visible snapshot without its separate
// commitment. The checksum detects accidental damage, not same-user forgery.
type atomicLegacyBatch struct {
	Payload       json.RawMessage `json:"payload"`
	PayloadSHA256 string          `json:"payload_sha256"`
	InputSHA256   string          `json:"input_sha256"`
}

type legacyBatchDir struct {
	root       *os.Root
	dir        *os.Root
	held       *os.File
	parentHeld *os.File
	homeHeld   *os.File
	home       os.FileInfo
	parent     os.FileInfo
	named      os.FileInfo
}

func openLegacyBatchDir(root *os.Root, create bool) (*legacyBatchDir, error) {
	homeHeld, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	home, err := homeHeld.Stat()
	if err != nil || !privateLegacyBatchEntry(home, true, false) {
		homeHeld.Close()
		return nil, fmt.Errorf("dispatch: unsafe legacy batch home")
	}
	keepHome := false
	defer func() {
		if !keepHome {
			_ = homeHeld.Close()
		}
	}()
	if create {
		if err := root.MkdirAll(".sirsi", 0700); err != nil {
			return nil, err
		}
	}
	parent, err := root.Lstat(".sirsi")
	if err != nil || !privateLegacyBatchEntry(parent, true, false) {
		return nil, fmt.Errorf("dispatch: unsafe legacy batch parent")
	}
	parentHeld, err := root.Open(".sirsi")
	if err != nil {
		return nil, err
	}
	keepParent := false
	defer func() {
		if !keepParent {
			_ = parentHeld.Close()
		}
	}()
	if create {
		if err := root.MkdirAll(importBatchDir, 0700); err != nil {
			return nil, err
		}
	}
	named, err := root.Lstat(importBatchDir)
	if err != nil || !privateLegacyBatchEntry(named, true, true) {
		return nil, fmt.Errorf("dispatch: unsafe legacy batch directory")
	}
	dir, err := root.OpenRoot(importBatchDir)
	if err != nil {
		return nil, err
	}
	held, err := dir.Open(".")
	if err != nil {
		dir.Close()
		return nil, err
	}
	g := &legacyBatchDir{root: root, dir: dir, held: held, parentHeld: parentHeld, homeHeld: homeHeld, home: home, parent: parent, named: named}
	if err := g.check(); err != nil {
		held.Close()
		dir.Close()
		return nil, err
	}
	keepHome, keepParent = true, true
	return g, nil
}

func (g *legacyBatchDir) check() error {
	parent, e1 := g.root.Lstat(".sirsi")
	named, e2 := g.root.Lstat(importBatchDir)
	held, e3 := g.held.Stat()
	parentHeld, e4 := g.parentHeld.Stat()
	homeHeld, e5 := g.homeHeld.Stat()
	homeNamed, e6 := os.Stat(g.root.Name())
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || e6 != nil || !privateLegacyBatchEntry(parent, true, false) || !privateLegacyBatchEntry(parentHeld, true, false) || !privateLegacyBatchEntry(homeHeld, true, false) || !privateLegacyBatchEntry(homeNamed, true, false) || !privateLegacyBatchEntry(named, true, true) || !privateLegacyBatchEntry(held, true, true) || !os.SameFile(g.home, homeHeld) || !os.SameFile(homeHeld, homeNamed) || !os.SameFile(g.parent, parent) || !os.SameFile(parent, parentHeld) || !os.SameFile(g.named, named) || !os.SameFile(named, held) {
		return fmt.Errorf("dispatch: legacy batch directory identity changed")
	}
	return nil
}

func (g *legacyBatchDir) close() {
	_ = g.held.Close()
	_ = g.dir.Close()
	_ = g.parentHeld.Close()
	_ = g.homeHeld.Close()
}

type legacyBatchHooks struct {
	afterStage      func() error
	afterLink       func() error
	afterSync       func() error
	syncDirectory   func(*os.File) error
	maxPayloadBytes int // tests may select a smaller limit
}

func foldLegacyJSONKey(name string) string {
	var out strings.Builder
	for _, r := range name {
		canonical := r
		for folded := unicode.SimpleFold(r); folded != r; folded = unicode.SimpleFold(folded) {
			if folded < canonical {
				canonical = folded
			}
		}
		out.WriteRune(canonical)
	}
	return out.String()
}

// Reject duplicate object keys throughout the envelope, including nested item
// objects. This keeps ambiguous JSON from acquiring a single interpreted hash.
func validateLegacyBatchJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value func(int) error
	value = func(depth int) error {
		if depth > 128 {
			return errors.New("legacy snapshot JSON is too deep")
		}
		token, err := d.Token()
		if err != nil {
			return err
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			keys := make(map[string]struct{})
			for d.More() {
				key, err := d.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return errors.New("legacy snapshot JSON object key invalid")
				}
				folded := foldLegacyJSONKey(name)
				if _, exists := keys[folded]; exists {
					return errors.New("legacy snapshot JSON contains duplicate or aliased keys")
				}
				keys[folded] = struct{}{}
				if err := value(depth + 1); err != nil {
					return err
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim('}') {
				return errors.New("legacy snapshot JSON object malformed")
			}
		case '[':
			for d.More() {
				if err := value(depth + 1); err != nil {
					return err
				}
			}
			end, err := d.Token()
			if err != nil || end != json.Delim(']') {
				return errors.New("legacy snapshot JSON array malformed")
			}
		default:
			return errors.New("legacy snapshot JSON delimiter invalid")
		}
		return nil
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("legacy snapshot JSON has trailing data")
	}
	return nil
}

// RetainAtomicLegacyBatch publishes a create-only private snapshot using a
// synced staging file and a create-only hard link. After publication an error
// means the caller must read back the same batch ID before another attempt.
// Parent directories are assumed to be controlled by the current account.
func RetainAtomicLegacyBatch(home, batchID, authorityID string, items []routerstore.Item) (string, error) {
	return retainAtomicLegacyBatch(home, batchID, authorityID, items, legacyBatchHooks{})
}

func retainAtomicLegacyBatch(home, batchID, authorityID string, items []routerstore.Item, hooks legacyBatchHooks) (retPath string, retErr error) {
	if err := routerstore.ValidateImportBatchID(batchID); err != nil {
		return "", err
	}
	if err := routerstore.ValidateImportBatchID(authorityID); err != nil {
		return "", err
	}
	input, err := json.Marshal(items)
	if err != nil {
		return "", fmt.Errorf("dispatch: encode legacy input: %w", err)
	}
	payload, err := json.Marshal(retainedImportBatch{Version: 3, BatchID: batchID, AuthorityID: authorityID, Items: items})
	if err != nil {
		return "", fmt.Errorf("dispatch: encode legacy snapshot: %w", err)
	}
	limit := importBatchMaxBytes
	if hooks.maxPayloadBytes > 0 && hooks.maxPayloadBytes < limit {
		limit = hooks.maxPayloadBytes
	}
	if len(payload) > limit {
		return "", fmt.Errorf("dispatch: legacy snapshot exceeds size limit")
	}
	inputSum, payloadSum := sha256.Sum256(input), sha256.Sum256(payload)
	envelope, err := json.Marshal(atomicLegacyBatch{Payload: payload, PayloadSHA256: hex.EncodeToString(payloadSum[:]), InputSHA256: hex.EncodeToString(inputSum[:])})
	if err != nil {
		return "", fmt.Errorf("dispatch: encode legacy envelope: %w", err)
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return "", fmt.Errorf("dispatch: open home: %w", err)
	}
	defer root.Close()
	guard, err := openLegacyBatchDir(root, true)
	if err != nil {
		return "", fmt.Errorf("dispatch: open legacy batch directory: %w", err)
	}
	defer guard.close()
	dir := guard.dir
	stageID, err := routerstore.NewImportBatchID()
	if err != nil {
		return "", err
	}
	stage, final := ".stage-"+stageID, batchID+".v3"
	f, err := dir.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", fmt.Errorf("dispatch: create legacy staging file: %w", err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("dispatch: close legacy staging file: %w", err))
		}
	}()
	// Only remove the staging entry if it still names the file we created.
	defer func() {
		opened, e1 := f.Stat()
		named, e2 := dir.Lstat(stage)
		if errors.Is(e2, os.ErrNotExist) {
			return
		}
		if e1 != nil || e2 != nil || guard.check() != nil || !privateLegacyBatchEntry(named, false, true) || !os.SameFile(opened, named) {
			retErr = errors.Join(retErr, errors.New("dispatch: legacy staging cleanup identity uncertain"))
			return
		}
		if err := dir.Remove(stage); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("dispatch: remove legacy staging file: %w", err))
			return
		}
		if err := guard.held.Sync(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("dispatch: sync legacy staging cleanup: %w", err))
		}
	}()
	if _, err := f.Write(envelope); err != nil {
		return "", fmt.Errorf("dispatch: write legacy snapshot: %w", err)
	}
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("dispatch: sync legacy snapshot: %w", err)
	}
	if hooks.afterStage != nil {
		if err := hooks.afterStage(); err != nil {
			return "", err
		}
	}
	if err := guard.check(); err != nil {
		return "", err
	}
	opened, err := f.Stat()
	if err != nil {
		return "", err
	}
	named, err := dir.Lstat(stage)
	if err != nil || !privateLegacyBatchEntry(named, false, true) || !os.SameFile(opened, named) {
		return "", fmt.Errorf("dispatch: legacy staging identity changed")
	}
	path := filepath.Join(home, importBatchDir, final)
	if err := dir.Link(stage, final); err != nil {
		return path, fmt.Errorf("dispatch: legacy publication requires readback: %w", err)
	}
	if hooks.afterLink != nil {
		if err := hooks.afterLink(); err != nil {
			return path, err
		}
	}
	if err := guard.check(); err != nil {
		return path, err
	}
	published, err := dir.Lstat(final)
	if err != nil || !privateLegacyBatchEntry(published, false, true) || !os.SameFile(opened, published) {
		return path, fmt.Errorf("dispatch: legacy publication identity uncertain")
	}
	// Sync the published directory entry and its existing ancestors before
	// treating the retained path as durable.
	syncDirectory := hooks.syncDirectory
	if syncDirectory == nil {
		syncDirectory = (*os.File).Sync
	}
	if err := syncDirectory(guard.held); err != nil {
		return path, fmt.Errorf("dispatch: sync legacy batch directory: %w", err)
	}
	for _, parent := range []*os.File{guard.parentHeld, guard.homeHeld} {
		if err := syncDirectory(parent); err != nil {
			return path, fmt.Errorf("dispatch: sync legacy batch parent: %w", err)
		}
	}
	if hooks.afterSync != nil {
		if err := hooks.afterSync(); err != nil {
			return path, err
		}
	}
	if err := guard.check(); err != nil {
		return path, err
	}
	published, err = dir.Lstat(final)
	if err != nil || !privateLegacyBatchEntry(published, false, true) || !os.SameFile(opened, published) {
		return path, fmt.Errorf("dispatch: legacy publication identity uncertain after sync")
	}
	return path, nil
}

// LoadAtomicLegacyBatch verifies the complete envelope and both digests. It
// never substitutes current files when retained evidence is absent or invalid.
func LoadAtomicLegacyBatch(home, batchID string) (string, []routerstore.Item, error) {
	return loadAtomicLegacyBatch(home, batchID, importBatchMaxBytes)
}

func loadAtomicLegacyBatch(home, batchID string, limit int) (string, []routerstore.Item, error) {
	if limit <= 0 || limit > importBatchMaxBytes {
		return "", nil, fmt.Errorf("dispatch: invalid legacy payload limit")
	}
	if err := routerstore.ValidateImportBatchID(batchID); err != nil {
		return "", nil, err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return "", nil, fmt.Errorf("dispatch: open home: %w", err)
	}
	defer root.Close()
	guard, err := openLegacyBatchDir(root, false)
	if err != nil {
		return "", nil, err
	}
	defer guard.close()
	name := batchID + ".v3"
	before, err := guard.dir.Lstat(name)
	if err != nil || !privateLegacyBatchEntry(before, false, true) {
		return "", nil, fmt.Errorf("dispatch: unsafe retained legacy snapshot")
	}
	raw, err := readPrivate(guard.dir, name, int64(limit)+1024)
	if err != nil {
		return "", nil, fmt.Errorf("dispatch: read retained legacy snapshot: %w", err)
	}
	after, err := guard.dir.Lstat(name)
	if err != nil || !privateLegacyBatchEntry(after, false, true) || !os.SameFile(before, after) {
		return "", nil, fmt.Errorf("dispatch: retained legacy snapshot changed")
	}
	if err := guard.check(); err != nil {
		return "", nil, err
	}
	if err := validateLegacyBatchJSON(raw); err != nil {
		return "", nil, fmt.Errorf("dispatch: invalid legacy JSON: %w", err)
	}
	var envelope atomicLegacyBatch
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&envelope); err != nil {
		return "", nil, fmt.Errorf("dispatch: invalid legacy envelope: %w", err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return "", nil, fmt.Errorf("dispatch: trailing legacy envelope data")
	}
	if len(envelope.Payload) > limit {
		return "", nil, fmt.Errorf("dispatch: legacy payload exceeds size limit")
	}
	payloadSum := sha256.Sum256(envelope.Payload)
	if envelope.PayloadSHA256 != hex.EncodeToString(payloadSum[:]) {
		return "", nil, fmt.Errorf("dispatch: legacy payload commitment mismatch")
	}
	var batch retainedImportBatch
	inner := json.NewDecoder(bytes.NewReader(envelope.Payload))
	inner.DisallowUnknownFields()
	if err := inner.Decode(&batch); err != nil || batch.Version != 3 || batch.BatchID != batchID || routerstore.ValidateImportBatchID(batch.AuthorityID) != nil {
		return "", nil, fmt.Errorf("dispatch: invalid legacy snapshot")
	}
	if err := inner.Decode(new(any)); err != io.EOF {
		return "", nil, fmt.Errorf("dispatch: trailing legacy snapshot data")
	}
	input, err := json.Marshal(batch.Items)
	if err != nil {
		return "", nil, err
	}
	inputSum := sha256.Sum256(input)
	if envelope.InputSHA256 != hex.EncodeToString(inputSum[:]) {
		return "", nil, fmt.Errorf("dispatch: legacy input digest mismatch")
	}
	if err := guard.check(); err != nil {
		return "", nil, err
	}
	return batch.AuthorityID, batch.Items, nil
}
