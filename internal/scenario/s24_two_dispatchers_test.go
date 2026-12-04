package scenario

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/million-chat/mc/internal/dispatch"
)

// TestS24_TwoDispatchers: two replicas tick at once on one due run. The
// advisory lock lets one run; the other returns at once, and exactly one
// step job is inserted.
func TestS24_TwoDispatchers(t *testing.T) {
	w := New(t)
	acct := w.Account("acct")
	_, media := w.Reel(acct, ReelOpts{})
	w.Comment(acct, media, "ann", "link")

	// The holder keeps the lock until the other caller has returned, so the
	// two calls overlap; each WithAdvisoryLock runs on its own connection.
	locked, otherDone := make(chan struct{}), make(chan struct{})
	var once sync.Once
	type result struct {
		ran bool
		err error
	}
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ran, err := dispatch.WithAdvisoryLock(w.Ctx, w.Pool, dispatch.LockDispatcher, func(pgx.Tx) error {
				once.Do(func() { close(locked) })
				select {
				case <-otherDone:
				case <-time.After(10 * time.Second):
					return errors.New("the other dispatcher never returned")
				}
				return dispatch.Tick(w.Ctx, w.Pool, w.Clock, w.River, 200)
			})
			if !ran {
				<-locked // only report after the holder took the lock
				close(otherDone)
			}
			results <- result{ran, err}
		}()
	}
	wg.Wait()
	close(results)

	var ran, skipped int
	for r := range results {
		if r.err != nil {
			t.Fatalf("dispatcher: %v", r.err)
		}
		if r.ran {
			ran++
		} else {
			skipped++
		}
	}
	if ran != 1 || skipped != 1 {
		t.Fatalf("ran = %d, skipped = %d; want 1 and 1", ran, skipped)
	}
	res, err := w.River.JobList(w.Ctx, river.NewJobListParams().Kinds(stepKinds...).First(100))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Jobs) != 1 {
		t.Fatalf("step jobs = %d, want 1", len(res.Jobs))
	}
}
