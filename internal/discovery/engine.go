// Package discovery implements vibez's multi-source music discovery engine.
//
// For streaming providers (e.g. Apple Music), it blends real catalog artist
// relationships, per-song stations, personalized recommendations, and Last.fm's
// public similarity/tag graph—falling back to an optional fast local AI planner
// and an expanded multi-genre artist pool only when primary sources yield too
// few candidates. For offline local libraries (--local), it scores library
// tracks directly by artist, genre, era, and session feedback without any
// network requests.
package discovery

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/simone-vibes/vibez/internal/lastfm"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/vibe"
)

const (
	// DefaultAutoRefillCap is the number of tracks queued ahead per auto-mode
	// discovery refill cycle, giving instant skip headroom and queue visibility.
	DefaultAutoRefillCap = 4

	// AutoRefillThreshold triggers the next background refill once this many
	// tracks or fewer remain ahead of the currently playing song.
	AutoRefillThreshold = 2

	// SameArtistThreshold is the similarity level at and above which discovery
	// strictly restricts results to the seed artist (#162).
	SameArtistThreshold = 0.85

	maxResolveConcurrency = 4
	primarySourceTimeout  = 8 * time.Second
	lastfmSourceTimeout   = 4 * time.Second
	aiRescueTimeout       = 5 * time.Second
)

// SimilarArtistsProvider is optionally implemented by providers that expose
// catalog artist similarity and top-song views (such as Apple Music).
type SimilarArtistsProvider interface {
	GetSongArtistID(ctx context.Context, songID string) (string, error)
	GetSimilarArtists(ctx context.Context, artistID string, limit int) ([]provider.Artist, error)
	GetArtistTopSongs(ctx context.Context, artistID string, limit int) ([]provider.Track, error)
}

// LastfmClient abstracts Last.fm's public read-only similarity and tag methods.
type LastfmClient interface {
	GetSimilarTracks(ctx context.Context, artist, track string, limit int) ([]lastfm.SimilarTrack, error)
	GetSimilarArtists(ctx context.Context, artist string, limit int) ([]lastfm.SimilarArtist, error)
	GetTrackTopTags(ctx context.Context, artist, track string, limit int) ([]string, error)
	GetTagTopTracks(ctx context.Context, tag string, limit int) ([]lastfm.SimilarTrack, error)
}

// Request configures one discovery recommendation cycle.
type Request struct {
	Seed            provider.Track
	LovedSeeds      []provider.Track
	Similarity      float64 // 0.0 (pure discovery) .. 1.0 (same artist)
	Limit           int
	ExcludeIDs      map[string]bool
	ExcludeKeys     map[string]bool
	DislikedArtists map[string]bool
	RecentArtists   map[string]int

	Provider  provider.Provider
	Lastfm    LastfmClient // optional; nil in offline/local/demo modes
	AIPlanner vibe.Planner // optional; fast local LLM rescue only when primary sources are thin
	Cache     *SessionCache
}

// Result holds the ranked, diversified tracks returned by Recommend along with
// human-readable provenance and any non-fatal backend warnings.
type Result struct {
	Tracks   []provider.Track
	Sources  []string
	Summary  string
	Warnings []string
}

type candidate struct {
	track   provider.Track
	score   float64
	sources map[string]bool
}

type candidatePool struct {
	mu       sync.Mutex
	byKey    map[string]*candidate
	warnings []string
}

func newCandidatePool() *candidatePool {
	return &candidatePool{byKey: make(map[string]*candidate)}
}

