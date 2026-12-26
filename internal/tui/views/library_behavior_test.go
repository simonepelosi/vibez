package views

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/provider"
)

func TestLibrary_InitialViewShowsLibrarySections(t *testing.T) {
	lib := NewLibrary(&mockProvider{})
	lib.SetSize(80, 24)
	view := lib.View()
	for _, want := range []string{"Songs", "Albums", "Artists", "Playlists"} {
		if !strings.Contains(view, want) {
			t.Fatalf("View() missing %q: %q", want, view)
		}
	}
}

func TestLibrary_SongsSectionLoadsAndPlaysSongs(t *testing.T) {
	tracks := []provider.Track{{ID: "i.1", Title: "One", Artist: "A", Album: "X"}, {ID: "i.2", Title: "Two", Artist: "B", Album: "Y"}}
	lib := NewLibrary(&mockProvider{libraryTracks: tracks})
	lib.SetSize(80, 24)
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(lib.View(), "Loading songs") {
		t.Fatalf("loading view missing songs copy: %q", lib.View())
	}
	lib, _ = lib.Update(libraryTracksLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, tracks: tracks})
	view := lib.View()
	if !strings.Contains(view, "One") || !strings.Contains(view, "Two") {
		t.Fatalf("songs not rendered: %q", view)
	}
	_, cmd := lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	assertPlayTracksMsg(t, cmd, []string{"i.1", "i.2"}, tracks)
}

func TestLibrary_AlbumsSectionGroupsSongsAndPlaysAlbumTracks(t *testing.T) {
	tracks := []provider.Track{{ID: "i.1", Title: "One", Artist: "A", Album: "Alpha"}, {ID: "i.2", Title: "Two", Artist: "A", Album: "Alpha"}, {ID: "i.3", Title: "Three", Artist: "B", Album: "Beta"}}
	lib := NewLibrary(&mockProvider{libraryTracks: tracks})
	lib.SetSize(80, 24)
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	lib, _ = lib.Update(libraryTracksLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, tracks: tracks})
	if view := lib.View(); !strings.Contains(view, "Alpha") || !strings.Contains(view, "Beta") {
		t.Fatalf("albums not rendered: %q", view)
	}
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := lib.View(); !strings.Contains(view, "One") || !strings.Contains(view, "Two") || strings.Contains(view, "Three") {
		t.Fatalf("album tracks wrong: %q", view)
	}
	_, cmd := lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	assertPlayTracksMsg(t, cmd, []string{"i.1", "i.2"}, tracks[:2])
}

func TestLibrary_ArtistsSectionGroupsSongsAndPlaysArtistTracks(t *testing.T) {
	tracks := []provider.Track{{ID: "i.1", Title: "One", Artist: "A", Album: "Alpha"}, {ID: "i.2", Title: "Two", Artist: "A", Album: "Beta"}, {ID: "i.3", Title: "Three", Artist: "B", Album: "Beta"}}
	lib := NewLibrary(&mockProvider{libraryTracks: tracks})
	lib.SetSize(80, 24)
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	lib, _ = lib.Update(libraryTracksLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, tracks: tracks})
	if view := lib.View(); !strings.Contains(view, "A") || !strings.Contains(view, "B") {
		t.Fatalf("artists not rendered: %q", view)
	}
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := lib.View(); !strings.Contains(view, "One") || !strings.Contains(view, "Two") || strings.Contains(view, "Three") {
		t.Fatalf("artist tracks wrong: %q", view)
	}
	_, cmd := lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	assertPlayTracksMsg(t, cmd, []string{"i.1", "i.2"}, tracks[:2])
}

func TestLibrary_AlbumsSectionTabQueuesAlbumTracksWithoutLeavingMenu(t *testing.T) {
	tracks := []provider.Track{{ID: "i.1", Title: "One", Artist: "A", Album: "Alpha"}, {ID: "i.2", Title: "Two", Artist: "A", Album: "Alpha"}}
	lib := NewLibrary(&mockProvider{libraryTracks: tracks})
	lib.SetSize(80, 24)
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	lib, _ = lib.Update(libraryTracksLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, tracks: tracks})

	updated, cmd := lib.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if updated.pane != paneItems {
		t.Fatalf("pane = %v, want paneItems", updated.pane)
	}
	assertQueueTracksMsg(t, cmd, []string{"i.1", "i.2"}, tracks)
}

