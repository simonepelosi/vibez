package discovery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/lastfm"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/vibe"
)

type covProvider struct {
	stubCatalogProvider
	name          string
	libTracks     []provider.Track
	libErr        error
	searchFn      func(ctx context.Context, q string) (*provider.SearchResult, error)
	stationFn     func(ctx context.Context, id string) ([]provider.Track, error)
	recsFn        func(ctx context.Context) ([]provider.RecommendationGroup, error)
	catPlaylistFn func(ctx context.Context, id string) ([]provider.Track, error)
}

func (p *covProvider) Name() string { return p.name }
func (p *covProvider) Search(ctx context.Context, q string) (*provider.SearchResult, error) {
	if p.searchFn != nil {
		return p.searchFn(ctx, q)
	}
	return &provider.SearchResult{}, nil
}
func (p *covProvider) GetCatalogPlaylistTracks(ctx context.Context, id string) ([]provider.Track, error) {
	if p.catPlaylistFn != nil {
		return p.catPlaylistFn(ctx, id)
	}
	return nil, nil
}
func (p *covProvider) GetLibraryTracks(context.Context) ([]provider.Track, error) {
	return p.libTracks, p.libErr
}
func (p *covProvider) GetRecommendations(ctx context.Context) ([]provider.RecommendationGroup, error) {
	if p.recsFn != nil {
		return p.recsFn(ctx)
	}
	return nil, nil
}
func (p *covProvider) GetStationTracks(ctx context.Context, id string) ([]provider.Track, error) {
	if p.stationFn != nil {
		return p.stationFn(ctx, id)
	}
	return nil, nil
}

type covSimProvider struct {
	covProvider
	songArtistFn  func(ctx context.Context, songID string) (string, error)
	simArtistsFn  func(ctx context.Context, artistID string, limit int) ([]provider.Artist, error)
	artistSongsFn func(ctx context.Context, artistID string, limit int) ([]provider.Track, error)
}

func (p *covSimProvider) GetSongArtistID(ctx context.Context, songID string) (string, error) {
	if p.songArtistFn != nil {
		return p.songArtistFn(ctx, songID)
	}
	return "", errors.New("no artist id")
}
func (p *covSimProvider) GetSimilarArtists(ctx context.Context, artistID string, limit int) ([]provider.Artist, error) {
	if p.simArtistsFn != nil {
		return p.simArtistsFn(ctx, artistID, limit)
	}
	return nil, nil
}
func (p *covSimProvider) GetArtistTopSongs(ctx context.Context, artistID string, limit int) ([]provider.Track, error) {
	if p.artistSongsFn != nil {
		return p.artistSongsFn(ctx, artistID, limit)
	}
	return nil, nil
}

type covLastfm struct {
	simTracksFn  func(ctx context.Context, artist, track string, limit int) ([]lastfm.SimilarTrack, error)
	simArtistsFn func(ctx context.Context, artist string, limit int) ([]lastfm.SimilarArtist, error)
	topTagsFn    func(ctx context.Context, artist, track string, limit int) ([]string, error)
	tagTracksFn  func(ctx context.Context, tag string, limit int) ([]lastfm.SimilarTrack, error)
}

func (l *covLastfm) GetSimilarTracks(ctx context.Context, artist, track string, limit int) ([]lastfm.SimilarTrack, error) {
	if l.simTracksFn != nil {
		return l.simTracksFn(ctx, artist, track, limit)
	}
	return nil, nil
}
func (l *covLastfm) GetSimilarArtists(ctx context.Context, artist string, limit int) ([]lastfm.SimilarArtist, error) {
	if l.simArtistsFn != nil {
		return l.simArtistsFn(ctx, artist, limit)
	}
	return nil, nil
}
func (l *covLastfm) GetTrackTopTags(ctx context.Context, artist, track string, limit int) ([]string, error) {
	if l.topTagsFn != nil {
		return l.topTagsFn(ctx, artist, track, limit)
	}
	return nil, nil
}
func (l *covLastfm) GetTagTopTracks(ctx context.Context, tag string, limit int) ([]lastfm.SimilarTrack, error) {
	if l.tagTracksFn != nil {
		return l.tagTracksFn(ctx, tag, limit)
	}
	return nil, nil
}

type covPlanner struct {
	name string
	plan *vibe.VibePlan
	err  error
}

func (p *covPlanner) Name() string { return p.name }
func (p *covPlanner) Plan(context.Context, vibe.PlanRequest) (*vibe.VibePlan, error) {
	return p.plan, p.err
}

