package views

import (
	"errors"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/list"
	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/provider"
)

func TestLibrary_AccessorsResetCacheAndBackEdgeCases(t *testing.T) {
	m := NewLibrary(&mockProvider{})
	m.SetSize(90, 25)
	m.SetSize(90, 25) // idempotent early return

	if m.Width() != 90 || m.Height() != 25 {
		t.Fatalf("Width/Height = (%d,%d), want (90,25)", m.Width(), m.Height())
	}
	if m.InTracksPane() || m.CanPlayAll() {
		t.Fatal("initial paneSections should have InTracksPane=false and CanPlayAll=false")
	}

	// libraryTracksExpired branches
	if !m.libraryTracksExpired(time.Now()) {
		t.Fatal("unloaded tracks must be expired")
	}
	m.tracksLoaded = true
	m.libraryTracksTime = time.Time{}
	if !m.libraryTracksExpired(time.Now()) {
		t.Fatal("zero libraryTracksTime must be expired")
	}
	m.libraryTracksTime = time.Now()
	if m.libraryTracksExpired(time.Now()) {
		t.Fatal("fresh tracks must not be expired")
	}
	m.InvalidateTracksCache()
	if m.tracksLoaded || !m.libraryTracksTime.IsZero() {
		t.Fatal("InvalidateTracksCache did not clear cache")
	}

	// Back() special cases: empty drillTitle from paneSections falls back to paneItems; invalid pane returns false.
	m.pane = paneTracks
	m.tracksBackPane = paneSections
	m.drillTitle = ""
	if !m.InTracksPane() || !m.CanPlayAll() {
		t.Fatal("paneTracks should have InTracksPane=true and CanPlayAll=true")
	}
	if !m.Back() || m.pane != paneItems {
		t.Fatalf("Back() with empty drillTitle: pane=%v, want paneItems", m.pane)
	}
	m.pane = libraryPane(99)
	if m.Back() {
		t.Fatal("Back() on invalid pane must return false")
	}

	// Reset clears cached state and restores paneSections.
	m.loading = true
	m.loadErr = errors.New("err")
	m.drillErr = errors.New("derr")
	m.playlistsLoaded = true
	m.Reset()
	if m.loading || m.loadErr != nil || m.drillErr != nil || m.playlistsLoaded || m.pane != paneSections {
		t.Fatal("Reset did not clear library state")
	}
}

func TestLibrary_StaleMessagesNilProviderAndUnhandledMsg(t *testing.T) {
	// Nil provider in loadPlaylistTracksFor
	nilLib := NewLibrary(nil)
	pl := provider.Playlist{ID: "pl1", Name: "Mix"}
	cmd := nilLib.loadPlaylistTracksFor(pl, playlistRequestTracks)
	msg, ok := cmd().(playlistTracksMsg)
	if !ok || !errors.Is(msg.err, errLibraryUnavailable) {
		t.Fatalf("nil provider loadPlaylistTracksFor = %+v, want errLibraryUnavailable", msg)
	}

	m := NewLibrary(&mockProvider{})
	m.SetSize(80, 20)

	// Stale libraryTracksLoadedMsg and libraryLoadedMsg are ignored.
	m.Update(libraryTracksLoadedMsg{generation: 999, section: sectionSongs, kind: libraryRequestTracks})
	m.Update(libraryLoadedMsg{generation: 999, section: sectionPlaylists, kind: libraryRequestPlaylists})

	// playlistTracksMsg with playlistRequestTracks when not in paneTracks -> ignored.
	m.drillPlaylist = pl
	m.drillRequestGeneration = 5
	m.drillRequestKind = playlistRequestTracks
	m.pane = paneItems
	m.Update(playlistTracksMsg{playlist: pl, generation: 5, kind: playlistRequestTracks})

	// playlistTracksMsg with playlistRequestPlay when not in paneItems -> ignored.
	m.drillRequestKind = playlistRequestPlay
	m.pane = paneSections
	m.Update(playlistTracksMsg{playlist: pl, generation: 5, kind: playlistRequestPlay})

	// playlistTracksMsg with default (playlistRequestNone) kind -> ignored.
	m.drillRequestKind = playlistRequestNone
	m.Update(playlistTracksMsg{playlist: pl, generation: 5, kind: playlistRequestNone})

	// Non-loading spinner tick and unknown message fall through to updateActiveList.
	m.loading = false
	m.drillLoading = false
	m.Update(spinner.TickMsg{})
	m.Update(struct{}{})
}