func TestLibrary_SongsSectionTabQueuesSelectedSongWithoutLeavingMenu(t *testing.T) {
	tracks := []provider.Track{{ID: "i.1", Title: "One", Artist: "A"}, {ID: "i.2", Title: "Two", Artist: "B"}}
	lib := NewLibrary(&mockProvider{libraryTracks: tracks})
	lib.SetSize(80, 24)
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	lib, _ = lib.Update(libraryTracksLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, tracks: tracks})

	updated, cmd := lib.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if updated.pane != paneTracks {
		t.Fatalf("pane = %v, want paneTracks", updated.pane)
	}
	assertQueueTracksMsg(t, cmd, []string{"i.1"}, tracks[:1])
}

func TestLibrary_ResetTopLevelShowsSections(t *testing.T) {
	lib := NewLibrary(&mockProvider{})
	lib.showGroups([]trackGroup{{title: "Artist", desc: "1 track"}})
	lib.ResetTopLevel()
	if lib.pane != paneSections {
		t.Fatalf("pane = %v, want paneSections", lib.pane)
	}
	if len(lib.list.Items()) != 4 {
		t.Fatalf("section item count = %d, want 4", len(lib.list.Items()))
	}
	for i, want := range []string{"Songs", "Albums", "Artists", "Playlists"} {
		item, ok := lib.list.Items()[i].(sectionItem)
		if !ok {
			t.Fatalf("item %d = %T, want sectionItem", i, lib.list.Items()[i])
		}
		if item.Title() != want {
			t.Fatalf("item %d title = %q, want %q", i, item.Title(), want)
		}
	}
}

func TestLibrary_PlaylistsSectionLoadsPlaylistThenPlaysTracks(t *testing.T) {
	playlists := []provider.Playlist{{ID: "p.1", Name: "Mix", TrackCount: 2}}
	tracks := []provider.Track{{ID: "i.1", Title: "One", Artist: "A"}, {ID: "i.2", Title: "Two", Artist: "B"}}
	lib := NewLibrary(&mockProvider{playlists: playlists, playlistTracks: map[string][]provider.Track{"p.1": tracks}})
	lib.SetSize(80, 24)
	for range 3 {
		lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	lib, _ = lib.Update(libraryLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, playlists: playlists})
	if view := lib.View(); !strings.Contains(view, "Mix") {
		t.Fatalf("playlists not rendered: %q", view)
	}
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	lib, _ = lib.Update(playlistTracksMsg{playlist: playlists[0], generation: lib.drillRequestGeneration, kind: lib.drillRequestKind, tracks: tracks})
	if view := lib.View(); !strings.Contains(view, "One") || !strings.Contains(view, "Two") {
		t.Fatalf("playlist tracks not rendered: %q", view)
	}
	_, cmd := lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	assertPlayTracksMsg(t, cmd, []string{"i.1", "i.2"}, tracks)
}

func TestLibrary_PlaylistsSection_PlayCollectionKey(t *testing.T) {
	playlists := []provider.Playlist{{ID: "p.1", Name: "Favourite Songs", TrackCount: 2}}
	tracks := []provider.Track{{ID: "i.1", Title: "One", Artist: "A"}, {ID: "i.2", Title: "Two", Artist: "B"}}
	lib := NewLibrary(&mockProvider{playlists: playlists, playlistTracks: map[string][]provider.Track{"p.1": tracks}})
	lib.SetSize(80, 24)
	for range 3 {
		lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	lib, _ = lib.Update(libraryLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, playlists: playlists})

	lib, cmd := lib.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
	if lib.pane != paneItems {
		t.Fatalf("pane = %v, want paneItems", lib.pane)
	}
	if !lib.drillLoading || lib.drillRequestKind != playlistRequestPlay {
		t.Fatalf("drillLoading=%v kind=%v, want loading playlistRequestPlay", lib.drillLoading, lib.drillRequestKind)
	}
	if view := lib.View(); !strings.Contains(view, "Loading Favourite Songs") {
		t.Fatalf("View() missing loading feedback: %q", view)
	}

	var playCmd tea.Cmd
	for _, msg := range execCmdMessages(cmd) {
		if ptm, ok := msg.(playlistTracksMsg); ok {
			lib, playCmd = lib.Update(ptm)
		}
	}
	assertPlayTracksMsgFromTop(t, playCmd, []string{"i.1", "i.2"}, tracks, provider.Container{Kind: "playlist", ID: "p.1"})
	if lib.drillLoading {
		t.Error("drillLoading should be false after playlist tracks arrive")
	}
}

