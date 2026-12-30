//go:build linux || windows || (darwin && cgo)

package local

import (
	"testing"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

func TestQueueEdgeCasesCoverage(t *testing.T) {
	// Empty queue operations: add(nil), advance, restart, previous, orderPos, clear.
	q := newQueue()
	q.add(nil, false)
	if q.advance(true) {
		t.Fatal("advance on empty queue = true, want false")
	}
	q.restart()
	q.previous()
	if got := q.orderPos(); got != -1 {
		t.Fatalf("orderPos on empty queue = %d, want -1", got)
	}
	q.clear()

	// Shuffled reset rebuilds shuffled order directly.
	q.setShuffle(true)
	q.reset([]provider.Track{{ID: "r1"}, {ID: "r2"}, {ID: "r3"}})
	if len(q.order) != 3 || q.cur != 0 {
		t.Fatalf("shuffled reset = (len=%d, cur=%d), want (3, 0)", len(q.order), q.cur)
	}
	q.clear()

	// Adding to an empty shuffled queue hits orderPos() == -1 and auto-starts.
	q.setShuffle(true)
	q.add([]provider.Track{{ID: "a"}, {ID: "b"}, {ID: "c"}}, false)
	if got := q.currentID(); got != "a" {
		t.Fatalf("current after add on empty shuffled queue = %q, want a", got)
	}

	// Previous at start of shuffle order: RepeatModeOff stays put, RepeatModeAll wraps to end.
	q.repeat = player.RepeatModeOff
	q.previous()
	if got := q.currentID(); got != "a" {
		t.Fatalf("shuffle previous at start (repeat off) = %q, want a", got)
	}
	q.repeat = player.RepeatModeAll
	q.previous()
	if q.orderPos() != len(q.order)-1 {
		t.Fatalf("shuffle previous at start (repeat all) pos = %d, want %d", q.orderPos(), len(q.order)-1)
	}

	// Removing current when it is LAST in shuffle order (len(q.order) > 0, no successor).
	wasCurrent, succeeded, ok := q.remove(q.cur)
	if !wasCurrent || succeeded || !ok {
		t.Fatalf("remove last in shuffle order = (%v, %v, %v), want (true, false, true)", wasCurrent, succeeded, ok)
	}

	// Advance to start and remove current when a successor exists in shuffle order.
	q.startAt(0)
	wasCurrent, succeeded, ok = q.remove(q.cur)
	if !wasCurrent || !succeeded || !ok {
		t.Fatalf("remove current with shuffle successor = (%v, %v, %v), want (true, true, true)", wasCurrent, succeeded, ok)
	}

	// Removing the only remaining track under shuffle empties the queue.
	wasCurrent, succeeded, ok = q.remove(q.cur)
	if !wasCurrent || succeeded || !ok || q.cur != -1 {
		t.Fatalf("remove final shuffled entry = (%v, %v, %v, cur=%d), want (true, false, true, -1)", wasCurrent, succeeded, ok, q.cur)
	}

	// Non-shuffled removal of an entry after cur hits the !wasCurrent branch without shifting cur.
	q2 := queueOf("a", "b", "c")
	q2.cur = 0
	if !q2.move(0, 2) || q2.cur != 2 {
		t.Fatalf("move cur from 0 to 2: cur=%d, want 2", q2.cur)
	}
	q2.cur = 1
	if !q2.move(2, 0) || q2.cur != 2 {
		t.Fatalf("move 2 before cur=1: cur=%d, want 2", q2.cur)
	}
	q2.cur = 0
	if wasCurrent, succeeded, ok := q2.remove(2); wasCurrent || succeeded || !ok || q2.cur != 0 {
		t.Fatalf("remove after cur = (%v, %v, %v, cur=%d), want (false, false, true, 0)", wasCurrent, succeeded, ok, q2.cur)
	}

	// Repeat newShuffleCycle on a 2-track queue enough times to deterministically hit the
	// order[0] == cur avoidance swap.
	q3 := queueOf("x", "y")
	q3.setShuffle(true)
	for range 40 {
		prev := q3.entries[q3.cur].key
		q3.newShuffleCycle()
		if q3.order[0] == prev {
			t.Fatalf("newShuffleCycle kept previous track %d at order[0]", prev)
		}
		q3.cur = q3.indexOf(q3.order[0])
	}
}