func (p *candidatePool) add(t provider.Track, score float64, source string, req Request, allowSameArtist bool) {
	if strings.TrimSpace(t.Title) == "" || strings.TrimSpace(t.Artist) == "" {
		return
	}
	if isExcluded(t, req.ExcludeIDs, req.ExcludeKeys) {
		return
	}
	if IsUnwantedCover(req.Seed, t) {
		return
	}
	isSame := SameArtist(req.Seed.Artist, t.Artist)
	if req.Similarity >= SameArtistThreshold && !isSame {
		return
	}
	if !allowSameArtist && isSame {
		return
	}
	if req.Similarity < SameArtistThreshold && IsDislikedArtist(t.Artist, req.DislikedArtists) {
		return
	}

	key := TrackKey(t.Artist, t.Title)
	if key == "||" {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if existing, ok := p.byKey[key]; ok {
		if !existing.sources[source] {
			existing.sources[source] = true
			// Multi-source consensus bonus (e.g. Apple + Last.fm agree).
			existing.score = max(existing.score, score) + 0.35
		} else if score > existing.score {
			existing.score = score
		}
		return
	}
	p.byKey[key] = &candidate{
		track:   t,
		score:   score,
		sources: map[string]bool{source: true},
	}
}

func (p *candidatePool) addWarning(w string) {
	w = strings.TrimSpace(w)
	if w == "" {
		return
	}
	p.mu.Lock()
	p.warnings = append(p.warnings, w)
	p.mu.Unlock()
}

func (p *candidatePool) count() int {
	p.mu.Lock()
	n := len(p.byKey)
	p.mu.Unlock()
	return n
}

func (p *candidatePool) finalize(req Request) ([]provider.Track, []string, []string) {
	p.mu.Lock()
	items := make([]candidate, 0, len(p.byKey))
	for _, c := range p.byKey {
		items = append(items, *c)
	}
	warnings := dedupeStrings(p.warnings)
	p.mu.Unlock()

	if len(items) == 0 {
		return nil, nil, warnings
	}

	sameArtistOnly := req.Similarity >= SameArtistThreshold
	lovedArtists := make(map[string]bool, len(req.LovedSeeds))
	lovedGenres := make(map[string]bool)
	for _, lt := range req.LovedSeeds {
		if na := NormalizeArtist(lt.Artist); na != "" {
			lovedArtists[na] = true
		}
		for g := range genreSet(lt.Genres) {
			lovedGenres[g] = true
		}
	}

	for i := range items {
		na := NormalizeArtist(items[i].track.Artist)
		if lovedArtists[na] {
			items[i].score += 0.20
		}
		if hasGenreOverlap(lovedGenres, genreSet(items[i].track.Genres)) {
			items[i].score += 0.10
		}
		if !sameArtistOnly {
			if count := req.RecentArtists[na]; count > 0 {
				items[i].score -= 0.30 * float64(count)
			}
			// Gently prefer non-seed artists in the 0.65..0.85 band while still
			// keeping seed artist tracks eligible if needed.
			if SameArtist(req.Seed.Artist, items[i].track.Artist) {
				items[i].score -= 0.25
			}
		} else if req.Seed.Album != "" && !strings.EqualFold(req.Seed.Album, items[i].track.Album) {
			items[i].score += 0.12
		}
		// Slight freshness jitter so consecutive refills from the same seed vary.
		items[i].score += rand.Float64() * 0.16 //nolint:gosec // music shuffle
	}

	picked := selectDiverse(items, req.Limit, sameArtistOnly)
	if len(picked) == 0 {
		return nil, nil, warnings
	}

	// Tally which sources contributed to the selected tracks.
	pickedKeys := make(map[string]bool, len(picked))
	for _, t := range picked {
		pickedKeys[TrackKey(t.Artist, t.Title)] = true
	}
	sourceCounts := make(map[string]int)
	for _, c := range items {
		if !pickedKeys[TrackKey(c.track.Artist, c.track.Title)] {
			continue
		}
		for src := range c.sources {
			sourceCounts[src]++
		}
	}
	sources := make([]string, 0, len(sourceCounts))
	for src := range sourceCounts {
		sources = append(sources, src)
	}
	slices.SortFunc(sources, func(a, b string) int {
		if sourceCounts[a] != sourceCounts[b] {
			if sourceCounts[a] > sourceCounts[b] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	return picked, sources, warnings
}

// Recommend selects up to req.Limit diverse, non-duplicate tracks calibrated to
// req.Seed and req.Similarity.
func Recommend(ctx context.Context, req Request) (Result, error) {
	if req.Provider == nil {
		return Result{}, errors.New("no provider")
	}
	if req.Limit <= 0 {
		req.Limit = DefaultAutoRefillCap
	}
	req.Similarity = clampSimilarity(req.Similarity)

	if isLocalProvider(req.Provider) {
		return recommendLocal(ctx, req)
	}

	// Never leak demo queries to external Last.fm servers.
	if strings.EqualFold(strings.TrimSpace(req.Provider.Name()), "Demo") {
		req.Lastfm = nil
	}

	pool := newCandidatePool()
	simProv, hasSimProv := req.Provider.(SimilarArtistsProvider)

	// Give primary sources a bounded sub-deadline so a slow/hanging external
	// source (e.g. Last.fm) never consumes the entire parent context and
	// starves the fallback query rescue.
	primaryCtx, primaryCancel := subTimeout(ctx, primarySourceTimeout, 0.55)
	switch {
	case req.Similarity >= SameArtistThreshold:
		collectSameArtist(primaryCtx, req, simProv, hasSimProv, pool)
	case req.Similarity >= 0.65:
		collectSimilarBand(primaryCtx, req, simProv, hasSimProv, pool)
	case req.Similarity >= 0.45:
		collectGenreBand(primaryCtx, req, simProv, hasSimProv, pool)
	case req.Similarity >= 0.20:
		collectExploringBand(primaryCtx, req, simProv, hasSimProv, pool)
	default:
		collectPureDiscoveryBand(primaryCtx, req, pool)
	}
	primaryCancel()

	// Smart rescue 1: if primary sources produced fewer tracks than requested
	// and a fast on-device AI planner is available, ask it for targeted ideas.
	if pool.count() < req.Limit && req.Similarity < SameArtistThreshold &&
		req.AIPlanner != nil && isFastLocalPlanner(req.AIPlanner.Name()) {
		collectAIRescue(ctx, req, pool)
	}

	// Smart rescue 2: fallback query search (ensures offline/mock/demo providers
	// and API outages still produce results cleanly).
	if pool.count() < req.Limit {
		collectFallbackQueries(ctx, req, pool)
	}

	tracks, sources, warnings := pool.finalize(req)
	if len(tracks) == 0 {
		if len(warnings) == 0 {
			return Result{}, errors.New("no results")
		}
		return Result{Warnings: warnings}, fmt.Errorf("no results (%s)", strings.Join(warnings, "; "))
	}

	return Result{
		Tracks:   tracks,
		Sources:  sources,
		Summary:  formatSourceSummary(sources, req),
		Warnings: warnings,
	}, nil
}

// ── Band collectors ──────────────────────────────────────────────────────────

func collectSameArtist(ctx context.Context, req Request, simProv SimilarArtistsProvider, hasSimProv bool, pool *candidatePool) {
	var wg sync.WaitGroup

	if hasSimProv {
		wg.Go(func() {
			artistID, err := cachedSongArtistID(ctx, simProv, req.Cache, seedCatalogID(req.Seed))
			if err != nil {
				return
			}
			songs, err := cachedArtistTopSongs(ctx, simProv, req.Cache, artistID, 20)
			if err != nil {
				pool.addWarning(err.Error())
				return
			}
			for i, t := range songs {
				score := 1.0 - float64(i)*0.02
				pool.add(t, max(0.5, score), "Apple top songs", req, true)
			}
		})
	}

	queries := FallbackQueries(&req.Seed, req.Similarity)
	for _, q := range queries {
		term := q
		wg.Go(func() {
			res, err := req.Provider.Search(ctx, term)
			if err != nil {
				pool.addWarning(err.Error())
				return
			}
			if res == nil {
				return
			}
			for _, w := range res.Warnings {
				pool.addWarning(w)
			}
			for _, t := range res.Tracks {
				pool.add(t, 0.85, "Catalog search", req, true)
			}
		})
	}
	wg.Wait()
}

func collectSimilarBand(ctx context.Context, req Request, simProv SimilarArtistsProvider, hasSimProv bool, pool *candidatePool) {
	var wg sync.WaitGroup

	// 1. Apple Music Similar Artists -> top songs (from seed and latest loved seed).
	if hasSimProv {
		wg.Go(func() {
			collectAppleSimilarArtists(ctx, req, simProv, req.Seed, 0, 8, 4, "Apple similar", 1.0, true, pool)
		})
		if len(req.LovedSeeds) > 0 {
			loved := req.LovedSeeds[len(req.LovedSeeds)-1]
			if !SameArtist(req.Seed.Artist, loved.Artist) {
				wg.Go(func() {
					collectAppleSimilarArtists(ctx, req, simProv, loved, 0, 5, 2, "Apple similar", 0.92, true, pool)
				})
			}
		}
	}

	// 2. Apple Music Track Station (per-song acoustic/collaborative similarity).
	if seedID := seedCatalogID(req.Seed); seedID != "" {
		wg.Go(func() {
			tracks, err := req.Provider.GetStationTracks(ctx, seedID)
			if err != nil || len(tracks) == 0 {
				return
			}
			for _, t := range tracks {
				pool.add(t, 0.90, "Apple station", req, true)
			}
		})
	}

	// 3. Last.fm high-match track.getSimilar + artist.getSimilar.
	if req.Lastfm != nil {
		wg.Go(func() {
			lfmCtx, cancel := subTimeout(ctx, lastfmSourceTimeout, 0.50)
			defer cancel()
			collectLastfmSimilar(lfmCtx, req, 0.25, 1.0, 5, 2, true, pool)
		})
	}

	wg.Wait()
}

func collectGenreBand(ctx context.Context, req Request, simProv SimilarArtistsProvider, hasSimProv bool, pool *candidatePool) {
	var wg sync.WaitGroup

	// 1. Deeper ranks of Apple similar artists + 2nd-hop expansion.
	if hasSimProv {
		wg.Go(func() {
			collectAppleSimilarArtists(ctx, req, simProv, req.Seed, 3, 15, 4, "Apple similar", 0.92, false, pool)
		})
	}

	// 2. Apple Station tracks (excluding seed artist).
	if seedID := seedCatalogID(req.Seed); seedID != "" {
		wg.Go(func() {
			tracks, err := req.Provider.GetStationTracks(ctx, seedID)
			if err != nil || len(tracks) == 0 {
				return
			}
			for _, t := range tracks {
				pool.add(t, 0.82, "Apple station", req, false)
			}
		})
	}

	// 3. Last.fm mid-match similar tracks + primary micro-genre tag top tracks.
	if req.Lastfm != nil {
		wg.Go(func() {
			lfmCtx, cancel := subTimeout(ctx, lastfmSourceTimeout, 0.50)
			defer cancel()
			collectLastfmSimilar(lfmCtx, req, 0.05, 0.65, 3, 2, false, pool)
		})
		wg.Go(func() {
			lfmCtx, cancel := subTimeout(ctx, lastfmSourceTimeout, 0.50)
			defer cancel()
			collectLastfmTags(lfmCtx, req, 0, 2, false, pool)
		})
	}

	wg.Wait()
}

func collectExploringBand(ctx context.Context, req Request, simProv SimilarArtistsProvider, hasSimProv bool, pool *candidatePool) {
	var wg sync.WaitGroup

	// 1. Apple 2nd-hop similar artists (similar artists of a similar artist).
	if hasSimProv {
		wg.Go(func() {
			collectAppleSecondHop(ctx, req, simProv, pool)
		})
	}

	// 2. Last.fm secondary tags + adjacent genre tag tracks.
	if req.Lastfm != nil {
		wg.Go(func() {
			lfmCtx, cancel := subTimeout(ctx, lastfmSourceTimeout, 0.50)
			defer cancel()
			collectLastfmTags(lfmCtx, req, 1, 3, false, pool)
		})
	}

	// 3. Personalized Apple Music recommendations (stations/playlists).
	wg.Go(func() {
		collectRecommendationsTracks(ctx, req, false, pool)
	})

	wg.Wait()
}

func collectPureDiscoveryBand(ctx context.Context, req Request, pool *candidatePool) {
	var wg sync.WaitGroup

	// 1. Personalized recommendations (Discovery Station, recommended playlists).
	wg.Go(func() {
		collectRecommendationsTracks(ctx, req, true, pool)
	})

	// 2. Last.fm orthogonal cross-genre tags.
	if req.Lastfm != nil {
		wg.Go(func() {
			lfmCtx, cancel := subTimeout(ctx, lastfmSourceTimeout, 0.50)
			defer cancel()
			excludeTags := slices.Clone(req.Seed.Genres)
			if tags, err := cachedLastfmTags(lfmCtx, req.Lastfm, req.Cache, req.Seed.Artist, req.Seed.Title); err == nil {
				excludeTags = append(excludeTags, tags...)
			}
			tags := DiverseDiscoveryTags(excludeTags)
			if len(tags) > 2 {
				tags = tags[:2]
			}
			var targets []lastfm.SimilarTrack
			for _, tag := range tags {
				tt, err := cachedLastfmTagTracks(lfmCtx, req.Lastfm, req.Cache, tag)
				if err != nil || len(tt) == 0 {
					continue
				}
				rand.Shuffle(len(tt), func(i, j int) { //nolint:gosec // music shuffle
					tt[i], tt[j] = tt[j], tt[i]
				})
				for i := 0; i < len(tt) && i < 3; i++ {
					targets = append(targets, tt[i])
				}
			}
			resolveLastfmTargets(lfmCtx, req, targets, "Last.fm tags", 0.85, false, pool)
		})
	}

	wg.Wait()
}

// ── Source helpers ───────────────────────────────────────────────────────────

func collectAppleSimilarArtists(
	ctx context.Context,
	req Request,
	simProv SimilarArtistsProvider,
	anchor provider.Track,
	rankStart, rankEnd, maxArtists int,
	sourceLabel string,
	baseScore float64,
	allowSameArtist bool,
	pool *candidatePool,
) {
	songID := seedCatalogID(anchor)
	if songID == "" {
		return
	}
	artistID, err := cachedSongArtistID(ctx, simProv, req.Cache, songID)
	if err != nil {
		return
	}
	artists, err := cachedSimilarArtists(ctx, simProv, req.Cache, artistID, 15)
	if err != nil || len(artists) == 0 {
		return
	}
	if rankStart >= len(artists) {
		rankStart = 0
	}
	if rankEnd > len(artists) || rankEnd <= rankStart {
		rankEnd = len(artists)
	}
	window := slices.Clone(artists[rankStart:rankEnd])
	// Filter disliked artists and rotate away from over-used artists.
	filtered := make([]provider.Artist, 0, len(window))
	for _, a := range window {
		if IsDislikedArtist(a.Name, req.DislikedArtists) {
			continue
		}
		if !allowSameArtist && SameArtist(req.Seed.Artist, a.Name) {
			continue
		}
		filtered = append(filtered, a)
	}
	if len(filtered) == 0 {
		return
	}
	rand.Shuffle(len(filtered), func(i, j int) { //nolint:gosec // music shuffle
		filtered[i], filtered[j] = filtered[j], filtered[i]
	})
	// Sort fresher artists ahead of recently queued ones while keeping random tie-breaks.
	slices.SortStableFunc(filtered, func(a, b provider.Artist) int {
		ca := req.RecentArtists[NormalizeArtist(a.Name)]
		cb := req.RecentArtists[NormalizeArtist(b.Name)]
		switch {
		case ca < cb:
			return -1
		case ca > cb:
			return 1
		default:
			return 0
		}
	})
	if len(filtered) > maxArtists {
		filtered = filtered[:maxArtists]
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, maxResolveConcurrency)
	for _, art := range filtered {
		a := art
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			songs, err := cachedArtistTopSongs(ctx, simProv, req.Cache, a.ID, 8)
			if err != nil || len(songs) == 0 {
				return
			}
			for i, t := range songs {
				score := baseScore - float64(i)*0.03
				pool.add(t, max(0.55, score), sourceLabel, req, allowSameArtist)
			}
		})
	}
	wg.Wait()
}

func collectAppleSecondHop(ctx context.Context, req Request, simProv SimilarArtistsProvider, pool *candidatePool) {
	songID := seedCatalogID(req.Seed)
	if songID == "" {
		return
	}
	artistID, err := cachedSongArtistID(ctx, simProv, req.Cache, songID)
	if err != nil {
		return
	}
	firstHop, err := cachedSimilarArtists(ctx, simProv, req.Cache, artistID, 15)
	if err != nil || len(firstHop) == 0 {
		return
	}
	// Pick 2 mid/lower-ranked first-hop artists and expand to their similar artists.
	start := min(len(firstHop)-1, 3)
	pivots := slices.Clone(firstHop[start:])
	rand.Shuffle(len(pivots), func(i, j int) { //nolint:gosec // music shuffle
		pivots[i], pivots[j] = pivots[j], pivots[i]
	})
	if len(pivots) > 2 {
		pivots = pivots[:2]
	}

	firstHopSet := make(map[string]bool, len(firstHop)+1)
	firstHopSet[artistID] = true
	for _, a := range firstHop {
		firstHopSet[a.ID] = true
	}

	var secondHop []provider.Artist
	seen := make(map[string]bool)
	for _, pivot := range pivots {
		hop, err := cachedSimilarArtists(ctx, simProv, req.Cache, pivot.ID, 10)
		if err != nil {
			continue
		}
		for _, a := range hop {
			if firstHopSet[a.ID] || seen[a.ID] || IsDislikedArtist(a.Name, req.DislikedArtists) {
				continue
			}
			seen[a.ID] = true
			secondHop = append(secondHop, a)
		}
	}
	if len(secondHop) == 0 {
		// Fall back to deeper first-hop artists if 2nd-hop had no novel artists.
		secondHop = pivots
	}
	rand.Shuffle(len(secondHop), func(i, j int) { //nolint:gosec // music shuffle
		secondHop[i], secondHop[j] = secondHop[j], secondHop[i]
	})
	if len(secondHop) > 4 {
		secondHop = secondHop[:4]
	}

	var wg sync.WaitGroup
	sem := make(chan struct{}, maxResolveConcurrency)
	for _, art := range secondHop {
		a := art
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			songs, err := cachedArtistTopSongs(ctx, simProv, req.Cache, a.ID, 6)
			if err != nil {
				return
			}
			for i, t := range songs {
				pool.add(t, max(0.60, 0.95-float64(i)*0.03), "Apple similar", req, false)
			}
		})
	}
	wg.Wait()
}