func TestFilterAndCacheFullCoverage(t *testing.T) {
	// PlaybackID
	if got := PlaybackID(provider.Track{ID: "i.123", CatalogID: "999"}); got != "i.123" {
		t.Fatalf("PlaybackID(library) = %q", got)
	}
	if got := PlaybackID(provider.Track{ID: "x", CatalogID: "999"}); got != "999" {
		t.Fatalf("PlaybackID(catalog) = %q", got)
	}
	if got := PlaybackID(provider.Track{ID: "plain"}); got != "plain" {
		t.Fatalf("PlaybackID(plain) = %q", got)
	}

	// SplitArtists: placeholder, duplicates, empty segments
	if got := SplitArtists("Various Artists"); got != nil {
		t.Fatalf("SplitArtists(VA) = %v", got)
	}
	if got := SplitArtists("Daft Punk feat. Unknown Artist & Daft Punk"); len(got) != 2 {
		t.Fatalf("SplitArtists dedup/placeholder = %v", got)
	}

	// IsDislikedArtist empty map
	if IsDislikedArtist("Daft Punk", nil) {
		t.Fatal("expected false for nil disliked")
	}

	// isEditionOrCreditSuffix + NormalizeBaseTitle edge cases
	if isEditionOrCreditSuffix("   ") {
		t.Fatal("empty suffix should be false")
	}
	if !isEditionOrCreditSuffix("with Pharrell") {
		t.Fatal("with suffix should be true")
	}
	if got := NormalizeBaseTitle("Song (unclosed"); got != "song unclosed" {
		t.Fatalf("unclosed paren = %q", got)
	}
	if got := NormalizeBaseTitle("Song - Remastered 2020"); got != "song" {
		t.Fatalf("dash edition = %q", got)
	}
	if got := NormalizeBaseTitle("Song feat. Someone"); got != "song" {
		t.Fatalf("feat suffix = %q", got)
	}
	if got := NormalizeBaseTitle("(Remastered)"); got != "remastered" {
		t.Fatalf("edition-only title = %q", got)
	}

	// SameArtist empty + containsWords empty sub on word string (hits size<=0)
	if SameArtist("", "A") || SameArtist("A", "") {
		t.Fatal("empty SameArtist should be false")
	}
	if containsWords("a b", "") {
		t.Fatal("containsWords('a b', '') = true, want false")
	}
	if !containsWords("  ", "") {
		t.Fatal("containsWords('  ', '') = false, want true")
	}
	if r, sz := utf8FirstRune(""); r != 0 || sz != 0 {
		t.Fatalf("utf8FirstRune('') = %v,%d", r, sz)
	}
	if r, sz := utf8LastRune(""); r != 0 || sz != 0 {
		t.Fatalf("utf8LastRune('') = %v,%d", r, sz)
	}

	// IsUnwantedCover when seed itself contains marker
	seedK := provider.Track{Artist: "A", Title: "Karaoke Night"}
	candK := provider.Track{Artist: "B", Title: "Karaoke Night"}
	if IsUnwantedCover(seedK, candK) {
		t.Fatal("seed containing karaoke should allow karaoke candidate")
	}

	// BestCatalogMatch edge cases: empty candidates, empty norm, unwanted cover, partial title, partial artist substring, below threshold
	if BestCatalogMatch("A", "B", provider.Track{}, nil) != nil {
		t.Fatal("nil candidates should return nil")
	}
	if BestCatalogMatch("!!!", "B", provider.Track{}, []provider.Track{{Artist: "A", Title: "B"}}) != nil {
		t.Fatal("empty norm artist should return nil")
	}
	cands := []provider.Track{
		{Artist: "Karaoke Kings", Title: "Starlight"},
		{Artist: "Different", Title: "Starlight"},
		{Artist: "Radiohead", Title: "Completely Different"},
		{Artist: "TheRadioheadBand", Title: "Starlight Mix"}, // substring artist (20) + substring title (35) = 55 < 60
	}
	if BestCatalogMatch("Radiohead", "Starlight", provider.Track{Artist: "X", Title: "Y"}, cands) != nil {
		t.Fatal("expected nil for <60 score candidates")
	}
	// Substring artist (20) + exact title (60) = 80 >= 60
	subArtMatch := BestCatalogMatch("Radiohead", "Starlight", provider.Track{}, []provider.Track{
		{Artist: "TheRadioheadBand", Title: "Starlight"},
	})
	if subArtMatch == nil {
		t.Fatal("expected match with score 80")
	}
	// SameArtist (30) + substring title (35) = 65 >= 60
	if BestCatalogMatch("Radiohead", "Starlight", provider.Track{}, []provider.Track{
		{Artist: "Radiohead & Friends", Title: "Starlight Extended"},
	}) == nil {
		t.Fatal("expected match with score 65")
	}

	// Nil SessionCache receivers
	var nilCache *SessionCache
	nilCache.setSongArtistID("s", "a")
	if _, ok := nilCache.getSongArtistID("s"); ok {
		t.Fatal("nil cache hit")
	}
	nilCache.setSimilarArtists("a", nil)
	if _, ok := nilCache.getSimilarArtists("a"); ok {
		t.Fatal("nil cache hit")
	}
	nilCache.setArtistTopSongs("a", nil)
	if _, ok := nilCache.getArtistTopSongs("a"); ok {
		t.Fatal("nil cache hit")
	}
	nilCache.setLastfmTracks("k", nil)
	if _, ok := nilCache.getLastfmTracks("k"); ok {
		t.Fatal("nil cache hit")
	}
	nilCache.setLastfmArtists("k", nil)
	if _, ok := nilCache.getLastfmArtists("k"); ok {
		t.Fatal("nil cache hit")
	}
	nilCache.setLastfmTags("k", nil)
	if _, ok := nilCache.getLastfmTags("k"); ok {
		t.Fatal("nil cache hit")
	}
	nilCache.setLastfmTagTracks("t", nil)
	if _, ok := nilCache.getLastfmTagTracks("t"); ok {
		t.Fatal("nil cache hit")
	}
	nilCache.setRecommendations(nil)
	if _, ok := nilCache.getRecommendations(); ok {
		t.Fatal("nil cache hit")
	}

	// Eviction at maxCacheEntries (128) for every bounded map + hits
	cache := NewSessionCache()
	for i := range maxCacheEntries + 2 {
		k := fmt.Sprintf("k%d", i)
		cache.setSongArtistID(k, k)
		cache.setSimilarArtists(k, []provider.Artist{{ID: k}})
		cache.setArtistTopSongs(k, []provider.Track{{ID: k}})
		cache.setLastfmTracks(k, []lastfm.SimilarTrack{{Title: k}})
		cache.setLastfmArtists(k, []lastfm.SimilarArtist{{Name: k}})
		cache.setLastfmTags(k, []string{k})
		cache.setLastfmTagTracks(k, []lastfm.SimilarTrack{{Title: k}})
	}
	lastKey := fmt.Sprintf("k%d", maxCacheEntries+1)
	if _, ok := cache.getSongArtistID(lastKey); !ok {
		t.Fatal("expected songArtistID hit")
	}
	if _, ok := cache.getSimilarArtists(lastKey); !ok {
		t.Fatal("expected similarArtists hit")
	}
	if _, ok := cache.getArtistTopSongs(lastKey); !ok {
		t.Fatal("expected artistTopSongs hit")
	}
	if _, ok := cache.getLastfmTracks(lastKey); !ok {
		t.Fatal("expected lastfmTracks hit")
	}
	if _, ok := cache.getLastfmArtists(lastKey); !ok {
		t.Fatal("expected lastfmArtists hit")
	}
	if _, ok := cache.getLastfmTags(lastKey); !ok {
		t.Fatal("expected lastfmTags hit")
	}
	if _, ok := cache.getLastfmTagTracks(lastKey); !ok {
		t.Fatal("expected lastfmTagTracks hit")
	}
	cache.setRecommendations([]provider.RecommendationGroup{{Title: "G"}})
	if groups, ok := cache.getRecommendations(); !ok || len(groups) != 1 {
		t.Fatalf("getRecommendations = (%v, %v)", groups, ok)
	}
}

