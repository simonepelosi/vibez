package discovery

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/lastfm"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/vibe"
)

type stubCatalogProvider struct {
	name            string
	songArtist      map[string]string
	similarArtists  map[string][]provider.Artist
	artistTopSongs  map[string][]provider.Track
	stationTracks   map[string][]provider.Track
	searchTracks    map[string][]provider.Track
	recommendations []provider.RecommendationGroup
	playlistTracks  map[string][]provider.Track
	libraryTracks   []provider.Track

	artistLookupCalls atomic.Int32
	similarCalls      atomic.Int32
}

func (p *stubCatalogProvider) Name() string          { return p.name }
func (p *stubCatalogProvider) IsAuthenticated() bool { return true }

func (p *stubCatalogProvider) Search(_ context.Context, query string) (*provider.SearchResult, error) {
	if tracks, ok := p.searchTracks[strings.ToLower(strings.TrimSpace(query))]; ok {
		return &provider.SearchResult{Tracks: tracks}, nil
	}
	// Substring fallback for flexible test queries.
	var out []provider.Track
	low := strings.ToLower(strings.TrimSpace(query))
	for k, list := range p.searchTracks {
		if strings.Contains(low, k) || strings.Contains(k, low) {
			out = append(out, list...)
		}
	}
	return &provider.SearchResult{Tracks: out}, nil
}

func (p *stubCatalogProvider) GetLibraryTracks(_ context.Context) ([]provider.Track, error) {
	return p.libraryTracks, nil
}
func (p *stubCatalogProvider) GetLibraryPlaylists(_ context.Context) ([]provider.Playlist, error) {
	return nil, nil
}
func (p *stubCatalogProvider) GetPlaylistTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return nil, nil
}
func (p *stubCatalogProvider) GetAlbumTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return nil, nil
}
func (p *stubCatalogProvider) GetLibraryAlbumTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return nil, nil
}
func (p *stubCatalogProvider) GetArtistAlbums(_ context.Context, _ string) ([]provider.Album, error) {
	return nil, nil
}
func (p *stubCatalogProvider) GetCatalogPlaylistTracks(_ context.Context, id string) ([]provider.Track, error) {
	return p.playlistTracks[id], nil
}
func (p *stubCatalogProvider) CreatePlaylist(_ context.Context, _ string, _ []string) (provider.Playlist, error) {
	return provider.Playlist{}, nil
}
func (p *stubCatalogProvider) SetSongRating(_ context.Context, _ string, _ provider.Rating) error {
	return nil
}
func (p *stubCatalogProvider) GetSongRating(_ context.Context, _ string) (provider.Rating, error) {
	return provider.RatingNone, nil
}
func (p *stubCatalogProvider) GetRecommendations(_ context.Context) ([]provider.RecommendationGroup, error) {
	return p.recommendations, nil
}
func (p *stubCatalogProvider) GetStationTracks(_ context.Context, seed string) ([]provider.Track, error) {
	return p.stationTracks[seed], nil
}
func (p *stubCatalogProvider) AddToPlaylist(_ context.Context, _, _ string) error { return nil }

func (p *stubCatalogProvider) GetSongArtistID(_ context.Context, songID string) (string, error) {
	p.artistLookupCalls.Add(1)
	if id, ok := p.songArtist[songID]; ok {
		return id, nil
	}
	return "", context.Canceled
}

func (p *stubCatalogProvider) GetSimilarArtists(_ context.Context, artistID string, _ int) ([]provider.Artist, error) {
	p.similarCalls.Add(1)
	return p.similarArtists[artistID], nil
}

func (p *stubCatalogProvider) GetArtistTopSongs(_ context.Context, artistID string, _ int) ([]provider.Track, error) {
	return p.artistTopSongs[artistID], nil
}

type stubLastfm struct {
	similarTracks  []lastfm.SimilarTrack
	similarArtists []lastfm.SimilarArtist
	tags           []string
	tagTracks      map[string][]lastfm.SimilarTrack
	calls          atomic.Int32
}