func collectLastfmSimilar(
	ctx context.Context,
	req Request,
	minMatch, maxMatch float64,
	maxTrackLookups, maxArtistLookups int,
	allowSameArtist bool,
	pool *candidatePool,
) {
	var (
		simTracks  []lastfm.SimilarTrack
		simArtists []lastfm.SimilarArtist
		wg         sync.WaitGroup
	)
	wg.Go(func() {
		simTracks, _ = cachedLastfmTracks(ctx, req.Lastfm, req.Cache, req.Seed.Artist, req.Seed.Title)
	})
	wg.Go(func() {
		simArtists, _ = cachedLastfmArtists(ctx, req.Lastfm, req.Cache, req.Seed.Artist)
	})
	wg.Wait()

	// Select track targets inside the match band, skipping excluded/disliked items.
	var targets []lastfm.SimilarTrack
	for _, st := range simTracks {
		if st.Match > 0 && (st.Match < minMatch || st.Match > maxMatch) {
			continue
		}
		if !allowSameArtist && SameArtist(req.Seed.Artist, st.Artist) {
			continue
		}
		if IsDislikedArtist(st.Artist, req.DislikedArtists) {
			continue
		}
		if req.ExcludeKeys[RawTrackKey(st.Artist, st.Title)] || req.ExcludeKeys[TrackKey(st.Artist, st.Title)] {
			continue
		}
		targets = append(targets, st)
	}
	// Shuffle within the selected band while biasing higher match scores first.
	if len(targets) > maxTrackLookups {
		// Take top 2*maxTrackLookups then shuffle so refills stay fresh.
		window := min(len(targets), maxTrackLookups*3)
		sub := slices.Clone(targets[:window])
		rand.Shuffle(len(sub), func(i, j int) { //nolint:gosec // music shuffle
			sub[i], sub[j] = sub[j], sub[i]
		})
		targets = sub[:maxTrackLookups]
	}

	var resolveWG sync.WaitGroup
	if len(targets) > 0 {
		resolveWG.Go(func() {
			resolveLastfmTargets(ctx, req, targets, "Last.fm", 0.92, allowSameArtist, pool)
		})
	}

	// Also sample a couple of similar artists in the match band.
	var artistPicks []lastfm.SimilarArtist
	for _, sa := range simArtists {
		if sa.Match > 0 && (sa.Match < minMatch || sa.Match > maxMatch) {
			continue
		}
		if IsDislikedArtist(sa.Name, req.DislikedArtists) {
			continue
		}
		if !allowSameArtist && SameArtist(req.Seed.Artist, sa.Name) {
			continue
		}
		artistPicks = append(artistPicks, sa)
	}
	if len(artistPicks) > maxArtistLookups {
		window := min(len(artistPicks), maxArtistLookups*4)
		sub := slices.Clone(artistPicks[:window])
		rand.Shuffle(len(sub), func(i, j int) { //nolint:gosec // music shuffle
			sub[i], sub[j] = sub[j], sub[i]
		})
		artistPicks = sub[:maxArtistLookups]
	}
	sem := make(chan struct{}, maxResolveConcurrency)
	for _, sa := range artistPicks {
		a := sa
		resolveWG.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			res, err := req.Provider.Search(ctx, a.Name)
			if err != nil || res == nil {
				return
			}
			for _, t := range res.Tracks {
				if !SameArtist(a.Name, t.Artist) {
					continue
				}
				score := 0.78 + a.Match*0.18
				pool.add(t, score, "Last.fm", req, allowSameArtist)
			}
		})
	}
	resolveWG.Wait()
}

