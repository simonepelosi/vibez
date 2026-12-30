package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

type stubPlayer struct {
	state           *player.State
	getStateErr     error
	playErr         error
	pauseErr        error
	stopErr         error
	nextErr         error
	prevErr         error
	seekErr         error
	setVolumeErr    error
	setQueueErr     error
	setPlaylistErr  error
	appendQueueErr  error
	setRepeatErr    error
	setShuffleErr   error
	clearQueueErr   error
	lastPlaylistID  string
	lastStartIdx    int
	lastQueueIDs    []string
	lastAppendedIDs []string
	lastSeek        time.Duration
	lastVolume      float64
	lastRepeat      int
	lastShuffle     bool
	moves           [][2]int
}

func (p *stubPlayer) Play() error                 { return p.playErr }
func (p *stubPlayer) Pause() error                { return p.pauseErr }
func (p *stubPlayer) Stop() error                 { return p.stopErr }
func (p *stubPlayer) Next() error                 { return p.nextErr }
func (p *stubPlayer) Previous() error             { return p.prevErr }
func (p *stubPlayer) Seek(d time.Duration) error  { p.lastSeek = d; return p.seekErr }
func (p *stubPlayer) SetVolume(v float64) error   { p.lastVolume = v; return p.setVolumeErr }
func (p *stubPlayer) SetAudioBitrate(int) error   { return nil }
func (p *stubPlayer) SetQueue(ids []string) error { p.lastQueueIDs = ids; return p.setQueueErr }
func (p *stubPlayer) SetRepeat(mode int) error    { p.lastRepeat = mode; return p.setRepeatErr }
func (p *stubPlayer) SetShuffle(on bool) error    { p.lastShuffle = on; return p.setShuffleErr }
func (p *stubPlayer) SetEqualizer([]player.EQBand) error {
	return nil
}
func (p *stubPlayer) RemoveFromQueue(int) error { return nil }
func (p *stubPlayer) MoveInQueue(from, to int) error {
	p.moves = append(p.moves, [2]int{from, to})
	return nil
}
func (p *stubPlayer) ClearQueue() error { return p.clearQueueErr }
func (p *stubPlayer) SetPlaylist(id string, startIdx int) error {
	p.lastPlaylistID = id
	p.lastStartIdx = startIdx
	return p.setPlaylistErr
}
func (p *stubPlayer) AppendQueue(ids []string) error {
	p.lastAppendedIDs = ids
	return p.appendQueueErr
}
func (p *stubPlayer) GetState() (*player.State, error) {
	if p.getStateErr != nil {
		return nil, p.getStateErr
	}
	return p.state, nil
}
func (p *stubPlayer) Subscribe() <-chan player.State { return nil }
func (p *stubPlayer) Close() error                   { return nil }

type queueReaderPlayer struct {
	stubPlayer
	queue      []provider.Track
	queueIndex int
}

func (p *queueReaderPlayer) Queue() []provider.Track { return p.queue }
func (p *queueReaderPlayer) QueueIndex() int         { return p.queueIndex }
func (p *queueReaderPlayer) AppendQueue(ids []string) error {
	if err := p.stubPlayer.AppendQueue(ids); err != nil {
		return err
	}
	for _, id := range ids {
		p.queue = append(p.queue, provider.Track{ID: id})
	}
	return nil
}

type nextQueuerPlayer struct {
	queueReaderPlayer
	playNextErr error
	lastNextIDs []string
}

func (p *nextQueuerPlayer) PlayNext(ids []string) error {
	p.lastNextIDs = ids
	return p.playNextErr
}

type stubProvider struct {
	name             string
	searchRes        *provider.SearchResult
	searchErr        error
	lastQuery        string
	playlists        []provider.Playlist
	playlistsErr     error
	playlistTracks   []provider.Track
	playlistErr      error
	catalogTracks    []provider.Track
	catalogTracksErr error
}

