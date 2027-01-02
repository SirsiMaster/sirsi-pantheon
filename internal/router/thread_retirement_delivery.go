package router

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
	copyReceipt := *receipt
	copyReceipt.Acknowledged = nil
	published := RetiredThreadReceipt{ThreadID: threadID, AgentID: record.Agent, Host: record.Host, Receipt: copyReceipt}
	content, err := json.Marshal(published)
	if err != nil {
		return err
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
	var envelope map[string]json.RawMessage
	var inner map[string]json.RawMessage
	if json.Unmarshal(record.Payload, &envelope) != nil || json.Unmarshal(envelope["retirement_receipt"], &inner) != nil || inner == nil {
		return errors.New("invalid retained retirement payload")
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

func publishReceiptFile(dir, threadID, receiptID string, content []byte) error {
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
	defer root.Remove(temp) // only the private temporary file created above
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
