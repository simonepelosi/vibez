package tui

import (
	"slices"
	"testing"

	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/tui/views"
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

func fourTracks() ([]provider.Track, []string) {
	return []provider.Track{{ID: "a", Title: "A"}, {ID: "b", Title: "B"}, {ID: "c", Title: "C"}, {ID: "d", Title: "D"}},
		[]string{"a", "b", "c", "d"}
}

func TestUpdate_PlayTracksMsg_FromTopShufflesFirstTrack(t *testing.T) {
	firsts := map[string]bool{}
	for range 100 {
		mp := newMockPlayer()
		m := newModel(mp)
		m.playerState.ShuffleMode = true
		tracks, ids := fourTracks()
		_, cmd := m.Update(views.PlayTracksMsg{IDs: ids, Tracks: tracks, Track: &tracks[0], FromTop: true})
		if cmd == nil {
			t.Fatal("PlayTracksMsg returned no cmd")
		}
		cmd()
		if len(mp.setQueueIDs) != 4 || mp.setQueueIDs[0] != m.queueTracks[0].ID {
			t.Fatalf("SetQueue(%v) does not match the queue view (first %q)", mp.setQueueIDs, m.queueTracks[0].ID)
		}
		if m.playerState.Track == nil || m.playerState.Track.ID != m.queueTracks[0].ID {
			t.Fatalf("now playing %v, want the queue's first track %q", m.playerState.Track, m.queueTracks[0].ID)
		}
		if m.playerState.Track == &m.queueTracks[0] {
			t.Fatal("now-playing track aliases queueTracks[0]; a queue move would change it")
		}
		firsts[mp.setQueueIDs[0]] = true
	}
	if len(firsts) < 2 {
		t.Errorf("100 shuffled starts all opened on %v", firsts)
	}
}

func TestUpdate_PlayTracksMsg_NotFromTopKeepsOrder(t *testing.T) {
	for range 50 {
		mp := newMockPlayer()
		m := newModel(mp)
		m.playerState.ShuffleMode = true
		tracks, ids := fourTracks()
		_, cmd := m.Update(views.PlayTracksMsg{IDs: ids, Tracks: tracks, Track: &tracks[0]})
		cmd()
		if !slices.Equal(mp.setQueueIDs, []string{"a", "b", "c", "d"}) {
			t.Fatalf("a track picked lower in the list was moved: SetQueue(%v)", mp.setQueueIDs)
		}
	}
}

func TestUpdate_FeedTracks_StationKeepsOrder(t *testing.T) {
	for range 50 {
		mp := newMockPlayer()
		m := newModel(mp)
		m.playerState.ShuffleMode = true
		tracks, _ := fourTracks()
		_, cmd := m.Update(feedTracksMsg{
			item:   provider.RecommendationItem{ID: "ra.1", Kind: "station", Title: "S"},
			tracks: tracks,
			play:   true,
		})
		if cmd == nil {
			t.Fatal("feedTracksMsg returned no cmd")
		}
		cmd()
		if !slices.Equal(mp.setQueueIDs, []string{"a", "b", "c", "d"}) {
			t.Fatalf("station tracks were reordered: SetQueue(%v)", mp.setQueueIDs)
		}
	}
}

func TestUpdate_FeedTracks_PlaylistShufflesFirstTrack(t *testing.T) {
	firsts := map[string]bool{}
	for range 100 {
		mp := newMockPlayer()
		m := newModel(mp)
		m.playerState.ShuffleMode = true
		tracks, _ := fourTracks()
		_, cmd := m.Update(feedTracksMsg{
			item:   provider.RecommendationItem{ID: "pl.1", Kind: "playlist", Title: "P"},
			tracks: tracks,
			play:   true,
		})
		cmd()
		firsts[mp.setQueueIDs[0]] = true
	}
	if len(firsts) < 2 {
		t.Errorf("100 shuffled feed starts all opened on %v", firsts)
	}
}