func (s *stubLastfm) GetSimilarTracks(_ context.Context, _, _ string, _ int) ([]lastfm.SimilarTrack, error) {
	s.calls.Add(1)
	return s.similarTracks, nil
}
func (s *stubLastfm) GetSimilarArtists(_ context.Context, _ string, _ int) ([]lastfm.SimilarArtist, error) {
	s.calls.Add(1)
	return s.similarArtists, nil
}
func (s *stubLastfm) GetTrackTopTags(_ context.Context, _, _ string, _ int) ([]string, error) {
	s.calls.Add(1)
	return s.tags, nil
}
func (s *stubLastfm) GetTagTopTracks(_ context.Context, tag string, _ int) ([]lastfm.SimilarTrack, error) {
	s.calls.Add(1)
	return s.tagTracks[strings.ToLower(tag)], nil
}

type stubAIPlanner struct {
	name  string
	seeds []vibe.SeedTrack
	calls atomic.Int32
}

func (p *stubAIPlanner) Name() string { return p.name }
func (p *stubAIPlanner) Plan(_ context.Context, _ vibe.PlanRequest) (*vibe.VibePlan, error) {
	p.calls.Add(1)
	return &vibe.VibePlan{SeedTracks: p.seeds}, nil
}

func TestRecommend_AppleSimilarAndLastfmConsensusDiversityAndFilters(t *testing.T) {
	prov := &stubCatalogProvider{
		name:       "Apple Music",
		songArtist: map[string]string{"seed-1": "art-daft"},
		similarArtists: map[string][]provider.Artist{
			"art-daft": {
				{ID: "art-justice", Name: "Justice"},
				{ID: "art-air", Name: "Air"},
				{ID: "art-bad", Name: "Disliked Band"},
				{ID: "art-modjo", Name: "Modjo"},
			},
		},
		artistTopSongs: map[string][]provider.Track{
			"art-justice": {
				{ID: "j1", Title: "D.A.N.C.E.", Artist: "Justice"},
				{ID: "j1-rem", Title: "D.A.N.C.E. (Remastered 2022)", Artist: "Justice"},
				{ID: "j2", Title: "Genesis", Artist: "Justice"},
				{ID: "j-kar", Title: "D.A.N.C.E. (Karaoke Version)", Artist: "Karaoke Band"},
			},
			"art-air": {
				{ID: "a1", Title: "Sexy Boy", Artist: "Air"},
				{ID: "a2", Title: "Kelly Watch the Stars", Artist: "Air"},
			},
			"art-bad": {
				{ID: "b1", Title: "Skip This", Artist: "Disliked Band"},
			},
			"art-modjo": {
				{ID: "m1", Title: "Lady (Hear Me Tonight)", Artist: "Modjo"},
			},
		},
		searchTracks: map[string][]provider.Track{
			"justice d.a.n.c.e.": {
				{ID: "j1", Title: "D.A.N.C.E.", Artist: "Justice"},
			},
			"cassius 1999": {
				{ID: "c1", Title: "1999", Artist: "Cassius"},
			},
		},
	}

	lfm := &stubLastfm{
		similarTracks: []lastfm.SimilarTrack{
			{Artist: "Justice", Title: "D.A.N.C.E.", Match: 0.92},
			{Artist: "Cassius", Title: "1999", Match: 0.78},
		},
	}

	res, err := Recommend(context.Background(), Request{
		Seed:            provider.Track{ID: "seed-1", Title: "Get Lucky", Artist: "Daft Punk", Genres: []string{"Electronic"}},
		Similarity:      0.75,
		Limit:           4,
		DislikedArtists: map[string]bool{NormalizeArtist("Disliked Band"): true},
		Provider:        prov,
		Lastfm:          lfm,
		Cache:           NewSessionCache(),
	})
	if err != nil {
		t.Fatalf("Recommend: %v", err)
	}
	if len(res.Tracks) != 4 {
		t.Fatalf("got %d tracks, want 4: %+v", len(res.Tracks), res.Tracks)
	}

	// Consensus track (Justice - D.A.N.C.E., endorsed by both Apple & Last.fm) should rank first.
	if res.Tracks[0].ID != "j1" {
		t.Errorf("top consensus track = %+v, want Justice D.A.N.C.E. (j1)", res.Tracks[0])
	}

	// Verify artist diversity (max 1 per artist), no disliked artists, no karaoke, no remaster dup.
	seenArtists := make(map[string]bool)
	for _, tr := range res.Tracks {
		na := NormalizeArtist(tr.Artist)
		if na == NormalizeArtist("Disliked Band") {
			t.Errorf("disliked artist leaked into results: %+v", tr)
		}
		if strings.Contains(strings.ToLower(tr.Title), "karaoke") {
			t.Errorf("karaoke leaked into results: %+v", tr)
		}
		if seenArtists[na] {
			t.Errorf("duplicate artist in diverse batch: %+v (all=%+v)", tr, res.Tracks)
		}
		seenArtists[na] = true
	}
	if res.Summary == "" || len(res.Sources) == 0 {
		t.Errorf("expected provenance summary and sources, got summary=%q sources=%v", res.Summary, res.Sources)
	}
}