func collectLastfmTags(ctx context.Context, req Request, tagStart, tagEnd int, allowSameArtist bool, pool *candidatePool) {
	tags, err := cachedLastfmTags(ctx, req.Lastfm, req.Cache, req.Seed.Artist, req.Seed.Title)
	var chosen []string
	if err == nil && len(tags) > 0 {
		start := min(tagStart, len(tags)-1)
		end := min(tagEnd, len(tags))
		if end <= start {
			end = len(tags)
		}
		chosen = slices.Clone(tags[start:end])
	}
	if len(chosen) == 0 {
		if g := PrimaryGenre(req.Seed.Genres); g != "" {
			if tagStart > 0 {
				chosen = []string{AdjacentGenre(g)}
			} else {
				chosen = []string{g}
			}
		}
	}
	if len(chosen) == 0 {
		return
	}

	var targets []lastfm.SimilarTrack
	for _, tag := range chosen {
		tt, err := cachedLastfmTagTracks(ctx, req.Lastfm, req.Cache, tag)
		if err != nil || len(tt) == 0 {
			continue
		}
		shuffled := slices.Clone(tt)
		rand.Shuffle(len(shuffled), func(i, j int) { //nolint:gosec // music shuffle
			shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
		})
		for _, st := range shuffled {
			if !allowSameArtist && SameArtist(req.Seed.Artist, st.Artist) {
				continue
			}
			if IsDislikedArtist(st.Artist, req.DislikedArtists) {
				continue
			}
			targets = append(targets, st)
			if len(targets) >= 5 {
				break
			}
		}
		if len(targets) >= 5 {
			break
		}
	}
	resolveLastfmTargets(ctx, req, targets, "Last.fm tags", 0.84, allowSameArtist, pool)
}