func TestLibrary_KeyHandlersCachedSectionsAndQueuePlayEdgeCases(t *testing.T) {
	tracks := []provider.Track{
		{ID: "t1", Title: "Song 1", Artist: "Artist 1", Album: "Album 1"},
		{ID: "t2", Title: "Song 2", Artist: "", Album: ""}, // triggers Unknown Artist / Unknown Album
	}
	pl := provider.Playlist{ID: "pl1", Name: "My Playlist"}
	prov := &mockProvider{
		libraryTracks:  tracks,
		playlists:      []provider.Playlist{pl},
		playlistTracks: map[string][]provider.Track{"pl1": tracks},
	}
	m := NewLibrary(prov)
	m.SetSize(80, 20)

	// Enter in paneSections when list has no sectionItem -> no-op.
	m.list.SetItems(nil)
	if _, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		t.Fatal("enter on empty sections list must return nil")
	}
	m.showSections()

	// Cached tracks branch in openSelectedSection.
	m.libraryTracks = tracks
	m.tracksLoaded = true
	m.libraryTracksTime = time.Now()
	m.selectedSection = sectionSongs
	if _, cmd := m.openSelectedSection(); cmd != nil || m.pane != paneTracks {
		t.Fatalf("cached sectionSongs open: cmd=%v pane=%v", cmd, m.pane)
	}

	// Cached playlists branch in openSelectedSection.
	m.playlists = []provider.Playlist{pl}
	m.playlistsLoaded = true
	m.selectedSection = sectionPlaylists
	if _, cmd := m.openSelectedSection(); cmd != nil || m.pane != paneItems {
		t.Fatalf("cached sectionPlaylists open: cmd=%v pane=%v", cmd, m.pane)
	}

	// routeLoadedLibraryTracks for sectionPlaylists and invalid section.
	m.selectedSection = sectionPlaylists
	m.routeLoadedLibraryTracks()
	if m.pane != paneItems {
		t.Fatal("routeLoadedLibraryTracks(sectionPlaylists) should show paneItems")
	}
	m.selectedSection = librarySection(99)
	m.routeLoadedLibraryTracks()
	if m.loadErr == nil || m.pane != paneSections {
		t.Fatal("routeLoadedLibraryTracks(invalid) should set loadErr and return to paneSections")
	}

	// paneItems esc key returns to paneSections.
	m.selectedSection = sectionArtists
	m.artists = buildLibraryArtists(tracks)
	m.showGroups(m.artists)
	// queueSelectedItem with artistItem via shift+tab (playNext=true)
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if cmd == nil {
		t.Fatal("shift+tab on artistItem returned nil cmd")
	}
	if qmsg, ok := cmd().(QueueTracksMsg); !ok || !qmsg.PlayNext {
		t.Fatalf("artist shift+tab msg = %+v, want PlayNext QueueTracksMsg", qmsg)
	}

	// paneItems esc -> back to paneSections.
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.pane != paneSections {
		t.Fatalf("esc in paneItems: pane=%v, want paneSections", m.pane)
	}

	// queueSelectedItem with playlistItem opens playlist drill loading.
	m.selectedSection = sectionPlaylists
	m.showPlaylists()
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if cmd == nil || m.pane != paneTracks || !m.drillLoading {
		t.Fatalf("tab on playlistItem: cmd=%v pane=%v drillLoading=%v", cmd, m.pane, m.drillLoading)
	}

	// queueSelectedItem / playSelectedItem default branch on empty paneItems list.
	m.pane = paneItems
	m.list.SetItems(nil)
	if _, cmd := m.queueSelectedItem(false); cmd != nil {
		t.Fatal("queueSelectedItem on empty list must return nil")
	}
	if _, cmd := m.playSelectedItem(); cmd != nil {
		t.Fatal("playSelectedItem on empty list must return nil")
	}

	// paneTracks shift+tab from non-Songs drill pane (album/playlist) queues from selection.
	m.showPlaylistTrackPane("Album 1", tracks, paneItems)
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if cmd == nil {
		t.Fatal("shift+tab in album drill pane returned nil cmd")
	}
	if qmsg, ok := cmd().(QueueTracksMsg); !ok || !qmsg.PlayNext || len(qmsg.Tracks) != 2 {
		t.Fatalf("album drill shift+tab = %+v, want 2 PlayNext tracks", qmsg)
	}

	// Edge guards in playTracksFromSelection, queueTracksFromSelection, playAllDrillTracks,
	// playTracksCmd, queueTracksCmd.
	m.drillList.SetItems(nil)
	if cmd := m.queueTracksFromSelection(false); cmd != nil {
		t.Fatal("queueTracksFromSelection on empty drillList must be nil")
	}
	m.drillList.SetItems([]list.Item{trackListItem{tracks[0]}})
	m.drillTracks = nil
	if cmd := m.playTracksFromSelection(); cmd != nil {
		t.Fatal("playTracksFromSelection with out-of-range drillTracks must be nil")
	}
	if cmd := m.queueTracksFromSelection(false); cmd != nil {
		t.Fatal("queueTracksFromSelection with out-of-range drillTracks must be nil")
	}
	if cmd := m.playAllDrillTracks(); cmd != nil {
		t.Fatal("playAllDrillTracks with empty drillTracks must be nil")
	}
	if cmd := playTracksCmd(nil, 0, false, provider.Container{}); cmd != nil {
		t.Fatal("playTracksCmd(nil) must return nil")
	}
	if cmd := playTracksCmd(tracks, -5, false, provider.Container{}); cmd == nil {
		t.Fatal("playTracksCmd with negative startIdx should clamp to 0")
	} else if pm, ok := cmd().(PlayTracksMsg); !ok || pm.StartIdx != 0 {
		t.Fatalf("clamped PlayTracksMsg = %+v, want StartIdx=0", pm)
	}
	if cmd := queueTracksCmd("x", nil, false, provider.Container{}); cmd != nil {
		t.Fatal("queueTracksCmd(nil) must return nil")
	}
}

