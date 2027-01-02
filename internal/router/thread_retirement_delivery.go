package router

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
	"path/filepath"
	"strings"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// PublishRetiredThreadReceipt durably publishes one known receipt into an
// already-existing private directory and only then acknowledges its row. A
// repeated call checks identical bytes and uses the same name; it never replaces
// an existing publication. This is a local receipt sink, not a Stele append.
// A missing row/receipt or uncertain RPC is returned as an error, not success.
func PublishRetiredThreadReceipt(routerRoot, threadID, dir string) error {
	if !routercfg.StoreWake() {
		return errors.New("retirement receipt publication requires the versioned store")
	}
	if threadID == "" || !filepath.IsAbs(dir) {
		return errors.New("retirement receipt requires thread ID and absolute publication directory")
	}
	store, err := openThreadStore()
	if err != nil {
		return err
	}
	defer store.Close()
	record, err := store.GetThreadRecord(threadID)
	if err != nil {
		return err
	}
	var thread Thread
	if err = json.Unmarshal(record.Payload, &thread); err != nil {
		return fmt.Errorf("decode retirement: %w", err)
	}
	receipt := thread.RetirementReceipt
	if err := validateRetainedRetirementReceipt(record, receipt); err != nil {
		return err
	}
	// Preserve extensions from newer writers. Refuse ambiguous JSON before
	// writing or acknowledging; otherwise typed decoding can discard data.
	if err := validateLegacyJSON(record.Payload); err != nil {
		return fmt.Errorf("invalid retained retirement payload: %w", err)
	}
	var envelope map[string]json.RawMessage
	var inner map[string]json.RawMessage
	if json.Unmarshal(record.Payload, &envelope) != nil || json.Unmarshal(envelope["retirement_receipt"], &inner) != nil || inner == nil {
		return errors.New("invalid retained retirement payload")
	}
	for key := range envelope {
		if key != "retirement_receipt" && strings.EqualFold(key, "retirement_receipt") {
			return errors.New("ambiguous retirement receipt key")
		}
	}
	for key := range inner {
		if key != "acknowledged" && strings.EqualFold(key, "acknowledged") {
			return errors.New("ambiguous receipt acknowledgment key")
		}
	}
	copyReceipt := *receipt
	copyReceipt.Acknowledged = nil
	published := RetiredThreadReceipt{ThreadID: threadID, AgentID: record.Agent, Host: record.Host, Receipt: copyReceipt}
	content, err := json.Marshal(published)
	if err != nil {
		return err
	}
	delete(inner, "acknowledged")
	rawReceipt, err := json.Marshal(inner)
	if err != nil {
		return err
	}
	typedReceipt, err := json.Marshal(copyReceipt)
	if err != nil {
		return err
	}
	represented, err := representedJSONValue(rawReceipt, typedReceipt)
	if err != nil {
		return err
	}
	if !represented {
		// Keep the old typed encoding when possible so receipts published by
		// earlier versions still replay byte-for-byte at their deterministic path.
		content, err = json.Marshal(struct {
			ThreadID string          `json:"thread_id"`
			AgentID  string          `json:"agent_id"`
			Host     string          `json:"host"`
			Receipt  json.RawMessage `json:"receipt"`
		}{threadID, record.Agent, record.Host, rawReceipt})
		if err != nil {
			return err
		}
	}
	if len(content) > 4<<20 {
		return errors.New("retirement receipt exceeds publication limit")
	}
	if err = publishReceiptFile(dir, threadID, receipt.ID, content); err != nil {
		return err
	}
	if receipt.Acknowledged != nil {
		return nil
	}
	snapshot := routerstore.SnapshotThread(record)
	ack := routerstore.ThreadReceiptAcknowledgment{ReceiptID: receipt.ID, PriorPayloadSHA256: snapshot.PayloadSHA256}
	inner["acknowledged"], err = json.Marshal(ack)
	if err != nil {
		return err
	}
	envelope["retirement_receipt"], err = json.Marshal(inner)
	if err != nil {
		return err
	}
	next := record
	next.Payload, err = json.Marshal(envelope)
	if err != nil {
		return err
	}
	next.UpdateOnlyAgent = record.Agent
	next.Expected = snapshot
	next.AcknowledgeReceipt = true
	applied, err := store.UpsertThreadCAS(next)
	if err != nil {
		return fmt.Errorf("receipt acknowledgment outcome: %w", err)
	}
	if !applied {
		return fmt.Errorf("receipt acknowledgment %w", ErrLostLifecycleFence)
	}
	return nil
}