func (p *stubProvider) Name() string { return p.name }
func (p *stubProvider) Search(_ context.Context, query string) (*provider.SearchResult, error) {
	p.lastQuery = query
	return p.searchRes, p.searchErr
}
func (p *stubProvider) GetLibraryTracks(context.Context) ([]provider.Track, error) { return nil, nil }
func (p *stubProvider) GetLibraryPlaylists(context.Context) ([]provider.Playlist, error) {
	return p.playlists, p.playlistsErr
}
func (p *stubProvider) GetPlaylistTracks(context.Context, string) ([]provider.Track, error) {
	return p.playlistTracks, p.playlistErr
}
func (p *stubProvider) GetAlbumTracks(context.Context, string) ([]provider.Track, error) {
	return nil, nil
}
func (p *stubProvider) GetLibraryAlbumTracks(context.Context, string) ([]provider.Track, error) {
	return nil, nil
}
func (p *stubProvider) GetArtistAlbums(context.Context, string) ([]provider.Album, error) {
	return nil, nil
}
func (p *stubProvider) GetCatalogPlaylistTracks(context.Context, string) ([]provider.Track, error) {
	return p.catalogTracks, p.catalogTracksErr
}
func (p *stubProvider) CreatePlaylist(context.Context, string, []string) (provider.Playlist, error) {
	return provider.Playlist{}, nil
}
func (p *stubProvider) SetSongRating(context.Context, string, provider.Rating) error { return nil }
func (p *stubProvider) GetSongRating(context.Context, string) (provider.Rating, error) {
	return provider.RatingNone, nil
}
func (p *stubProvider) GetRecommendations(context.Context) ([]provider.RecommendationGroup, error) {
	return nil, nil
}
func (p *stubProvider) GetStationTracks(context.Context, string) ([]provider.Track, error) {
	return nil, nil
}
func (p *stubProvider) AddToPlaylist(context.Context, string, string) error { return nil }
func (p *stubProvider) IsAuthenticated() bool                               { return true }

func TestHandler_Handle_ValidationAndDispatch(t *testing.T) {
	ctx := t.Context()

	var nilHandler *Handler
	if _, err := nilHandler.Handle(ctx, MethodGetState, nil); err == nil {
		t.Fatal("expected error for nil handler")
	}
	if _, err := (&Handler{}).Handle(ctx, MethodGetState, nil); err == nil {
		t.Fatal("expected error for nil player")
	}

	plyr := &stubPlayer{state: &player.State{}}
	prov := &stubProvider{
		name:      "stub",
		searchRes: &provider.SearchResult{},
		playlists: []provider.Playlist{{ID: "p.1", Name: "Mix"}},
	}
	h := &Handler{Player: plyr, Provider: prov}

	// Malformed JSON params for every parameterized method.
	badJSON := json.RawMessage(`{invalid`)
	for _, method := range []string{
		MethodSearch,
		MethodListPlaylists,
		MethodGetPlaylistTracks,
		MethodPlayTracks,
		MethodQueueTracks,
		MethodControl,
	} {
		if _, err := h.Handle(ctx, method, badJSON); err == nil {
			t.Errorf("Handle(%q) with bad JSON: expected error", method)
		}
	}

	// Unknown method.
	if _, err := h.Handle(ctx, "no_such_method", nil); err == nil {
		t.Fatal("expected error for unknown method")
	}

	// Null / empty params are accepted by decodeParams.
	if _, err := h.Handle(ctx, MethodListPlaylists, json.RawMessage("null")); err != nil {
		t.Fatalf("Handle(list_playlists, null): %v", err)
	}
	if _, err := h.Handle(ctx, MethodListPlaylists, json.RawMessage("  ")); err != nil {
		t.Fatalf("Handle(list_playlists, empty): %v", err)
	}
}

