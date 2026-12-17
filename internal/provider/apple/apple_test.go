package apple_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/provider/apple"
)

// newTestProvider creates an AppleProvider pointed at a test server.
func newTestProvider(t *testing.T, srv *httptest.Server) *apple.AppleProvider {
	t.Helper()
	cfg := &config.Config{ //nolint:gosec // G101: test credentials, not real secrets
		AppleDeveloperToken: "test-dev-token",
		AppleUserToken:      "test-user-token",
		StoreFront:          "us",
	}
	p := apple.New(cfg)
	p.SetBaseURL(srv.URL) // injected for tests
	return p
}

func newAuthedConfig() *config.Config {
	return &config.Config{
		AppleDeveloperToken: "dev",
		AppleUserToken:      "usr",
		StoreFront:          "us",
		AuthPort:            7777,
	}
}

// --- IsAuthenticated ---

func TestIsAuthenticated_BothTokensPresent(t *testing.T) {
	p := apple.New(newAuthedConfig())
	if !p.IsAuthenticated() {
		t.Error("expected authenticated, got false")
	}
}

func TestIsAuthenticated_MissingDevToken(t *testing.T) {
	cfg := newAuthedConfig()
	cfg.AppleDeveloperToken = ""
	p := apple.New(cfg)
	if p.IsAuthenticated() {
		t.Error("expected not authenticated (missing dev token)")
	}
}

func TestIsAuthenticated_MissingUserToken(t *testing.T) {
	cfg := newAuthedConfig()
	cfg.AppleUserToken = ""
	p := apple.New(cfg)
	if p.IsAuthenticated() {
		t.Error("expected not authenticated (missing user token)")
	}
}

func TestName(t *testing.T) {
	p := apple.New(newAuthedConfig())
	if p.Name() != "apple" {
		t.Errorf("Name() = %q, want %q", p.Name(), "apple")
	}
}

// --- Search ---

// searchHandler routes the two Search sub-requests by path:
//
//	/me/library/search   → libraryResp
//	/catalog/{sf}/search → catalogResp  (albums/playlists only; no songs)
func searchHandler(t *testing.T, w http.ResponseWriter, r *http.Request, libraryResp, catalogResp any) {
	t.Helper()
	if strings.Contains(r.URL.Path, "/me/library/search") {
		writeJSON(t, w, libraryResp)
	} else {
		writeJSON(t, w, catalogResp)
	}
}

func TestSearch_ReturnsTracksAlbumsPlaylists(t *testing.T) {
	// Library song comes first; catalog adds album and playlist.
	libSong := songJSON("i.Abc123", "Humble", "Kendrick Lamar", "DAMN.", 212000, "https://art/{w}x{h}.jpg")
	libResp := map[string]any{
		"results": map[string]any{
			"library-songs":     map[string]any{"data": []any{libSong}},
			"library-albums":    map[string]any{"data": []any{}},
			"library-playlists": map[string]any{"data": []any{}},
		},
	}
	catResp := map[string]any{
		"results": map[string]any{
			"songs":     map[string]any{"data": []any{}},
			"albums":    map[string]any{"data": []any{albumJSON("a1", "DAMN.", "Kendrick Lamar", 14)}},
			"playlists": map[string]any{"data": []any{playlistJSON("p1", "Hip Hop Hits", 50)}},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-dev-token" {
			t.Errorf("Authorization header = %q", r.Header.Get("Authorization"))
		}
		if r.Header.Get("Music-User-Token") != "test-user-token" {
			t.Errorf("Music-User-Token header = %q", r.Header.Get("Music-User-Token"))
		}
		searchHandler(t, w, r, libResp, catResp)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "kendrick")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}

	if len(result.Tracks) != 1 {
		t.Fatalf("Tracks: got %d, want 1", len(result.Tracks))
	}
	tk := result.Tracks[0]
	if tk.ID != "i.Abc123" {
		t.Errorf("Track.ID = %q, want i.Abc123", tk.ID)
	}
	if tk.Title != "Humble" {
		t.Errorf("Track.Title = %q", tk.Title)
	}
	if tk.Artist != "Kendrick Lamar" {
		t.Errorf("Track.Artist = %q", tk.Artist)
	}
	if tk.Duration != 212*time.Second {
		t.Errorf("Track.Duration = %v, want 212s", tk.Duration)
	}
	if tk.ArtworkURL != "https://art/300x300.jpg" {
		t.Errorf("Track.ArtworkURL = %q", tk.ArtworkURL)
	}
	if len(result.Albums) != 1 || result.Albums[0].ID != "a1" {
		t.Errorf("Albums mismatch: %+v", result.Albums)
	}
	if len(result.Playlists) != 1 || result.Playlists[0].ID != "p1" {
		t.Errorf("Playlists mismatch: %+v", result.Playlists)
	}
}

func TestSearch_CatalogTracksIncluded(t *testing.T) {
	// Catalog tracks appear when they are not already in the library.
	catSong := songJSON("999", "New Song", "New Artist", "New Album", 180000, "")
	libEmpty := map[string]any{"results": map[string]any{}}
	catResp := map[string]any{
		"results": map[string]any{
			"songs":     map[string]any{"data": []any{catSong}},
			"albums":    map[string]any{"data": []any{}},
			"playlists": map[string]any{"data": []any{}},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searchHandler(t, w, r, libEmpty, catResp)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "new song")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Tracks) != 1 || result.Tracks[0].ID != "999" {
		t.Errorf("expected catalog track 999, got %+v", result.Tracks)
	}
}

func TestSearch_UnplayableCatalogTracksDropped(t *testing.T) {
	// What the standard catalog endpoint can tell us: playParams must be
	// present (absent means radio-only, which always fails in MusicKit) and
	// kind must be "song" (excluding music videos and radio episodes).
	playable := songJSON("111", "Playable Song", "Artist A", "Album A", 200000, "")
	noPlayParams := songJSONNoPlay("222", "Radio Song", "Artist B", "Album B", 200000)
	musicVideo := songJSONKind("444", "Video Song", "Artist D", "Album D", 200000, "musicVideo")
	libEmpty := map[string]any{"results": map[string]any{}}
	catResp := map[string]any{
		"results": map[string]any{
			"songs":     map[string]any{"data": []any{playable, noPlayParams, musicVideo}},
			"albums":    map[string]any{"data": []any{}},
			"playlists": map[string]any{"data": []any{}},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searchHandler(t, w, r, libEmpty, catResp)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "song")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Tracks) != 1 || result.Tracks[0].ID != "111" {
		t.Errorf("expected only playable track 111, got %+v", result.Tracks)
	}
}

// Streamability is no longer part of the filter. Only amp-api reports it, and
// requiring a field the supported endpoint never sends is what emptied the
// queue in #93. A purchase-only or region-locked track now reaches the queue
// and fails at playback, which is how catalog album and playlist tracks have
// behaved since #82.
func TestSearch_CatalogSongWithoutAssetURLsKept(t *testing.T) {
	purchaseOnly := songJSONNoStream("333", "Buy Only Song", "Artist C", "Album C", 200000)
	libEmpty := map[string]any{"results": map[string]any{}}
	catResp := map[string]any{
		"results": map[string]any{
			"songs":     map[string]any{"data": []any{purchaseOnly}},
			"albums":    map[string]any{"data": []any{}},
			"playlists": map[string]any{"data": []any{}},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searchHandler(t, w, r, libEmpty, catResp)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "song")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Tracks) != 1 || result.Tracks[0].ID != "333" {
		t.Errorf("Tracks: got %+v, want track 333 kept despite carrying no streaming URLs", result.Tracks)
	}
}

