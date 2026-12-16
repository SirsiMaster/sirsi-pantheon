package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

func TestLiveRefreshAfterRepeatedAtomicScans(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := jackal.Persist(&jackal.ScanResult{TotalSize: 1}, 0); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	refreshed := make(chan int64, 8)
	startLiveRefreshWith(ctx, func() {
		scan, err := jackal.LoadLatest()
		if err == nil {
			refreshed <- scan.TotalSize
		}
	})
	for _, size := range []int64{2, 3} {
		if err := jackal.Persist(&jackal.ScanResult{TotalSize: size}, 0); err != nil {
			t.Fatal(err)
		}
		timer := time.NewTimer(6 * time.Second)
		matched := false
		for !matched {
			select {
			case got := <-refreshed:
				matched = got == size
			case <-timer.C:
				t.Fatalf("no refresh for scan size %d", size)
			}
		}
		timer.Stop()
	}
}

func TestLiveRefreshAfterSlowStagedPublication(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := jackal.Persist(&jackal.ScanResult{TotalSize: 1}, 0); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	refreshed := make(chan int64, 8)
	startLiveRefreshWith(ctx, func() {
		scan, err := jackal.LoadLatest()
		if err == nil {
			refreshed <- scan.TotalSize
		}
	})
	stage, err := os.MkdirTemp(jackal.FindingsDir(), ".latest-scan-*")
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(stage, "scan")
	if err := os.WriteFile(staged, []byte(`{"total_size":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	// Wait for the staging notification and its debounce before publication.
	select {
	case got := <-refreshed:
		if got != 1 {
			t.Fatalf("unpublished value %d", got)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("no staging refresh")
	}
	if err := os.Rename(staged, jackal.LatestScanPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(6 * time.Second)
	defer timer.Stop()
	for {
		select {
		case got := <-refreshed:
			if got == 2 {
				return
			}
		case <-timer.C:
			t.Fatal("no refresh after publication")
		}
	}
}

func TestScanAttentionSurvivesRefreshAndRenderOrdering(t *testing.T) {
	state := &menubarState{ramPressure: "low"}
	started, release := make(chan struct{}), make(chan struct{})
	titles := make(chan string, 4)
	done := make(chan struct{}, 2)
	go func() {
		state.renderTitle(func(title, _ string) { close(started); <-release; titles <- title }, func() bool { return true })
		done <- struct{}{}
	}()
	<-started
	state.mu.Lock()
	state.scanSaveError = true
	state.mu.Unlock()
	go func() {
		state.renderTitle(func(title, _ string) { titles <- title }, func() bool { return true })
		done <- struct{}{}
	}()
	close(release)
	<-done
	<-done
	if first, second := <-titles, <-titles; first != "☥ Ready" || second != "☥ Scan" {
		t.Fatalf("render order = %q, %q", first, second)
	}
	state.mu.Lock()
	state.ramPressure = "high"
	state.mu.Unlock()
	state.renderTitle(func(title, _ string) { titles <- title }, func() bool { return true })
	if title := <-titles; title != "☥ Memory" {
		t.Fatalf("memory precedence = %q", title)
	}
	state.mu.Lock()
	state.ramPressure = "low"
	state.mu.Unlock()
	state.renderTitle(func(title, _ string) { titles <- title }, func() bool { return true })
	if title := <-titles; title != "☥ Scan" {
		t.Fatalf("attention lost = %q", title)
	}
	state.mu.Lock()
	state.scanSaveError = false
	state.mu.Unlock()
	state.renderTitle(func(title, _ string) { titles <- title }, func() bool { return true })
	if title := <-titles; title != "☥ Ready" {
		t.Fatalf("recovery = %q", title)
	}
}

func TestRescanSaveOutcomesRemainOrdered(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		firstFails, secondFails bool
	}{
		{"success then failure", false, true}, {"failure then success", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &menubarState{}
			entered, release, secondEntered := make(chan struct{}), make(chan struct{}), make(chan struct{})
			done := make(chan error, 2)
			injected := errors.New("save failed")
			go func() {
				done <- s.persistRescan(&jackal.ScanResult{}, 0, func(*jackal.ScanResult, time.Duration) error {
					close(entered)
					<-release
					if tc.firstFails {
						return injected
					}
					return nil
				})
			}()
			<-entered
			go func() {
				done <- s.persistRescan(&jackal.ScanResult{}, 0, func(*jackal.ScanResult, time.Duration) error {
					close(secondEntered)
					if tc.secondFails {
						return injected
					}
					return nil
				})
			}()
			select {
			case <-secondEntered:
				t.Fatal("second save entered early")
			case <-time.After(100 * time.Millisecond):
			}
			close(release)
			<-done
			<-done
			s.mu.RLock()
			got := s.scanSaveError
			s.mu.RUnlock()
			if got != tc.secondFails {
				t.Fatalf("attention=%v; want %v", got, tc.secondFails)
			}
		})
	}
}