func TestHandler_GetState_EdgeCases(t *testing.T) {
	ctx := t.Context()

	// Player.GetState returns error.
	hErr := &Handler{Player: &stubPlayer{getStateErr: errors.New("state boom")}}
	if _, err := hErr.GetState(ctx); err == nil {
		t.Fatal("expected GetState error")
	}

	// Nil player.State and nil provider, non-QueueReader player.
	hNilState := &Handler{Player: &stubPlayer{state: nil}}
	snap, err := hNilState.GetState(ctx)
	if err != nil {
		t.Fatalf("GetState(nil state): %v", err)
	}
	if snap.QueueIndex != -1 || snap.RepeatMode != "off" || snap.Provider != "" {
		t.Fatalf("unexpected snapshot for nil state: %+v", snap)
	}

	// Large queue (> maxQueueStateItems), repeat one, clamping volume/duration, genres, playback IDs.
	q := make([]provider.Track, maxQueueStateItems+10)
	for i := range q {
		q[i] = provider.Track{
			ID:        "track",
			CatalogID: "cat-1",
			Title:     "Song",
			Genres:    []string{"Pop", "   ", "Jazz"},
		}
	}
	qp := &queueReaderPlayer{
		stubPlayer: stubPlayer{
			state: &player.State{
				Playing:    true,
				Position:   -5 * time.Second,
				Volume:     math.NaN(),
				RepeatMode: player.RepeatModeOne,
				Track: &provider.Track{
					ID:          "i.lib1",
					CatalogID:   "cat-lib1",
					Title:       "Lib Track",
					Duration:    125500 * time.Millisecond,
					Genres:      []string{"Electronic", "\x00"},
					LocalFormat: "FLAC",
				},
			},
		},
		queue:      q,
		queueIndex: 2,
	}
	h := &Handler{Player: qp, Provider: &stubProvider{name: "local"}}
	snap, err = h.GetState(ctx)
	if err != nil {
		t.Fatalf("GetState(full): %v", err)
	}
	if snap.RepeatMode != "one" || snap.Volume != 0 || snap.PositionSeconds != 0 {
		t.Fatalf("unexpected clamped state: %+v", snap)
	}
	if snap.QueueLength != maxQueueStateItems+10 || len(snap.Queue) != maxQueueStateItems || snap.QueueIndex != 2 {
		t.Fatalf("unexpected queue snapshot: len=%d total=%d idx=%d", len(snap.Queue), snap.QueueLength, snap.QueueIndex)
	}
	if snap.Track == nil || snap.Track.PlaybackID != "i.lib1" || len(snap.Track.Genres) != 1 {
		t.Fatalf("unexpected track info: %+v", snap.Track)
	}
	if snap.Queue[0].PlaybackID != "cat-1" {
		t.Fatalf("expected catalog playback ID for non-library track, got %q", snap.Queue[0].PlaybackID)
	}

	// Volume clamping bounds (< 0 and > 1) and empty QueueReader.
	qp.queue = nil
	qp.state.Volume = -0.25
	snap, err = h.GetState(ctx)
	if err != nil || snap.Volume != 0 || len(snap.Queue) != 0 {
		t.Fatalf("negative volume clamp failed: snap=%+v err=%v", snap, err)
	}
	qp.state.Volume = 2.5
	snap, err = h.GetState(ctx)
	if err != nil || snap.Volume != 1 {
		t.Fatalf("high volume clamp failed: snap=%+v err=%v", snap, err)
	}
	qp.state.Volume = math.Inf(1)
	snap, err = h.GetState(ctx)
	if err != nil || snap.Volume != 0 {
		t.Fatalf("inf volume clamp failed: snap=%+v err=%v", snap, err)
	}
}