func TestSearch_LibraryTracksOnly(t *testing.T) {
	// Library song deduplicates the same song from catalog (library wins).
	libSong := songJSON("i.AbCdEf", "Humble", "Kendrick Lamar", "DAMN.", 212000, "")
	catSong := songJSON("1234", "Humble", "Kendrick Lamar", "DAMN.", 212000, "")

	libResp := map[string]any{
		"results": map[string]any{
			"library-songs":     map[string]any{"data": []any{libSong}},
			"library-albums":    map[string]any{"data": []any{}},
			"library-playlists": map[string]any{"data": []any{}},
		},
	}
	catResp := map[string]any{
		"results": map[string]any{
			"songs":     map[string]any{"data": []any{catSong}},
			"albums":    map[string]any{"data": []any{}},
			"playlists": map[string]any{"data": []any{}},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searchHandler(t, w, r, libResp, catResp)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "humble")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Tracks) != 1 {
		t.Fatalf("Tracks: got %d, want 1 (deduped)", len(result.Tracks))
	}
	if result.Tracks[0].ID != "i.AbCdEf" {
		t.Errorf("expected library ID i.AbCdEf, got %q", result.Tracks[0].ID)
	}
}

func TestSearch_EmptyResults(t *testing.T) {
	empty := map[string]any{"results": map[string]any{}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searchHandler(t, w, r, empty, empty)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "zzznoresults")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Tracks) != 0 || len(result.Albums) != 0 || len(result.Playlists) != 0 {
		t.Errorf("expected empty result, got %+v", result)
	}
}

func TestSearch_PartialFailureRecordedAsWarning(t *testing.T) {
	// One failing leg must not look like an empty catalog. When the catalog-song
	// search fails but the library and album/playlist legs succeed, Search still
	// returns the library results — and must say the result is incomplete.
	libSong := songJSON("i.AbCdEf", "Humble", "Kendrick Lamar", "DAMN.", 212000, "")
	libResp := map[string]any{
		"results": map[string]any{
			"library-songs":     map[string]any{"data": []any{libSong}},
			"library-playlists": map[string]any{"data": []any{}},
		},
	}
	empty := map[string]any{"results": map[string]any{}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/me/library/search"):
			writeJSON(t, w, libResp)
		case r.URL.Query().Get("types") == "songs":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			writeJSON(t, w, empty)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "humble")
	if err != nil {
		t.Fatalf("Search: got error %v, want nil (two legs succeeded)", err)
	}
	if len(result.Tracks) != 1 || result.Tracks[0].ID != "i.AbCdEf" {
		t.Errorf("Tracks: got %+v, want the library song", result.Tracks)
	}
	if len(result.Warnings) != 1 {
		t.Fatalf("Warnings: got %d (%v), want 1", len(result.Warnings), result.Warnings)
	}
	if !strings.Contains(result.Warnings[0], "catalog song search") {
		t.Errorf("Warnings[0] = %q, want it to name the catalog song search", result.Warnings[0])
	}
}

func TestSearch_NoWarningsWhenAllLegsSucceed(t *testing.T) {
	empty := map[string]any{"results": map[string]any{}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searchHandler(t, w, r, empty, empty)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "zzznoresults")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Warnings) != 0 {
		t.Errorf("Warnings: got %v, want none — an empty result is not a failure", result.Warnings)
	}
}

// The catalog songs leg goes to the supported host, unconditionally and on the
// first attempt. amp-api answered it until #118 demoted it to a fallback; it
// spent months 401ing token pairs the supported endpoints accept, and each
// rejection left discovery refilling from the user's library alone. There is
// no retry left to hide that, so the request must not ask for
// extendedAssetUrls, and a 401 must surface as a warning rather than silently
// producing an empty songs leg.
func TestSearch_CatalogSongsUseTheSupportedHost(t *testing.T) {
	song := songJSONNoStream("777", "Catalog Song", "Artist", "Album", 210000)
	empty := map[string]any{"results": map[string]any{}}

	var songCalls, extendCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "extend=extendedAssetUrls") {
			extendCalls.Add(1)
		}
		switch {
		case strings.Contains(r.URL.Path, "/me/library/search"):
			writeJSON(t, w, empty)
		case r.URL.Query().Get("types") != "songs":
			writeJSON(t, w, empty) // albums/playlists leg
		default:
			songCalls.Add(1)
			writeJSON(t, w, map[string]any{"results": map[string]any{
				"songs": map[string]any{"data": []any{song}},
			}})
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "catalog song")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if got := songCalls.Load(); got != 1 {
		t.Errorf("catalog song calls: got %d, want exactly 1", got)
	}
	if got := extendCalls.Load(); got != 0 {
		t.Errorf("extend=extendedAssetUrls calls: got %d, want 0", got)
	}
	if len(result.Tracks) != 1 || result.Tracks[0].ID != "777" {
		t.Fatalf("Tracks: got %+v, want the catalog track 777", result.Tracks)
	}
	if len(result.Warnings) != 0 {
		t.Errorf("Warnings: got %v, want none", result.Warnings)
	}
}

func TestSearch_CatalogSongRejectionWarnsInsteadOfSilentlyEmptying(t *testing.T) {
	empty := map[string]any{"results": map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/me/library/search"):
			writeJSON(t, w, empty)
		case r.URL.Query().Get("types") != "songs":
			writeJSON(t, w, empty)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "song")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Tracks) != 0 {
		t.Errorf("Tracks: got %+v, want none", result.Tracks)
	}
	if len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "catalog song search") {
		t.Errorf("Warnings: got %v, want one naming the catalog song search", result.Warnings)
	}
}

func TestSearch_QueryEncoded(t *testing.T) {
	// Search fans its catalog requests out across goroutines, so the handler
	// runs concurrently and the request log needs a lock.
	var (
		mu      sync.Mutex
		gotURLs []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotURLs = append(gotURLs, r.URL.RawQuery)
		mu.Unlock()
		writeJSON(t, w, map[string]any{"results": map[string]any{}})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, _ = p.Search(context.Background(), "lofi hip hop")

	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, q := range gotURLs {
		if containsStr(q, "lofi+hip+hop") || containsStr(q, "lofi%20hip%20hop") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("query not encoded correctly in any request: %v", gotURLs)
	}
}

func TestSearch_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, err := p.Search(context.Background(), "test")
	if err == nil {
		t.Fatal("expected error for HTTP 401, got nil")
	}
	if !strings.Contains(err.Error(), "Re-run `vibez login`") {
		t.Fatalf("expected actionable auth guidance, got %q", err)
	}
}

func TestSearch_ContextCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		writeJSON(t, w, map[string]any{"results": map[string]any{}})
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	p := newTestProvider(t, srv)
	_, err := p.Search(ctx, "test")
	if err == nil {
		t.Fatal("expected error for cancelled context")
	}
}

// --- GetLibraryTracks ---

func TestGetLibraryTracks_SinglePage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{
			"data": []any{
				songJSON("10", "Song A", "Artist A", "Album A", 180000, ""),
				songJSON("11", "Song B", "Artist B", "Album B", 200000, ""),
			},
			"next": "",
		})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetLibraryTracks(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryTracks: %v", err)
	}
	if len(tracks) != 2 {
		t.Fatalf("got %d tracks, want 2", len(tracks))
	}
	if tracks[0].Title != "Song A" {
		t.Errorf("tracks[0].Title = %q", tracks[0].Title)
	}
}

