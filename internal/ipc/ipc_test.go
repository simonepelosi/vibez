package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	demoPlayer "github.com/simone-vibes/vibez/internal/player/demo"
	"github.com/simone-vibes/vibez/internal/provider"
	demoProvider "github.com/simone-vibes/vibez/internal/provider/demo"
)

func testEndpoint(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return `\\.\pipe\vibez-ipc-test-` + strings.ReplaceAll(t.Name(), "/", "-")
	}
	// Keep Unix socket paths short (<104 bytes on macOS).
	dir, err := os.MkdirTemp("", "vbz-ipc-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "c.sock")
}

func TestServerAndClient_RoundTripControlAndSearch(t *testing.T) {
	plyr := demoPlayer.New()
	defer func() { _ = plyr.Close() }()
	prov := demoProvider.Provider{}

	var queueNotified int
	h := &Handler{
		Player:   plyr,
		Provider: prov,
		OnQueueChanged: func([]provider.Track) {
			queueNotified++
		},
	}

	ep := testEndpoint(t)
	srv, err := Start(ep, h, nil)
	if err != nil {
		t.Fatalf("ipc.Start: %v", err)
	}
	defer func() { _ = srv.Close() }()

	client := NewClient(ep)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. GetState
	st, err := client.GetState(ctx)
	if err != nil {
		t.Fatalf("GetState: %v", err)
	}
	if !st.Playing || st.Track == nil || st.QueueLength == 0 {
		t.Fatalf("unexpected initial demo state: %+v", st)
	}

	// 2. Search
	sr, err := client.Search(ctx, SearchParams{Query: "a", Limit: 3})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(sr.Tracks) == 0 || len(sr.Tracks) > 3 {
		t.Fatalf("Search returned %d tracks, want 1..3", len(sr.Tracks))
	}

	// 3. ListPlaylists + GetPlaylistTracks
	pls, err := client.ListPlaylists(ctx, ListPlaylistsParams{Limit: 10})
	if err != nil {
		t.Fatalf("ListPlaylists: %v", err)
	}
	if len(pls.Playlists) == 0 {
		t.Fatal("expected demo playlists")
	}
	pt, err := client.GetPlaylistTracks(ctx, PlaylistTracksParams{PlaylistID: pls.Playlists[0].ID, Limit: 5})
	if err != nil {
		t.Fatalf("GetPlaylistTracks: %v", err)
	}
	if len(pt.Tracks) == 0 {
		t.Fatal("expected tracks from demo playlist")
	}

	// 4. PlayTracks + QueueTracks (play_next)
	firstID := pt.Tracks[0].PlaybackID
	secondID := sr.Tracks[len(sr.Tracks)-1].PlaybackID
	if _, err := client.PlayTracks(ctx, PlayTracksParams{TrackIDs: []string{firstID}}); err != nil {
		t.Fatalf("PlayTracks: %v", err)
	}
	if _, err := client.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{secondID}, PlayNext: true}); err != nil {
		t.Fatalf("QueueTracks: %v", err)
	}
	if queueNotified < 2 {
		t.Errorf("OnQueueChanged called %d times, want >= 2", queueNotified)
	}

	// 5. Control actions: pause, volume, repeat, shuffle, seek, clear_queue
	vol := 0.42
	if _, err := client.Control(ctx, ControlParams{Action: "volume", Volume: &vol}); err != nil {
		t.Fatalf("Control(volume): %v", err)
	}
	if _, err := client.Control(ctx, ControlParams{Action: "repeat", Repeat: "all"}); err != nil {
		t.Fatalf("Control(repeat): %v", err)
	}
	shuf := true
	if _, err := client.Control(ctx, ControlParams{Action: "shuffle", Shuffle: &shuf}); err != nil {
		t.Fatalf("Control(shuffle): %v", err)
	}
	pos := 12.5
	if _, err := client.Control(ctx, ControlParams{Action: "seek", PositionSeconds: &pos}); err != nil {
		t.Fatalf("Control(seek): %v", err)
	}
	res, err := client.Control(ctx, ControlParams{Action: "pause"})
	if err != nil {
		t.Fatalf("Control(pause): %v", err)
	}
	if res.State == nil || res.State.Playing || res.State.RepeatMode != "all" || !res.State.Shuffle {
		t.Fatalf("unexpected state after control actions: %+v", res.State)
	}
}