func TestRecommend_SameArtistStrictness(t *testing.T) {
	prov := &stubCatalogProvider{
		name:       "Apple Music",
		songArtist: map[string]string{"seed-1": "art-daft"},
		artistTopSongs: map[string][]provider.Track{
			"art-daft": {
				{ID: "dp1", Title: "Around the World", Artist: "Daft Punk"},
				{ID: "dp2", Title: "Digital Love", Artist: "Daft Punk"},
			},
		},
		searchTracks: map[string][]provider.Track{
			"daft punk": {
				{ID: "other", Title: "Daft Punk Is Playing at My House", Artist: "LCD Soundsystem"},
				{ID: "dp3", Title: "Veridis Quo", Artist: "Daft Punk"},
			},
		},
	}

	res, err := Recommend(context.Background(), Request{
		Seed:       provider.Track{ID: "seed-1", Title: "Get Lucky", Artist: "Daft Punk"},
		Similarity: 0.95,
		Limit:      5,
		Provider:   prov,
	})
	if err != nil {
		t.Fatalf("Recommend same artist: %v", err)
	}
	if len(res.Tracks) != 3 {
		t.Fatalf("got %d tracks, want 3 Daft Punk tracks: %+v", len(res.Tracks), res.Tracks)
	}
	for _, tr := range res.Tracks {
		if !SameArtist("Daft Punk", tr.Artist) {
			t.Errorf("non-seed artist returned in same-artist mode: %+v", tr)
		}
	}
}

func TestRecommend_SessionCacheAvoidsRedundantLookups(t *testing.T) {
	prov := &stubCatalogProvider{
		name:       "Apple Music",
		songArtist: map[string]string{"seed-1": "art-1"},
		similarArtists: map[string][]provider.Artist{
			"art-1": {
				{ID: "art-2", Name: "Artist Two"},
				{ID: "art-3", Name: "Artist Three"},
			},
		},
		artistTopSongs: map[string][]provider.Track{
			"art-2": {{ID: "t2a", Title: "Two A", Artist: "Artist Two"}, {ID: "t2b", Title: "Two B", Artist: "Artist Two"}},
			"art-3": {{ID: "t3a", Title: "Three A", Artist: "Artist Three"}, {ID: "t3b", Title: "Three B", Artist: "Artist Three"}},
		},
	}
	cache := NewSessionCache()
	req := Request{
		Seed:       provider.Track{ID: "seed-1", Title: "Origin", Artist: "Artist One"},
		Similarity: 0.75,
		Limit:      2,
		Provider:   prov,
		Cache:      cache,
	}

	if _, err := Recommend(context.Background(), req); err != nil {
		t.Fatalf("first Recommend: %v", err)
	}
	firstArtistCalls := prov.artistLookupCalls.Load()
	firstSimCalls := prov.similarCalls.Load()

	if _, err := Recommend(context.Background(), req); err != nil {
		t.Fatalf("second Recommend: %v", err)
	}
	if prov.artistLookupCalls.Load() != firstArtistCalls {
		t.Errorf("GetSongArtistID called again despite cache: %d -> %d", firstArtistCalls, prov.artistLookupCalls.Load())
	}
	if prov.similarCalls.Load() != firstSimCalls {
		t.Errorf("GetSimilarArtists called again despite cache: %d -> %d", firstSimCalls, prov.similarCalls.Load())
	}
}