func TestGetLibraryTracks_AlbumPosition(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		song := songJSON("i.1", "Evil", "Interpol", "Antics", 216000, "")
		attrs := song["attributes"].(map[string]any)
		attrs["discNumber"] = 1
		attrs["trackNumber"] = 2
		writeJSON(t, w, map[string]any{"data": []any{song}, "next": ""})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetLibraryTracks(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryTracks: %v", err)
	}
	if len(tracks) != 1 {
		t.Fatalf("got %d tracks, want 1", len(tracks))
	}
	if tracks[0].DiscNumber != 1 || tracks[0].TrackNumber != 2 {
		t.Errorf("disc/track = %d/%d, want 1/2", tracks[0].DiscNumber, tracks[0].TrackNumber)
	}
}

func TestGetLibraryTracks_Pagination(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1:
			writeJSON(t, w, map[string]any{
				"data": []any{songJSON("1", "Track 1", "Art", "Alb", 100000, "")},
				"next": "/me/library/songs?limit=100&offset=100",
			})
		case 2:
			writeJSON(t, w, map[string]any{
				"data": []any{songJSON("2", "Track 2", "Art", "Alb", 100000, "")},
				"next": "",
			})
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetLibraryTracks(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryTracks: %v", err)
	}
	if len(tracks) != 2 {
		t.Fatalf("got %d tracks, want 2 (pagination)", len(tracks))
	}
	if calls != 2 {
		t.Errorf("expected 2 HTTP calls for pagination, got %d", calls)
	}
}

func TestGetLibraryTracks_Pagination_404OnNextPage(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1:
			writeJSON(t, w, map[string]any{
				"data": []any{songJSON("1", "Track 1", "Art", "Alb", 100000, "")},
				"next": "/me/library/songs?limit=100&offset=100",
			})
		case 2:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 Not Found"))
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetLibraryTracks(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryTracks: unexpected error: %v", err)
	}
	if len(tracks) != 1 {
		t.Fatalf("got %d tracks, want 1 (gracefully stopped on 404 next page)", len(tracks))
	}
	if calls != 2 {
		t.Errorf("expected 2 HTTP calls, got %d", calls)
	}
}

func TestGetLibraryTracks_PaginationWithV1Prefix(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if strings.Contains(r.URL.Path, "/v1/v1/") {
			t.Errorf("unexpected path with double /v1/: %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch calls {
		case 1:
			writeJSON(t, w, map[string]any{
				"data": []any{songJSON("1", "Track 1", "Art", "Alb", 100000, "")},
				"next": "/v1/me/library/songs?limit=100&offset=100",
			})
		case 2:
			writeJSON(t, w, map[string]any{
				"data": []any{songJSON("2", "Track 2", "Art", "Alb", 100000, "")},
				"next": "",
			})
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetLibraryTracks(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryTracks: %v", err)
	}
	if len(tracks) != 2 {
		t.Fatalf("got %d tracks, want 2 (pagination with v1 prefix)", len(tracks))
	}
	if calls != 2 {
		t.Errorf("expected 2 HTTP calls, got %d", calls)
	}
}

func TestGetLibraryTracks_PaginationParallel(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		val := atomic.AddInt32(&calls, 1)
		if val == 1 {
			var songs []any
			for range 100 {
				songs = append(songs, songJSON("1", "Track 1", "Art", "Alb", 100000, ""))
			}
			writeJSON(t, w, map[string]any{
				"data": songs,
				"next": "/me/library/songs?limit=100&offset=100",
				"meta": map[string]any{
					"total": 101,
				},
			})
		} else {
			if r.URL.Query().Get("offset") != "100" {
				t.Errorf("unexpected offset: %q", r.URL.Query().Get("offset"))
			}
			writeJSON(t, w, map[string]any{
				"data": []any{songJSON("2", "Track 2", "Art", "Alb", 100000, "")},
			})
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetLibraryTracks(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryTracks: %v", err)
	}
	if len(tracks) != 101 {
		t.Fatalf("got %d tracks, want 101", len(tracks))
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Errorf("expected 2 HTTP calls, got %d", calls)
	}
}

// --- GetLibraryPlaylists ---

func TestGetLibraryPlaylists(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{
			"data": []any{
				playlistJSON("pl1", "Favorites", 10),
				playlistJSON("pl2", "Workout", 25),
			},
			"next": "",
		})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	lists, err := p.GetLibraryPlaylists(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryPlaylists: %v", err)
	}
	if len(lists) != 2 {
		t.Fatalf("got %d playlists, want 2", len(lists))
	}
	if lists[0].Name != "Favorites" {
		t.Errorf("Name = %q", lists[0].Name)
	}
	if lists[1].TrackCount != 25 {
		t.Errorf("TrackCount = %d", lists[1].TrackCount)
	}
}

func TestGetLibraryPlaylists_PaginationParallel(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		val := atomic.AddInt32(&calls, 1)
		if val == 1 {
			var playlists []any
			for range 100 {
				playlists = append(playlists, playlistJSON("pl", "Workout", 25))
			}
			writeJSON(t, w, map[string]any{
				"data": playlists,
				"next": "/me/library/playlists?limit=100&offset=100",
				"meta": map[string]any{
					"total": 101,
				},
			})
		} else {
			if r.URL.Query().Get("offset") != "100" {
				t.Errorf("unexpected offset: %q", r.URL.Query().Get("offset"))
			}
			writeJSON(t, w, map[string]any{
				"data": []any{playlistJSON("pl2", "Another", 10)},
			})
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	lists, err := p.GetLibraryPlaylists(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryPlaylists: %v", err)
	}
	if len(lists) != 102 {
		t.Fatalf("got %d playlists, want 102", len(lists))
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Errorf("expected 2 HTTP calls, got %d", calls)
	}
}

// --- GetPlaylistTracks ---

func TestGetPlaylistTracks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !containsStr(r.URL.Path, "pl-abc") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		writeJSON(t, w, map[string]any{
			"data": []any{
				songJSON("s1", "Playlist Track", "Some Artist", "Some Album", 240000, ""),
			},
			"next": "",
		})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetPlaylistTracks(context.Background(), "pl-abc")
	if err != nil {
		t.Fatalf("GetPlaylistTracks: %v", err)
	}
	if len(tracks) != 1 {
		t.Fatalf("got %d tracks, want 1", len(tracks))
	}
	if tracks[0].Title != "Playlist Track" {
		t.Errorf("Title = %q", tracks[0].Title)
	}
}

func TestGetPlaylistTracks_Pagination_404OnNextPage(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1:
			writeJSON(t, w, map[string]any{
				"data": []any{songJSON("1", "Track 1", "Art", "Alb", 100000, "")},
				"next": "/me/library/playlists/pl-abc/tracks?limit=100&offset=100",
			})
		case 2:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 Not Found"))
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetPlaylistTracks(context.Background(), "pl-abc")
	if err != nil {
		t.Fatalf("GetPlaylistTracks: unexpected error: %v", err)
	}
	if len(tracks) != 1 {
		t.Fatalf("got %d tracks, want 1 (gracefully stopped on 404 next page)", len(tracks))
	}
}

// --- GetAlbumTracks ---

func TestGetAlbumTracks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{
			"data": []any{
				songJSON("a1", "Album Track 1", "Artist", "Album", 200000, ""),
				songJSON("a2", "Album Track 2", "Artist", "Album", 220000, ""),
			},
		})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetAlbumTracks(context.Background(), "alb-xyz")
	if err != nil {
		t.Fatalf("GetAlbumTracks: %v", err)
	}
	if len(tracks) != 2 {
		t.Fatalf("got %d tracks, want 2", len(tracks))
	}
}

// --- Track preview URL ---

