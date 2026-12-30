package demo

import (
	"testing"
	"time"
)

func TestRun_TicksAndAdvancesTrack(t *testing.T) {
	origInterval := tickInterval
	tickInterval = 5 * time.Millisecond
	t.Cleanup(func() { tickInterval = origInterval })

	p := New()
	t.Cleanup(func() { _ = p.Close() })

	ch := p.Subscribe()

	// Wait for at least one tick to advance Position while playing.
	deadline := time.After(2 * time.Second)
	var firstID string
	for firstID == "" {
		select {
		case st := <-ch:
			if st.Track != nil && st.Position > 0 {
				firstID = st.Track.ID
			}
		case <-deadline:
			t.Fatal("timed out waiting for ticker to advance position")
		}
	}

	st, err := p.GetState()
	if err != nil {
		t.Fatalf("GetState: %v", err)
	}
	if err := p.Seek(st.Track.Duration - time.Second); err != nil {
		t.Fatalf("Seek: %v", err)
	}

	// Next tick reaches Duration and advances to the next track.
	deadline = time.After(2 * time.Second)
	for {
		select {
		case st := <-ch:
			if st.Track != nil && st.Track.ID != firstID && st.Position == 0 {
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for ticker to advance to next track")
		}
	}
}

func TestSyncTrackAfterQueueMutation_NegativeIdxClampsToZero(t *testing.T) {
	p := New()
	t.Cleanup(func() { _ = p.Close() })

	p.mu.Lock()
	p.idx = -1
	p.syncTrackAfterQueueMutation()
	idx := p.idx
	track := p.state.Track
	p.mu.Unlock()

	if idx != 0 {
		t.Fatalf("idx = %d, want 0", idx)
	}
	if track == nil || track.ID != tracks[0].ID {
		t.Fatalf("track = %+v, want %s", track, tracks[0].ID)
	}
}
