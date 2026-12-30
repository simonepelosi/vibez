//go:build linux || (darwin && cgo)

package local

import (
	"slices"
	"testing"

	"github.com/simone-vibes/vibez/internal/provider"
)

// checkShuffle turns shuffle on and plays the whole queue. Every track must
// play once, out of queue order, without reordering the queue the TUI indexes.
func checkShuffle(t *testing.T, p *Player, tracks []provider.Track) {
	t.Helper()
	ids := make([]string, len(tracks))
	for i, tr := range tracks {
		ids[i] = tr.ID
	}
	playing := func() string {
		t.Helper()
		s, _ := p.GetState()
		if s.Track == nil {
			t.Fatalf("nothing playing: %q", s.Error)
		}
		if q, i := p.Queue(), p.QueueIndex(); q[i].ID != s.Track.ID {
			t.Fatalf("queue index points at %s while %s plays", q[i].ID, s.Track.ID)
		}
		return s.Track.ID
	}

	p.LoadTracks(tracks)
	_ = p.SetShuffle(true)
	_ = p.SetQueue(ids)
	played := []string{playing()}
	for range len(ids) - 1 {
		_ = p.Next()
		played = append(played, playing())
	}
	if slices.Equal(played, ids) {
		t.Error("shuffle played the queue in order")
	}
	if got := slices.Sorted(slices.Values(played)); !slices.Equal(got, slices.Sorted(slices.Values(ids))) {
		t.Errorf("shuffle played %v, want every track once", played)
	}
	var order []string
	for _, tr := range p.Queue() {
		order = append(order, tr.ID)
	}
	if !slices.Equal(order, ids) {
		t.Errorf("shuffle reordered the queue: %v", order)
	}

	_ = p.Previous()
	if got, want := playing(), played[len(played)-2]; got != want {
		t.Errorf("previous went to %s, want %s", got, want)
	}

	// With repeat off the pass ends, and Play starts another one.
	_ = p.Next()
	_ = p.Next()
	if s, _ := p.GetState(); s.Playing {
		t.Error("still playing after every track had played")
	}
	_ = p.Play()
	if s, _ := p.GetState(); !s.Playing {
		t.Error("play after the end did not start a new pass")
	}
	playing()
}