func TestSearch_TrackPreviewURL(t *testing.T) {
	// PreviewURL must be preserved for library songs.
	libSong := map[string]any{
		"id": "i.preview99",
		"attributes": map[string]any{
			"name":             "Test Song",
			"artistName":       "Test Artist",
			"albumName":        "Test Album",
			"durationInMillis": 180000,
			"artwork":          map[string]any{"url": "", "width": 300, "height": 300},
			"previews": []any{
				map[string]any{"url": "https://preview.example.com/song.m4a"},
			},
			"genreNames": []string{"pop"},
		},
	}
	libResp := map[string]any{
		"results": map[string]any{
			"library-songs":     map[string]any{"data": []any{libSong}},
			"library-albums":    map[string]any{"data": []any{}},
			"library-playlists": map[string]any{"data": []any{}},
		},
	}
	catEmpty := map[string]any{"results": map[string]any{}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		searchHandler(t, w, r, libResp, catEmpty)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "test")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Tracks) == 0 {
		t.Fatal("no tracks returned")
	}
	if result.Tracks[0].PreviewURL != "https://preview.example.com/song.m4a" {
		t.Errorf("PreviewURL = %q", result.Tracks[0].PreviewURL)
	}
}

// --- helpers ---

func songJSON(id, name, artist, album string, durationMs int, artURL string) map[string]any {
	return map[string]any{
		"id": id,
		"attributes": map[string]any{
			"name":             name,
			"artistName":       artist,
			"albumName":        album,
			"durationInMillis": durationMs,
			"artwork":          map[string]any{"url": artURL, "width": 300, "height": 300},
			"previews":         []any{},
			"genreNames":       []string{},
			// playParams with kind "song" is the whole playability contract
			// the standard catalog endpoint can report.
			"playParams": map[string]any{"id": id, "kind": "song"},
		},
	}
}

// songJSONKind produces a catalog song fixture whose playParams carry a kind
// other than "song" (music video, radio episode), which Search drops.
func songJSONKind(id, name, artist, album string, durationMs int, kind string) map[string]any {
	s := songJSON(id, name, artist, album, durationMs, "")
	s["attributes"].(map[string]any)["playParams"] = map[string]any{"id": id, "kind": kind}
	return s
}

// songJSONNoPlay produces a catalog song fixture without playParams (radio-only / unplayable).
func songJSONNoPlay(id, name, artist, album string, durationMs int) map[string]any {
	return map[string]any{
		"id": id,
		"attributes": map[string]any{
			"name":             name,
			"artistName":       artist,
			"albumName":        album,
			"durationInMillis": durationMs,
			"artwork":          map[string]any{"url": "", "width": 300, "height": 300},
			"previews":         []any{},
			"genreNames":       []string{},
			// no playParams — filtered out by Search()
		},
	}
}

// songJSONNoStream produces a catalog song with playParams but an explicit
// empty extendedAssetUrls, the shape of a purchase-only or region-locked
// track. Search no longer reads that field (the standard catalog endpoint does
// not send it), so this is kept only to prove such a song now survives the
// filter rather than being dropped for a field vibez cannot see.
func songJSONNoStream(id, name, artist, album string, durationMs int) map[string]any {
	s := songJSON(id, name, artist, album, durationMs, "")
	s["attributes"].(map[string]any)["extendedAssetUrls"] = map[string]any{}
	return s
}

func albumJSON(id, name, artist string, trackCount int) map[string]any {
	return map[string]any{
		"id": id,
		"attributes": map[string]any{
			"name":       name,
			"artistName": artist,
			"trackCount": trackCount,
			"artwork":    map[string]any{"url": "", "width": 300, "height": 300},
		},
	}
}

func playlistJSON(id, name string, trackCount int) map[string]any {
	return map[string]any{
		"id": id,
		"attributes": map[string]any{
			"name":       name,
			"trackCount": trackCount,
			"artwork":    map[string]any{"url": "", "width": 300, "height": 300},
		},
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("writeJSON: %v", err)
	}
}

func containsStr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 ||
		func() bool {
			for i := 0; i <= len(s)-len(sub); i++ {
				if s[i:i+len(sub)] == sub {
					return true
				}
			}
			return false
		}())
}

// --- Error path tests ---

func TestGetLibraryTracks_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, err := p.GetLibraryTracks(context.Background())
	if err == nil {
		t.Fatal("expected error for HTTP 500, got nil")
	}
}

func TestGetLibraryTracks_EmptyLibrary404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":404,"message":"HTTP 404 Not Found"}`, http.StatusNotFound)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetLibraryTracks(context.Background())
	if err != nil {
		t.Fatalf("expected nil error on 404 Not Found, got: %v", err)
	}
	if len(tracks) != 0 {
		t.Errorf("expected 0 tracks, got %d", len(tracks))
	}
}

func TestGetLibraryPlaylists_EmptyLibrary404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":404,"message":"HTTP 404 Not Found"}`, http.StatusNotFound)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	playlists, err := p.GetLibraryPlaylists(context.Background())
	if err != nil {
		t.Fatalf("expected nil error on 404 Not Found, got: %v", err)
	}
	if len(playlists) != 1 || playlists[0].ID != "vibez:favorites" {
		t.Errorf("expected exactly 1 playlist (Favorites), got: %+v", playlists)
	}
}

func TestGetLibraryPlaylists_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, err := p.GetLibraryPlaylists(context.Background())
	if err == nil {
		t.Fatal("expected error for HTTP 403, got nil")
	}
}

func TestGetLibraryTracks_HTTPUnauthorizedHasGuidance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, err := p.GetLibraryTracks(context.Background())
	if err == nil {
		t.Fatal("expected error for HTTP 401, got nil")
	}
	if !strings.Contains(err.Error(), "refresh apple_developer_token") {
		t.Fatalf("expected developer token guidance, got %q", err)
	}
}

func TestGetPlaylistTracks_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, err := p.GetPlaylistTracks(context.Background(), "pl-id")
	if err == nil {
		t.Fatal("expected error for HTTP 404, got nil")
	}
}

func TestGetPlaylistTracks_FallbackToIncludeTracksOn404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/me/library/playlists/pl-id/tracks":
			http.Error(w, "not found", http.StatusNotFound)
		case "/me/library/playlists/pl-id":
			if r.URL.Query().Get("include") != "tracks" {
				t.Fatalf("include query = %q", r.URL.Query().Get("include"))
			}
			writeJSON(t, w, map[string]any{"data": []any{map[string]any{
				"id":            "pl-id",
				"attributes":    map[string]any{"name": "Mix", "trackCount": 1, "artwork": map[string]any{"url": "", "width": 300, "height": 300}},
				"relationships": map[string]any{"tracks": map[string]any{"data": []any{songJSON("s1", "Playlist Track", "Some Artist", "Some Album", 240000, "")}}},
			}}})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetPlaylistTracks(context.Background(), "pl-id")
	if err != nil {
		t.Fatalf("GetPlaylistTracks fallback: %v", err)
	}
	if len(tracks) != 1 || tracks[0].Title != "Playlist Track" {
		t.Fatalf("tracks = %+v", tracks)
	}
}

func TestGetAlbumTracks_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, err := p.GetAlbumTracks(context.Background(), "alb-id")
	if err == nil {
		t.Fatal("expected error for HTTP 503, got nil")
	}
}

func TestSearch_NoResultsKey(t *testing.T) {
	// Valid JSON but no recognized keys — both endpoints return empty objects.
	empty := map[string]any{"results": map[string]any{}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, empty)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	result, err := p.Search(context.Background(), "test")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(result.Tracks) != 0 || len(result.Albums) != 0 || len(result.Playlists) != 0 {
		t.Errorf("expected empty result, got %+v", result)
	}
}

// --- CreatePlaylist ---