func resolveLastfmTargets(
	ctx context.Context,
	req Request,
	targets []lastfm.SimilarTrack,
	sourceLabel string,
	baseScore float64,
	allowSameArtist bool,
	pool *candidatePool,
) {
	if len(targets) == 0 {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxResolveConcurrency)
	for _, target := range targets {
		st := target
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			q := strings.TrimSpace(st.Artist + " " + st.Title)
			res, err := req.Provider.Search(ctx, q)
			if err != nil || res == nil {
				return
			}
			if best := BestCatalogMatch(st.Artist, st.Title, req.Seed, res.Tracks); best != nil {
				score := baseScore
				if st.Match > 0 {
					score = 0.78 + st.Match*0.25
				}
				pool.add(*best, score, sourceLabel, req, allowSameArtist)
			}
		})
	}
	wg.Wait()
}

func collectRecommendationsTracks(ctx context.Context, req Request, pureDiscovery bool, pool *candidatePool) {
	groups, err := cachedRecommendations(ctx, req.Provider, req.Cache)
	if err != nil || len(groups) == 0 {
		return
	}

	var stations []provider.RecommendationItem
	var playlists []provider.RecommendationItem
	for _, g := range groups {
		for _, item := range g.Items {
			switch item.Kind {
			case "station":
				stations = append(stations, item)
			case "playlist":
				playlists = append(playlists, item)
			}
		}
	}

	// Prefer Discovery Station when pureDiscovery is active.
	if pureDiscovery && len(stations) > 0 {
		for _, st := range stations {
			if strings.Contains(strings.ToLower(st.Title), "discover") {
				if tracks, err := req.Provider.GetStationTracks(ctx, st.ID); err == nil && len(tracks) > 0 {
					for _, t := range tracks {
						pool.add(t, 0.95, "Discovery station", req, false)
					}
					return
				}
			}
		}
	}

	// Otherwise sample a random recommended station or catalog playlist.
	if len(stations) > 0 {
		st := stations[rand.Intn(len(stations))] //nolint:gosec // music shuffle
		if tracks, err := req.Provider.GetStationTracks(ctx, st.ID); err == nil && len(tracks) > 0 {
			for _, t := range tracks {
				pool.add(t, 0.78, "Apple feed", req, false)
			}
		}
	}
	if len(playlists) > 0 {
		pl := playlists[rand.Intn(len(playlists))] //nolint:gosec // music shuffle
		if tracks, err := req.Provider.GetCatalogPlaylistTracks(ctx, pl.ID); err == nil && len(tracks) > 0 {
			rand.Shuffle(len(tracks), func(i, j int) { //nolint:gosec // music shuffle
				tracks[i], tracks[j] = tracks[j], tracks[i]
			})
			for i := 0; i < len(tracks) && i < 12; i++ {
				pool.add(tracks[i], 0.76, "Apple feed", req, false)
			}
		}
	}
}