func TestPoolAndLocalFullCoverage(t *testing.T) {
	// Pool functions
	if PrimaryGenre([]string{"Music", "  "}) != "" {
		t.Fatal("expected empty primary genre")
	}
	if FallbackQueries(nil, 0.5) != nil {
		t.Fatal("expected nil queries for nil seed")
	}
	seed := &provider.Track{Artist: "Daft Punk", Album: "Discovery", Genres: []string{"Electronic"}}
	for _, sim := range []float64{0.95, 0.70, 0.50, 0.30, 0.05} {
		if qs := FallbackQueries(seed, sim); len(qs) == 0 {
			t.Fatalf("FallbackQueries(%.2f) empty", sim)
		}
	}
	if AdjacentGenre("unknown-weird-genre") == "" {
		t.Fatal("AdjacentGenre empty")
	}
	// DiverseDiscoveryTags: partial exclusion + exclude-all fallback
	if tags := DiverseDiscoveryTags([]string{"ambient", "jazz"}); len(tags) == 0 {
		t.Fatal("DiverseDiscoveryTags empty")
	}
	allExcluded := []string{
		"ambient", "shoegaze", "neo-soul", "afrobeat", "bossa nova",
		"trip-hop", "post-punk", "nu jazz", "synthwave", "dream pop",
		"dub", "krautrock", "modern classical", "funk", "folk",
		"downtempo", "city pop", "desert blues", "uk garage", "soul",
		"psych rock", "idm", "indie folk", "jazz fusion",
	}
	if tags := DiverseDiscoveryTags(allExcluded); len(tags) != len(allExcluded) {
		t.Fatalf("DiverseDiscoveryTags all excluded len = %d", len(tags))
	}

	// Local provider helper + error paths + all similarity bands + eraScore + parseYear + selectDiverse
	if isLocalProvider(nil) {
		t.Fatal("isLocalProvider(nil) = true")
	}
	if _, err := recommendLocal(t.Context(), Request{Provider: &covProvider{name: "Local", libErr: errors.New("disk err")}}); err == nil {
		t.Fatal("expected libErr")
	}
	if _, err := recommendLocal(t.Context(), Request{Provider: &covProvider{name: "Local"}}); err == nil {
		t.Fatal("expected empty library error")
	}

	localTracks := []provider.Track{
		{ID: "1", Artist: "Seed Artist", Title: "Other Album Song", Album: "Album B", Genres: []string{"Electronic"}, ReleaseDate: "2020-01-01"},
		{ID: "2", Artist: "Close Artist", Title: "Close Song", Album: "X", Genres: []string{"Electronic"}, ReleaseDate: "2019-05-01"},
		{ID: "3", Artist: "Adj Artist", Title: "Adj Song", Album: "Y", Genres: []string{"Ambient Pop"}, ReleaseDate: "2014-01-01"},
		{ID: "4", Artist: "Other Artist", Title: "Different Genre", Album: "Z", Genres: []string{"Country"}, ReleaseDate: "2008-01-01"},
		{ID: "5", Artist: "Other Artist", Title: "Second By Other", Album: "Z2", Genres: []string{"Country"}, ReleaseDate: "1980-01-01"},
		{ID: "6", Artist: "Karaoke Band", Title: "Karaoke Hit", Album: "K", Genres: []string{"Electronic"}},
		{ID: "7", Artist: "Loved Artist", Title: "Loved Song", Album: "L", Genres: []string{"Synth Electronic"}, ReleaseDate: "2021-01-01"},
		{ID: "8", Artist: "Disliked", Title: "Skip Me", Album: "D", Genres: []string{"Electronic"}},
	}
	localProv := &covProvider{name: "Local", libTracks: localTracks}
	localSeed := provider.Track{ID: "seed", Artist: "Seed Artist", Title: "Seed Song", Album: "Album A", Genres: []string{"Electronic"}, ReleaseDate: "2020-01-01"}

	for _, sim := range []float64{0.95, 0.70, 0.50, 0.30, 0.05} {
		res, err := Recommend(t.Context(), Request{
			Seed:            localSeed,
			LovedSeeds:      []provider.Track{{Artist: "Loved Artist", Genres: []string{"Electronic"}}},
			Similarity:      sim,
			Limit:           10,
			ExcludeIDs:      map[string]bool{"seed": true},
			DislikedArtists: map[string]bool{"disliked": true},
			RecentArtists:   map[string]int{"close artist": 1},
			Provider:        localProv,
		})
		if err != nil || len(res.Tracks) == 0 {
			t.Fatalf("local Recommend(%.2f) = (%d, %v)", sim, len(res.Tracks), err)
		}
	}
	// No matching tracks left in local library
	if _, err := recommendLocal(t.Context(), Request{
		Seed:       localSeed,
		Similarity: 0.95,
		Limit:      4,
		ExcludeIDs: map[string]bool{"1": true},
		Provider:   &covProvider{name: "Local", libTracks: []provider.Track{localTracks[0]}},
	}); err == nil {
		t.Fatal("expected no matching tracks error")
	}

	// parseYear, eraScore, hasGenreOverlap, selectDiverse edge cases
	if parseYear("99") != 0 || parseYear("abcd") != 0 || parseYear("0500") != 0 || parseYear("2024") != 2024 {
		t.Fatal("parseYear mismatch")
	}
	if eraScore(0, 2020, 0.2) != 0 || eraScore(2020, 2020, 0) != 0 {
		t.Fatal("eraScore zero mismatch")
	}
	if eraScore(2020, 2019, 1.0) != 1.0 || eraScore(2020, 2014, 1.0) != 0.6 || eraScore(2020, 2008, 1.0) != 0.25 || eraScore(2020, 1980, 1.0) != 0 {
		t.Fatal("eraScore tiers mismatch")
	}
	if hasGenreOverlap(nil, map[string]bool{"a": true}) {
		t.Fatal("empty genreSet overlap should be false")
	}
	if !hasGenreOverlap(map[string]bool{"indie": true}, map[string]bool{"indie rock": true}) {
		t.Fatal("substring genre overlap should be true")
	}
	if selectDiverse(nil, 5, false) != nil || selectDiverse([]candidate{{}}, 0, false) != nil {
		t.Fatal("selectDiverse empty/zero limit should return nil")
	}
	// Duplicate track keys + tie scores + pass 1 & pass 2 cap relaxation + break at limit
	cands := []candidate{
		{track: provider.Track{Artist: "A", Title: "T1"}, score: 1.0},
		{track: provider.Track{Artist: "A", Title: "T1"}, score: 1.0}, // dup key
		{track: provider.Track{Artist: "A", Title: "T2"}, score: 0.9},
		{track: provider.Track{Artist: "B", Title: "T3"}, score: 1.0},
		{track: provider.Track{Artist: "A", Title: "T4"}, score: 0.8},
	}
	if got := selectDiverse(cands, 3, false); len(got) != 3 {
		t.Fatalf("selectDiverse(limit=3) = %d", len(got))
	}
	if got := selectDiverse(cands, 2, false); len(got) != 2 {
		t.Fatalf("selectDiverse(limit=2) = %d", len(got))
	}
}