func TestCreatePlaylist_Success(t *testing.T) {
	resp := map[string]any{
		"data": []any{
			map[string]any{
				"id": "p.NewPlaylist123",
				"attributes": map[string]any{
					"name":       "My New Playlist",
					"trackCount": 2,
					"artwork":    map[string]any{"url": "", "width": 300, "height": 300},
				},
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if !strings.Contains(r.URL.Path, "library/playlists") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusCreated)
		writeJSON(t, w, resp)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	pl, err := p.CreatePlaylist(context.Background(), "My New Playlist", []string{"111", "222"})
	if err != nil {
		t.Fatalf("CreatePlaylist: %v", err)
	}
	if pl.ID != "p.NewPlaylist123" {
		t.Errorf("ID = %q, want %q", pl.ID, "p.NewPlaylist123")
	}
	if pl.Name != "My New Playlist" {
		t.Errorf("Name = %q, want %q", pl.Name, "My New Playlist")
	}
}

func TestCreatePlaylist_EmptyResponse(t *testing.T) {
	// API returns 201 with empty data array — should succeed with Name only.
	resp := map[string]any{"data": []any{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		writeJSON(t, w, resp)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	pl, err := p.CreatePlaylist(context.Background(), "Empty Body Playlist", []string{})
	if err != nil {
		t.Fatalf("CreatePlaylist(empty body): %v", err)
	}
	if pl.Name != "Empty Body Playlist" {
		t.Errorf("Name = %q, want %q", pl.Name, "Empty Body Playlist")
	}
}

func TestCreatePlaylist_LibraryTrackIDs(t *testing.T) {
	// Library IDs (i. prefix) should use "library-songs" type.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		writeJSON(t, w, map[string]any{"data": []any{}})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, err := p.CreatePlaylist(context.Background(), "Library Playlist", []string{"i.Abc123", "456"})
	if err != nil {
		t.Fatalf("CreatePlaylist(library IDs): %v", err)
	}
}

func TestCreatePlaylist_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, err := p.CreatePlaylist(context.Background(), "Failing Playlist", []string{})
	if err == nil {
		t.Error("CreatePlaylist: expected error for 500 response, got nil")
	}
}

// --- GetStationTracks ---

func TestGetStationTracks_Success(t *testing.T) {
	resp := map[string]any{
		"data": []any{
			songJSON("1001", "Related Song", "Related Artist", "Related Album", 200000, ""),
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if !strings.Contains(r.URL.Path, "stations/next-tracks/ra.500") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		if strings.TrimSpace(string(body)) != "{}" {
			t.Errorf("unexpected request body: %s", body)
		}
		writeJSON(t, w, resp)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetStationTracks(context.Background(), "500")
	if err != nil {
		t.Fatalf("GetStationTracks: %v", err)
	}
	if len(tracks) != 1 {
		t.Fatalf("tracks: got %d, want 1", len(tracks))
	}
	if tracks[0].ID != "1001" || tracks[0].Title != "Related Song" {
		t.Errorf("unexpected track: %+v", tracks[0])
	}
}

func TestGetStationTracks_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, err := p.GetStationTracks(context.Background(), "500")
	if err == nil {
		t.Error("GetStationTracks: expected error for 500 response, got nil")
	}
}

func TestGetStationTracks_Batches(t *testing.T) {
	// Apple returns ~2 tracks per next-tracks call; GetStationTracks should page
	// several times and accumulate a larger, deduped batch.
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		n := calls.Add(1)
		writeJSON(t, w, map[string]any{"data": []any{
			songJSON("s"+strconv.FormatInt(n*2-1, 10), "T", "A", "Al", 200000, ""),
			songJSON("s"+strconv.FormatInt(n*2, 10), "T", "A", "Al", 200000, ""),
		}})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetStationTracks(context.Background(), "500")
	if err != nil {
		t.Fatalf("GetStationTracks: %v", err)
	}
	if len(tracks) != 10 {
		t.Fatalf("expected 10 accumulated tracks, got %d (server calls=%d)", len(tracks), calls.Load())
	}
}

func TestGetStationTracks_ResolvesLibraryID(t *testing.T) {
	// A library seed ("i.XXXX") 500s at Apple, so it must be resolved to its
	// catalog id (playParams.catalogId) before seeding the station.
	var stationPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/me/library/songs/i.LIB1"):
			writeJSON(t, w, map[string]any{"data": []any{
				songJSONWithCatalog("i.LIB1", "777", "Lib Song", "Artist", "Album", 200000, ""),
			}})
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "stations/next-tracks/"):
			stationPath = r.URL.Path
			writeJSON(t, w, map[string]any{"data": []any{
				songJSON("1001", "Related", "A", "Al", 200000, ""),
			}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetStationTracks(context.Background(), "i.LIB1")
	if err != nil {
		t.Fatalf("GetStationTracks: %v", err)
	}
	if !strings.Contains(stationPath, "ra.777") {
		t.Errorf("station should be seeded with resolved catalog id ra.777, got path %q", stationPath)
	}
	if len(tracks) == 0 {
		t.Error("expected tracks after resolving library id")
	}
}

func TestGetStationTracks_LibraryNoCatalog(t *testing.T) {
	// A library song with no catalog equivalent has no per-song station: error
	// out cleanly instead of seeding with a doomed library id.
	var stationCalled atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "stations/next-tracks/") {
			stationCalled.Store(true)
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/me/library/songs/") {
			writeJSON(t, w, map[string]any{"data": []any{
				songJSON("i.LIB2", "Uploaded", "Artist", "Album", 200000, ""), // no catalogId
			}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	if _, err := p.GetStationTracks(context.Background(), "i.LIB2"); err == nil {
		t.Error("expected error for library song with no catalog equivalent")
	}
	if stationCalled.Load() {
		t.Error("should not hit the station endpoint when the catalog id cannot be resolved")
	}
}

// --- SetSongRating ---

func TestSetSongRating_LoveSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			// Add to library request.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method == http.MethodPut {
			// Rating PUT request.
			if !strings.Contains(r.URL.Path, "ratings/songs") {
				t.Errorf("unexpected PUT path: %s", r.URL.Path)
			}
			w.WriteHeader(http.StatusOK)
			writeJSON(t, w, map[string]any{})
			return
		}
		t.Errorf("unexpected method: %s", r.Method)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	if err := p.SetSongRating(context.Background(), "123456", provider.RatingLoved); err != nil {
		t.Fatalf("SetSongRating(RatingLoved): %v", err)
	}
}

func TestSetSongRating_ClearSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		t.Errorf("unexpected method: %s", r.Method)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	if err := p.SetSongRating(context.Background(), "123456", provider.RatingNone); err != nil {
		t.Fatalf("SetSongRating(RatingNone): %v", err)
	}
}

func TestSetSongRating_ContinuesAfterAddFailure(t *testing.T) {
	// Even if add-to-library fails (non-fatal), the rating PUT should proceed.
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusConflict) // already in library — non-fatal
			return
		}
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusOK)
			writeJSON(t, w, map[string]any{})
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	if err := p.SetSongRating(context.Background(), "abc", provider.RatingLoved); err != nil {
		t.Fatalf("SetSongRating: %v", err)
	}
	if callCount < 2 {
		t.Errorf("expected >= 2 HTTP calls (add+rate), got %d", callCount)
	}
}

func TestSetSongRating_ResolvesLibraryIDToCatalogID(t *testing.T) {
	var putPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/me/library/songs/i.LIB1":
			writeJSON(t, w, map[string]any{
				"data": []any{songJSONWithCatalog("i.LIB1", "617154366", "Get Lucky", "Daft Punk", "RAM", 248000, "")},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/me/library":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPut:
			putPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
			writeJSON(t, w, map[string]any{})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	if err := p.SetSongRating(context.Background(), "i.LIB1", provider.RatingLoved); err != nil {
		t.Fatalf("SetSongRating(i.LIB1): %v", err)
	}
	if putPath != "/me/ratings/songs/617154366" {
		t.Errorf("PUT path = %q, want /me/ratings/songs/617154366", putPath)
	}
}

func TestGetSongRating_ResolvesLibraryIDToCatalogID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/me/library/songs/i.LIB1":
			writeJSON(t, w, map[string]any{
				"data": []any{songJSONWithCatalog("i.LIB1", "617154366", "Get Lucky", "Daft Punk", "RAM", 248000, "")},
			})
		case "/me/ratings/songs/617154366":
			writeJSON(t, w, map[string]any{
				"data": []any{map[string]any{"attributes": map[string]any{"value": 1}}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	rating, err := p.GetSongRating(context.Background(), "i.LIB1")
	if err != nil {
		t.Fatalf("GetSongRating(i.LIB1): %v", err)
	}
	if rating != provider.RatingLoved {
		t.Errorf("GetSongRating(i.LIB1) = %d, want RatingLoved", rating)
	}
}

// --- GetSongRating ---

func TestGetSongRating_Loved(t *testing.T) {
	resp := map[string]any{
		"data": []any{
			map[string]any{
				"attributes": map[string]any{"value": 1},
			},
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "ratings/songs") {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		writeJSON(t, w, resp)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	rating, err := p.GetSongRating(context.Background(), "123")
	if err != nil {
		t.Fatalf("GetSongRating: %v", err)
	}
	if rating != provider.RatingLoved {
		t.Errorf("GetSongRating = %d, want RatingLoved (value=1)", rating)
	}
}

func TestGetSongRating_NotRated_404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	rating, err := p.GetSongRating(context.Background(), "123")
	if err != nil {
		t.Fatalf("GetSongRating: %v", err)
	}
	if rating != provider.RatingNone {
		t.Errorf("GetSongRating = %d for 404, want RatingNone", rating)
	}
}

func TestGetSongRating_NoContent_204(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	rating, err := p.GetSongRating(context.Background(), "123")
	if err != nil {
		t.Fatalf("GetSongRating: %v", err)
	}
	if rating != provider.RatingNone {
		t.Errorf("GetSongRating = %d for 204 NoContent, want RatingNone", rating)
	}
}

func TestGetSongRating_ServerError_ReturnsNone(t *testing.T) {
	// 500 errors are treated as "not rated" — non-fatal.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	rating, err := p.GetSongRating(context.Background(), "123")
	if err != nil {
		t.Fatalf("GetSongRating: %v", err)
	}
	if rating != provider.RatingNone {
		t.Errorf("GetSongRating = %d for 500, want RatingNone", rating)
	}
}

func TestGetSongRating_InvalidJSON_ReturnsNone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not-json"))
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	rating, err := p.GetSongRating(context.Background(), "123")
	if err != nil {
		t.Fatalf("GetSongRating: %v", err)
	}
	if rating != provider.RatingNone {
		t.Errorf("GetSongRating = %d for invalid JSON, want RatingNone", rating)
	}
}

func TestGetSongRating_Disliked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{
			"data": []any{map[string]any{"attributes": map[string]any{"value": -1}}},
		})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	rating, err := p.GetSongRating(context.Background(), "123")
	if err != nil {
		t.Fatalf("GetSongRating: %v", err)
	}
	if rating != provider.RatingDisliked {
		t.Errorf("GetSongRating = %d, want RatingDisliked (value=-1)", rating)
	}
}

func TestGetSongRating_EmptyData_ReturnsNone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{"data": []any{}})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	rating, err := p.GetSongRating(context.Background(), "123")
	if err != nil {
		t.Fatalf("GetSongRating: %v", err)
	}
	if rating != provider.RatingNone {
		t.Errorf("GetSongRating = %d for empty data, want RatingNone", rating)
	}
}

func TestSetSongRating_DislikePutsMinusOneWithoutAddingToLibrary(t *testing.T) {
	var putBody []byte
	var putPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			putPath = r.URL.Path
			putBody, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			writeJSON(t, w, map[string]any{})
		default:
			// Suggest Less must not add the song to the library (POST
			// /me/library) or delete the rating.
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	if err := p.SetSongRating(context.Background(), "123456", provider.RatingDisliked); err != nil {
		t.Fatalf("SetSongRating(RatingDisliked): %v", err)
	}
	if putPath != "/me/ratings/songs/123456" {
		t.Errorf("PUT path = %q, want /me/ratings/songs/123456", putPath)
	}
	var body struct {
		Type       string `json:"type"`
		Attributes struct {
			Value int `json:"value"`
		} `json:"attributes"`
	}
	if err := json.Unmarshal(putBody, &body); err != nil {
		t.Fatalf("PUT body %q: %v", putBody, err)
	}
	if body.Type != "ratings" || body.Attributes.Value != -1 {
		t.Errorf("PUT body = %+v, want type=ratings value=-1", body)
	}
}

func TestSetSongRating_InvalidRating(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s for invalid rating", r.Method, r.URL.Path)
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	if err := p.SetSongRating(context.Background(), "123456", provider.Rating(5)); err == nil {
		t.Error("SetSongRating(5) = nil, want error")
	}
}

func TestGetLibraryPlaylists_AddsSyntheticFavorites(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{"data": []any{playlistJSON("pl2", "Workout", 25)}, "next": ""})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	lists, err := p.GetLibraryPlaylists(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryPlaylists: %v", err)
	}
	if len(lists) != 2 || lists[0].Name != "Favorites" || !lists[0].ReadOnly {
		t.Fatalf("synthetic favorites not prepended/read-only: %+v", lists)
	}
}