func TestRecommend_ExploringSecondHopAndPureDiscoveryStation(t *testing.T) {
	prov := &stubCatalogProvider{
		name:       "Apple Music",
		songArtist: map[string]string{"seed-1": "art-1"},
		similarArtists: map[string][]provider.Artist{
			"art-1": {{ID: "art-hop1", Name: "Hop One"}},
			"art-hop1": {
				{ID: "art-1", Name: "Seed Artist"},
				{ID: "art-hop2", Name: "Hop Two"},
			},
		},
		artistTopSongs: map[string][]provider.Track{
			"art-hop2": {{ID: "h2-1", Title: "Second Hop Song", Artist: "Hop Two"}},
		},
		recommendations: []provider.RecommendationGroup{
			{
				Title: "Stations for You",
				Items: []provider.RecommendationItem{
					{ID: "ra.discovery", Kind: "station", Title: "Discovery Station"},
				},
			},
		},
		stationTracks: map[string][]provider.Track{
			"ra.discovery": {
				{ID: "ds1", Title: "Unexpected Gem", Artist: "Fresh Artist"},
				{ID: "ds2", Title: "Another Gem", Artist: "New Horizon"},
			},
		},
	}

	// Exploring (0.30) should find 2nd-hop artist tracks.
	expRes, err := Recommend(context.Background(), Request{
		Seed:       provider.Track{ID: "seed-1", Title: "Origin", Artist: "Seed Artist"},
		Similarity: 0.30,
		Limit:      2,
		Provider:   prov,
	})
	if err != nil {
		t.Fatalf("exploring Recommend: %v", err)
	}
	foundSecondHop := false
	for _, tr := range expRes.Tracks {
		if tr.Artist == "Hop Two" {
			foundSecondHop = true
		}
	}
	if !foundSecondHop {
		t.Errorf("exploring band missed 2nd-hop artist Hop Two: %+v", expRes.Tracks)
	}

	// Pure discovery (0.10) should pull from Discovery Station.
	pureRes, err := Recommend(context.Background(), Request{
		Seed:       provider.Track{ID: "seed-1", Title: "Origin", Artist: "Seed Artist"},
		Similarity: 0.10,
		Limit:      2,
		Provider:   prov,
	})
	if err != nil {
		t.Fatalf("pure discovery Recommend: %v", err)
	}
	if len(pureRes.Tracks) != 2 {
		t.Fatalf("pure discovery tracks = %+v, want 2 Discovery Station tracks", pureRes.Tracks)
	}
}