func TestLibrary_PlaylistsSection_PlayCollectionBackInvalidatesStaleLoad(t *testing.T) {
	playlists := []provider.Playlist{{ID: "p.1", Name: "Mix", TrackCount: 2}}
	tracks := []provider.Track{{ID: "i.1", Title: "One", Artist: "A"}, {ID: "i.2", Title: "Two", Artist: "B"}}
	lib := NewLibrary(&mockProvider{playlists: playlists, playlistTracks: map[string][]provider.Track{"p.1": tracks}})
	lib.SetSize(80, 24)
	for range 3 {
		lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	lib, _ = lib.Update(libraryLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, playlists: playlists})

	lib, cmd := lib.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
	if !lib.Back() {
		t.Fatal("Back() = false, want true")
	}
	for _, msg := range execCmdMessages(cmd) {
		if ptm, ok := msg.(playlistTracksMsg); ok {
			_, playCmd := lib.Update(ptm)
			if playCmd != nil {
				t.Fatalf("stale playlistRequestPlay returned cmd %v, want nil", playCmd)
			}
		}
	}
}

func TestLibrary_PlaylistsSection_PlayCollectionErrorAndEmpty(t *testing.T) {
	playlists := []provider.Playlist{{ID: "p.1", Name: "Mix"}}
	cases := []struct {
		name string
		prov *mockProvider
	}{
		{
			name: "provider error",
			prov: &mockProvider{playlists: playlists, playlistTrackErr: errors.New("apple 500")},
		},
		{
			name: "empty playlist",
			prov: &mockProvider{playlists: playlists, playlistTracks: map[string][]provider.Track{"p.1": nil}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lib := NewLibrary(tc.prov)
			lib.SetSize(80, 24)
			for range 3 {
				lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
			}
			lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			lib, _ = lib.Update(libraryLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, playlists: playlists})

			lib, cmd := lib.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
			for _, msg := range execCmdMessages(cmd) {
				if ptm, ok := msg.(playlistTracksMsg); ok {
					var playCmd tea.Cmd
					lib, playCmd = lib.Update(ptm)
					if playCmd != nil {
						t.Fatal("expected nil cmd on failed/empty playlist play")
					}
				}
			}
			if lib.DrillErr() == nil {
				t.Fatal("DrillErr() = nil, want non-nil error")
			}
			if lib.pane != paneItems {
				t.Fatalf("pane = %v, want paneItems", lib.pane)
			}
		})
	}
}

func TestLibrary_AlbumsAndArtists_PlayCollectionKey(t *testing.T) {
	tracks := []provider.Track{
		{ID: "i.1", Title: "One", Artist: "A", Album: "Alpha"},
		{ID: "i.2", Title: "Two", Artist: "A", Album: "Alpha"},
		{ID: "i.3", Title: "Three", Artist: "B", Album: "Beta"},
	}

	t.Run("album", func(t *testing.T) {
		lib := NewLibrary(&mockProvider{libraryTracks: tracks})
		lib.SetSize(80, 24)
		lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		lib, _ = lib.Update(libraryTracksLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, tracks: tracks})

		updated, cmd := lib.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
		if updated.pane != paneItems {
			t.Fatalf("pane = %v, want paneItems", updated.pane)
		}
		assertPlayTracksMsgFromTop(t, cmd, []string{"i.1", "i.2"}, tracks[:2], provider.Container{})
	})

	t.Run("artist", func(t *testing.T) {
		lib := NewLibrary(&mockProvider{libraryTracks: tracks})
		lib.SetSize(80, 24)
		lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		lib, _ = lib.Update(libraryTracksLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, tracks: tracks})

		updated, cmd := lib.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
		if updated.pane != paneItems {
			t.Fatalf("pane = %v, want paneItems", updated.pane)
		}
		assertPlayTracksMsgFromTop(t, cmd, []string{"i.1", "i.2"}, tracks[:2], provider.Container{})
	})
}