func TestLibrary_ViewStatesTextsGroupingAndFilterValues(t *testing.T) {
	m := NewLibrary(&mockProvider{})
	m.SetSize(80, 20)

	// Theme signature refresh in View().
	m.themeSig = listThemeSig{}
	_ = m.View()
	if m.themeSig != currentListThemeSig() {
		t.Fatal("View() should refresh themeSig")
	}

	// Loading with header (paneItems) and empty list with/without header.
	m.pane = paneItems
	m.selectedSection = sectionAlbums
	m.loading = true
	if v := m.View(); !strings.Contains(v, "Loading albums") {
		t.Fatalf("paneItems loading View = %q", v)
	}
	m.loading = false
	m.list.SetItems(nil)
	if v := m.View(); !strings.Contains(v, "No albums found") {
		t.Fatalf("paneItems empty View = %q", v)
	}
	m.pane = paneSections
	m.selectedSection = sectionSongs
	m.list.SetItems(nil)
	if v := m.View(); !strings.Contains(v, "No songs found") {
		t.Fatalf("paneSections empty View = %q", v)
	}

	// All loadingText and emptyText switch cases.
	for _, tc := range []struct {
		sec     librarySection
		loading string
		empty   string
	}{
		{sectionSongs, "Loading songs…", "No songs found"},
		{sectionAlbums, "Loading albums…", "No albums found"},
		{sectionArtists, "Loading artists…", "No artists found"},
		{sectionPlaylists, "Loading playlists…", "No playlists found"},
		{librarySection(99), "Loading…", "No items found"},
	} {
		m.selectedSection = tc.sec
		if got := m.loadingText(); got != tc.loading {
			t.Errorf("loadingText(%v) = %q, want %q", tc.sec, got, tc.loading)
		}
		if got := m.emptyText(); got != tc.empty {
			t.Errorf("emptyText(%v) = %q, want %q", tc.sec, got, tc.empty)
		}
	}

	// Unknown Album / Unknown Artist fallback in builders.
	albums := buildLibraryAlbums([]provider.Track{{ID: "1", Title: "T"}})
	if len(albums) != 1 || albums[0].title != "Unknown Album" {
		t.Fatalf("buildLibraryAlbums empty album = %+v", albums)
	}
	artists := buildLibraryArtists([]provider.Track{{ID: "1", Title: "T"}})
	if len(artists) != 1 || artists[0].title != "Unknown Artist" {
		t.Fatalf("buildLibraryArtists empty artist = %+v", artists)
	}

	// list.Item FilterValue implementations.
	if got := (sectionItem{sectionSongs}).FilterValue(); got != "Songs" {
		t.Errorf("sectionItem.FilterValue() = %q", got)
	}
	if got := (albumItem{trackGroup{title: "A", desc: "B"}}).FilterValue(); got != "A B" {
		t.Errorf("albumItem.FilterValue() = %q", got)
	}
	if got := (artistItem{trackGroup{title: "Art"}}).FilterValue(); got != "Art" {
		t.Errorf("artistItem.FilterValue() = %q", got)
	}
}