func collectAIRescue(ctx context.Context, req Request, pool *candidatePool) {
	aiCtx, cancel := subTimeout(ctx, aiRescueTimeout, 0.50)
	defer cancel()

	bandDesc := similarityBandDescription(req.Similarity)
	prompt := fmt.Sprintf(
		"Suggest %d songs for %s based on %s — %s",
		max(req.Limit+2, 6), bandDesc, req.Seed.Artist, req.Seed.Title,
	)
	if g := PrimaryGenre(req.Seed.Genres); g != "" {
		prompt += " (genre: " + g + ")"
	}
	if len(req.LovedSeeds) > 0 {
		names := make([]string, 0, min(3, len(req.LovedSeeds)))
		for i := len(req.LovedSeeds) - 1; i >= 0 && len(names) < 3; i-- {
			names = append(names, req.LovedSeeds[i].Artist+" — "+req.LovedSeeds[i].Title)
		}
		prompt += ". User also loved: " + strings.Join(names, "; ")
	}
	if len(req.DislikedArtists) > 0 {
		avoid := make([]string, 0, min(5, len(req.DislikedArtists)))
		for a := range req.DislikedArtists {
			avoid = append(avoid, a)
			if len(avoid) >= 5 {
				break
			}
		}
		prompt += ". Avoid artists: " + strings.Join(avoid, ", ")
	}

	plan, err := req.AIPlanner.Plan(aiCtx, vibe.PlanRequest{
		Prompt:     prompt,
		NowPlaying: req.Seed.Artist + " — " + req.Seed.Title,
	})
	if err != nil || plan == nil || len(plan.SeedTracks) == 0 {
		return
	}

	targets := make([]lastfm.SimilarTrack, 0, len(plan.SeedTracks))
	for _, st := range plan.SeedTracks {
		if st.Artist != "" && st.Title != "" {
			targets = append(targets, lastfm.SimilarTrack{Artist: st.Artist, Title: st.Title})
		}
	}
	allowSame := req.Similarity >= 0.65
	resolveLastfmTargets(ctx, req, targets, req.AIPlanner.Name(), 0.88, allowSame, pool)
}

