package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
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

type playlistMockProvider struct {
	mockProvider
	playlists      []provider.Playlist
	playlistTracks map[string][]provider.Track
	playlistErr    error
}

func (m *playlistMockProvider) GetLibraryPlaylists(_ context.Context) ([]provider.Playlist, error) {
	return m.playlists, nil
}

func (m *playlistMockProvider) GetPlaylistTracks(_ context.Context, id string) ([]provider.Track, error) {
	if m.playlistErr != nil {
		return nil, m.playlistErr
	}
	return m.playlistTracks[id], nil
}

// drainModelCmd executes cmd (expanding batches) and feeds resulting non-tick
// messages back into m up to maxDepth rounds so library async loads complete.
func drainModelCmd(m *Model, cmd tea.Cmd, maxDepth int) {
	if cmd == nil || maxDepth <= 0 {
		return
	}
	queue := []tea.Cmd{cmd}
	for depth := 0; depth < maxDepth && len(queue) > 0; depth++ {
		var next []tea.Cmd
		for _, c := range queue {
			if c == nil {
				continue
			}
			msg := c()
			if msg == nil {
				continue
			}
			switch v := msg.(type) {
			case tea.BatchMsg:
				next = append(next, v...)
				continue
			case spinner.TickMsg:
				continue
			}
			_, follow := m.Update(msg)
			if follow != nil {
				next = append(next, follow)
			}
		}
		queue = next
	}
}

func openLibraryPlaylistsModel(prov provider.Provider, mp *mockPlayer) *Model {
	m := New(testCfg(), prov, mp, Options{})
	m.introStep = introDone
	m.width = 100
	m.height = 30
	m.library.SetSize(96, 20)
	// Open Library panel via 'l'.
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	drainModelCmd(m, cmd, 2)
	// Move down 3 times to "Playlists" and press Enter.
	for range 3 {
		_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drainModelCmd(m, cmd, 3)
	return m
}

func TestLibrary_ShuffleOn_EnterFirstTrackPlaysFirstTrack(t *testing.T) {
	tracks, _ := fourTracks()
	prov := &playlistMockProvider{
		playlists:      []provider.Playlist{{ID: "p.fav", Name: "Favourite Songs", TrackCount: len(tracks)}},
		playlistTracks: map[string][]provider.Track{"p.fav": tracks},
	}

	// Regression test for #318: selecting Track 1 inside a playlist with
	// shuffle enabled must start playback on Track 1, not a random song.
	for range 100 {
		mp := newMockPlayer()
		m := openLibraryPlaylistsModel(prov, mp)
		m.playerState.ShuffleMode = true

		// Open "Favourite Songs" track list.
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainModelCmd(m, cmd, 3)

		// Select Track 1 with Enter.
		_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainModelCmd(m, cmd, 4)

		if !slices.Equal(mp.setQueueIDs, []string{"a", "b", "c", "d"}) {
			t.Fatalf("SetQueue(%v), want track 1 first [a b c d]", mp.setQueueIDs)
		}
		if m.playerState.Track == nil || m.playerState.Track.ID != "a" {
			t.Fatalf("now playing = %v, want track a", m.playerState.Track)
		}
	}
}

func TestLibrary_ShuffleOn_PlayCollectionKeyShufflesFirstTrack(t *testing.T) {
	tracks, _ := fourTracks()
	prov := &playlistMockProvider{
		playlists:      []provider.Playlist{{ID: "p.fav", Name: "Favourite Songs", TrackCount: len(tracks)}},
		playlistTracks: map[string][]provider.Track{"p.fav": tracks},
	}

	t.Run("from playlist list", func(t *testing.T) {
		firsts := map[string]bool{}
		for range 100 {
			mp := newMockPlayer()
			m := openLibraryPlaylistsModel(prov, mp)
			m.playerState.ShuffleMode = true

			// Press P directly on the playlist to play the whole collection.
			_, cmd := m.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
			drainModelCmd(m, cmd, 5)

			if len(mp.setQueueIDs) != 4 {
				t.Fatalf("SetQueue len = %d, want 4 (%v)", len(mp.setQueueIDs), mp.setQueueIDs)
			}
			if m.playerState.Track == nil || m.playerState.Track.ID != mp.setQueueIDs[0] {
				t.Fatalf("now playing = %v, want queue head %q", m.playerState.Track, mp.setQueueIDs[0])
			}
			firsts[mp.setQueueIDs[0]] = true
		}
		if len(firsts) < 2 {
			t.Errorf("100 shuffled collection starts from playlist list all opened on %v", firsts)
		}
	})

	t.Run("from track pane", func(t *testing.T) {
		firsts := map[string]bool{}
		for range 100 {
			mp := newMockPlayer()
			m := openLibraryPlaylistsModel(prov, mp)
			m.playerState.ShuffleMode = true

			// Open playlist track list and move cursor off track 1.
			_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			drainModelCmd(m, cmd, 3)
			_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})

			// Press P to play the whole playlist (with random first track under shuffle).
			_, cmd = m.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
			drainModelCmd(m, cmd, 4)

			if len(mp.setQueueIDs) != 4 {
				t.Fatalf("SetQueue len = %d, want 4 (%v)", len(mp.setQueueIDs), mp.setQueueIDs)
			}
			if m.playerState.Track == nil || m.playerState.Track.ID != mp.setQueueIDs[0] {
				t.Fatalf("now playing = %v, want queue head %q", m.playerState.Track, mp.setQueueIDs[0])
			}
			firsts[mp.setQueueIDs[0]] = true
		}
		if len(firsts) < 2 {
			t.Errorf("100 shuffled collection starts from track pane all opened on %v", firsts)
		}
	})
}