func TestHandler_Search_AllBranches(t *testing.T) {
	ctx := t.Context()

	// Nil provider.
	hNoProv := &Handler{Player: &stubPlayer{}}
	if _, err := hNoProv.Search(ctx, SearchParams{Query: "test"}); err == nil {
		t.Fatal("expected error with nil provider")
	}

	prov := &stubProvider{name: "stub"}
	h := &Handler{Player: &stubPlayer{}, Provider: prov}

	// Empty query.
	if _, err := h.Search(ctx, SearchParams{Query: "   "}); err == nil {
		t.Fatal("expected error for blank query")
	}

	// Provider error.
	prov.searchErr = errors.New("search failed")
	if _, err := h.Search(ctx, SearchParams{Query: "jazz"}); err == nil {
		t.Fatal("expected provider search error")
	}
	prov.searchErr = nil

	// Nil SearchResult and query rune truncation (> maxQueryRunes).
	prov.searchRes = nil
	longQuery := strings.Repeat("é", maxQueryRunes+25)
	out, err := h.Search(ctx, SearchParams{Query: longQuery, Limit: 999})
	if err != nil {
		t.Fatalf("Search(nil result): %v", err)
	}
	if len([]rune(prov.lastQuery)) != maxQueryRunes || out.Query != prov.lastQuery || len(out.Tracks) != 0 {
		t.Fatalf("unexpected truncated search result: queryLen=%d out=%+v", len([]rune(prov.lastQuery)), out)
	}

	// Populated SearchResult with albums, artists, playlists, warnings, and limit truncation.
	prov.searchRes = &provider.SearchResult{
		Tracks:    []provider.Track{{ID: "t1", Title: "A"}, {ID: "t2", Title: "B"}},
		Albums:    []provider.Album{{ID: "a1", Title: "Alb1"}, {ID: "a2", Title: "Alb2"}},
		Artists:   []provider.Artist{{ID: "ar1", Name: "Art1"}, {ID: "ar2", Name: "Art2"}},
		Playlists: []provider.Playlist{{ID: "p1", Name: "PL1"}, {ID: "p2", Name: "PL2"}},
		Warnings:  []string{"", "partial outage"},
	}
	out, err = h.Search(ctx, SearchParams{Query: "mix", Limit: 1})
	if err != nil {
		t.Fatalf("Search(populated): %v", err)
	}
	if len(out.Tracks) != 1 || len(out.Albums) != 1 || len(out.Artists) != 1 || len(out.Playlists) != 1 {
		t.Fatalf("limit truncation failed: %+v", out)
	}
	if len(out.Warnings) != 1 || out.Warnings[0] != "partial outage" {
		t.Fatalf("unexpected warnings: %+v", out.Warnings)
	}
}

func TestHandler_ListPlaylistsAndGetPlaylistTracks_AllBranches(t *testing.T) {
	ctx := t.Context()

	hNoProv := &Handler{Player: &stubPlayer{}}
	if _, err := hNoProv.ListPlaylists(ctx, ListPlaylistsParams{}); err == nil {
		t.Fatal("expected ListPlaylists error with nil provider")
	}
	if _, err := hNoProv.GetPlaylistTracks(ctx, PlaylistTracksParams{PlaylistID: "p.1"}); err == nil {
		t.Fatal("expected GetPlaylistTracks error with nil provider")
	}

	prov := &stubProvider{
		playlistsErr: errors.New("list failed"),
	}
	h := &Handler{Player: &stubPlayer{}, Provider: prov}

	if _, err := h.ListPlaylists(ctx, ListPlaylistsParams{}); err == nil {
		t.Fatal("expected ListPlaylists provider error")
	}

	prov.playlistsErr = nil
	prov.playlists = []provider.Playlist{{ID: "p.1"}, {ID: "p.2"}}
	lp, err := h.ListPlaylists(ctx, ListPlaylistsParams{Limit: 1})
	if err != nil || len(lp.Playlists) != 1 {
		t.Fatalf("ListPlaylists(limit=1) = %+v, err=%v", lp, err)
	}

	// Empty playlist ID.
	if _, err := h.GetPlaylistTracks(ctx, PlaylistTracksParams{PlaylistID: "  "}); err == nil {
		t.Fatal("expected error for empty playlist_id")
	}

	// Library playlist error.
	prov.playlistErr = errors.New("lib tracks failed")
	if _, err := h.GetPlaylistTracks(ctx, PlaylistTracksParams{PlaylistID: "p.1"}); err == nil {
		t.Fatal("expected library GetPlaylistTracks error")
	}
	prov.playlistErr = nil

	// Catalog playlist via Catalog flag and via "pl." prefix.
	prov.catalogTracks = []provider.Track{{ID: "c1"}, {ID: "c2"}}
	pt, err := h.GetPlaylistTracks(ctx, PlaylistTracksParams{PlaylistID: "custom", Catalog: true, Limit: 1})
	if err != nil || len(pt.Tracks) != 1 || pt.Tracks[0].ID != "c1" {
		t.Fatalf("GetPlaylistTracks(Catalog:true) = %+v, err=%v", pt, err)
	}
	pt, err = h.GetPlaylistTracks(ctx, PlaylistTracksParams{PlaylistID: "pl.123", Limit: 500})
	if err != nil || len(pt.Tracks) != 2 {
		t.Fatalf("GetPlaylistTracks(pl.123) = %+v, err=%v", pt, err)
	}
}