func collectFallbackQueries(ctx context.Context, req Request, pool *candidatePool) {
	queries := FallbackQueries(&req.Seed, req.Similarity)
	if len(queries) == 0 {
		return
	}
	allowSame := req.Similarity >= 0.65
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxResolveConcurrency)
	for _, q := range queries {
		term := q
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			res, err := req.Provider.Search(ctx, term)
			if err != nil {
				pool.addWarning(err.Error())
				return
			}
			if res == nil {
				return
			}
			for _, w := range res.Warnings {
				pool.addWarning(w)
			}
			for _, t := range res.Tracks {
				pool.add(t, 0.60, "Genre pool", req, allowSame)
			}
		})
	}
	wg.Wait()
}

// ── Cache wrappers ───────────────────────────────────────────────────────────

func cachedSongArtistID(ctx context.Context, simProv SimilarArtistsProvider, cache *SessionCache, songID string) (string, error) {
	if id, ok := cache.getSongArtistID(songID); ok {
		return id, nil
	}
	id, err := simProv.GetSongArtistID(ctx, songID)
	if err == nil && id != "" {
		cache.setSongArtistID(songID, id)
	}
	return id, err
}

func cachedSimilarArtists(ctx context.Context, simProv SimilarArtistsProvider, cache *SessionCache, artistID string, limit int) ([]provider.Artist, error) {
	if artists, ok := cache.getSimilarArtists(artistID); ok {
		return artists, nil
	}
	artists, err := simProv.GetSimilarArtists(ctx, artistID, limit)
	if err == nil {
		cache.setSimilarArtists(artistID, artists)
	}
	return artists, err
}