func TestEngineFullCoverage(t *testing.T) {
	// candidatePool edge cases: empty title, cover, sameArtistOnly mismatch, disallowed sameArtist, disliked, "||" key, higher score same source, empty warning, finalize limit=0, source tie-breaking
	pool := newCandidatePool()
	req := Request{
		Seed:            provider.Track{ID: "s1", Artist: "Seed", Title: "Song", Album: "Alb", Genres: []string{"Electronic"}},
		LovedSeeds:      []provider.Track{{Artist: "Loved", Genres: []string{"Electronic"}}},
		RecentArtists:   map[string]int{"recent": 2},
		DislikedArtists: map[string]bool{"bad": true},
		Similarity:      0.7,
		Limit:           10,
	}
	pool.add(provider.Track{Artist: "", Title: "X"}, 1.0, "S1", req, true)
	pool.add(provider.Track{ID: "ex1", Artist: "Other", Title: "Ex"}, 1.0, "S1", Request{Seed: req.Seed, ExcludeIDs: map[string]bool{"ex1": true}}, true)
	pool.add(provider.Track{Artist: "Karaoke", Title: "X"}, 1.0, "S1", req, true)
	pool.add(provider.Track{Artist: "Other", Title: "X"}, 1.0, "S1", Request{Seed: req.Seed, Similarity: 0.95}, true)
	pool.add(provider.Track{Artist: "Seed", Title: "X"}, 1.0, "S1", req, false)
	pool.add(provider.Track{Artist: "Bad", Title: "X"}, 1.0, "S1", req, true)
	pool.add(provider.Track{Artist: "!!!", Title: "???"}, 1.0, "S1", req, true)
	pool.add(provider.Track{Artist: "Loved", Title: "Track1", Genres: []string{"Electronic"}}, 0.5, "S1", req, true)
	pool.add(provider.Track{Artist: "Loved", Title: "Track1", Genres: []string{"Electronic"}}, 0.9, "S1", req, true) // higher score same source
	pool.add(provider.Track{Artist: "Recent", Title: "Track2"}, 0.8, "S2", req, true)
	pool.add(provider.Track{Artist: "Alpha", Title: "Track3"}, 0.8, "S2", req, true)
	pool.add(provider.Track{Artist: "Seed", Title: "Track4", Album: "OtherAlb"}, 0.8, "S3", req, true)
	pool.addWarning("")
	pool.addWarning("w1")
	pool.addWarning("w1")

	if tr, _, _ := pool.finalize(Request{Limit: 0}); tr != nil {
		t.Fatal("finalize with limit=0 should return nil tracks")
	}
	// Limit=1 exercises skipped non-picked keys in source tally
	if tr, srcs, warns := pool.finalize(Request{Seed: req.Seed, LovedSeeds: req.LovedSeeds, RecentArtists: req.RecentArtists, Similarity: 0.7, Limit: 1}); len(tr) != 1 || len(srcs) == 0 || len(warns) != 1 {
		t.Fatalf("finalize(limit=1) = (%d, %v, %v)", len(tr), srcs, warns)
	}
	// Limit=10 exercises source sorting (both count diff and alphabetical tie) + >2 sources in formatSourceSummary
	_, srcs, _ := pool.finalize(req)
	if summary := formatSourceSummary(srcs, req); summary == "" {
		t.Fatal("empty summary")
	}
	if summary := formatSourceSummary(nil, req); summary != "" {
		t.Fatalf("empty sources summary = %q", summary)
	}
	// SameArtist finalize branch with different album boost
	samePool := newCandidatePool()
	sameReq := Request{Seed: req.Seed, Similarity: 0.95, Limit: 4}
	samePool.add(provider.Track{Artist: "Seed", Title: "OtherTrack", Album: "Different"}, 0.8, "S1", sameReq, true)
	if tr, _, _ := samePool.finalize(sameReq); len(tr) != 1 {
		t.Fatalf("sameArtist finalize = %d", len(tr))
	}

	// Recommend error & clamp & Demo provider & nil/empty warnings & AI rescue + FallbackQueries
	if _, err := Recommend(t.Context(), Request{}); err == nil {
		t.Fatal("expected no provider error")
	}
	// Demo provider with warnings & no results
	demoProv := &covProvider{
		name: "Demo",
		searchFn: func(context.Context, string) (*provider.SearchResult, error) {
			return &provider.SearchResult{Warnings: []string{"warn1"}}, nil
		},
	}
	if _, err := Recommend(t.Context(), Request{
		Seed:       provider.Track{Artist: "A", Title: "B"},
		Similarity: -1.0, // clamped to 0
		Limit:      0,    // defaulted
		Provider:   demoProv,
		Lastfm:     &covLastfm{}, // stripped for Demo
	}); err == nil || !strings.Contains(err.Error(), "warn1") {
		t.Fatalf("expected no results with warning, got %v", err)
	}
	// No results with no warnings
	if _, err := Recommend(t.Context(), Request{
		Seed:       provider.Track{Artist: "", Title: ""},
		Similarity: 2.0, // clamped to 1
		Provider:   &covProvider{name: "Apple", searchFn: func(context.Context, string) (*provider.SearchResult, error) { return nil, nil }},
	}); err == nil {
		t.Fatal("expected no results error")
	}

	// SameArtist band with errors (songArtistID fail, artistTopSongs fail, Search fail, Search nil, Search warnings)
	simErrProv := &covSimProvider{
		covProvider: covProvider{
			name: "Apple",
			searchFn: func(_ context.Context, q string) (*provider.SearchResult, error) {
				if strings.Contains(q, " ") {
					return nil, errors.New("search boom")
				}
				return &provider.SearchResult{Warnings: []string{"sw"}}, nil
			},
		},
		songArtistFn:  func(context.Context, string) (string, error) { return "a1", nil },
		artistSongsFn: func(context.Context, string, int) ([]provider.Track, error) { return nil, errors.New("top boom") },
	}
	_, _ = Recommend(t.Context(), Request{
		Seed:       provider.Track{ID: "100", Artist: "Radiohead", Album: "OK", Title: "Paranoid"},
		Similarity: 0.95,
		Limit:      4,
		Provider:   simErrProv,
		Cache:      NewSessionCache(),
	})
	// songArtistID fail path + Search returning nil result
	simErrProv.songArtistFn = func(context.Context, string) (string, error) { return "", errors.New("no artist") }
	simErrProv.searchFn = func(context.Context, string) (*provider.SearchResult, error) { return nil, nil }
	collectSameArtist(t.Context(), Request{Seed: provider.Track{ID: "100", Artist: "Radiohead"}, Similarity: 0.95, Provider: simErrProv}, simErrProv, true, newCandidatePool())

	// Similar band with LovedSeeds (different artist) + Apple similar artists (disliked, sameArtist, RecentArtists sorting, >maxArtists, error paths) + Track Station + Last.fm
	richSimProv := &covSimProvider{
		covProvider: covProvider{
			name: "Apple",
			stationFn: func(_ context.Context, id string) ([]provider.Track, error) {
				if id == "disc-st" {
					return []provider.Track{{ID: "ds1", Artist: "DiscArt", Title: "DiscSong"}}, nil
				}
				if id == "empty-st" {
					return nil, errors.New("st err")
				}
				return []provider.Track{{ID: "st1", Artist: "StationArt", Title: "StationSong"}}, nil
			},
			recsFn: func(context.Context) ([]provider.RecommendationGroup, error) {
				return []provider.RecommendationGroup{{
					Title: "For You",
					Items: []provider.RecommendationItem{
						{Kind: "station", ID: "disc-st", Title: "Discovery Station"},
						{Kind: "station", ID: "other-st", Title: "Chill Mix"},
						{Kind: "playlist", ID: "pl-1", Title: "Indie Gems"},
					},
				}}, nil
			},
			catPlaylistFn: func(context.Context, string) ([]provider.Track, error) {
				out := make([]provider.Track, 15)
				for i := range out {
					out[i] = provider.Track{ID: fmt.Sprintf("pl%d", i), Artist: fmt.Sprintf("PlArt%d", i), Title: fmt.Sprintf("PlSong%d", i)}
				}
				return out, nil
			},
			searchFn: func(_ context.Context, q string) (*provider.SearchResult, error) {
				if strings.Contains(q, "ErrArtist") {
					return nil, errors.New("search err")
				}
				parts := strings.Fields(q)
				art := parts[0]
				title := "Matched"
				if len(parts) > 1 {
					title = strings.Join(parts[1:], " ")
				}
				return &provider.SearchResult{
					Tracks: []provider.Track{
						{ID: "s-" + q, Artist: art, Title: title},
						{ID: "wrong-" + q, Artist: "Unrelated", Title: "Wrong"},
					},
				}, nil
			},
		},
		songArtistFn: func(_ context.Context, songID string) (string, error) {
			if songID == "bad" {
				return "", errors.New("no artist")
			}
			return "art-" + songID, nil
		},
		simArtistsFn: func(_ context.Context, artistID string, _ int) ([]provider.Artist, error) {
			switch artistID {
			case "art-empty":
				return nil, nil
			case "pivot-err":
				return nil, errors.New("hop err")
			case "pivot-dup":
				return []provider.Artist{{ID: "art-seed", Name: "Seed"}, {ID: "bad-a", Name: "Disliked"}}, nil
			case "p1", "p2", "p3", "p4", "p5":
				return []provider.Artist{
					{ID: "hop1", Name: "HopOne"},
					{ID: "hop2", Name: "HopTwo"},
					{ID: "hop3", Name: "HopThree"},
					{ID: "hop4", Name: "HopFour"},
					{ID: "hop5", Name: "HopFive"},
					{ID: "hop1", Name: "HopOne"}, // duplicate
				}, nil
			default:
				return []provider.Artist{
					{ID: "p0", Name: "Disliked"},
					{ID: "pSeed", Name: "Seed"},
					{ID: "p1", Name: "ArtistOne"},
					{ID: "p2", Name: "ArtistTwo"},
					{ID: "p3", Name: "ArtistThree"},
					{ID: "p4", Name: "ArtistFour"},
					{ID: "p5", Name: "ArtistFive"},
				}, nil
			}
		},
		artistSongsFn: func(_ context.Context, artistID string, _ int) ([]provider.Track, error) {
			if artistID == "p5" {
				return nil, errors.New("songs err")
			}
			return []provider.Track{{ID: "top-" + artistID, Artist: "Art_" + artistID, Title: "Hit " + artistID}}, nil
		},
	}

	richLastfm := &covLastfm{
		simTracksFn: func(context.Context, string, string, int) ([]lastfm.SimilarTrack, error) {
			return []lastfm.SimilarTrack{
				{Artist: "TooLow", Title: "T", Match: 0.01},
				{Artist: "Seed", Title: "SameArt", Match: 0.50},
				{Artist: "Disliked", Title: "Dis", Match: 0.50},
				{Artist: "Excluded", Title: "Ex", Match: 0.50},
				{Artist: "Lfm1", Title: "Song1", Match: 0.60},
				{Artist: "Lfm2", Title: "Song2", Match: 0.55},
				{Artist: "Lfm3", Title: "Song3", Match: 0.52},
				{Artist: "Lfm4", Title: "Song4", Match: 0.48},
				{Artist: "Lfm5", Title: "Song5", Match: 0.45},
				{Artist: "Lfm6", Title: "Song6", Match: 0.42},
			}, nil
		},
		simArtistsFn: func(context.Context, string, int) ([]lastfm.SimilarArtist, error) {
			return []lastfm.SimilarArtist{
				{Name: "TooLowA", Match: 0.01},
				{Name: "Disliked", Match: 0.50},
				{Name: "Seed", Match: 0.50},
				{Name: "SimA1", Match: 0.60},
				{Name: "SimA2", Match: 0.55},
				{Name: "SimA3", Match: 0.50},
				{Name: "ErrArtist", Match: 0.45},
			}, nil
		},
		topTagsFn: func(context.Context, string, string, int) ([]string, error) {
			return []string{"shoegaze", "dream pop", "ambient"}, nil
		},
		tagTracksFn: func(_ context.Context, tag string, _ int) ([]lastfm.SimilarTrack, error) {
			if tag == "errtag" {
				return nil, errors.New("tag err")
			}
			return []lastfm.SimilarTrack{
				{Artist: "Seed", Title: "SkipSeed"},
				{Artist: "Disliked", Title: "SkipDis"},
				{Artist: "TagA1", Title: "T1"},
				{Artist: "TagA2", Title: "T2"},
				{Artist: "TagA3", Title: "T3"},
				{Artist: "TagA4", Title: "T4"},
				{Artist: "TagA5", Title: "T5"},
				{Artist: "TagA6", Title: "T6"},
			}, nil
		},
	}

	cache := NewSessionCache()
	baseReq := Request{
		Seed:            provider.Track{ID: "i.1", CatalogID: "seed", Artist: "Seed", Title: "SeedSong", Genres: []string{"Electronic"}},
		LovedSeeds:      []provider.Track{{ID: "l1", Artist: "LovedOther", Title: "LovedT", Genres: []string{"Electronic"}}},
		Limit:           6,
		ExcludeKeys:     map[string]bool{RawTrackKey("Excluded", "Ex"): true},
		DislikedArtists: map[string]bool{"disliked": true},
		RecentArtists:   map[string]int{"artistone": 2, "artisttwo": 1},
		Provider:        richSimProv,
		Lastfm:          richLastfm,
		Cache:           cache,
	}

	// Run all 4 non-sameArtist bands (0.70, 0.50, 0.30, 0.05) + repeat to hit cache reads
	for _, sim := range []float64{0.70, 0.50, 0.30, 0.05, 0.70, 0.30, 0.05} {
		r := baseReq
		r.Similarity = sim
		res, err := Recommend(t.Context(), r)
		if err != nil || len(res.Tracks) == 0 {
			t.Fatalf("Recommend(%.2f) = (%d, %v)", sim, len(res.Tracks), err)
		}
	}

	// Direct edge cases in helpers:
	// collectAppleSimilarArtists: empty songID, songArtistID error, empty artists, rankStart>=len, all filtered
	collectAppleSimilarArtists(t.Context(), baseReq, richSimProv, provider.Track{}, 0, 5, 2, "L", 1, true, newCandidatePool())
	collectAppleSimilarArtists(t.Context(), baseReq, richSimProv, provider.Track{ID: "bad"}, 0, 5, 2, "L", 1, true, newCandidatePool())
	collectAppleSimilarArtists(t.Context(), baseReq, richSimProv, provider.Track{ID: "empty"}, 0, 5, 2, "L", 1, true, newCandidatePool())
	collectAppleSimilarArtists(t.Context(), baseReq, richSimProv, provider.Track{ID: "seed"}, 99, 2, 2, "L", 1, true, newCandidatePool())
	allDislikedReq := baseReq
	allDislikedReq.DislikedArtists = map[string]bool{"disliked": true, "artistone": true, "artisttwo": true, "artistthree": true, "artistfour": true, "artistfive": true}
	collectAppleSimilarArtists(t.Context(), allDislikedReq, richSimProv, provider.Track{ID: "seed"}, 0, 10, 2, "L", 1, false, newCandidatePool())

	// collectAppleSecondHop: empty songID, bad songID, empty firstHop, fallback to pivots when 2nd hop fails/empty, artistSongs err
	collectAppleSecondHop(t.Context(), Request{Seed: provider.Track{}}, richSimProv, newCandidatePool())
	collectAppleSecondHop(t.Context(), Request{Seed: provider.Track{ID: "bad"}}, richSimProv, newCandidatePool())
	collectAppleSecondHop(t.Context(), Request{Seed: provider.Track{ID: "empty"}}, richSimProv, newCandidatePool())
	secondHopFallbackProv := &covSimProvider{
		songArtistFn: func(context.Context, string) (string, error) { return "root", nil },
		simArtistsFn: func(_ context.Context, id string, _ int) ([]provider.Artist, error) {
			if id == "root" {
				return []provider.Artist{{ID: "p0", Name: "P0"}, {ID: "p1", Name: "P1"}, {ID: "p2", Name: "P2"}, {ID: "pivot-err", Name: "P3"}, {ID: "pivot-dup", Name: "P4"}}, nil
			}
			if id == "pivot-err" {
				return nil, errors.New("hop err")
			}
			return []provider.Artist{{ID: "root", Name: "Root"}}, nil
		},
		artistSongsFn: func(context.Context, string, int) ([]provider.Track, error) {
			return nil, errors.New("songs err")
		},
	}
	collectAppleSecondHop(t.Context(), Request{Seed: provider.Track{ID: "ok"}}, secondHopFallbackProv, newCandidatePool())

	// collectLastfmTags edge cases: end<=start (tagStart=1, tagEnd=1), no tags -> PrimaryGenre / AdjacentGenre, no tags & no genre, tag error, multiple tags hitting >=5 cap
	lfmTagEdge := &covLastfm{
		topTagsFn: func(context.Context, string, string, int) ([]string, error) { return []string{"errtag", "oktag"}, nil },
		tagTracksFn: func(_ context.Context, tag string, _ int) ([]lastfm.SimilarTrack, error) {
			if tag == "errtag" {
				return nil, errors.New("err")
			}
			return []lastfm.SimilarTrack{{Artist: "X1", Title: "Y1"}, {Artist: "X2", Title: "Y2"}, {Artist: "X3", Title: "Y3"}, {Artist: "X4", Title: "Y4"}, {Artist: "X5", Title: "Y5"}}, nil
		},
	}
	collectLastfmTags(t.Context(), Request{Seed: baseReq.Seed, Provider: richSimProv, Lastfm: lfmTagEdge}, 1, 1, false, newCandidatePool())
	collectLastfmTags(t.Context(), Request{Seed: baseReq.Seed, Provider: richSimProv, Lastfm: lfmTagEdge}, 0, 2, false, newCandidatePool())
	resolveLastfmTargets(t.Context(), Request{Provider: &covProvider{searchFn: func(context.Context, string) (*provider.SearchResult, error) { return nil, errors.New("boom") }}}, []lastfm.SimilarTrack{{Artist: "A", Title: "B"}}, "L", 0.8, true, newCandidatePool())
	lfmNoTags := &covLastfm{
		topTagsFn: func(context.Context, string, string, int) ([]string, error) { return nil, errors.New("no tags") },
		tagTracksFn: func(context.Context, string, int) ([]lastfm.SimilarTrack, error) {
			return []lastfm.SimilarTrack{{Artist: "G1", Title: "S1"}}, nil
		},
	}
	collectLastfmTags(t.Context(), Request{Seed: baseReq.Seed, Provider: richSimProv, Lastfm: lfmNoTags}, 0, 1, false, newCandidatePool())
	collectLastfmTags(t.Context(), Request{Seed: baseReq.Seed, Provider: richSimProv, Lastfm: lfmNoTags}, 1, 2, false, newCandidatePool())
	collectLastfmTags(t.Context(), Request{Seed: provider.Track{Artist: "A"}, Provider: richSimProv, Lastfm: lfmNoTags}, 0, 1, false, newCandidatePool())

	// PureDiscovery with tagTracks error
	pureErrReq := baseReq
	pureErrReq.Similarity = 0.05
	pureErrReq.Cache = nil
	pureErrReq.Lastfm = &covLastfm{
		topTagsFn:   func(context.Context, string, string, int) ([]string, error) { return []string{"x"}, nil },
		tagTracksFn: func(context.Context, string, int) ([]lastfm.SimilarTrack, error) { return nil, errors.New("tag fail") },
	}
	collectPureDiscoveryBand(t.Context(), pureErrReq, newCandidatePool())

	// collectRecommendationsTracks: empty recs, pureDiscovery without discovery station, non-pureDiscovery
	collectRecommendationsTracks(t.Context(), Request{Provider: &covProvider{name: "Apple"}}, true, newCandidatePool())
	collectRecommendationsTracks(t.Context(), Request{Provider: richSimProv, Seed: baseReq.Seed}, false, newCandidatePool())

	// AI Rescue: fast local planner with LovedSeeds, DislikedArtists (>5), error/nil plan, valid plan
	aiProv := &covProvider{
		name: "Apple",
		searchFn: func(_ context.Context, q string) (*provider.SearchResult, error) {
			return &provider.SearchResult{Tracks: []provider.Track{{ID: "ai1", Artist: "AIArt", Title: "AISong"}}}, nil
		},
	}
	aiReq := Request{
		Seed:            provider.Track{Artist: "Seed", Title: "Song", Genres: []string{"Jazz"}},
		LovedSeeds:      []provider.Track{{Artist: "L1", Title: "T1"}, {Artist: "L2", Title: "T2"}},
		DislikedArtists: map[string]bool{"d1": true, "d2": true, "d3": true, "d4": true, "d5": true, "d6": true},
		Similarity:      0.50,
		Limit:           4,
		Provider:        aiProv,
		AIPlanner: &covPlanner{
			name: "ollama:llama3",
			plan: &vibe.VibePlan{SeedTracks: []vibe.SeedTrack{{Artist: "AIArt", Title: "AISong"}}},
		},
	}
	resAI, err := Recommend(t.Context(), aiReq)
	if err != nil || len(resAI.Tracks) == 0 {
		t.Fatalf("AI rescue Recommend = (%d, %v)", len(resAI.Tracks), err)
	}
	// AI planner error path + slow/non-local planner check
	aiReq.AIPlanner = &covPlanner{name: "ollama", err: errors.New("llm down")}
	collectAIRescue(t.Context(), aiReq, newCandidatePool())
	if isFastLocalPlanner("openai:gpt-4") || !isFastLocalPlanner("apple-fm") {
		t.Fatal("isFastLocalPlanner mismatch")
	}

	// collectFallbackQueries: empty queries, search error, nil result
	collectFallbackQueries(t.Context(), Request{Seed: provider.Track{}, Similarity: 0.95, Provider: aiProv}, newCandidatePool())
	collectFallbackQueries(t.Context(), Request{
		Seed:       provider.Track{Artist: "A", Title: "B"},
		Similarity: 0.50,
		Provider:   &covProvider{searchFn: func(context.Context, string) (*provider.SearchResult, error) { return nil, errors.New("fb err") }},
	}, newCandidatePool())
	collectFallbackQueries(t.Context(), Request{
		Seed:       provider.Track{Artist: "A", Title: "B"},
		Similarity: 0.50,
		Provider:   &covProvider{searchFn: func(context.Context, string) (*provider.SearchResult, error) { return nil, nil }},
	}, newCandidatePool())

	// Misc helpers: isExcluded by ID / CatalogID / key, similarityBandDescription all 4 bands, subTimeout expired / short / long, dedupeStrings
	if !isExcluded(provider.Track{ID: "i.1", CatalogID: "c1"}, map[string]bool{"c1": true}, nil) {
		t.Fatal("expected excluded by CatalogID")
	}
	if !isExcluded(provider.Track{ID: "p1", CatalogID: "c2"}, map[string]bool{"p1": true}, nil) {
		t.Fatal("expected excluded by ID")
	}
	if !isExcluded(provider.Track{Artist: "Art", Title: "Song"}, nil, map[string]bool{RawTrackKey("Art", "Song"): true}) {
		t.Fatal("expected excluded by ExcludeKeys")
	}
	for _, s := range []float64{0.7, 0.5, 0.3, 0.1} {
		if similarityBandDescription(s) == "" {
			t.Fatalf("empty band desc for %.1f", s)
		}
	}
	expiredCtx, cancelExp := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancelExp()
	cExp, fExp := subTimeout(expiredCtx, time.Second, 0.5)
	fExp()
	_ = cExp
	shortCtx, cancelShort := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer cancelShort()
	cShort, fShort := subTimeout(shortCtx, 5*time.Second, 0.1) // scaled=12ms < 50ms while rem > 100ms -> clamps to 50ms
	fShort()
	_ = cShort
	if got := dedupeStrings([]string{"", "a", "a", "b"}); len(got) != 2 {
		t.Fatalf("dedupeStrings = %v", got)
	}

	// Deterministic collectLastfmSimilar artist Search error (not dependent on shuffle)
	errCache := NewSessionCache()
	errCache.setLastfmTracks(TrackKey("Seed", "Song"), nil)
	errCache.setLastfmArtists(NormalizeArtist("Seed"), []lastfm.SimilarArtist{{Name: "ErrArtist", Match: 0.9}})
	collectLastfmSimilar(t.Context(), Request{
		Seed:   provider.Track{Artist: "Seed", Title: "Song"},
		Cache:  errCache,
		Lastfm: &lastfm.Client{},
		Provider: &covProvider{searchFn: func(context.Context, string) (*provider.SearchResult, error) {
			return nil, errors.New("artist search err")
		}},
	}, 0, 1, 0, 1, false, newCandidatePool())

	// Deterministic collectLastfmTags filtering: with fewer than 5 usable tracks,
	// every shuffled item is inspected, so both SameArtist and IsDislikedArtist
	// branches always run regardless of shuffle order.
	tagCache := NewSessionCache()
	tagCache.setLastfmTags(TrackKey("Seed", "Song"), []string{"rock"})
	tagCache.setLastfmTagTracks("rock", []lastfm.SimilarTrack{
		{Artist: "Seed", Title: "OwnTrack"},
		{Artist: "Blocked", Title: "BlockedTrack"},
		{Artist: "Other1", Title: "Good1"},
		{Artist: "Other2", Title: "Good2"},
	})
	collectLastfmTags(t.Context(), Request{
		Seed:            provider.Track{Artist: "Seed", Title: "Song"},
		Cache:           tagCache,
		Lastfm:          &lastfm.Client{},
		DislikedArtists: map[string]bool{NormalizeArtist("Blocked"): true},
		Provider: &covProvider{searchFn: func(_ context.Context, q string) (*provider.SearchResult, error) {
			return &provider.SearchResult{Tracks: []provider.Track{{ID: "id-" + q, Artist: "Other1", Title: "Good1"}}}, nil
		}},
	}, 0, 1, false, newCandidatePool())
}