func TestLibrary_PlayPlaylistKey_ErrorSurfacesStatusMessage(t *testing.T) {
	prov := &playlistMockProvider{
		playlists:   []provider.Playlist{{ID: "p.fav", Name: "Favourite Songs"}},
		playlistErr: errors.New("upstream 503"),
	}
	mp := newMockPlayer()
	m := openLibraryPlaylistsModel(prov, mp)

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
	drainModelCmd(m, cmd, 4)

	if !strings.Contains(m.errMsg, "upstream 503") {
		t.Fatalf("errMsg = %q, want error containing upstream 503", m.errMsg)
	}
	if len(mp.setQueueIDs) != 0 {
		t.Fatalf("SetQueue called on error: %v", mp.setQueueIDs)
	}
}

func TestLibrary_EnterNonFirstTrack_ShuffleQueuesWholePlaylist(t *testing.T) {
	tracks, _ := fourTracks()
	prov := &playlistMockProvider{
		playlists:      []provider.Playlist{{ID: "p.fav", Name: "Favourite Songs", TrackCount: len(tracks)}},
		playlistTracks: map[string][]provider.Track{"p.fav": tracks},
	}

	t.Run("shuffle on keeps earlier tracks behind selection", func(t *testing.T) {
		mp := newMockPlayer()
		m := openLibraryPlaylistsModel(prov, mp)
		m.playerState.ShuffleMode = true

		// Open playlist and move to Track 3 ("c").
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainModelCmd(m, cmd, 3)
		for range 2 {
			_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		}

		_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainModelCmd(m, cmd, 4)

		if !slices.Equal(mp.setQueueIDs, []string{"c", "a", "b", "d"}) {
			t.Fatalf("SetQueue(%v), want [c a b d]", mp.setQueueIDs)
		}
		if m.playerState.Track == nil || m.playerState.Track.ID != "c" {
			t.Fatalf("now playing = %v, want track c", m.playerState.Track)
		}
		if m.playerState.Track == &m.queueTracks[0] {
			t.Fatal("now-playing track aliases queueTracks[0]")
		}
	})

	t.Run("shuffle off plays sequentially from selection", func(t *testing.T) {
		mp := newMockPlayer()
		m := openLibraryPlaylistsModel(prov, mp)
		m.playerState.ShuffleMode = false

		// Open playlist and move to Track 3 ("c").
		_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainModelCmd(m, cmd, 3)
		for range 2 {
			_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		}

		_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		drainModelCmd(m, cmd, 4)

		if !slices.Equal(mp.setQueueIDs, []string{"c", "d"}) {
			t.Fatalf("SetQueue(%v), want [c d]", mp.setQueueIDs)
		}
		if m.playerState.Track == nil || m.playerState.Track.ID != "c" {
			t.Fatalf("now playing = %v, want track c", m.playerState.Track)
		}
	})
}

func TestLibrary_StatusBarHidesPlayAllOnTopLevelSections(t *testing.T) {
	tracks, _ := fourTracks()
	prov := &playlistMockProvider{
		playlists:      []provider.Playlist{{ID: "p.fav", Name: "Favourite Songs", TrackCount: len(tracks)}},
		playlistTracks: map[string][]provider.Track{"p.fav": tracks},
	}
	m := New(testCfg(), prov, newMockPlayer(), Options{})
	m.introStep = introDone
	m.width = 120
	m.height = 30
	m.library.SetSize(116, 20)

	// Open Library top-level section list: P does nothing here, so hide "play all".
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	drainModelCmd(m, cmd, 2)
	if joined := strings.Join(m.statusLines(120), "\n"); strings.Contains(joined, "play all") {
		t.Fatalf("top-level Library status bar should not show 'play all': %q", joined)
	}

	// Open Playlists (paneItems): "play all" should appear.
	for range 3 {
		_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drainModelCmd(m, cmd, 3)
	if joined := strings.Join(m.statusLines(120), "\n"); !strings.Contains(joined, "play all") {
		t.Fatalf("Playlists status bar missing 'play all': %q", joined)
	}

	// Open Favourite Songs (paneTracks): "play all" should remain visible.
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	drainModelCmd(m, cmd, 3)
	if joined := strings.Join(m.statusLines(120), "\n"); !strings.Contains(joined, "play all") {
		t.Fatalf("Track pane status bar missing 'play all': %q", joined)
	}

	// Back twice to top-level sections: cache must update and hide "play all".
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if joined := strings.Join(m.statusLines(120), "\n"); strings.Contains(joined, "play all") {
		t.Fatalf("top-level Library status bar after Back still shows 'play all': %q", joined)
	}
}