func TestGetPlaylistTracks_FavoritesUsesRatings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/me/library/songs":
			writeJSON(t, w, map[string]any{"data": []any{
				songJSONWithCatalog("i.one", "cat1", "Loved", "A", "B", 1000, ""),
				songJSONWithCatalog("i.two", "cat2", "Plain", "A", "B", 1000, ""),
			}, "next": ""})
		case "/me/ratings/songs":
			if r.URL.Query().Get("ids") != "cat1,cat2" {
				t.Errorf("ids query = %q", r.URL.Query().Get("ids"))
			}
			writeJSON(t, w, map[string]any{"data": []any{map[string]any{"id": "r.cat1", "attributes": map[string]any{"value": 1}}}})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetPlaylistTracks(context.Background(), "vibez:favorites")
	if err != nil {
		t.Fatalf("GetPlaylistTracks(favorites): %v", err)
	}
	if len(tracks) != 1 || tracks[0].Title != "Loved" {
		t.Fatalf("favorites tracks = %+v", tracks)
	}
}

func TestGetPlaylistTracks_FavoritesRatingsBatchesAreBoundedParallel(t *testing.T) {
	librarySongs := make([]any, 250)
	for i := range librarySongs {
		catalogID := "cat" + strconv.Itoa(i)
		librarySongs[i] = songJSONWithCatalog("i."+catalogID, catalogID, "Song "+catalogID, "A", "B", 1000, "")
	}

	var active atomic.Int32
	var maxActive atomic.Int32
	var ratingCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/me/library/songs":
			writeJSON(t, w, map[string]any{"data": librarySongs, "next": ""})
		case "/me/ratings/songs":
			current := active.Add(1)
			for {
				maxSeen := maxActive.Load()
				if current <= maxSeen || maxActive.CompareAndSwap(maxSeen, current) {
					break
				}
			}
			ratingCalls.Add(1)
			time.Sleep(20 * time.Millisecond)
			active.Add(-1)
			writeJSON(t, w, map[string]any{"data": []any{}})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	_, err := p.GetPlaylistTracks(context.Background(), "vibez:favorites")
	if err != nil {
		t.Fatalf("GetPlaylistTracks(favorites): %v", err)
	}
	if ratingCalls.Load() != 3 {
		t.Fatalf("ratingCalls = %d, want 3", ratingCalls.Load())
	}
	if maxActive.Load() < 2 {
		t.Fatalf("ratings were not fetched in parallel, maxActive = %d", maxActive.Load())
	}
	if maxActive.Load() > 5 {
		t.Fatalf("ratings concurrency unbounded, maxActive = %d", maxActive.Load())
	}
}