func TestServer_RejectsInvalidTokenAndValidationErrors(t *testing.T) {
	plyr := demoPlayer.New()
	defer func() { _ = plyr.Close() }()
	h := &Handler{Player: plyr, Provider: demoProvider.Provider{}}

	ep := testEndpoint(t)
	srv, err := Start(ep, h, nil)
	if err != nil {
		t.Fatalf("ipc.Start: %v", err)
	}
	defer func() { _ = srv.Close() }()

	// Connect directly and send a wrong bearer token.
	conn, err := dialLocal(context.Background(), ep)
	if err != nil {
		t.Fatalf("dialLocal: %v", err)
	}
	defer func() { _ = conn.Close() }()

	badReq, _ := json.Marshal(Request{Token: "deadbeef", Method: MethodGetState})
	if _, err := conn.Write(append(badReq, '\n')); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.Unmarshal(buf[:n], &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.OK || !strings.Contains(resp.Error, "invalid auth token") {
		t.Fatalf("unexpected response for bad token: %+v", resp)
	}

	// Handler rejects out-of-range volume, NaN seek, and empty track IDs.
	badVol := 1.5
	if _, err := h.Control(context.Background(), ControlParams{Action: "volume", Volume: &badVol}); err == nil {
		t.Error("expected error for volume > 1.0")
	}
	nanPos := math.NaN()
	if _, err := h.Control(context.Background(), ControlParams{Action: "seek", PositionSeconds: &nanPos}); err == nil {
		t.Error("expected error for NaN seek")
	}
	if _, err := h.PlayTracks(context.Background(), PlayTracksParams{}); err == nil {
		t.Error("expected error for empty PlayTracks")
	}
}

func TestClient_ReturnsErrNotRunningWhenNoServer(t *testing.T) {
	ep := testEndpoint(t)
	client := NewClient(ep)
	_, err := client.GetState(context.Background())
	if !errors.Is(err, ErrNotRunning) {
		t.Fatalf("GetState without server = %v, want ErrNotRunning", err)
	}
}

func TestUnixEndpoint_RefusesNonSocketAndRemovesStaleSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket path safety test")
	}
	plyr := demoPlayer.New()
	defer func() { _ = plyr.Close() }()
	h := &Handler{Player: plyr, Provider: demoProvider.Provider{}}

	// Regular file at endpoint must never be unlinked.
	ep := testEndpoint(t)
	if err := os.WriteFile(ep, []byte("not-a-socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(ep, h, nil); err == nil {
		t.Fatal("expected Start to fail when a regular file occupies endpoint")
	}
	if _, err := os.Stat(ep); err != nil {
		t.Fatalf("regular file was unexpectedly deleted: %v", err)
	}

	// Stale socket left behind by an ungraceful exit should be replaced cleanly.
	stale := testEndpoint(t)
	ln, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	// Detach fd without removing socket file by duplicating behavior via closing? Note Go's UnixListener
	// unlinks on Close by default unless SetUnlinkOnClose(false) is called.
	if uln, ok := ln.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false)
	}
	_ = ln.Close()

	srv, err := Start(stale, h, nil)
	if err != nil {
		t.Fatalf("Start should recover from stale socket: %v", err)
	}
	_ = srv.Close()
}

type catalogPlaylistStubProvider struct {
	demoProvider.Provider
	tracks map[string][]provider.Track
	err    error
}

func (p catalogPlaylistStubProvider) GetCatalogPlaylistTracks(_ context.Context, playlistID string) ([]provider.Track, error) {
	if p.err != nil {
		return nil, p.err
	}
	return p.tracks[playlistID], nil
}

func TestHandler_PlayTracks_ResolvesCatalogPlaylistIDs(t *testing.T) {
	plyr := demoPlayer.New()
	defer func() { _ = plyr.Close() }()

	prov := catalogPlaylistStubProvider{
		tracks: map[string][]provider.Track{
			"pl.u-catalog1": {
				{ID: "d1", Title: "Nights", Artist: "Frank Ocean"},
				{ID: "d4", Title: "Redbone", Artist: "Childish Gambino"},
				{ID: "d8", Title: "Kill Bill", Artist: "SZA"},
			},
		},
	}
	h := &Handler{Player: plyr, Provider: prov}

	// Start catalog playlist from index 1 -> queue should be [d4, d8], starting on d4.
	res, err := h.PlayTracks(context.Background(), PlayTracksParams{
		PlaylistID: "pl.u-catalog1",
		StartIndex: 1,
	})
	if err != nil {
		t.Fatalf("PlayTracks(pl.u-catalog1): %v", err)
	}
	if res.State == nil || res.State.Track == nil || res.State.Track.ID != "d4" || res.State.QueueLength != 2 {
		t.Fatalf("unexpected state after catalog playlist play: %+v", res.State)
	}

	// Out-of-range start_index must return an error instead of silently succeeding.
	if _, err := h.PlayTracks(context.Background(), PlayTracksParams{
		PlaylistID: "pl.u-catalog1",
		StartIndex: 10,
	}); err == nil {
		t.Fatal("expected error for out-of-range start_index on catalog playlist")
	}

	// Failed catalog fetch must propagate error.
	hFail := &Handler{
		Player:   plyr,
		Provider: catalogPlaylistStubProvider{err: errors.New("catalog playlist not found")},
	}
	if _, err := hFail.PlayTracks(context.Background(), PlayTracksParams{PlaylistID: "pl.missing"}); err == nil {
		t.Fatal("expected error when GetCatalogPlaylistTracks fails")
	}
}
