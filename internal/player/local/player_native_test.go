//go:build (linux || darwin) && cgo

package local

import (
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
)

func TestCloseIsIdempotent(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	// Match a TUI quit followed by the caller's deferred cleanup.
	defer func() { _ = p.Close() }()

	const callers = 8
	start := make(chan struct{})
	results := make(chan error, callers)
	for range callers {
		go func() {
			<-start
			results <- p.Close()
		}()
	}
	close(start)
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for range callers {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-timeout.C:
			t.Fatal("concurrent shutdown did not finish")
		}
	}
	select {
	case <-p.done:
	default:
		t.Fatal("Close did not signal the player workers to stop")
	}
}

// Nothing plays here, so no position update can carry the change instead.
func TestModeChangesAreReported(t *testing.T) {
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	states := p.Subscribe()
	next := func(change string) player.State {
		t.Helper()
		select {
		case s := <-states:
			return s
		case <-time.After(2 * time.Second):
			t.Fatalf("%s sent no state", change)
			return player.State{}
		}
	}
	for _, on := range []bool{true, false} {
		_ = p.SetShuffle(on)
		if s := next("shuffle"); s.ShuffleMode != on {
			t.Errorf("SetShuffle(%v) sent %v", on, s.ShuffleMode)
		}
	}
	for _, mode := range []int{player.RepeatModeAll, player.RepeatModeOne, player.RepeatModeOff} {
		_ = p.SetRepeat(mode)
		if s := next("repeat"); s.RepeatMode != mode {
			t.Errorf("SetRepeat(%d) sent %d", mode, s.RepeatMode)
		}
	}
}
