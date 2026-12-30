package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/simone-vibes/vibez/internal/provider"
)

type covMdlMoveErrPlayer struct {
	*mockPlayer
	moveErr error
}

func (p *covMdlMoveErrPlayer) MoveInQueue(from, to int) error {
	if p.moveErr != nil {
		return p.moveErr
	}
	return p.mockPlayer.MoveInQueue(from, to)
}

func TestCovModelPlayNextVolumeViewAndEnrich(t *testing.T) {
	t1 := provider.Track{ID: "t1", Title: "One", Artist: "Artist"}
	t2 := provider.Track{ID: "t2", Title: "Two", Artist: "Artist"}

	// playNextFromCmd: AppendQueue error.
	pAppErr := newMockPlayer()
	pAppErr.err = errors.New("append boom")
	mApp := newModel(pAppErr)
	mApp.queueTracks = []provider.Track{t1}
	mApp.queueIDs = []string{"t1"}
	mApp.playerState.Track = &t1
	if msg, ok := mApp.playNextFromCmd("next", []provider.Track{t2}, []string{"t2"}, provider.Container{})().(errMsg); !ok || msg.err == nil {
		t.Fatalf("playNextFromCmd append err = %#v", msg)
	}

	// playNextFromCmd: MoveInQueue error.
	pMoveErr := &covMdlMoveErrPlayer{mockPlayer: newMockPlayer(), moveErr: errors.New("move boom")}
	mMove := newModel(pMoveErr)
	mMove.queueTracks = []provider.Track{t1}
	mMove.queueIDs = []string{"t1"}
	mMove.playerState.Track = &t1
	if msg, ok := mMove.playNextFromCmd("next", []provider.Track{t2}, []string{"t2"}, provider.Container{})().(errMsg); !ok || msg.err == nil {
		t.Fatalf("playNextFromCmd move err = %#v", msg)
	}

	// adjustVolume when SetVolume returns error.
	if msg, ok := mApp.adjustVolume(0.1)().(errMsg); !ok || msg.err == nil {
		t.Fatalf("adjustVolume err = %#v", msg)
	}

	// View() with modePlaylistPicker.
	m := newModel(newMockPlayer())
	m.width = 90
	m.height = 28
	m.introStep = introDone
	m.mode = modePlaylistPicker
	m.playlistPickerLoading = true
	_ = m.View()

	// renderIntro: out-of-range step -> "", final step with empty initStatus -> "connecting…".
	m.introStep = -1
	if got := m.renderIntro(); got != "" {
		t.Fatalf("renderIntro(-1) = %q, want empty", got)
	}
	m.introStep = len(introFrames) - 1
	m.initStatus = ""
	if got := m.renderIntro(); !strings.Contains(got, "connecting") {
		t.Fatalf("renderIntro(connecting) = %q", got)
	}
	m.introStep = introDone

	// enrichTrackFromQueue: nil track, and genres copy.
	m.enrichTrackFromQueue(nil)
	m.queueTracks = []provider.Track{{ID: "g1", Title: "Jazz", Artist: "Miles", Genres: []string{"Jazz"}}}
	target := &provider.Track{ID: "g1", Title: "Jazz", Artist: "Miles"}
	m.enrichTrackFromQueue(target)
	if len(target.Genres) != 1 || target.Genres[0] != "Jazz" {
		t.Fatalf("enriched genres = %v", target.Genres)
	}

	// enrichQueueIdx(nil, nil) and playingQueueIdx(nil, nil).
	if enrichQueueIdx(nil, nil) != -1 {
		t.Fatal("enrichQueueIdx(nil, nil) != -1")
	}
	if playingQueueIdx(nil, nil) != -1 {
		t.Fatal("playingQueueIdx(nil, nil) != -1")
	}
}