func TestRecommend_AIRescueAndDemoSkipsLastfm(t *testing.T) {
	prov := &stubCatalogProvider{
		name: "Apple Music",
		searchTracks: map[string][]provider.Track{
			"khruangbin time": {
				{ID: "k1", Title: "Time (You and I)", Artist: "Khruangbin"},
			},
		},
	}
	ai := &stubAIPlanner{
		name:  "apple-fm",
		seeds: []vibe.SeedTrack{{Artist: "Khruangbin", Title: "Time"}},
	}

	res, err := Recommend(context.Background(), Request{
		Seed:       provider.Track{ID: "seed", Title: "Obscure", Artist: "Unknown"},
		Similarity: 0.50,
		Limit:      1,
		Provider:   prov,
		AIPlanner:  ai,
	})
	if err != nil {
		t.Fatalf("Recommend with AI rescue: %v", err)
	}
	if ai.calls.Load() != 1 {
		t.Errorf("AI planner calls = %d, want 1", ai.calls.Load())
	}
	if len(res.Tracks) != 1 || res.Tracks[0].ID != "k1" {
		t.Errorf("tracks = %+v, want Khruangbin k1", res.Tracks)
	}

	// Demo provider must never touch Last.fm.
	demoProv := &stubCatalogProvider{
		name: "Demo",
		searchTracks: map[string][]provider.Track{
			"radiohead": {{ID: "d1", Title: "Demo Song", Artist: "Radiohead"}},
		},
	}
	lfm := &stubLastfm{}
	_, _ = Recommend(context.Background(), Request{
		Seed:       provider.Track{ID: "s", Title: "Demo", Artist: "Other", Genres: []string{"Alternative"}},
		Similarity: 0.70,
		Limit:      1,
		Provider:   demoProv,
		Lastfm:     lfm,
	})
	if lfm.calls.Load() != 0 {
		t.Errorf("Demo provider called Last.fm %d times, want 0", lfm.calls.Load())
	}
}

func TestRecommend_LocalLibraryOfflineScoring(t *testing.T) {
	prov := &stubCatalogProvider{
		name: "Local",
		libraryTracks: []provider.Track{
			{ID: "local:seed", Title: "Everything In Its Right Place", Artist: "Radiohead", Album: "Kid A", Genres: []string{"Alternative"}, ReleaseDate: "2000"},
			{ID: "local:same", Title: "Pyramid Song", Artist: "Radiohead", Album: "Amnesiac", Genres: []string{"Alternative"}, ReleaseDate: "2001"},
			{ID: "local:genre", Title: "Teardrop", Artist: "Massive Attack", Album: "Mezzanine", Genres: []string{"Alternative"}, ReleaseDate: "1998"},
			{ID: "local:adj", Title: "Windowlicker", Artist: "Aphex Twin", Album: "Single", Genres: []string{"Electronic"}, ReleaseDate: "1999"},
			{ID: "local:diff", Title: "So What", Artist: "Miles Davis", Album: "Kind of Blue", Genres: []string{"Jazz"}, ReleaseDate: "1959"},
			{ID: "local:disliked", Title: "Bad Song", Artist: "Skip Band", Album: "X", Genres: []string{"Alternative"}, ReleaseDate: "2000"},
		},
	}
	lfm := &stubLastfm{}
	seed := prov.libraryTracks[0]

	// Same artist (0.95): only Radiohead.
	res, err := Recommend(context.Background(), Request{
		Seed:       seed,
		Similarity: 0.95,
		Limit:      3,
		ExcludeIDs: map[string]bool{"local:seed": true},
		Provider:   prov,
		Lastfm:     lfm,
	})
	if err != nil {
		t.Fatalf("local same artist: %v", err)
	}
	if len(res.Tracks) != 1 || res.Tracks[0].ID != "local:same" {
		t.Fatalf("local same artist = %+v, want local:same", res.Tracks)
	}
	if lfm.calls.Load() != 0 {
		t.Fatalf("local discovery must stay offline, got %d Last.fm calls", lfm.calls.Load())
	}

	// Same genre (0.50) with DislikedArtists excludes Skip Band and prefers Massive Attack over Miles Davis.
	res, err = Recommend(context.Background(), Request{
		Seed:            seed,
		Similarity:      0.50,
		Limit:           2,
		ExcludeIDs:      map[string]bool{"local:seed": true},
		DislikedArtists: map[string]bool{NormalizeArtist("Skip Band"): true},
		Provider:        prov,
		Lastfm:          lfm,
	})
	if err != nil {
		t.Fatalf("local same genre: %v", err)
	}
	if len(res.Tracks) != 2 || res.Tracks[0].ID != "local:genre" {
		t.Fatalf("local same genre = %+v, want Massive Attack first", res.Tracks)
	}
	for _, tr := range res.Tracks {
		if tr.Artist == "Skip Band" {
			t.Errorf("disliked artist included in local discovery: %+v", tr)
		}
	}

	// Pure discovery (0.10): prefers Jazz (Miles Davis) over same-genre Alternative.
	res, err = Recommend(context.Background(), Request{
		Seed:       seed,
		Similarity: 0.10,
		Limit:      1,
		ExcludeIDs: map[string]bool{"local:seed": true},
		Provider:   prov,
	})
	if err != nil {
		t.Fatalf("local pure discovery: %v", err)
	}
	if len(res.Tracks) != 1 || res.Tracks[0].ID != "local:diff" {
		t.Fatalf("local pure discovery = %+v, want Miles Davis (local:diff)", res.Tracks)
	}
}

