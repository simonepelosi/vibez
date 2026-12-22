package discovery

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"slices"
	"strconv"
	"strings"

	"github.com/simone-vibes/vibez/internal/provider"
)

// isLocalProvider reports whether prov serves the user's offline local library.
func isLocalProvider(prov provider.Provider) bool {
	if prov == nil {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(prov.Name()))
	return name == "local" || name == "local files"
}

// recommendLocal scores tracks directly from the user's local library metadata
// (artist, genres, release year, album variety, loved/disliked session signals,
// and recency) without making any network calls.
func recommendLocal(ctx context.Context, req Request) (Result, error) {
	tracks, err := req.Provider.GetLibraryTracks(ctx)
	if err != nil {
		return Result{}, err
	}
	if len(tracks) == 0 {
		return Result{}, errors.New("local library is empty")
	}

	seed := req.Seed
	sim := clampSimilarity(req.Similarity)
	seedGenre := strings.ToLower(PrimaryGenre(seed.Genres))
	seedGenres := genreSet(seed.Genres)
	adjGenres := make(map[string]bool)
	for _, g := range AdjacentGenres(seedGenre) {
		adjGenres[strings.ToLower(g)] = true
	}
	seedYear := parseYear(seed.ReleaseYear())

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

	sameArtistOnly := sim >= SameArtistThreshold
	scored := make([]candidate, 0, len(tracks))

	for _, t := range tracks {
		if isExcluded(t, req.ExcludeIDs, req.ExcludeKeys) {
			continue
		}
		if IsUnwantedCover(seed, t) {
			continue
		}
		isSame := SameArtist(seed.Artist, t.Artist)
		if sameArtistOnly && !isSame {
			continue
		}
		normArtist := NormalizeArtist(t.Artist)
		if !sameArtistOnly && IsDislikedArtist(t.Artist, req.DislikedArtists) {
			continue
		}

		tGenres := genreSet(t.Genres)
		genreOverlap := hasGenreOverlap(seedGenres, tGenres)
		adjOverlap := hasGenreOverlap(adjGenres, tGenres)
		tYear := parseYear(t.ReleaseYear())

		score := 0.25 // base score
		switch {
		case sameArtistOnly:
			score = 1.0
			if seed.Album != "" && !strings.EqualFold(seed.Album, t.Album) {
				score += 0.15 // encourage exploring across albums
			}
		case sim >= 0.65:
			// Similar artists / close vibe.
			if isSame {
				score += 0.35
			}
			if genreOverlap {
				score += 0.55
			} else if adjOverlap {
				score += 0.25
			}
			score += eraScore(seedYear, tYear, 0.20)
		case sim >= 0.45:
			// Same genre, strongly prefer other artists.
			if isSame {
				score -= 0.40
			}
			if genreOverlap {
				score += 0.70
			} else if adjOverlap {
				score += 0.30
			}
			score += eraScore(seedYear, tYear, 0.15)
		case sim >= 0.20:
			// Exploring: adjacent genres & other artists.
			if isSame {
				score -= 0.70
			}
			switch {
			case adjOverlap:
				score += 0.65
			case genreOverlap:
				score += 0.25
			case len(tGenres) > 0:
				score += 0.35
			}
		default:
			// Pure discovery: dig into different genres & unheard corners.
			if isSame {
				score -= 0.90
			}
			if !genreOverlap && len(tGenres) > 0 {
				score += 0.65
			}
			if !genreOverlap && !adjOverlap {
				score += 0.20
			}
		}

		// Boost tracks matching user's loved seeds in this session.
		if lovedArtists[normArtist] {
			score += 0.25
		}
		if hasGenreOverlap(lovedGenres, tGenres) {
			score += 0.15
		}

		// Penalize artists already queued recently for diversity.
		if count := req.RecentArtists[normArtist]; count > 0 && !sameArtistOnly {
			score -= 0.30 * float64(count)
		}

		// Small freshness jitter so repeated refills explore differently.
		score += rand.Float64() * 0.18 //nolint:gosec // music shuffle

		scored = append(scored, candidate{
			track:   t,
			score:   score,
			sources: map[string]bool{"Local library": true},
		})
	}

	picked := selectDiverse(scored, req.Limit, sameArtistOnly)
	if len(picked) == 0 {
		return Result{}, errors.New("no matching tracks left in local library")
	}

	summary := "local library"
	if sameArtistOnly && seed.Artist != "" {
		summary = "local · " + seed.Artist
	} else if g := PrimaryGenre(seed.Genres); g != "" && sim >= 0.45 {
		summary = "local · " + g
	}
	return Result{
		Tracks:  picked,
		Sources: []string{"Local library"},
		Summary: summary,
	}, nil
}

func genreSet(genres []string) map[string]bool {
	out := make(map[string]bool, len(genres))
	for _, g := range genres {
		g = strings.ToLower(strings.TrimSpace(g))
		if g != "" && g != "music" {
			out[g] = true
		}
	}
	return out
}

func hasGenreOverlap(a, b map[string]bool) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for ga := range a {
		if b[ga] {
			return true
		}
		for gb := range b {
			if strings.Contains(ga, gb) || strings.Contains(gb, ga) {
				return true
			}
		}
	}
	return false
}

func parseYear(y string) int {
	if len(y) < 4 {
		return 0
	}
	n, err := strconv.Atoi(y[:4])
	if err != nil || n < 1000 || n > 9999 {
		return 0
	}
	return n
}

func eraScore(seedYear, candYear int, weight float64) float64 {
	if seedYear == 0 || candYear == 0 || weight <= 0 {
		return 0
	}
	diff := math.Abs(float64(seedYear - candYear))
	switch {
	case diff <= 3:
		return weight
	case diff <= 8:
		return weight * 0.6
	case diff <= 15:
		return weight * 0.25
	default:
		return 0
	}
}

func selectDiverse(candidates []candidate, limit int, allowSameArtist bool) []provider.Track {
	if len(candidates) == 0 || limit <= 0 {
		return nil
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		default:
			return 0
		}
	})

	picked := make([]provider.Track, 0, min(limit, len(candidates)))
	pickedKey := make(map[string]bool, limit)
	artistCount := make(map[string]int, limit)

	// Pass 1: enforce at most 1 track per artist when exploring across artists.
	for _, c := range candidates {
		if len(picked) >= limit {
			break
		}
		tk := TrackKey(c.track.Artist, c.track.Title)
		if pickedKey[tk] {
			continue
		}
		na := NormalizeArtist(c.track.Artist)
		if !allowSameArtist && na != "" && artistCount[na] >= 1 {
			continue
		}
		picked = append(picked, c.track)
		pickedKey[tk] = true
		if na != "" {
			artistCount[na]++
		}
	}

	// Pass 2: if unique-artist pool was smaller than limit, relax cap cleanly.
	if len(picked) < limit {
		for _, c := range candidates {
			if len(picked) >= limit {
				break
			}
			tk := TrackKey(c.track.Artist, c.track.Title)
			if pickedKey[tk] {
				continue
			}
			picked = append(picked, c.track)
			pickedKey[tk] = true
		}
	}
	return picked
}
