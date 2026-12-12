package routerstore

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// Tests concurrent stale imports against a real local HTTP service and SQLite store.
// It does not establish PostgreSQL or multi-process behavior.
func TestConcurrentStaleImportPreservesLifecycle(t *testing.T) {
	backend, client := remoteHarness(t)
	authority, err := client.ImportAuthorityID()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		item := Item{ID: fmt.Sprintf("concurrent-%d", i), From: "a", To: "b", Status: "open", Instructions: "original"}
		if err := backend.Put(item); err != nil {
			t.Fatal(err)
		}
		lease, err := backend.ClaimItem("b", item.ID, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make(chan error, 4)
		for j := 0; j < 3; j++ {
			batch := fmt.Sprintf("%032x", i*3+j)
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				rep, e := client.BackfillWithBatch(batch, authority, []Item{item})
				if e != nil {
					errs <- e
					return
				}
				if rep.Inserted != 0 {
					errs <- fmt.Errorf("unexpected insert: %+v", rep)
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if e := backend.Complete(item.ID, lease.Token, "retained"); e != nil {
				errs <- e
			}
		}()
		close(start)
		wg.Wait()
		close(errs)
		for e := range errs {
			t.Error(e)
		}
		got, e := backend.Get(item.ID)
		if e != nil || got.Status != "completed" || got.Result != "retained" {
			t.Fatalf("lifecycle overwritten: %+v err=%v", got, e)
		}
	}
}
