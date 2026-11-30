package harness

import (
	"testing"
	"time"
)

// TestSweepBacklogCost measures one owner start's cleanup against the backlog an
// operator actually accumulates: ~920 abandoned pairs plus live owners, which is
// what the first fixed build faced. The bound is generous by design; it fails if a
// sweep ever becomes the slow part of starting.
func TestSweepBacklogCost(t *testing.T) {
	dir := discoveryFixture(t)
	const backlog = 920
	for _, id := range ids(backlog) {
		abandonedPair(t, dir, id)
	}
	live := publishedPair(t, dir, executionID(backlog+1))

	started := time.Now()
	count := sweepStale(dir, time.Now())
	elapsed := time.Since(started)
	if count.Removed != backlog {
		t.Fatalf("removed %d of %d", count.Removed, backlog)
	}
	mustExist(t, live, true)
	t.Logf("swept %d abandoned pairs plus one live owner in %v", backlog, elapsed)
	if elapsed > 2*time.Second {
		t.Fatalf("sweep took %v; a start must not wait on cleanup", elapsed)
	}
}