func TestCovModelSearchFooterCommandDebugAndPicker(t *testing.T) {
	m := newModel(newMockPlayer())
	m.width = 100
	m.height = 30
	m.introStep = introDone
	m.search.SetSize(80, 20)
	m.mode = modeSearch

	// searchFooterContext + statusLinesCached: artist selected with >1 sections.
	m.search.SetResults(&provider.SearchResult{
		Artists:   []provider.Artist{{ID: "ar1", Name: "Miles Davis"}},
		Playlists: []provider.Playlist{{ID: "pl1", Name: "Jazz"}},
	}, false, nil)
	lines := m.statusLines(100)
	joined := strings.Join(lines, " ")
	if !strings.Contains(joined, "open artist") || !strings.Contains(joined, "section") {
		t.Fatalf("artist+multi statusLines = %q", joined)
	}

	// Album selected.
	m.search.SetResults(&provider.SearchResult{
		Albums: []provider.Album{{ID: "al1", Title: "Blue"}},
	}, false, nil)
	if _, kind, _, _, _ := m.searchFooterContext(); kind != "album" {
		t.Fatalf("searchFooterContext(album) kind = %q", kind)
	}

	// Playlist selected.
	m.search.SetResults(&provider.SearchResult{
		Playlists: []provider.Playlist{{ID: "pl1", Name: "Mix"}},
	}, false, nil)
	if _, kind, _, _, _ := m.searchFooterContext(); kind != "playlist" {
		t.Fatalf("searchFooterContext(playlist) kind = %q", kind)
	}

	// InArtist() == true.
	m.search.OpenArtist(provider.Artist{ID: "ar1", Name: "Miles Davis"})
	if _, _, esc, _, _ := m.searchFooterContext(); esc != " back" {
		t.Fatalf("searchFooterContext(InArtist) esc = %q", esc)
	}

	// commandLines with no matching commands.
	m.cmdBuf = "zzz_no_match"
	cmdLines := m.commandLines(80, 6)
	if !strings.Contains(strings.Join(cmdLines, "\n"), "no matching commands") {
		t.Fatalf("commandLines(no match) = %v", cmdLines)
	}

	// writePadded with w <= 0.
	var sb strings.Builder
	writePadded(&sb, "hello", 0)
	if sb.Len() != 0 {
		t.Fatalf("writePadded(w=0) wrote %q", sb.String())
	}

	// debugLogLines: long line truncation and [js: prefix styling.
	m.debugLog = nil
	m.appendLog("[js:bridge] " + strings.Repeat("x", 120))
	dLines := m.debugLogLines(30, 5)
	if !strings.Contains(strings.Join(dLines, "\n"), "…") {
		t.Fatalf("debugLogLines expected truncation: %v", dLines)
	}

	// fetchPlaylistsForPickerCmd with nil provider and non-nil provider.
	mNilProv := New(testCfg(), nil, newMockPlayer(), Options{})
	if pm, ok := mNilProv.fetchPlaylistsForPickerCmd()().(playlistsForPickerMsg); !ok || pm.err == nil {
		t.Fatalf("fetchPlaylistsForPickerCmd(nil prov) = %#v", pm)
	}
	if pm, ok := m.fetchPlaylistsForPickerCmd()().(playlistsForPickerMsg); !ok || pm.err != nil {
		t.Fatalf("fetchPlaylistsForPickerCmd(ok) = %#v", pm)
	}

	// handlePlaylistPickerKey:
	// 1. enter while loading -> nil.
	m.playlistPickerLoading = true
	if cmd := m.handlePlaylistPickerKey("enter"); cmd != nil {
		t.Fatal("picker enter while loading should return nil")
	}

	// 2. enter with cursor out of range + non-"i." track using CatalogID, with nil and non-nil provider.
	m.playlistPickerLoading = false
	m.playlistPickerItems = []provider.Playlist{{ID: "pl1", Name: "Mix"}}
	m.playlistPickerTrack = &provider.Track{ID: "track-1", CatalogID: "cat-1", Title: "Song"}
	m.playlistPickerCursor = 50
	m.provider = nil
	addNilCmd := m.handlePlaylistPickerKey("enter")
	if tm, ok := addNilCmd().(trackAddedToPlaylistMsg); !ok || tm.err == nil {
		t.Fatalf("picker enter(nil prov) = %#v", tm)
	}

	m.provider = &mockProvider{}
	m.playlistPickerCursor = 0
	addOkCmd := m.handlePlaylistPickerKey("enter")
	if tm, ok := addOkCmd().(trackAddedToPlaylistMsg); !ok || tm.err != nil {
		t.Fatalf("picker enter(ok) = %#v", tm)
	}

	// renderPlaylistPickerModal + pickerWindow:
	// loading, empty, top (↓ more), middle (↑ more & ↓ more), bottom (end > n clamp).
	m.playlistPickerLoading = true
	if got := m.renderPlaylistPickerModal(); !strings.Contains(got, "Loading playlists") {
		t.Fatalf("picker loading modal = %q", got)
	}
	m.playlistPickerLoading = false
	m.playlistPickerItems = nil
	if got := m.renderPlaylistPickerModal(); !strings.Contains(got, "No playlists found") {
		t.Fatalf("picker empty modal = %q", got)
	}
	items := make([]provider.Playlist, 15)
	for i := range items {
		items[i] = provider.Playlist{ID: fmt.Sprintf("p.%d", i), Name: fmt.Sprintf("Playlist %d", i)}
	}
	m.playlistPickerItems = items
	m.playlistPickerCursor = 0
	if got := m.renderPlaylistPickerModal(); !strings.Contains(got, "↓") {
		t.Fatalf("picker top modal missing down indicator: %q", got)
	}
	m.playlistPickerCursor = 7
	mid := m.renderPlaylistPickerModal()
	if !strings.Contains(mid, "↑") || !strings.Contains(mid, "↓") {
		t.Fatalf("picker mid modal missing arrows: %q", mid)
	}
	m.playlistPickerCursor = 14
	if got := m.renderPlaylistPickerModal(); !strings.Contains(got, "↑") {
		t.Fatalf("picker bottom modal missing up indicator: %q", got)
	}
}