func TestFilterHelpers(t *testing.T) {
	if got := NormalizeBaseTitle("Paranoid Android (Remastered 2017)"); got != "paranoid android" {
		t.Errorf("NormalizeBaseTitle = %q, want %q", got, "paranoid android")
	}
	if got := NormalizeBaseTitle("Get Lucky [feat. Pharrell Williams] - Radio Edit"); got != "get lucky" {
		t.Errorf("NormalizeBaseTitle = %q, want %q", got, "get lucky")
	}
	// Meaningful parentheticals, symphony movements, and bracket-only titles must stay distinct.
	if p1, p2 := NormalizeBaseTitle("Song (Part 1)"), NormalizeBaseTitle("Song (Part 2)"); p1 == p2 {
		t.Errorf("Part 1 and Part 2 collapsed together: %q", p1)
	}
	if m1, m2 := NormalizeBaseTitle("Symphony No. 5 - I. Allegro"), NormalizeBaseTitle("Symphony No. 5 - II. Andante"); m1 == m2 {
		t.Errorf("symphony movements collapsed together: %q", m1)
	}
	if u, inter := NormalizeBaseTitle("[untitled]"), NormalizeBaseTitle("(Interlude)"); u == "" || inter == "" || u == inter {
		t.Errorf("bracket-only titles collapsed or emptied: untitled=%q interlude=%q", u, inter)
	}
	// Whole-word edition matching must not strip "(Left Side)", "(Monologue)", or "(Dancing With Myself)".
	for _, keep := range []string{"Song (Left Side)", "Song (Monologue)", "Song (Dancing With Myself)"} {
		if got := NormalizeBaseTitle(keep); got == "song" {
			t.Errorf("NormalizeBaseTitle(%q) stripped non-edition phrase -> %q", keep, got)
		}
	}
	for _, strip := range []string{"Song (Mono)", "Song (2009 Mono Remaster)", "Song (with SZA)", "Song (ft. Drake)"} {
		if got := NormalizeBaseTitle(strip); got != "song" {
			t.Errorf("NormalizeBaseTitle(%q) = %q, want %q", strip, got, "song")
		}
	}

	seed := provider.Track{Artist: "Daft Punk", Title: "Get Lucky"}
	if !IsUnwantedCover(seed, provider.Track{Artist: "Party Karaoke", Title: "Get Lucky"}) {
		t.Error("expected karaoke cover to be rejected")
	}
	if !IsUnwantedCover(seed, provider.Track{Artist: "8-Bit Arcade", Title: "Get Lucky"}) {
		t.Error("expected 8-bit cover to be rejected")
	}
	if IsUnwantedCover(provider.Track{Artist: "Karaoke Stars", Title: "Song"}, provider.Track{Artist: "Karaoke Band", Title: "Other"}) {
		t.Error("seed containing karaoke should not reject karaoke candidates")
	}
}

