package routerstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"syscall"
	"time"
)

// The relay keeps each lane's live notices in <lane>/failed/.undelivered-notices
// so a relay restart does not forget them (ADR-069 section 8). failed/ is the
// relay's own custody directory (0700): the file is relay-private (0600), carries
// only UndeliveredNotice fields, and is written atomically. Its name has no
// ".json" suffix and starts with a dot, so nothing that reads failed/ envelopes
// takes it for one. Everything read back is untrusted: a missing, unsafe,
// corrupt or oversized file is logged and ignored, never repaired, and never
// changes a response or stops the relay.
const (
	noticeFileName = ".undelivered-notices"
	noticeFileMax  = 256 << 10 // 20 notices are about 15 KB; this is generous
)

type noticeFile struct {
	Notices []UndeliveredNotice `json:"notices"`
}

// relayPrivate reports whether st is owned by this uid with no group/other access.
func relayPrivate(st fs.FileInfo) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(sys.Uid) == os.Geteuid() && st.Mode().Perm()&0o077 == 0
}

// openNoticeDir opens <spool>/<agent>/failed through os.Root without following a
// symlink, and only if it is a real directory this uid owns, closed to others.
func (rl *Relay) openNoticeDir(agent string, create bool) (*os.Root, error) {
	if !validSpoolAgentName(agent) {
		return nil, errors.New("invalid lane name")
	}
	spool, err := os.OpenRoot(rl.Spool)
	if err != nil {
		return nil, err
	}
	defer spool.Close()
	if st, err := spool.Lstat(agent); err != nil || !st.IsDir() {
		return nil, errors.Join(fs.ErrNotExist, err)
	}
	lane, err := spool.OpenRoot(agent)
	if err != nil {
		return nil, err
	}
	defer lane.Close()
	if create {
		if err := lane.Mkdir("failed", 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	named, err := lane.Lstat("failed")
	if err != nil {
		return nil, err
	}
	if !named.IsDir() {
		return nil, errors.New("failed is not a plain directory")
	}
	failed, err := lane.OpenRoot("failed")
	if err != nil {
		return nil, err
	}
	opened, err := failed.Stat(".")
	if err != nil || !os.SameFile(named, opened) || !relayPrivate(opened) {
		_ = failed.Close()
		return nil, errors.Join(errors.New("failed is not a relay-private directory"), err)
	}
	return failed, nil
}

// saveNotices replaces the lane's file with list (temp file, fsync, rename).
func (rl *Relay) saveNotices(agent string, list []UndeliveredNotice) error {
	failed, err := rl.openNoticeDir(agent, true)
	if err != nil {
		return err
	}
	defer failed.Close()
	b, err := json.Marshal(noticeFile{Notices: list})
	if err != nil {
		return err
	}
	tmp := noticeFileName + ".tmp"
	_ = failed.Remove(tmp)
	f, err := failed.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = failed.Rename(tmp, noticeFileName)
	}
	if err != nil {
		_ = failed.Remove(tmp)
	}
	return err
}

// readNotices returns the lane's valid persisted notices; fs.ErrNotExist when none.
func (rl *Relay) readNotices(agent string, now time.Time) ([]UndeliveredNotice, error) {
	failed, err := rl.openNoticeDir(agent, false)
	if err != nil {
		return nil, err
	}
	defer failed.Close()
	named, err := failed.Lstat(noticeFileName)
	if err != nil {
		return nil, err
	}
	if !named.Mode().IsRegular() || !relayPrivate(named) || named.Size() > noticeFileMax {
		return nil, errors.New("notice file is not a small relay-private regular file")
	}
	f, err := failed.Open(noticeFileName)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(named, opened) {
		return nil, errors.Join(errors.New("notice file changed while opening"), err)
	}
	raw, err := io.ReadAll(io.LimitReader(f, noticeFileMax+1))
	if err != nil || len(raw) > noticeFileMax {
		return nil, errors.Join(errors.New("notice file unreadable or oversized"), err)
	}
	var nf noticeFile
	if err := json.Unmarshal(raw, &nf); err != nil {
		return nil, fmt.Errorf("notice file corrupt: %w", err)
	}
	return validNotices(nf.Notices, now), nil
}

// validNotices cleans untrusted notices: it drops malformed, stale and
// future-dated entries and keeps the newest undeliveredMax.
func validNotices(in []UndeliveredNotice, now time.Time) []UndeliveredNotice {
	var out []UndeliveredNotice
	for _, n := range in {
		n.ID, n.Method, n.To, n.Title = cleanNoticeText(n.ID), cleanNoticeText(n.Method), cleanNoticeText(n.To), cleanNoticeText(n.Title)
		if n.ID == "" || n.Method == "" || (n.Status < 100 || n.Status > 599) && !(n.Unknown && n.Status == 0) || !n.At.After(now.Add(-undeliveredTTL)) || n.At.After(now) {
			continue
		}
		n.At = n.At.UTC()
		out = append(out, n)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	if len(out) > undeliveredMax {
		out = out[len(out)-undeliveredMax:]
	}
	return out
}

// loadNotices restores every lane's notices before the relay serves. It only
// reads; a lane whose file is unsafe or unreadable starts with no notices.
func (rl *Relay) loadNotices() {
	lanes, err := os.ReadDir(rl.Spool)
	if err != nil {
		return
	}
	now := rl.clock()
	for _, e := range lanes {
		if !e.IsDir() || !validSpoolAgentName(e.Name()) {
			continue
		}
		list, err := rl.readNotices(e.Name(), now)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				rl.Log.Warn("relay: undelivered-notice file ignored", "lane", e.Name(), "err", err)
			}
			continue
		}
		if len(list) == 0 {
			continue
		}
		rl.noticeMu.Lock()
		if rl.notices == nil {
			rl.notices = map[string][]UndeliveredNotice{}
		}
		rl.notices[e.Name()] = list
		rl.noticeMu.Unlock()
	}
}