func songJSONWithCatalog(id, catalogID, name, artist, album string, durationMs int, artURL string) map[string]any {
	s := songJSON(id, name, artist, album, durationMs, artURL)
	s["attributes"].(map[string]any)["playParams"] = map[string]any{"id": id, "kind": "song", "catalogId": catalogID}
	return s
}

func TestToTrack_ExtendedMetadataAndPalette(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/me/library/songs"):
			writeJSON(t, w, map[string]any{
				"data": []any{
					map[string]any{
						"id": "i.1",
						"attributes": map[string]any{
							"name":                 "Get Lucky",
							"artistName":           "Daft Punk",
							"albumName":            "Random Access Memories",
							"durationInMillis":     248000,
							"contentRating":        "explicit",
							"isAppleDigitalMaster": true,
							"releaseDate":          "2013-04-19",
							"artwork": map[string]any{
								"url":        "https://example.com/{w}x{h}.jpg",
								"width":      1500,
								"height":     1500,
								"bgColor":    "090D0E",
								"textColor1": "CDE0F2",
								"textColor2": "acc1e1",
								"textColor3": "invalid",
								"textColor4": "8b9db7",
							},
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetLibraryTracks(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryTracks: %v", err)
	}
	if len(tracks) != 1 {
		t.Fatalf("got %d tracks, want 1", len(tracks))
	}
	tr := tracks[0]
	if tr.ContentRating != "explicit" {
		t.Errorf("ContentRating = %q, want %q", tr.ContentRating, "explicit")
	}
	if !tr.IsAppleDigitalMaster {
		t.Errorf("IsAppleDigitalMaster = false, want true")
	}
	if tr.ReleaseYear() != "2013" {
		t.Errorf("ReleaseYear() = %q, want 2013", tr.ReleaseYear())
	}
	if tr.ArtworkPalette.BgColor != "#090d0e" || tr.ArtworkPalette.TextColor1 != "#cde0f2" || tr.ArtworkPalette.TextColor2 != "#acc1e1" || tr.ArtworkPalette.TextColor3 != "" || tr.ArtworkPalette.TextColor4 != "#8b9db7" {
		t.Errorf("unexpected ArtworkPalette: %+v", tr.ArtworkPalette)
	}
}

func TestGetStationTracks_DirectStationID(t *testing.T) {
	var seenPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		writeJSON(t, w, map[string]any{
			"data": []any{
				songJSON("2001", "Discovery Song", "Artist", "Album", 190000, ""),
			},
		})
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetStationTracks(context.Background(), "ra.u-04bcab05bb818ecf1abb70ff757")
	if err != nil {
		t.Fatalf("GetStationTracks(ra.u-...): %v", err)
	}
	wantSuffix := "/stations/next-tracks/ra.u-04bcab05bb818ecf1abb70ff757"
	if !strings.HasSuffix(seenPath, wantSuffix) {
		t.Fatalf("station endpoint path = %q, want suffix %q (no double ra. prefix)", seenPath, wantSuffix)
	}
	if len(tracks) != 1 || tracks[0].ID != "2001" {
		t.Fatalf("tracks = %+v, want song 2001", tracks)
	}
}

func TestGetRecommendations_IncludesStationsAndSkipsLiveStreams(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/me/recommendations?limit=10":
			writeJSON(t, w, map[string]any{
				"next": "/v1/me/recommendations?offset=10&limit=10",
				"data": []any{
					map[string]any{
						"attributes": map[string]any{
							"title": map[string]any{"stringForDisplay": "Top Picks"},
						},
						"relationships": map[string]any{
							"contents": map[string]any{
								"data": []any{
									map[string]any{
										"id":   "alb-1",
										"type": "albums",
										"attributes": map[string]any{
											"name":       "Album One",
											"artistName": "Artist A",
										},
									},
									map[string]any{
										"id":   "../evil",
										"type": "stations",
										"attributes": map[string]any{
											"name": "Bad ID Station",
										},
									},
								},
							},
						},
					},
				},
			})
		case "/me/recommendations?offset=10&limit=10":
			writeJSON(t, w, map[string]any{
				"data": []any{
					map[string]any{
						"attributes": map[string]any{
							"title": map[string]any{"stringForDisplay": "Stations for You"},
						},
						"relationships": map[string]any{
							"contents": map[string]any{
								"data": []any{
									map[string]any{
										"id":   "ra.u-personal-1",
										"type": "stations",
										"attributes": map[string]any{
											"name":   "Simone's Station",
											"isLive": false,
										},
									},
									map[string]any{
										"id":   "ra.discovery-1",
										"type": "stations",
										"attributes": map[string]any{
											"name":   "Discovery Station",
											"isLive": false,
											"editorialNotes": map[string]any{
												"short": "New music picked for you\x1b[31m",
											},
										},
									},
									map[string]any{
										"id":   "ra.live-1",
										"type": "stations",
										"attributes": map[string]any{
											"name":   "Apple Music 1",
											"isLive": true,
										},
									},
								},
							},
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	groups, err := p.GetRecommendations(context.Background())
	if err != nil {
		t.Fatalf("GetRecommendations: %v", err)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %d (%+v), want 2", len(groups), groups)
	}
	if groups[1].Title != "Stations for You" {
		t.Fatalf("groups[1].Title = %q, want %q", groups[1].Title, "Stations for You")
	}
	if len(groups[1].Items) != 2 {
		t.Fatalf("station items = %d (%+v), want 2 (live stream skipped)", len(groups[1].Items), groups[1].Items)
	}
	personal := groups[1].Items[0]
	if personal.Kind != "station" || personal.ID != "ra.u-personal-1" || personal.Subtitle != "" {
		t.Fatalf("unexpected personal station item: %+v", personal)
	}
	discovery := groups[1].Items[1]
	if discovery.Kind != "station" || discovery.ID != "ra.discovery-1" || strings.Contains(discovery.Subtitle, "\x1b") {
		t.Fatalf("unexpected discovery station item: %+v", discovery)
	}
}

func TestGetRecommendations_StopsPaginatingOnceStationsFound(t *testing.T) {
	page2Requested := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/me/recommendations?limit=10":
			writeJSON(t, w, map[string]any{
				"next": "/v1/me/recommendations?offset=10&limit=10",
				"data": []any{
					map[string]any{
						"attributes": map[string]any{
							"title": map[string]any{"stringForDisplay": "Stations for You"},
						},
						"relationships": map[string]any{
							"contents": map[string]any{
								"data": []any{
									map[string]any{
										"id":   "ra.u-page1",
										"type": "stations",
										"attributes": map[string]any{
											"name":   "My Station",
											"isLive": false,
										},
									},
								},
							},
						},
					},
				},
			})
		case "/me/recommendations?offset=10&limit=10":
			page2Requested = true
			writeJSON(t, w, map[string]any{"data": []any{}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	groups, warnings, err := p.GetRecommendationsWithWarnings(context.Background())
	if err != nil {
		t.Fatalf("GetRecommendationsWithWarnings: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if page2Requested {
		t.Fatal("expected pagination to stop after page 1 already contained stations")
	}
	if len(groups) != 1 || groups[0].Items[0].ID != "ra.u-page1" {
		t.Fatalf("groups = %+v, want page 1 station group", groups)
	}
}

func TestGetRecommendations_PersonalStationFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/me/recommendations?limit=10":
			writeJSON(t, w, map[string]any{
				"data": []any{
					map[string]any{
						"attributes": map[string]any{
							"title": map[string]any{"stringForDisplay": "Albums"},
						},
						"relationships": map[string]any{
							"contents": map[string]any{
								"data": []any{
									map[string]any{
										"id":   "alb-1",
										"type": "albums",
										"attributes": map[string]any{
											"name":       "Album",
											"artistName": "Artist",
										},
									},
								},
							},
						},
					},
				},
			})
		case "/catalog/us/stations?filter[identity]=personal":
			writeJSON(t, w, map[string]any{
				"data": []any{
					map[string]any{
						"id":   "ra.u-fallback",
						"type": "stations",
						"attributes": map[string]any{
							"name":   "My Station",
							"isLive": false,
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	groups, err := p.GetRecommendations(context.Background())
	if err != nil {
		t.Fatalf("GetRecommendations: %v", err)
	}
	if len(groups) != 2 || groups[1].Title != "Stations for You" {
		t.Fatalf("groups = %+v, want personal station fallback group", groups)
	}
	if got := groups[1].Items[0]; got.Kind != "station" || got.ID != "ra.u-fallback" || got.Title != "My Station" || got.Subtitle != "" {
		t.Fatalf("fallback item = %+v", got)
	}
}

func TestGetRecommendationsWithWarnings_LogsPersonalStationFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/me/recommendations?limit=10":
			writeJSON(t, w, map[string]any{
				"data": []any{
					map[string]any{
						"attributes": map[string]any{
							"title": map[string]any{"stringForDisplay": "Albums"},
						},
						"relationships": map[string]any{
							"contents": map[string]any{
								"data": []any{
									map[string]any{
										"id":         "alb-1",
										"type":       "albums",
										"attributes": map[string]any{"name": "Album", "artistName": "Artist"},
									},
								},
							},
						},
					},
				},
			})
		case "/catalog/us/stations?filter[identity]=personal":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	groups, warnings, err := p.GetRecommendationsWithWarnings(context.Background())
	if err != nil {
		t.Fatalf("GetRecommendationsWithWarnings: %v", err)
	}
	if len(groups) != 1 {
		t.Fatalf("groups = %+v, want 1 album group", groups)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "personal station fallback:") {
		t.Fatalf("warnings = %v, want personal station fallback error warning", warnings)
	}
}

// A re-issued release gets new song IDs; the replacement is the equivalent
// whose length matches the library copy, never a longer or shorter cut (#297).
func TestEquivalentCatalogSongID(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/me/library/songs/i.lib" {
			writeJSON(t, w, map[string]any{"data": []any{
				map[string]any{"id": "i.lib", "attributes": map[string]any{"durationInMillis": 199000}},
			}})
			return
		}
		if r.URL.Path != "/catalog/us/songs" {
			http.NotFound(w, r)
			return
		}
		gotQuery = r.URL.Query().Get("filter[equivalents]")
		song := func(id string, ms int, kind string) map[string]any {
			attrs := map[string]any{"durationInMillis": ms}
			if kind != "" {
				attrs["playParams"] = map[string]any{"id": id, "kind": kind}
			}
			return map[string]any{"id": id, "attributes": attrs}
		}
		writeJSON(t, w, map[string]any{"data": []any{
			song("old", 200000, "song"),
			song("extended", 380000, "song"),
			song("unplayable", 200000, ""),      // no playParams: radio-only
			song("video", 200000, "musicVideo"), // not a song
			song("nolength", 0, "song"),         // must not match a short track
			song("near", 204000, "song"),        // inside the slack, but further off
			song("remaster", 200500, "song"),
		}})
	}))
	defer srv.Close()
	p := newTestProvider(t, srv)
	ctx := context.Background()

	// Exact-length candidates that cannot play are skipped, and the closest
	// playable one wins although near comes first.
	got, err := p.EquivalentCatalogSongID(ctx, "i.lib", "old", 200*time.Second, "")
	if err != nil || got != "remaster" {
		t.Fatalf("EquivalentCatalogSongID = %q, %v; want remaster", got, err)
	}
	if gotQuery != "old" {
		t.Errorf("filter[equivalents] = %q, want old", gotQuery)
	}
	if got, err := p.EquivalentCatalogSongID(ctx, "i.lib", "old", 100*time.Second, ""); err == nil {
		t.Errorf("no candidate near 100s, got %q", got)
	}
	// Only the length-less song is within 5s of a 3s track; it must not match.
	if got, err := p.EquivalentCatalogSongID(ctx, "i.lib", "old", 3*time.Second, ""); err == nil {
		t.Errorf("a song with no length matched a 3s track: %q", got)
	}
	// remaster above came after near and still won; here near is closer.
	if got, err := p.EquivalentCatalogSongID(ctx, "i.lib", "old", 204*time.Second, ""); err != nil || got != "near" {
		t.Errorf("want near for 204s, got %q, %v", got, err)
	}
	// Queued by ID alone: the library copy supplies the length.
	if got, err := p.EquivalentCatalogSongID(ctx, "i.lib", "old", 0, ""); err != nil || got != "remaster" {
		t.Errorf("length from library: got %q, %v; want remaster", got, err)
	}
	if got, err := p.EquivalentCatalogSongID(ctx, "i.gone", "old", 0, ""); err == nil {
		t.Errorf("no length anywhere must not pick a replacement, got %q", got)
	}
}

func TestEquivalentCatalogSongID_PrefersMatchingContentRating(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/me/library/songs/i.exp" {
			writeJSON(t, w, map[string]any{"data": []any{
				map[string]any{"id": "i.exp", "attributes": map[string]any{
					"durationInMillis": 200000,
					"contentRating":    "explicit",
				}},
			}})
			return
		}
		if r.URL.Path != "/catalog/us/songs" {
			http.NotFound(w, r)
			return
		}
		song := func(id string, ms int, rating string) map[string]any {
			attrs := map[string]any{
				"durationInMillis": ms,
				"playParams":       map[string]any{"id": id, "kind": "song"},
			}
			if rating != "" {
				attrs["contentRating"] = rating
			}
			return map[string]any{"id": id, "attributes": attrs}
		}
		writeJSON(t, w, map[string]any{"data": []any{
			song("clean-exact", 200000, "clean"),
			song("explicit-near", 200400, "explicit"),
		}})
	}))
	defer srv.Close()
	p := newTestProvider(t, srv)
	ctx := t.Context()

	// Explicit library copy must not be swapped for a clean cut even if clean
	// is marginally closer in duration.
	got, err := p.EquivalentCatalogSongID(ctx, "i.exp", "old", 200*time.Second, "explicit")
	if err != nil || got != "explicit-near" {
		t.Fatalf("explicit preference = %q, %v; want explicit-near", got, err)
	}
	// Bare library ID fetches both length and contentRating from /me/library/songs.
	got, err = p.EquivalentCatalogSongID(ctx, "i.exp", "old", 0, "")
	if err != nil || got != "explicit-near" {
		t.Fatalf("bare library explicit preference = %q, %v; want explicit-near", got, err)
	}
	// Clean preference picks the clean edition.
	got, err = p.EquivalentCatalogSongID(ctx, "i.exp", "old", 200*time.Second, "clean")
	if err != nil || got != "clean-exact" {
		t.Fatalf("clean preference = %q, %v; want clean-exact", got, err)
	}
}
