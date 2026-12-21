package discovery

import (
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/simone-vibes/vibez/internal/lastfm"
	"github.com/simone-vibes/vibez/internal/provider"
)

// PlaybackID mirrors views.PlaybackID so discovery deduplication matches the
// queue's playback identifiers: library tracks ("i.*") keep their library ID
// while catalog tracks prefer CatalogID when set.
func PlaybackID(t provider.Track) string {
	if strings.HasPrefix(t.ID, "i.") {
		return t.ID
	}
	if t.CatalogID != "" {
		return t.CatalogID
	}
	return t.ID
}

// RawTrackKey returns the simple lowercase "artist||title" dedup key used in
// TUI queue exclusion sets.
func RawTrackKey(artist, title string) string {
	return strings.ToLower(strings.TrimSpace(artist) + "||" + strings.TrimSpace(title))
}

// NormalizeArtist canonicalizes an artist name for matching and deduplication.
func NormalizeArtist(s string) string {
	return normalizeToken(s)
}

// NormalizeBaseTitle strips common edition/remaster/feat suffixes and
// canonicalizes a track title so duplicate versions (e.g. "Song" vs
// "Song (Remastered 2019)") deduplicate cleanly.
func NormalizeBaseTitle(s string) string {
	lower := strings.ToLower(s)
	for _, pair := range [][2]byte{{'(', ')'}, {'[', ']'}} {
		for {
			open := strings.IndexByte(lower, pair[0])
			if open < 0 {
				break
			}
			closeIdx := strings.IndexByte(lower[open:], pair[1])
			if closeIdx < 0 {
				lower = lower[:open]
				break
			}
			lower = lower[:open] + " " + lower[open+closeIdx+1:]
		}
	}
	for _, sep := range []string{" - ", " feat.", " ft.", " featuring "} {
		if idx := strings.Index(lower, sep); idx > 0 {
			lower = lower[:idx]
		}
	}
	return normalizeToken(lower)
}

// TrackKey returns a normalized dedup key combining artist and base title.
func TrackKey(artist, title string) string {
	return NormalizeArtist(artist) + "||" + NormalizeBaseTitle(title)
}

func normalizeToken(s string) string {
	var b strings.Builder
	lastSpace := true
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

// SameArtist reports whether a candidate's artist credit matches the seed's.
// Whole-word containment either way keeps collaborations ("Daft Punk" <->
// "Daft Punk feat. Julian Casablancas") while rejecting false substrings
// ("Yes" vs "Bad Eyes", "Muse" vs "Musetta").
func SameArtist(seed, artist string) bool {
	seed = strings.ToLower(strings.TrimSpace(seed))
	artist = strings.ToLower(strings.TrimSpace(artist))
	if seed == "" || artist == "" {
		return false
	}
	return containsWords(seed, artist) || containsWords(artist, seed)
}

func containsWords(s, sub string) bool {
	isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for i := 0; i <= len(s)-len(sub); {
		j := strings.Index(s[i:], sub)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(sub)
		before, _ := utf8LastRune(s[:start])
		after, _ := utf8FirstRune(s[end:])
		if (start == 0 || !isWord(before)) && (end == len(s) || !isWord(after)) {
			return true
		}
		_, size := utf8FirstRune(s[start:])
		if size <= 0 {
			size = 1
		}
		i = start + size
	}
	return false
}

func utf8FirstRune(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 0
}

func utf8LastRune(s string) (rune, int) {
	var last rune
	for _, r := range s {
		last = r
	}
	if last == 0 {
		return 0, 0
	}
	return last, len(string(last))
}

var unwantedCoverMarkers = []string{
	"karaoke",
	"tribute",
	"made famous by",
	"originally performed by",
	"lullaby version",
	"8 bit",
	"8-bit",
	"ringtone",
	"sound-alike",
	"in the style of",
}

// IsUnwantedCover rejects karaoke, tribute, 8-bit, and sound-alike tracks
// unless the seed itself explicitly contains the matching keyword.
func IsUnwantedCover(seed, cand provider.Track) bool {
	seedNorm := strings.ToLower(seed.Artist + " " + seed.Title + " " + seed.Album)
	candArtist := strings.ToLower(cand.Artist)
	candTitle := strings.ToLower(cand.Title)
	candAlbum := strings.ToLower(cand.Album)
	for _, marker := range unwantedCoverMarkers {
		if strings.Contains(seedNorm, marker) {
			continue
		}
		if strings.Contains(candArtist, marker) ||
			strings.Contains(candTitle, marker) ||
			strings.Contains(candAlbum, marker) {
			return true
		}
	}
	return false
}

// BestCatalogMatch picks the candidate from a provider search that best matches
// a target (artist, title) pair, filtering out karaoke/tribute covers.
func BestCatalogMatch(wantArtist, wantTitle string, seed provider.Track, candidates []provider.Track) *provider.Track {
	if len(candidates) == 0 {
		return nil
	}
	normArtist := NormalizeArtist(wantArtist)
	normTitle := NormalizeBaseTitle(wantTitle)
	if normArtist == "" || normTitle == "" {
		return nil
	}

	bestIdx := -1
	bestScore := 0
	for i, c := range candidates {
		if IsUnwantedCover(seed, c) {
			continue
		}
		gotArtist := NormalizeArtist(c.Artist)
		gotTitle := NormalizeBaseTitle(c.Title)

		score := 0
		switch {
		case gotTitle == normTitle:
			score += 60
		case strings.Contains(gotTitle, normTitle) || strings.Contains(normTitle, gotTitle):
			score += 35
		}

		switch {
		case gotArtist == normArtist:
			score += 40
		case SameArtist(wantArtist, c.Artist):
			score += 30
		case strings.Contains(gotArtist, normArtist) || strings.Contains(normArtist, gotArtist):
			score += 20
		}

		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx >= 0 && bestScore >= 60 {
		t := candidates[bestIdx]
		return &t
	}
	return nil
}

// SessionCache stores per-session similarity API lookups in bounded maps so
// repeated auto-refills avoid redundant round-trips.
type SessionCache struct {
	mu              sync.RWMutex
	songArtistID    map[string]string
	similarArtists  map[string][]provider.Artist
	artistTopSongs  map[string][]provider.Track
	lastfmTracks    map[string][]lastfm.SimilarTrack
	lastfmArtists   map[string][]lastfm.SimilarArtist
	lastfmTags      map[string][]string
	lastfmTagTracks map[string][]lastfm.SimilarTrack
	recsLoaded      bool
	recommendations []provider.RecommendationGroup
}

const maxCacheEntries = 128

// NewSessionCache creates an empty bounded SessionCache.
func NewSessionCache() *SessionCache {
	return &SessionCache{
		songArtistID:    make(map[string]string),
		similarArtists:  make(map[string][]provider.Artist),
		artistTopSongs:  make(map[string][]provider.Track),
		lastfmTracks:    make(map[string][]lastfm.SimilarTrack),
		lastfmArtists:   make(map[string][]lastfm.SimilarArtist),
		lastfmTags:      make(map[string][]string),
		lastfmTagTracks: make(map[string][]lastfm.SimilarTrack),
	}
}

func (c *SessionCache) getSongArtistID(songID string) (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.RLock()
	v, ok := c.songArtistID[songID]
	c.mu.RUnlock()
	return v, ok
}

func (c *SessionCache) setSongArtistID(songID, artistID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if len(c.songArtistID) >= maxCacheEntries {
		clear(c.songArtistID)
	}
	c.songArtistID[songID] = artistID
	c.mu.Unlock()
}

func (c *SessionCache) getSimilarArtists(artistID string) ([]provider.Artist, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	v, ok := c.similarArtists[artistID]
	c.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return slices.Clone(v), true
}

func (c *SessionCache) setSimilarArtists(artistID string, artists []provider.Artist) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if len(c.similarArtists) >= maxCacheEntries {
		clear(c.similarArtists)
	}
	c.similarArtists[artistID] = slices.Clone(artists)
	c.mu.Unlock()
}

func (c *SessionCache) getArtistTopSongs(artistID string) ([]provider.Track, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	v, ok := c.artistTopSongs[artistID]
	c.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return slices.Clone(v), true
}

func (c *SessionCache) setArtistTopSongs(artistID string, tracks []provider.Track) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if len(c.artistTopSongs) >= maxCacheEntries {
		clear(c.artistTopSongs)
	}
	c.artistTopSongs[artistID] = slices.Clone(tracks)
	c.mu.Unlock()
}