func TestHandler_PlayTracks_AllBranches(t *testing.T) {
	ctx := t.Context()

	// Catalog playlist with nil provider.
	hNoProv := &Handler{Player: &stubPlayer{}}
	if _, err := hNoProv.PlayTracks(ctx, PlayTracksParams{PlaylistID: "pl.abc"}); err == nil {
		t.Fatal("expected error for catalog playlist with nil provider")
	}

	plyr := &stubPlayer{state: &player.State{}}
	prov := &stubProvider{}
	h := &Handler{Player: plyr, Provider: prov, OnQueueChanged: func([]provider.Track) {}}

	// Empty catalog playlist.
	prov.catalogTracks = nil
	if _, err := h.PlayTracks(ctx, PlayTracksParams{PlaylistID: "pl.empty"}); err == nil {
		t.Fatal("expected error for empty catalog playlist")
	}

	// Catalog playlist with no playable tracks.
	prov.catalogTracks = []provider.Track{{ID: "", CatalogID: ""}}
	if _, err := h.PlayTracks(ctx, PlayTracksParams{PlaylistID: "pl.unplayable"}); err == nil {
		t.Fatal("expected error for unplayable catalog playlist")
	}

	// Catalog playlist SetQueue error.
	prov.catalogTracks = []provider.Track{{ID: "t1"}}
	plyr.setQueueErr = errors.New("set queue failed")
	if _, err := h.PlayTracks(ctx, PlayTracksParams{PlaylistID: "pl.ok", StartIndex: -5}); err == nil {
		t.Fatal("expected SetQueue error on catalog playlist")
	}
	plyr.setQueueErr = nil

	// Library playlist SetPlaylist error & success.
	plyr.setPlaylistErr = errors.New("set playlist failed")
	if _, err := h.PlayTracks(ctx, PlayTracksParams{PlaylistID: "p.lib1", StartIndex: 2}); err == nil {
		t.Fatal("expected SetPlaylist error")
	}
	plyr.setPlaylistErr = nil
	res, err := h.PlayTracks(ctx, PlayTracksParams{PlaylistID: "p.lib1", StartIndex: 2})
	if err != nil || res.Status != "ok" || plyr.lastPlaylistID != "p.lib1" || plyr.lastStartIdx != 2 {
		t.Fatalf("PlayTracks(library playlist) = %+v, err=%v", res, err)
	}

	// TrackIDs validation: > maxTrackIDsPerCall, all blank, SetQueue error.
	tooMany := make([]string, maxTrackIDsPerCall+1)
	if _, err := h.PlayTracks(ctx, PlayTracksParams{TrackIDs: tooMany}); err == nil {
		t.Fatal("expected error for too many track IDs")
	}
	if _, err := h.PlayTracks(ctx, PlayTracksParams{TrackIDs: []string{"  ", "\x00"}}); err == nil {
		t.Fatal("expected error for all-blank track IDs")
	}
	plyr.setQueueErr = errors.New("queue fail")
	if _, err := h.PlayTracks(ctx, PlayTracksParams{TrackIDs: []string{" ", "id1"}}); err == nil {
		t.Fatal("expected SetQueue error for track IDs")
	}
	if len(plyr.lastQueueIDs) != 1 || plyr.lastQueueIDs[0] != "id1" {
		t.Fatalf("lastQueueIDs = %v, want [id1]", plyr.lastQueueIDs)
	}
}