func TestSplitArtistsAndPlaceholders(t *testing.T) {
	parts := SplitArtists("Drake & 21 Savage")
	disliked := make(map[string]bool, len(parts))
	for _, p := range parts {
		disliked[p] = true
	}
	if !IsDislikedArtist("Drake", disliked) {
		t.Errorf("expected Drake to match dislike of 'Drake & 21 Savage', parts=%v", parts)
	}
	if !IsDislikedArtist("21 Savage", disliked) {
		t.Errorf("expected 21 Savage to match dislike of 'Drake & 21 Savage', parts=%v", parts)
	}
	if !IsDislikedArtist("Drake feat. Rihanna", disliked) {
		t.Errorf("expected Drake feat. Rihanna to match dislike of 'Drake & 21 Savage'")
	}
	if IsDislikedArtist("Kendrick Lamar", disliked) {
		t.Errorf("Kendrick Lamar should not match Drake & 21 Savage ban")
	}

	for _, placeholder := range []string{"Unknown Artist", "unknown", "Various Artists", ""} {
		if got := SplitArtists(placeholder); len(got) != 0 {
			t.Errorf("SplitArtists(%q) = %v, want empty (placeholder must not ban unrelated files)", placeholder, got)
		}
	}
}

func TestBestCatalogMatch_RequiresArtistAndTitle(t *testing.T) {
	seed := provider.Track{Artist: "Seed", Title: "Song"}
	// Exact title by a completely different artist must be rejected (#316 review #7).
	got := BestCatalogMatch("Adele", "Hello", seed, []provider.Track{
		{ID: "wrong", Artist: "Lionel Richie", Title: "Hello"},
	})
	if got != nil {
		t.Fatalf("BestCatalogMatch(Adele, Hello) matched wrong artist: %+v", got)
	}

	got = BestCatalogMatch("Adele", "Hello", seed, []provider.Track{
		{ID: "wrong", Artist: "Lionel Richie", Title: "Hello"},
		{ID: "right", Artist: "Adele", Title: "Hello (Album Version)"},
	})
	if got == nil || got.ID != "right" {
		t.Fatalf("BestCatalogMatch(Adele, Hello) = %+v, want right", got)
	}
}

type hangingLastfm struct{}

func (h *hangingLastfm) GetSimilarTracks(ctx context.Context, _, _ string, _ int) ([]lastfm.SimilarTrack, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (h *hangingLastfm) GetSimilarArtists(ctx context.Context, _ string, _ int) ([]lastfm.SimilarArtist, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (h *hangingLastfm) GetTrackTopTags(ctx context.Context, _, _ string, _ int) ([]string, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (h *hangingLastfm) GetTagTopTracks(ctx context.Context, _ string, _ int) ([]lastfm.SimilarTrack, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRecommend_HangingLastfmDoesNotStarveFallback(t *testing.T) {
	prov := &stubCatalogProvider{
		name: "Apple Music",
		searchTracks: map[string][]provider.Track{
			"radiohead": {{ID: "fb1", Title: "Fallback Track", Artist: "Radiohead"}},
			"daft punk": {{ID: "fb2", Title: "Fallback Electronic", Artist: "Daft Punk"}},
		},
	}

	// Short parent context with a hanging Last.fm client: subTimeout must cut
	// Last.fm early so the fallback search still runs with live context (#316 review #8).
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()

	res, err := Recommend(ctx, Request{
		Seed:       provider.Track{ID: "seed", Title: "Origin", Artist: "Daft Punk", Genres: []string{"Electronic"}},
		Similarity: 0.70,
		Limit:      1,
		Provider:   prov,
		Lastfm:     &hangingLastfm{},
	})
	if err != nil {
		t.Fatalf("Recommend with hanging Last.fm failed: %v", err)
	}
	if len(res.Tracks) == 0 {
		t.Fatal("expected fallback track after hanging Last.fm timed out")
	}
}
