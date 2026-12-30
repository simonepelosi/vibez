package tui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/tui/art"
)

type covMdlCollectionProvider struct {
	mockProvider
	createPlaylistErr error
	albumTracks       []provider.Track
	libPlaylistTracks []provider.Track
	catPlaylistTracks []provider.Track
	stationErr        error
}

func (p *covMdlCollectionProvider) CreatePlaylist(_ context.Context, _ string, _ []string) (provider.Playlist, error) {
	return provider.Playlist{}, p.createPlaylistErr
}

func (p *covMdlCollectionProvider) GetAlbumTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return p.albumTracks, nil
}

func (p *covMdlCollectionProvider) GetPlaylistTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return p.libPlaylistTracks, nil
}

func (p *covMdlCollectionProvider) GetCatalogPlaylistTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return p.catPlaylistTracks, nil
}

func (p *covMdlCollectionProvider) GetStationTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return nil, p.stationErr
}

func TestCovModelAsyncFetchesAndArtwork(t *testing.T) {
	prov := &covMdlCollectionProvider{
		createPlaylistErr: errors.New("create boom"),
		albumTracks:       []provider.Track{{ID: "a1", Title: "Alb 1", Artist: "A"}},
		libPlaylistTracks: []provider.Track{{ID: "lp1", Title: "LibPL 1", Artist: "A"}},
		catPlaylistTracks: []provider.Track{{ID: "cp1", Title: "CatPL 1", Artist: "A"}},
		stationErr:        errors.New("station boom"),
	}
	m := New(testCfg(), prov, newMockPlayer(), Options{})

	// createPlaylistCmd error branch.
	msg := m.createPlaylistCmd("Mix", []string{"t1"})()
	if em, ok := msg.(errMsg); !ok || em.err == nil {
		t.Fatalf("createPlaylistCmd err = %#v", msg)
	}

	// putCachedArtwork: empty/nil guard, nil map init, existing entry update.
	m.putCachedArtwork("", covMdlSolidImg())
	m.putCachedArtwork("https://example.com/a.jpg", nil)
	m.artworkLRU = nil
	m.artworkLRUOrder = nil
	img := covMdlSolidImg()
	m.putCachedArtwork("https://example.com/a.jpg", img)
	m.putCachedArtwork("https://example.com/a.jpg", img)
	if len(m.artworkLRU) != 1 {
		t.Fatalf("artworkLRU len = %d, want 1", len(m.artworkLRU))
	}

	// nextQueuedTrack when current is last / not found.
	t1 := provider.Track{ID: "t1", Title: "One", Artist: "A", ArtworkURL: "u1"}
	t2 := provider.Track{ID: "t2", Title: "Two", Artist: "A", ArtworkURL: "u2"}
	m.queueTracks = []provider.Track{t1, t2}
	if got := m.nextQueuedTrack(&t2); got != nil {
		t.Fatalf("nextQueuedTrack(last) = %v, want nil", got)
	}

	// prefetchNextArtworkCmd: nil/no color, already cached, HTTP ok, HTTP fail.
	if cmd := m.prefetchNextArtworkCmd(nil); cmd != nil {
		t.Fatal("prefetchNextArtworkCmd(nil) should be nil")
	}
	m.supportsArtColor = func() bool { return true }
	m.putCachedArtwork("u2", img)
	if cmd := m.prefetchNextArtworkCmd(&t1); cmd != nil {
		t.Fatal("prefetchNextArtworkCmd(already cached) should be nil")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			http.Error(w, "nope", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testArtworkPNG(t))
	}))
	defer srv.Close()
	m.artHTTP = srv.Client()

	m.queueTracks = []provider.Track{
		{ID: "p1", Title: "One", Artist: "A", ArtworkURL: srv.URL + "/a.png"},
		{ID: "p2", Title: "Two", Artist: "A", ArtworkURL: srv.URL + "/ok.png"},
	}
	pfOk := m.prefetchNextArtworkCmd(&m.queueTracks[0])
	if pfOk == nil {
		t.Fatal("expected prefetch cmd for ok url")
	}
	if _, ok := pfOk().(artworkPrefetchMsg); !ok {
		t.Fatal("expected artworkPrefetchMsg")
	}

	m.queueTracks[1].ArtworkURL = srv.URL + "/fail"
	pfFail := m.prefetchNextArtworkCmd(&m.queueTracks[0])
	if pfFail == nil {
		t.Fatal("expected prefetch cmd for fail url")
	}
	if got := pfFail(); got != nil {
		t.Fatalf("expected nil on prefetch HTTP failure, got %#v", got)
	}

	// fetchArtworkCmd: already failed for same url/gen, and LRU cache hit closure.
	m.artwork = artworkCache{url: "u-fail", failed: true, rendered: map[art.Size][]string{}}
	m.artworkGen = 5
	if cmd := m.fetchArtworkCmd("u-fail", 5); cmd != nil {
		t.Fatal("fetchArtworkCmd for already failed url/gen should return nil")
	}
	m.putCachedArtwork("u-cached", img)
	cachedCmd := m.fetchArtworkCmd("u-cached", 6)
	if cachedCmd == nil {
		t.Fatal("expected cached artwork cmd")
	}
	if loaded, ok := cachedCmd().(artworkLoadedMsg); !ok || loaded.img == nil {
		t.Fatalf("cached fetchArtworkCmd msg = %#v", loaded)
	}

	// fetchLyricsCmd with nil lyricsClient.
	m.lyricsClient = nil
	if lr, ok := m.fetchLyricsCmd(&t1)().(lyricsResultMsg); !ok || lr.err == nil {
		t.Fatalf("fetchLyricsCmd(nil client) = %#v", lr)
	}

	// Nil-provider branches for fetchFeedCmd, openArtistCmd, fetchSearchCollectionCmd, fetchFeedItemTracksCmd.
	mNilProv := New(testCfg(), nil, newMockPlayer(), Options{})
	if fr, ok := mNilProv.fetchFeedCmd()().(feedResultMsg); !ok || fr.err == nil {
		t.Fatalf("fetchFeedCmd(nil prov) = %#v", fr)
	}
	if ar, ok := mNilProv.openArtistCmd(provider.Artist{ID: "ar1", Name: "Miles"})().(artistAlbumsMsg); !ok || ar.err == nil {
		t.Fatalf("openArtistCmd(nil prov) = %#v", ar)
	}
	if sc, ok := mNilProv.fetchSearchCollectionCmd(&provider.Album{ID: "al1", Title: "A"}, nil, true, false)().(searchCollectionTracksMsg); !ok || sc.err == nil {
		t.Fatalf("fetchSearchCollectionCmd(album, nil prov) = %#v", sc)
	}
	if sc, ok := mNilProv.fetchSearchCollectionCmd(nil, &provider.Playlist{ID: "p.1", Name: "P"}, false, false)().(searchCollectionTracksMsg); !ok || sc.err == nil {
		t.Fatalf("fetchSearchCollectionCmd(playlist, nil prov) = %#v", sc)
	}
	if ft, ok := mNilProv.fetchFeedItemTracksCmd(&provider.RecommendationItem{Kind: "album", ID: "al1"}, true, false)().(feedTracksMsg); !ok || ft.err == nil {
		t.Fatalf("fetchFeedItemTracksCmd(nil prov) = %#v", ft)
	}

	// Non-nil provider branches for fetchSearchCollectionCmd (album, library playlist, catalog playlist, nil/nil).
	if sc, ok := m.fetchSearchCollectionCmd(&provider.Album{ID: "al1", Title: "A"}, nil, true, false)().(searchCollectionTracksMsg); !ok || len(sc.tracks) != 1 {
		t.Fatalf("fetchSearchCollectionCmd(album) = %#v", sc)
	}
	if sc, ok := m.fetchSearchCollectionCmd(nil, &provider.Playlist{ID: "p.lib", Name: "Lib"}, false, false)().(searchCollectionTracksMsg); !ok || len(sc.tracks) != 1 {
		t.Fatalf("fetchSearchCollectionCmd(lib playlist) = %#v", sc)
	}
	if sc, ok := m.fetchSearchCollectionCmd(nil, &provider.Playlist{ID: "pl.cat", Name: "Cat"}, false, true)().(searchCollectionTracksMsg); !ok || len(sc.tracks) != 1 {
		t.Fatalf("fetchSearchCollectionCmd(cat playlist) = %#v", sc)
	}
	if cmd := m.fetchSearchCollectionCmd(nil, nil, false, false); cmd != nil {
		t.Fatal("fetchSearchCollectionCmd(nil, nil) should return nil")
	}

	// fetchFeedItemTracksCmd: nil item, playlist kind, unknown kind.
	if cmd := m.fetchFeedItemTracksCmd(nil, true, false); cmd != nil {
		t.Fatal("fetchFeedItemTracksCmd(nil) should return nil")
	}
	if ft, ok := m.fetchFeedItemTracksCmd(&provider.RecommendationItem{Kind: "playlist", ID: "pl1", Title: "PL"}, false, false)().(feedTracksMsg); !ok || len(ft.tracks) != 1 {
		t.Fatalf("fetchFeedItemTracksCmd(playlist) = %#v", ft)
	}
	if ft, ok := m.fetchFeedItemTracksCmd(&provider.RecommendationItem{Kind: "mystery", ID: "x", Title: "X"}, false, false)().(feedTracksMsg); !ok || ft.err == nil {
		t.Fatalf("fetchFeedItemTracksCmd(unknown) = %#v", ft)
	}
}