func TestHandler_QueueTracks_AllBranches(t *testing.T) {
	ctx := t.Context()

	// Invalid track IDs.
	plain := &stubPlayer{state: &player.State{}}
	hPlain := &Handler{Player: plain}
	if _, err := hPlain.QueueTracks(ctx, QueueTracksParams{}); err == nil {
		t.Fatal("expected error for empty QueueTracks")
	}

	// PlayNext == false: AppendQueue error & success.
	plain.appendQueueErr = errors.New("append failed")
	if _, err := hPlain.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"t1"}}); err == nil {
		t.Fatal("expected AppendQueue error")
	}
	plain.appendQueueErr = nil
	res, err := hPlain.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"t1"}})
	if err != nil || !strings.Contains(res.Message, "queued 1 track") || len(plain.lastAppendedIDs) != 1 {
		t.Fatalf("QueueTracks(append) = %+v, appended=%v, err=%v", res, plain.lastAppendedIDs, err)
	}

	// PlayNext == true on plain Player (neither NextQueuer nor QueueReader).
	plain.appendQueueErr = errors.New("append next failed")
	if _, err := hPlain.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"t1"}, PlayNext: true}); err == nil {
		t.Fatal("expected AppendQueue error on plain player PlayNext")
	}
	plain.appendQueueErr = nil
	if _, err := hPlain.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"t1"}, PlayNext: true}); err != nil {
		t.Fatalf("QueueTracks(plain PlayNext): %v", err)
	}

	// PlayNext == true on QueueReader (not NextQueuer): error and reorder via MoveInQueue.
	qr := &queueReaderPlayer{
		stubPlayer: stubPlayer{state: &player.State{}},
		queue:      []provider.Track{{ID: "a"}, {ID: "b"}, {ID: "c"}},
		queueIndex: 0,
	}
	hQR := &Handler{Player: qr}
	qr.appendQueueErr = errors.New("qr append failed")
	if _, err := hQR.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"x", "y"}, PlayNext: true}); err == nil {
		t.Fatal("expected QueueReader AppendQueue error")
	}
	qr.appendQueueErr = nil
	if _, err := hQR.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"x", "y"}, PlayNext: true}); err != nil {
		t.Fatalf("QueueTracks(QueueReader PlayNext): %v", err)
	}
	if len(qr.moves) != 2 || qr.moves[0] != [2]int{3, 1} || qr.moves[1] != [2]int{4, 2} {
		t.Fatalf("unexpected MoveInQueue calls: %+v", qr.moves)
	}

	// PlayNext == true on NextQueuer: error and success.
	nq := &nextQueuerPlayer{
		queueReaderPlayer: queueReaderPlayer{stubPlayer: stubPlayer{state: &player.State{}}},
		playNextErr:       errors.New("playnext failed"),
	}
	hNQ := &Handler{Player: nq}
	if _, err := hNQ.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"z"}, PlayNext: true}); err == nil {
		t.Fatal("expected NextQueuer PlayNext error")
	}
	nq.playNextErr = nil
	if _, err := hNQ.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"z"}, PlayNext: true}); err != nil {
		t.Fatalf("QueueTracks(NextQueuer PlayNext): %v", err)
	}
	if len(nq.lastNextIDs) != 1 || nq.lastNextIDs[0] != "z" {
		t.Fatalf("lastNextIDs = %v, want [z]", nq.lastNextIDs)
	}
}