func cachedArtistTopSongs(ctx context.Context, simProv SimilarArtistsProvider, cache *SessionCache, artistID string, limit int) ([]provider.Track, error) {
	if songs, ok := cache.getArtistTopSongs(artistID); ok {
		return songs, nil
	}
	songs, err := simProv.GetArtistTopSongs(ctx, artistID, limit)
	if err == nil {
		cache.setArtistTopSongs(artistID, songs)
	}
	return songs, err
}

func cachedLastfmTracks(ctx context.Context, lfm LastfmClient, cache *SessionCache, artist, title string) ([]lastfm.SimilarTrack, error) {
	key := RawTrackKey(artist, title)
	if v, ok := cache.getLastfmTracks(key); ok {
		return v, nil
	}
	v, err := lfm.GetSimilarTracks(ctx, artist, title, 30)
	if err == nil {
		cache.setLastfmTracks(key, v)
	}
	return v, err
}

func cachedLastfmArtists(ctx context.Context, lfm LastfmClient, cache *SessionCache, artist string) ([]lastfm.SimilarArtist, error) {
	key := NormalizeArtist(artist)
	if v, ok := cache.getLastfmArtists(key); ok {
		return v, nil
	}
	v, err := lfm.GetSimilarArtists(ctx, artist, 25)
	if err == nil {
		cache.setLastfmArtists(key, v)
	}
	return v, err
}

func cachedLastfmTags(ctx context.Context, lfm LastfmClient, cache *SessionCache, artist, title string) ([]string, error) {
	key := RawTrackKey(artist, title)
	if v, ok := cache.getLastfmTags(key); ok {
		return v, nil
	}
	v, err := lfm.GetTrackTopTags(ctx, artist, title, 8)
	if err == nil {
		cache.setLastfmTags(key, v)
	}
	return v, err
}

func cachedLastfmTagTracks(ctx context.Context, lfm LastfmClient, cache *SessionCache, tag string) ([]lastfm.SimilarTrack, error) {
	key := strings.ToLower(strings.TrimSpace(tag))
	if v, ok := cache.getLastfmTagTracks(key); ok {
		return v, nil
	}
	v, err := lfm.GetTagTopTracks(ctx, tag, 25)
	if err == nil {
		cache.setLastfmTagTracks(key, v)
	}
	return v, err
}

func cachedRecommendations(ctx context.Context, prov provider.Provider, cache *SessionCache) ([]provider.RecommendationGroup, error) {
	if groups, ok := cache.getRecommendations(); ok {
		return groups, nil
	}
	groups, err := prov.GetRecommendations(ctx)
	if err == nil {
		cache.setRecommendations(groups)
	}
	return groups, err
}

// ── Misc helpers ─────────────────────────────────────────────────────────────

func seedCatalogID(t provider.Track) string {
	if t.CatalogID != "" {
		return t.CatalogID
	}
	return t.ID
}

func clampSimilarity(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func isExcluded(t provider.Track, excludeIDs, excludeKeys map[string]bool) bool {
	if id := PlaybackID(t); id != "" && excludeIDs[id] {
		return true
	}
	if t.ID != "" && excludeIDs[t.ID] {
		return true
	}
	if t.CatalogID != "" && excludeIDs[t.CatalogID] {
		return true
	}
	if excludeKeys[RawTrackKey(t.Artist, t.Title)] || excludeKeys[TrackKey(t.Artist, t.Title)] {
		return true
	}
	return false
}

func isFastLocalPlanner(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if idx := strings.IndexByte(low, ':'); idx >= 0 {
		low = low[:idx]
	}
	switch low {
	case "apple-fm", "ollama", "lmstudio", "llamacpp", "llama.cpp", "llama-server":
		return true
	default:
		return false
	}
}

func similarityBandDescription(sim float64) string {
	switch {
	case sim >= 0.65:
		return "closely similar artists and mood"
	case sim >= 0.45:
		return "same genre and sonic neighborhood (different artists)"
	case sim >= 0.20:
		return "adventurous exploration across adjacent genres"
	default:
		return "eclectic pure discovery across unexpected genres"
	}
}

func formatSourceSummary(sources []string, req Request) string {
	if req.Similarity >= SameArtistThreshold && req.Seed.Artist != "" {
		return "same artist · " + req.Seed.Artist
	}
	if len(sources) == 0 {
		return ""
	}
	if len(sources) > 2 {
		sources = sources[:2]
	}
	return strings.Join(sources, " · ")
}

func subTimeout(ctx context.Context, maxDur time.Duration, fraction float64) (context.Context, context.CancelFunc) {
	dur := maxDur
	if deadline, ok := ctx.Deadline(); ok {
		rem := time.Until(deadline)
		if rem <= 0 {
			return context.WithCancel(ctx) //nolint:gosec // caller defers cancel
		}
		scaled := time.Duration(float64(rem) * fraction)
		if scaled < 50*time.Millisecond && rem > 100*time.Millisecond {
			scaled = 50 * time.Millisecond
		}
		if scaled > 0 && scaled < dur {
			dur = scaled
		}
	}
	return context.WithTimeout(ctx, dur)
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