func (c *SessionCache) getLastfmTracks(key string) ([]lastfm.SimilarTrack, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	v, ok := c.lastfmTracks[key]
	c.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return slices.Clone(v), true
}

func (c *SessionCache) setLastfmTracks(key string, tracks []lastfm.SimilarTrack) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if len(c.lastfmTracks) >= maxCacheEntries {
		clear(c.lastfmTracks)
	}
	c.lastfmTracks[key] = slices.Clone(tracks)
	c.mu.Unlock()
}

func (c *SessionCache) getLastfmArtists(key string) ([]lastfm.SimilarArtist, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	v, ok := c.lastfmArtists[key]
	c.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return slices.Clone(v), true
}

func (c *SessionCache) setLastfmArtists(key string, artists []lastfm.SimilarArtist) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if len(c.lastfmArtists) >= maxCacheEntries {
		clear(c.lastfmArtists)
	}
	c.lastfmArtists[key] = slices.Clone(artists)
	c.mu.Unlock()
}

func (c *SessionCache) getLastfmTags(key string) ([]string, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	v, ok := c.lastfmTags[key]
	c.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return slices.Clone(v), true
}

func (c *SessionCache) setLastfmTags(key string, tags []string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if len(c.lastfmTags) >= maxCacheEntries {
		clear(c.lastfmTags)
	}
	c.lastfmTags[key] = slices.Clone(tags)
	c.mu.Unlock()
}

func (c *SessionCache) getLastfmTagTracks(tag string) ([]lastfm.SimilarTrack, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	v, ok := c.lastfmTagTracks[tag]
	c.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return slices.Clone(v), true
}

func (c *SessionCache) setLastfmTagTracks(tag string, tracks []lastfm.SimilarTrack) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if len(c.lastfmTagTracks) >= maxCacheEntries {
		clear(c.lastfmTagTracks)
	}
	c.lastfmTagTracks[tag] = slices.Clone(tracks)
	c.mu.Unlock()
}

func (c *SessionCache) getRecommendations() ([]provider.RecommendationGroup, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	ok := c.recsLoaded
	v := c.recommendations
	c.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return slices.Clone(v), true
}

func (c *SessionCache) setRecommendations(groups []provider.RecommendationGroup) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.recsLoaded = true
	c.recommendations = slices.Clone(groups)
	c.mu.Unlock()
}