// validateRetainedRetirementReceipt validates acknowledgments even when a
// recovery page will skip an already-published record. An invalid marker must
// not silently turn into a completed scan.
func validateRetainedRetirementReceipt(record routerstore.ThreadRecord, receipt *routerstore.ThreadRetirementReceipt) error {
	threadID := record.ThreadID
	if record.Status != "closed" || receipt == nil || receipt.ID == "" || receipt.Data["thread_id"] != threadID {
		return errors.New("thread has no valid retained retirement receipt")
	}
	beforeDigest := sha256.Sum256(receipt.Before)
	if receipt.Observed == nil || !bytes.Equal(beforeDigest[:], receipt.Observed.PayloadSHA256) {
		return errors.New("retirement receipt has invalid observed payload")
	}
	if receipt.Acknowledged != nil && receipt.Acknowledged.ReceiptID != receipt.ID {
		return errors.New("invalid prior receipt acknowledgment")
	}
	if strings.ContainsRune(threadID, 0) || strings.ContainsRune(receipt.ID, 0) || len(threadID) > 1024 || len(receipt.ID) > 1024 {
		return errors.New("invalid retirement receipt identity")
	}
	if receipt.Acknowledged != nil && len(receipt.Acknowledged.PriorPayloadSHA256) != sha256.Size {
		return errors.New("invalid prior receipt acknowledgment digest")
	}
	return nil
}

func publishReceiptFile(dir, threadID, receiptID string, content []byte) (retErr error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0077 != 0 || !receiptOwnedByCurrentUser(info) {
		return errors.New("receipt publication directory must be private and not a symlink")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	bound, err := root.Stat(".")
	if err != nil || !os.SameFile(info, bound) {
		return errors.New("receipt publication directory changed")
	}
	key := sha256.Sum256([]byte(threadID + "\x00" + receiptID))
	name := hex.EncodeToString(key[:]) + ".json"
	temp := ".receipt-" + NewThreadID()
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		// The private temporary file is ours. Report cleanup failure so the
		// caller does not acknowledge an operation with uncertain residue.
		if err := root.Remove(temp); err != nil && !errors.Is(err, os.ErrNotExist) {
			retErr = errors.Join(retErr, fmt.Errorf("remove temporary receipt: %w", err))
		}
	}()
	if _, err = file.Write(content); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = root.Link(temp, name); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	stat, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !stat.Mode().IsRegular() || stat.Mode().Perm()&0077 != 0 || !receiptOwnedByCurrentUser(stat) {
		return errors.New("existing receipt publication is not a private regular file")
	}
	existing, err := root.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	bytesRead, readErr := io.ReadAll(io.LimitReader(existing, int64(len(content))+1))
	syncErr := existing.Sync()
	closeErr := existing.Close()
	if readErr != nil {
		return readErr
	}
	if !bytes.Equal(bytesRead, content) {
		return errors.New("receipt publication ID has different contents")
	}
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	syncErr = directory.Sync()
	closeErr = directory.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// RetirementRecoveryPage reports only completed checks. On error Next is the
// input cursor, so a caller can replay the whole page after an unknown outcome.
type RetirementRecoveryPage struct {
	Scanned int      `json:"scanned"`
	Checked []string `json:"checked"`
	Next    string   `json:"next,omitempty"`
}

// RecoverRetirementReceiptPage performs one explicitly scoped, bounded page.
// Restarting a scan at an empty cursor discovers rows inserted behind an old
// cursor; already-acknowledged rows are skipped without claiming new delivery.
func RecoverRetirementReceiptPage(routerRoot, agent, after, dir string, limit int) (RetirementRecoveryPage, error) {
	out := RetirementRecoveryPage{Next: after}
	if !routercfg.StoreWake() {
		return out, errors.New("retirement recovery requires the versioned store")
	}
	if agent == "" || !filepath.IsAbs(dir) {
		return out, errors.New("retirement recovery requires agent and absolute directory")
	}
	store, err := openThreadStore()
	if err != nil {
		return out, err
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	page, err := store.ScanRetirementReceiptIDs(ctx, agent, after, limit)
	if err != nil {
		return out, err
	}
	out.Scanned = page.Scanned
	for _, id := range page.IDs {
		row, err := store.GetThreadRecord(id)
		if err != nil {
			return out, fmt.Errorf("recovery read %q: %w", id, err)
		}
		var thread Thread
		if err = json.Unmarshal(row.Payload, &thread); err != nil {
			return out, fmt.Errorf("recovery decode %q: %w", id, err)
		}
		if row.Agent != agent || row.Status != "closed" {
			return out, fmt.Errorf("recovery row %q changed or has invalid receipt", id)
		}
		if thread.RetirementReceipt == nil {
			continue
		} // conservative SQL marker may match a nested field
		if err := validateRetainedRetirementReceipt(row, thread.RetirementReceipt); err != nil {
			return out, fmt.Errorf("recovery receipt %q: %w", id, err)
		}
		if thread.RetirementReceipt.Acknowledged != nil {
			continue
		}
		if err = PublishRetiredThreadReceipt(routerRoot, id, dir); err != nil {
			return out, fmt.Errorf("recovery publish %q: %w", id, err)
		}
		out.Checked = append(out.Checked, id)
	}
	out.Next = page.Next
	return out, nil
}