func TestHandler_Control_AllActionsAndErrors(t *testing.T) {
	ctx := t.Context()
	plyr := &stubPlayer{state: &player.State{}}
	h := &Handler{
		Player:         plyr,
		OnQueueChanged: func([]provider.Track) {},
	}

	// Success paths for play, pause, stop, next, previous, prev, clear_queue.
	for _, action := range []string{"play", "pause", "stop", "next", "previous", "prev", "clear_queue"} {
		if _, err := h.Control(ctx, ControlParams{Action: action}); err != nil {
			t.Fatalf("Control(%q): %v", action, err)
		}
	}

	// Error paths for simple transport actions.
	plyr.playErr = errors.New("play")
	if _, err := h.Control(ctx, ControlParams{Action: "play"}); err == nil {
		t.Error("expected play error")
	}
	plyr.pauseErr = errors.New("pause")
	if _, err := h.Control(ctx, ControlParams{Action: "pause"}); err == nil {
		t.Error("expected pause error")
	}
	plyr.stopErr = errors.New("stop")
	if _, err := h.Control(ctx, ControlParams{Action: "stop"}); err == nil {
		t.Error("expected stop error")
	}
	plyr.nextErr = errors.New("next")
	if _, err := h.Control(ctx, ControlParams{Action: "next"}); err == nil {
		t.Error("expected next error")
	}
	plyr.prevErr = errors.New("prev")
	if _, err := h.Control(ctx, ControlParams{Action: "prev"}); err == nil {
		t.Error("expected prev error")
	}
	plyr.clearQueueErr = errors.New("clear")
	if _, err := h.Control(ctx, ControlParams{Action: "clear_queue"}); err == nil {
		t.Error("expected clear_queue error")
	}

	// Seek validation and error.
	if _, err := h.Control(ctx, ControlParams{Action: "seek"}); err == nil {
		t.Error("expected error when seek position_seconds is nil")
	}
	validPos := 10.0
	plyr.seekErr = errors.New("seek")
	if _, err := h.Control(ctx, ControlParams{Action: "seek", PositionSeconds: &validPos}); err == nil {
		t.Error("expected seek error")
	}
	plyr.seekErr = nil
	if _, err := h.Control(ctx, ControlParams{Action: "seek", PositionSeconds: &validPos}); err != nil || plyr.lastSeek != 10*time.Second {
		t.Fatalf("Control(seek) lastSeek=%v err=%v", plyr.lastSeek, err)
	}

	// Volume validation and error.
	if _, err := h.Control(ctx, ControlParams{Action: "volume"}); err == nil {
		t.Error("expected error when volume is nil")
	}
	validVol := 0.5
	plyr.setVolumeErr = errors.New("vol")
	if _, err := h.Control(ctx, ControlParams{Action: "volume", Volume: &validVol}); err == nil {
		t.Error("expected setVolume error")
	}
	plyr.setVolumeErr = nil
	if _, err := h.Control(ctx, ControlParams{Action: "volume", Volume: &validVol}); err != nil || plyr.lastVolume != validVol {
		t.Fatalf("Control(volume) lastVolume=%v err=%v", plyr.lastVolume, err)
	}

	// Repeat validation, all modes, and error.
	if _, err := h.Control(ctx, ControlParams{Action: "repeat", Repeat: "bogus"}); err == nil {
		t.Error("expected error for invalid repeat mode")
	}
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"off", player.RepeatModeOff},
		{"none", player.RepeatModeOff},
		{"0", player.RepeatModeOff},
		{"one", player.RepeatModeOne},
		{"1", player.RepeatModeOne},
		{"all", player.RepeatModeAll},
		{"2", player.RepeatModeAll},
	} {
		if _, err := h.Control(ctx, ControlParams{Action: "repeat", Repeat: tc.raw}); err != nil {
			t.Fatalf("Control(repeat=%q): %v", tc.raw, err)
		}
		if plyr.lastRepeat != tc.want {
			t.Fatalf("repeat(%q) = %d, want %d", tc.raw, plyr.lastRepeat, tc.want)
		}
	}
	plyr.setRepeatErr = errors.New("repeat")
	if _, err := h.Control(ctx, ControlParams{Action: "repeat", Repeat: "one"}); err == nil {
		t.Error("expected setRepeat error")
	}
	plyr.setRepeatErr = nil

	// Shuffle validation and error.
	if _, err := h.Control(ctx, ControlParams{Action: "shuffle"}); err == nil {
		t.Error("expected error when shuffle is nil")
	}
	shuf := true
	plyr.setShuffleErr = errors.New("shuffle")
	if _, err := h.Control(ctx, ControlParams{Action: "shuffle", Shuffle: &shuf}); err == nil {
		t.Error("expected setShuffle error")
	}
	plyr.setShuffleErr = nil
	if _, err := h.Control(ctx, ControlParams{Action: "shuffle", Shuffle: &shuf}); err != nil || !plyr.lastShuffle {
		t.Fatalf("Control(shuffle) lastShuffle=%v err=%v", plyr.lastShuffle, err)
	}

	// Unsupported action.
	if _, err := h.Control(ctx, ControlParams{Action: "explode"}); err == nil {
		t.Error("expected error for unsupported control action")
	}
}