func TestLibrary_TrackPane_PlayAllAndSelectTrack(t *testing.T) {
	playlists := []provider.Playlist{{ID: "p.1", Name: "Mix", TrackCount: 3}}
	tracks := []provider.Track{
		{ID: "i.1", Title: "One", Artist: "A"},
		{ID: "i.2", Title: "Two", Artist: "B"},
		{ID: "i.3", Title: "Three", Artist: "C"},
	}
	lib := NewLibrary(&mockProvider{playlists: playlists, playlistTracks: map[string][]provider.Track{"p.1": tracks}})
	lib.SetSize(80, 24)
	for range 3 {
		lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	lib, _ = lib.Update(libraryLoadedMsg{generation: lib.libraryRequestGeneration, section: lib.libraryRequestSection, kind: lib.libraryRequestKind, playlists: playlists})
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	lib, _ = lib.Update(playlistTracksMsg{playlist: playlists[0], generation: lib.drillRequestGeneration, kind: lib.drillRequestKind, tracks: tracks})

	// Move cursor to track 2.
	lib, _ = lib.Update(tea.KeyPressMsg{Code: tea.KeyDown})

	// Enter carries all tracks with StartIdx=1 and FromTop=false so the model
	// can shuffle earlier tracks behind track 2 when shuffle is on, or play
	// from track 2 onwards when shuffle is off.
	_, enterCmd := lib.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if enterCmd == nil {
		t.Fatal("expected play command")
	}
	enterMsg, ok := enterCmd().(PlayTracksMsg)
	if !ok {
		t.Fatalf("enterCmd returned %T, want PlayTracksMsg", enterCmd())
	}
	if enterMsg.FromTop {
		t.Fatal("FromTop = true, want false for explicit track selection")
	}
	if enterMsg.StartIdx != 1 {
		t.Fatalf("StartIdx = %d, want 1", enterMsg.StartIdx)
	}
	if strings.Join(enterMsg.IDs, ",") != "i.1,i.2,i.3" {
		t.Fatalf("IDs = %#v, want all tracks [i.1 i.2 i.3]", enterMsg.IDs)
	}
	if enterMsg.Track == nil || enterMsg.Track.ID != "i.2" {
		t.Fatalf("Track = %#v, want i.2", enterMsg.Track)
	}

	// P plays the entire playlist with FromTop=true regardless of cursor position.
	_, playAllCmd := lib.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
	assertPlayTracksMsgFromTop(t, playAllCmd, []string{"i.1", "i.2", "i.3"}, tracks, provider.Container{Kind: "playlist", ID: "p.1"})
}

func execCmdMessages(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, execCmdMessages(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func assertQueueTracksMsg(t *testing.T, cmd tea.Cmd, ids []string, tracks []provider.Track) {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected queue command")
	}
	msg, ok := cmd().(QueueTracksMsg)
	if !ok {
		t.Fatalf("cmd returned %T, want QueueTracksMsg", cmd())
	}
	if strings.Join(msg.IDs, ",") != strings.Join(ids, ",") {
		t.Fatalf("IDs = %#v, want %#v", msg.IDs, ids)
	}
	if len(msg.Tracks) != len(tracks) {
		t.Fatalf("Tracks len = %d, want %d", len(msg.Tracks), len(tracks))
	}
}

func assertPlayTracksMsg(t *testing.T, cmd tea.Cmd, ids []string, tracks []provider.Track) {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected play command")
	}
	msg, ok := cmd().(PlayTracksMsg)
	if !ok {
		t.Fatalf("cmd returned %T, want PlayTracksMsg", cmd())
	}
	if msg.FromTop {
		t.Fatal("FromTop = true, want false for explicit track selection")
	}
	if msg.StartIdx != 0 {
		t.Fatalf("StartIdx = %d, want 0", msg.StartIdx)
	}
	if strings.Join(msg.IDs, ",") != strings.Join(ids, ",") {
		t.Fatalf("IDs = %#v, want %#v", msg.IDs, ids)
	}
	if len(msg.Tracks) != len(tracks) {
		t.Fatalf("Tracks len = %d, want %d", len(msg.Tracks), len(tracks))
	}
	if msg.Track == nil || msg.Track.ID != tracks[0].ID {
		t.Fatalf("Track = %#v, want first %#v", msg.Track, tracks[0])
	}
}

func assertPlayTracksMsgFromTop(t *testing.T, cmd tea.Cmd, ids []string, tracks []provider.Track, wantContainer provider.Container) {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected play command")
	}
	msg, ok := cmd().(PlayTracksMsg)
	if !ok {
		t.Fatalf("cmd returned %T, want PlayTracksMsg", cmd())
	}
	if !msg.FromTop {
		t.Fatal("FromTop = false, want true for collection play")
	}
	if msg.Container != wantContainer {
		t.Fatalf("Container = %#v, want %#v", msg.Container, wantContainer)
	}
	if strings.Join(msg.IDs, ",") != strings.Join(ids, ",") {
		t.Fatalf("IDs = %#v, want %#v", msg.IDs, ids)
	}
	if len(msg.Tracks) != len(tracks) {
		t.Fatalf("Tracks len = %d, want %d", len(msg.Tracks), len(tracks))
	}
	if msg.Track == nil || msg.Track.ID != tracks[0].ID {
		t.Fatalf("Track = %#v, want first %#v", msg.Track, tracks[0])
	}
}
