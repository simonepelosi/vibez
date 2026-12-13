package tui

import (
	"slices"
	"testing"

	"github.com/simone-vibes/vibez/internal/provider"
)

func TestShuffleFirst(t *testing.T) {
	tracks := []provider.Track{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}
	ids := []string{"a", "b", "c", "d"}

	m := &Model{}
	gotT, gotI := m.shuffleFirst(tracks, ids)
	if !slices.Equal(gotI, ids) || gotT[0].ID != "a" {
		t.Fatalf("shuffle off: got %v, want the original order", gotI)
	}

	m.playerState.ShuffleMode = true
	firsts := map[string]bool{}
	for range 200 {
		gotT, gotI = m.shuffleFirst(tracks, ids)
		if gotT[0].ID != gotI[0] {
			t.Fatalf("tracks and IDs disagree: %q vs %q", gotT[0].ID, gotI[0])
		}
		rest := slices.DeleteFunc(slices.Clone(ids), func(s string) bool { return s == gotI[0] })
		if !slices.Equal(gotI[1:], rest) {
			t.Fatalf("got %v, want %q then the rest in order", gotI, gotI[0])
		}
		firsts[gotI[0]] = true
	}
	if len(firsts) < 2 {
		t.Errorf("200 shuffled starts all opened on %v", firsts)
	}
	if !slices.Equal(ids, []string{"a", "b", "c", "d"}) || tracks[0].ID != "a" {
		t.Errorf("inputs were modified: %v", ids)
	}
}
