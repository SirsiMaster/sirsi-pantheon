package routerstore

// A session mint carrying a token id must not outlive DiscardMintedToken of that token (the authenticated-then-paused
// mint race). Runs on SQLite, and on Postgres when SIRSI_TEST_PG_DSN is set (identityHarness uses openBackendStore).
// Synthetic values only.

import (
	"errors"
	"testing"
)

func sessionCount(t *testing.T, s *SQLiteStore) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMintAfterDiscardIsRefused(t *testing.T) {
	f := newReplacementFixture(t)
	s := f.h.backend
	if err := s.DiscardMintedToken(f.newTok.ID); err != nil {
		t.Fatal(err)
	}
	before := sessionCount(t, s)
	if _, err := s.mintSessionForToken(f.newTok.ID, discardHost, "lane-late", "rt", ""); !errors.Is(err, ErrTokenRevoked) {
		t.Fatalf("mint for a discarded token = %v, want ErrTokenRevoked", err)
	}
	if got := sessionCount(t, s); got != before {
		t.Fatalf("refused mint left a row: %d -> %d", before, got)
	}
}

func TestMintBeforeDiscardIsRevoked(t *testing.T) {
	f := newReplacementFixture(t)
	s := f.h.backend
	sess, err := s.mintSessionForToken(f.newTok.ID, discardHost, "lane-early", "rt", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DiscardMintedToken(f.newTok.ID); err != nil {
		t.Fatal(err)
	}
	if sessionLive(s, sess.ID) {
		t.Fatal("session minted before the discard must be revoked by it")
	}
}

func TestUnattributedMintSurvivesOtherTokenDiscard(t *testing.T) {
	f := newReplacementFixture(t)
	s := f.h.backend
	if err := s.DiscardMintedToken(f.newTok.ID); err != nil {
		t.Fatal(err)
	}
	sess, err := s.mintSessionForToken("", discardHost, "lane-unattr", "rt", "")
	if err != nil {
		t.Fatalf("unattributed mint after a discard: %v", err)
	}
	for name, id := range map[string]string{"new-unattributed": sess.ID, "old-token": f.oldSess, "legacy": f.legacySess} {
		if !sessionLive(s, id) {
			t.Fatalf("%s session must stay live", name)
		}
	}
}
