package certs

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestManagerConcurrentPurgeDuringIssueNoRaceDeepHunt(t *testing.T) {
	useIdentityJitter(t)
	ca := startTestCA(t, true, "")
	clock := newFakeClock()
	dir := t.TempDir()
	m := newTestManager(t, ca, dir, clock)
	ctx := context.Background()

	staleStore, err := newStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Each round: ensure m.issuer is already populated so doIssue passes ensureIssuer
	// in nanoseconds, enters ACME obtain + saveCert, and then reaches the post-saveCert
	// m.gen check concurrently with Purge() goroutines incrementing m.gen.
	for range 5 {
		m.Want(wantIDs("127.0.0.1"))
		if _, err := m.ensureIssuer(ctx, m.store); err != nil {
			t.Fatalf("ensureIssuer: %v", err)
		}
		m.mu.Lock()
		e := m.entries["127.0.0.1"]
		gen := m.gen
		m.mu.Unlock()

		var stop atomic.Bool
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// Let doIssue return from ensureIssuer (fast path) and enter obtain.
				time.Sleep(5 * time.Millisecond)
				for !stop.Load() {
					_ = m.Purge()
				}
			}()
		}

		m.doIssue(ctx, "127.0.0.1", e, staleStore, gen)
		stop.Store(true)
		wg.Wait()
	}
}
