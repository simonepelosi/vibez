package lastfm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/simone-vibes/vibez/internal/provider"
)

// SimilarTrack is a track returned by Last.fm's track.getSimilar or tag.getTopTracks APIs.
type SimilarTrack struct {
	Artist string
	Title  string
	Match  float64 // 0.0–1.0 similarity score when provided by track.getSimilar
}

// SimilarArtist is an artist returned by Last.fm's artist.getSimilar API.
type SimilarArtist struct {
	Name  string
	Match float64 // 0.0–1.0 similarity score
}

// flexFloat unmarshals a Last.fm numeric field that may arrive as either a JSON
// number (e.g. 0.84 in track.getSimilar) or a JSON string (e.g. "0.84" in artist.getSimilar).
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = 0
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			*f = 0
			return nil
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			*f = 0
			return nil
		}
		*f = flexFloat(clampUnit(v))
		return nil
	}
	var v float64
	if err := json.Unmarshal(trimmed, &v); err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		*f = 0
		return nil
	}
	*f = flexFloat(clampUnit(v))
	return nil
}

func clampUnit(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func clampSimilarLimit(limit, def, maxVal int) int {
	if limit <= 0 {
		return def
	}
	if limit > maxVal {
		return maxVal
	}
	return limit
}

// GetSimilarTracks queries Last.fm's public track.getSimilar endpoint using only api_key.
func (c *Client) GetSimilarTracks(ctx context.Context, artist, track string, limit int) ([]SimilarTrack, error) {
	artist = strings.TrimSpace(artist)
	track = strings.TrimSpace(track)
	if artist == "" || track == "" {
		return nil, nil
	}
	limit = clampSimilarLimit(limit, 25, 50)
	body, err := c.getPublic(ctx, "track.getSimilar", map[string]string{
		"artist":      artist,
		"track":       track,
		"autocorrect": "1",
		"limit":       strconv.Itoa(limit),
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		SimilarTracks struct {
			Track []struct {
				Name   string    `json:"name"`
				Match  flexFloat `json:"match"`
				Artist struct {
					Name string `json:"name"`
				} `json:"artist"`
			} `json:"track"`
		} `json:"similartracks"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parsing last.fm similar tracks: %w", err)
	}
	out := make([]SimilarTrack, 0, len(resp.SimilarTracks.Track))
	for _, t := range resp.SimilarTracks.Track {
		a := strings.TrimSpace(provider.Clean(t.Artist.Name))
		title := strings.TrimSpace(provider.Clean(t.Name))
		if a == "" || title == "" {
			continue
		}
		out = append(out, SimilarTrack{
			Artist: a,
			Title:  title,
			Match:  float64(t.Match),
		})
	}
	return out, nil
}

// GetSimilarArtists queries Last.fm's public artist.getSimilar endpoint using only api_key.
func (c *Client) GetSimilarArtists(ctx context.Context, artist string, limit int) ([]SimilarArtist, error) {
	artist = strings.TrimSpace(artist)
	if artist == "" {
		return nil, nil
	}
	limit = clampSimilarLimit(limit, 25, 50)
	body, err := c.getPublic(ctx, "artist.getSimilar", map[string]string{
		"artist":      artist,
		"autocorrect": "1",
		"limit":       strconv.Itoa(limit),
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		SimilarArtists struct {
			Artist []struct {
				Name  string    `json:"name"`
				Match flexFloat `json:"match"`
			} `json:"artist"`
		} `json:"similarartists"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parsing last.fm similar artists: %w", err)
	}
	out := make([]SimilarArtist, 0, len(resp.SimilarArtists.Artist))
	for _, a := range resp.SimilarArtists.Artist {
		name := strings.TrimSpace(provider.Clean(a.Name))
		if name == "" {
			continue
		}
		out = append(out, SimilarArtist{
			Name:  name,
			Match: float64(a.Match),
		})
	}
	return out, nil
}

// GetTrackTopTags returns cleaned community genre/mood tags for a track
// (falling back to artist.getTopTags when track-level tags are empty).
func (c *Client) GetTrackTopTags(ctx context.Context, artist, track string, limit int) ([]string, error) {
	artist = strings.TrimSpace(artist)
	track = strings.TrimSpace(track)
	if artist == "" {
		return nil, nil
	}
	limit = clampSimilarLimit(limit, 8, 20)

	var tags []string
	var lastErr error
	if track != "" {
		body, err := c.getPublic(ctx, "track.getTopTags", map[string]string{
			"artist":      artist,
			"track":       track,
			"autocorrect": "1",
		})
		if err != nil {
			lastErr = err
		} else {
			tags = parseTopTags(body, limit)
		}
	}
	if len(tags) == 0 {
		body, err := c.getPublic(ctx, "artist.getTopTags", map[string]string{
			"artist":      artist,
			"autocorrect": "1",
		})
		if err != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, err
		}
		tags = parseTopTags(body, limit)
	}
	return tags, nil
}

// GetTagTopTracks queries Last.fm's public tag.getTopTracks endpoint using only api_key.
func (c *Client) GetTagTopTracks(ctx context.Context, tag string, limit int) ([]SimilarTrack, error) {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return nil, nil
	}
	limit = clampSimilarLimit(limit, 25, 50)
	body, err := c.getPublic(ctx, "tag.getTopTracks", map[string]string{
		"tag":   tag,
		"limit": strconv.Itoa(limit),
	})
	if err != nil {
		return nil, err
	}
	var resp struct {
		Tracks struct {
			Track []struct {
				Name   string `json:"name"`
				Artist struct {
					Name string `json:"name"`
				} `json:"artist"`
			} `json:"track"`
		} `json:"tracks"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parsing last.fm tag top tracks: %w", err)
	}
	out := make([]SimilarTrack, 0, len(resp.Tracks.Track))
	for _, t := range resp.Tracks.Track {
		a := strings.TrimSpace(provider.Clean(t.Artist.Name))
		title := strings.TrimSpace(provider.Clean(t.Name))
		if a == "" || title == "" {
			continue
		}
		out = append(out, SimilarTrack{Artist: a, Title: title})
	}
	return out, nil
}

func parseTopTags(body []byte, limit int) []string {
	var resp struct {
		TopTags struct {
			Tag []struct {
				Name string `json:"name"`
			} `json:"tag"`
		} `json:"toptags"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil
	}
	seen := make(map[string]bool, limit)
	out := make([]string, 0, limit)
	for _, t := range resp.TopTags.Tag {
		name := strings.TrimSpace(provider.Clean(t.Name))
		low := strings.ToLower(name)
		if name == "" || len(name) > 40 || isNoisyLastfmTag(low) || seen[low] {
			continue
		}
		seen[low] = true
		out = append(out, name)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func isNoisyLastfmTag(low string) bool {
	switch low {
	case "seen live", "favorites", "favourites", "favorite", "favourite",
		"my favorite", "my favorites", "love", "awesome", "amazing",
		"best", "good", "music", "spotify", "apple music", "albums i own",
		"check out", "under 2000 listeners", "love at first listen",
		"my playlist", "great", "cool", "beautiful":
		return true
	}
	return strings.HasPrefix(low, "seen live") || strings.Contains(low, "listeners")
}