func TestCovModelDiscoveryAndRadioEdgeCases(t *testing.T) {
	prov := &covMdlCollectionProvider{stationErr: errors.New("station down")}
	p := newMockPlayer()
	m := New(testCfg(), prov, p, Options{})

	t1 := provider.Track{ID: "t1", Title: "One", Artist: "Alpha"}
	t2 := provider.Track{ID: "t2", Title: "Two", Artist: "Beta"}
	t3 := provider.Track{ID: "t3", Title: "Three", Artist: "Gamma"}
	m.queueTracks = []provider.Track{t1, t2, t3}
	m.queueIDs = []string{"t1"} // intentionally shorter than queueTracks for line 3134

	// currentQueueIndex with non-empty queueTracks and nil cur.
	if got := m.currentQueueIndex(nil); got != -1 {
		t.Fatalf("currentQueueIndex(nil) = %d, want -1", got)
	}

	// queueExcludingPendingDrop when curIdx < 0, and when len(queueIDs) < len(queueTracks).
	m.discovery.pendingDrop = map[string]int{"t2": 1}
	m.playerState.Track = nil
	qt, _ := m.queueExcludingPendingDrop()
	if len(qt) != 3 {
		t.Fatalf("queueExcludingPendingDrop(curIdx<0) len = %d, want 3", len(qt))
	}
	m.playerState.Track = &t1
	qt, qi := m.queueExcludingPendingDrop()
	if len(qt) != 2 || len(qi) != 2 || qi[1] != "t3" {
		t.Fatalf("queueExcludingPendingDrop short queueIDs = (%d, %v)", len(qt), qi)
	}

	// startDiscovery with nil playing track.
	m.playerState.Track = nil
	if cmd := m.startDiscovery(true, 5); cmd != nil {
		t.Fatal("startDiscovery(nil track) should return nil")
	}

	// dropPendingDiscoveryTailNow: empty pending, curIdx < 0, no matching tracks.
	m.discovery.pendingDrop = nil
	m.dropPendingDiscoveryTailNow(&t1)
	m.discovery.pendingDrop = map[string]int{"t2": 1}
	m.dropPendingDiscoveryTailNow(nil)
	m.discovery.pendingDrop = map[string]int{"no-such-id": 1}
	m.dropPendingDiscoveryTailNow(&t1)

	// refreshDiscoveryQueue when disabled.
	m.discovery.enabled = false
	if cmd := m.refreshDiscoveryQueue(); cmd != nil {
		t.Fatal("refreshDiscoveryQueue(disabled) should return nil")
	}

	// recordDiscoveryPlayed when played == nil.
	m.discovery.played = nil
	m.recordDiscoveryPlayed(t1)
	if !m.discovery.played["t1"] {
		t.Fatal("recordDiscoveryPlayed did not record t1")
	}

	// revertDiscoverySeedAfterDislike: nil seed, lovedSeeds with banned artist + usable track.
	m.discovery.seed = nil
	m.revertDiscoverySeedAfterDislike(t1)
	badSeed := provider.Track{ID: "bad1", Title: "Bad 1", Artist: "Bad Band"}
	badLoved := provider.Track{ID: "bad2", Title: "Bad 2", Artist: "Bad Band"}
	goodLoved := provider.Track{ID: "good1", Title: "Good 1", Artist: "Good Band"}
	m.discovery.seed = &badSeed
	m.discovery.similarity = 0.5
	m.discovery.dislikedArtists = map[string]bool{"bad band": true}
	m.discovery.lovedSeeds = []provider.Track{goodLoved, badLoved}
	m.revertDiscoverySeedAfterDislike(badSeed)
	if m.discovery.seed == nil || m.discovery.seed.ID != "good1" {
		t.Fatalf("revertDiscoverySeedAfterDislike seed = %#v, want good1", m.discovery.seed)
	}

	// applyDiscoveryRatingFeedback:
	// 1. RatingLoved when disabled.
	m.discovery.enabled = false
	m.applyDiscoveryRatingFeedback(t1, provider.RatingLoved, provider.RatingNone)
	// 2. RatingDisliked when disabled.
	m.applyDiscoveryRatingFeedback(t1, provider.RatingDisliked, provider.RatingNone)
	// 3. Unknown rating value (falls past switch).
	m.applyDiscoveryRatingFeedback(t1, provider.Rating(99), provider.RatingNone)

	// 4. RatingLoved when enabled: duplicate love, and >5 lovedSeeds eviction.
	m.discovery.enabled = true
	m.discovery.lovedSeeds = nil
	for i := range 6 {
		tr := provider.Track{ID: "lv-" + string(rune('a'+i)), Title: "Love", Artist: "Artist " + string(rune('A'+i))}
		m.applyDiscoveryRatingFeedback(tr, provider.RatingLoved, provider.RatingNone)
	}
	if len(m.discovery.lovedSeeds) != 5 {
		t.Fatalf("lovedSeeds len = %d, want 5", len(m.discovery.lovedSeeds))
	}
	// Love an already-loved track again (hits exists = true; break).
	m.applyDiscoveryRatingFeedback(m.discovery.lovedSeeds[0], provider.RatingLoved, provider.RatingNone)

	// 5. RatingDisliked with similarity >= discoverySameArtist.
	m.discovery.similarity = discoverySameArtist
	m.discovery.seed = &t1
	m.applyDiscoveryRatingFeedback(t1, provider.RatingDisliked, provider.RatingNone)

	// 6. RatingDisliked with similarity < discoverySameArtist, pruning lovedSeeds by both ID and artist,
	//    empty trackID fallback to RawTrackKey, and executing removeCmd on both ok and failing player.
	m.discovery.similarity = 0.5
	disTrack := provider.Track{ID: "", CatalogID: "", Title: "Meh", Artist: "Dis Artist"}
	disTrackWithID := provider.Track{ID: "d-id", Title: "Other", Artist: "Dis Artist"}
	keepTrack := provider.Track{ID: "keep-id", Title: "Keep", Artist: "Keep Artist"}
	m.discovery.lovedSeeds = []provider.Track{disTrackWithID, keepTrack}
	m.applyDiscoveryRatingFeedback(disTrack, provider.RatingDisliked, provider.RatingNone)

	// Also dislike by exact track ID in lovedSeeds + purge upcoming queue tracks with removeCmd error & ok.
	m.discovery.lovedSeeds = []provider.Track{disTrackWithID, keepTrack}
	m.playerState.Track = &t1
	m.queueTracks = []provider.Track{t1, disTrackWithID, keepTrack}
	m.queueIDs = []string{"t1", "d-id", "keep-id"}
	remCmd, _ := m.applyDiscoveryRatingFeedback(disTrackWithID, provider.RatingDisliked, provider.RatingNone)
	if remCmd == nil {
		t.Fatal("expected removeCmd for disliked artist in queue")
	}
	_ = remCmd()

	pErr := newMockPlayer()
	pErr.err = errors.New("remove fail")
	m.player = pErr
	m.queueTracks = []provider.Track{t1, disTrackWithID}
	m.queueIDs = []string{"t1", "d-id"}
	remCmdErr, _ := m.applyDiscoveryRatingFeedback(disTrackWithID, provider.RatingDisliked, provider.RatingNone)
	if remCmdErr == nil {
		t.Fatal("expected removeCmd for failing player")
	}
	if _, ok := remCmdErr().(errMsg); !ok {
		t.Fatal("expected errMsg when RemoveFromQueue fails")
	}

	// dropQueueAfter: seed is already last track -> returns nil; and RemoveFromQueue error.
	m.queueTracks = []provider.Track{t1, t2}
	m.queueIDs = []string{"t1", "t2"}
	if cmd := m.dropQueueAfter(&t2); cmd != nil {
		t.Fatal("dropQueueAfter(last) should return nil")
	}
	dropCmd := m.dropQueueAfter(&t1)
	if dropCmd == nil {
		t.Fatal("expected dropQueueAfter cmd")
	}
	if _, ok := dropCmd().(errMsg); !ok {
		t.Fatal("expected errMsg when dropQueueAfter RemoveFromQueue fails")
	}

	// runRadioSearch: disabled -> nil, nil provider -> err, station error -> err.
	m.radio.enabled = false
	if cmd := m.runRadioSearch(); cmd != nil {
		t.Fatal("runRadioSearch(disabled) should return nil")
	}
	m.radio.enabled = true
	m.radio.seed = &t1
	m.provider = nil
	if vr, ok := m.runRadioSearch()().(vibeResultMsg); !ok || vr.err == nil {
		t.Fatalf("runRadioSearch(nil prov) = %#v", vr)
	}
	m.provider = prov
	if vr, ok := m.runRadioSearch()().(vibeResultMsg); !ok || vr.err == nil {
		t.Fatalf("runRadioSearch(stationErr) = %#v", vr)
	}
}