type queueLoaderNextInserterPlayer struct {
	stubPlayer
	loadedTracks  []provider.Track
	loadQueueErr  error
	insertedIDs   []string
	insertNextErr error
}

func (p *queueLoaderNextInserterPlayer) LoadQueue(load func() ([]provider.Track, error), _ provider.Container) error {
	if p.loadQueueErr != nil {
		return p.loadQueueErr
	}
	tracks, err := load()
	if err != nil {
		return err
	}
	p.loadedTracks = tracks
	return nil
}

func (p *queueLoaderNextInserterPlayer) InsertNext(ids []string) error {
	p.insertedIDs = ids
	return p.insertNextErr
}

func TestHandler_QueueLoaderAndNextInserter(t *testing.T) {
	ctx := t.Context()
	plyr := &queueLoaderNextInserterPlayer{stubPlayer: stubPlayer{state: &player.State{}}}
	prov := &stubProvider{
		catalogTracks: []provider.Track{
			{ID: "t1", Title: "One"},
			{ID: "t2", Title: "Two"},
		},
	}
	h := &Handler{Player: plyr, Provider: prov}

	if _, err := h.PlayTracks(ctx, PlayTracksParams{PlaylistID: "pl.cat", StartIndex: 1}); err != nil {
		t.Fatalf("PlayTracks catalog via queueLoader: %v", err)
	}
	if len(plyr.loadedTracks) != 1 || plyr.loadedTracks[0].ID != "t2" {
		t.Fatalf("loadedTracks = %+v, want [t2]", plyr.loadedTracks)
	}

	if _, err := h.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"n1"}, PlayNext: true}); err != nil {
		t.Fatalf("QueueTracks via nextInserter: %v", err)
	}
	if len(plyr.insertedIDs) != 1 || plyr.insertedIDs[0] != "n1" {
		t.Fatalf("insertedIDs = %v, want [n1]", plyr.insertedIDs)
	}

	plyr.insertNextErr = errors.New("queue changed")
	if _, err := h.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"n2"}, PlayNext: true}); err == nil {
		t.Fatal("expected InsertNext error")
	}
}
