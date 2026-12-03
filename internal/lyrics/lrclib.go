// Package lyrics fetches and parses lyrics from LRCLIB (https://lrclib.net),
// a free, open, community-maintained lyrics database that requires no API key.
package lyrics

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/version"
)

const (
	// maxLyricsResponseBytes bounds single-record and v2 search responses (1 MiB).
	maxLyricsResponseBytes = 1 << 20
	// maxSearchResponseBytes bounds legacy /api/search responses, which include
	// full YAML lyricsfile payloads for up to 20 candidates (4 MiB).
	maxSearchResponseBytes = 4 << 20
	maxLyricsCacheEntries  = 64
	lyricsNegCacheTTL      = 5 * time.Minute
	maxRateLimitRetries    = 2
	maxRetryAfterDelay     = 5 * time.Second
	defaultRetryAfterDelay = 1 * time.Second
	minLRCLIBDurationSec   = 1
	maxLRCLIBDurationSec   = 3600
)

// ErrNotFound reports that LRCLIB has no lyrics matching the requested track.
// Callers can distinguish genuine misses from transient HTTP/network errors.
var ErrNotFound = errors.New("lyrics not found")

var errV2SearchUnavailable = errors.New("lrclib v2 search unavailable")

// Word is a single timed word or syllable span within an enhanced LRC line.
type Word struct {
	Start time.Duration
	Text  string
}

// Line is a single lyric line with an optional start timestamp.
// For plain (unsynced) lyrics, Start is always 0.
type Line struct {
	Start time.Duration
	Text  string
	Words []Word // populated when enhanced LRC (<mm:ss.xx>) word timestamps are present
}

// Result holds the parsed lyrics returned by the client.
type Result struct {
	Lines  []Line
	Synced bool   // true when Start timestamps are meaningful
	Plain  string // original plain-text fallback (may be empty)
}

const defaultBaseURL = "https://lrclib.net"

type lyricsCacheEntry struct {
	result   *Result
	notFound bool
	cachedAt time.Time
}

// Client is a thin HTTP wrapper around the LRCLIB API.
type Client struct {
	http    *http.Client
	baseURL string
	sleep   func(context.Context, time.Duration) error // nil uses sleepWithContext; overridden in tests

	mu         sync.Mutex
	cache      map[string]lyricsCacheEntry
	cacheOrder []string
}

// NewClient returns a Client ready for use with a pooled HTTP transport and
// bounded in-memory lyrics cache.
func NewClient() *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 8
	transport.MaxIdleConnsPerHost = 4
	transport.IdleConnTimeout = 60 * time.Second
	return &Client{
		http: &http.Client{
			Timeout:       10 * time.Second,
			Transport:     transport,
			CheckRedirect: sameOriginRedirectPolicy,
		},
		baseURL: defaultBaseURL,
		cache:   make(map[string]lyricsCacheEntry, maxLyricsCacheEntries),
	}
}

func userAgent() string {
	v := strings.TrimPrefix(strings.TrimSpace(version.Version), "v")
	if v == "" {
		v = "dev"
	}
	return fmt.Sprintf("vibez v%s (https://github.com/simonepelosi/vibez)", v)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retryAfterDelay parses an HTTP Retry-After header (seconds or HTTP-date).
// Returns ok=false when the server asks to wait longer than maxRetryAfterDelay.
func retryAfterDelay(hdr string) (time.Duration, bool) {
	hdr = strings.TrimSpace(hdr)
	if hdr == "" {
		return defaultRetryAfterDelay, true
	}
	if sec, err := strconv.Atoi(hdr); err == nil {
		if sec <= 0 {
			return defaultRetryAfterDelay, true
		}
		d := time.Duration(sec) * time.Second
		if d > maxRetryAfterDelay {
			return 0, false
		}
		return d, true
	}
	if t, err := http.ParseTime(hdr); err == nil {
		d := time.Until(t)
		if d <= 0 {
			return defaultRetryAfterDelay, true
		}
		if d > maxRetryAfterDelay {
			return 0, false
		}
		return d, true
	}
	return defaultRetryAfterDelay, true
}

// addRetryJitter adds up to 30% positive jitter to base, per LRCLIB's
// rate-limiting guidance, so throttled clients do not retry in lockstep.
func addRetryJitter(base time.Duration) time.Duration {
	if base <= 0 {
		return base
	}
	var b [1]byte
	if _, err := rand.Read(b[:]); err != nil {
		return base
	}
	jitter := (base * 30 * time.Duration(b[0])) / (100 * 255)
	return base + jitter
}

func (c *Client) waitRetry(ctx context.Context, d time.Duration) error {
	if c.sleep != nil {
		return c.sleep(ctx, d)
	}
	return sleepWithContext(ctx, d)
}

// doRequest performs an HTTP GET against LRCLIB with the required User-Agent
// and bounded retries on 429 Too Many Requests and 503 Server Overloaded.
func (c *Client) doRequest(ctx context.Context, rawURL string) (*http.Response, error) {
	ua := userAgent()
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil) //nolint:gosec // G107: URL is constructed from a validated base with safe query params
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", ua)

		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != http.StatusServiceUnavailable {
			return resp, nil
		}

		status := resp.StatusCode
		retryAfter := resp.Header.Get("Retry-After")
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		if attempt >= maxRateLimitRetries {
			return nil, fmt.Errorf("lrclib: status %d", status)
		}
		delay, ok := retryAfterDelay(retryAfter)
		if !ok {
			return nil, fmt.Errorf("lrclib: status %d (retry-after exceeded cap)", status)
		}
		delay = addRetryJitter(delay)
		if deadline, hasDeadline := ctx.Deadline(); hasDeadline && time.Until(deadline) <= delay {
			return nil, fmt.Errorf("lrclib: status %d", status)
		}
		if err := c.waitRetry(ctx, delay); err != nil {
			return nil, err
		}
	}
}

func lyricsCacheKey(artist, title, album string, duration time.Duration) string {
	sec := int64(duration.Seconds() + 0.5)
	return strings.ToLower(strings.TrimSpace(artist)) + "\x00" +
		strings.ToLower(strings.TrimSpace(title)) + "\x00" +
		strings.ToLower(strings.TrimSpace(album)) + "\x00" +
		strconv.FormatInt(sec, 10)
}

func (c *Client) cacheGet(key string, now time.Time) (*Result, error, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) == 0 {
		return nil, nil, false
	}
	entry, ok := c.cache[key]
	if !ok {
		return nil, nil, false
	}
	if entry.notFound && now.Sub(entry.cachedAt) >= lyricsNegCacheTTL {
		delete(c.cache, key)
		c.removeCacheKeyLocked(key)
		return nil, nil, false
	}
	c.touchCacheKeyLocked(key)
	if entry.notFound {
		return nil, ErrNotFound, true
	}
	return entry.result, nil, true
}

func (c *Client) cachePut(key string, res *Result, notFound bool, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil {
		c.cache = make(map[string]lyricsCacheEntry, maxLyricsCacheEntries)
	}
	entry := lyricsCacheEntry{result: res, notFound: notFound, cachedAt: now}
	if _, exists := c.cache[key]; exists {
		c.cache[key] = entry
		c.touchCacheKeyLocked(key)
		return
	}
	for len(c.cacheOrder) >= maxLyricsCacheEntries {
		oldest := c.cacheOrder[0]
		copy(c.cacheOrder, c.cacheOrder[1:])
		c.cacheOrder = c.cacheOrder[:len(c.cacheOrder)-1]
		delete(c.cache, oldest)
	}
	c.cache[key] = entry
	c.cacheOrder = append(c.cacheOrder, key)
}

func (c *Client) touchCacheKeyLocked(key string) {
	n := len(c.cacheOrder)
	if n > 0 && c.cacheOrder[n-1] == key {
		return
	}
	for i, k := range c.cacheOrder {
		if k == key {
			copy(c.cacheOrder[i:], c.cacheOrder[i+1:])
			c.cacheOrder[n-1] = key
			return
		}
	}
	c.cacheOrder = append(c.cacheOrder, key)
}

func (c *Client) removeCacheKeyLocked(key string) {
	for i, k := range c.cacheOrder {
		if k == key {
			copy(c.cacheOrder[i:], c.cacheOrder[i+1:])
			c.cacheOrder = c.cacheOrder[:len(c.cacheOrder)-1]
			return
		}
	}
}

func sameOriginRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return fmt.Errorf("lrclib: stopped after 5 redirects")
	}
	if len(via) == 0 {
		return nil
	}
	orig := via[0].URL
	if req.URL.User != nil || !strings.EqualFold(req.URL.Scheme, orig.Scheme) || !strings.EqualFold(req.URL.Host, orig.Host) {
		return fmt.Errorf("lrclib: refusing cross-origin redirect")
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (c *Client) validatedBaseURL() (string, error) {
	base := c.base()
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return "", fmt.Errorf("lrclib: invalid base URL")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackHost(u.Hostname())) {
		return "", fmt.Errorf("lrclib: refusing non-https base URL")
	}
	return base, nil
}

type lrclibTrack struct {
	ID           int64   `json:"id"`
	TrackName    string  `json:"trackName"`
	ArtistName   string  `json:"artistName"`
	AlbumName    string  `json:"albumName"`
	Duration     float64 `json:"duration"`
	SyncedLyrics string  `json:"syncedLyrics"`
	PlainLyrics  string  `json:"plainLyrics"`
	Instrumental bool    `json:"instrumental"`
	HasWordSync  bool    `json:"hasWordSync"`
}

// lrclibSearchSummary matches the lightweight metadata objects returned by
// GET /api/v2/search (no lyrics text or Lyricsfile YAML payloads).
type lrclibSearchSummary struct {
	ID              int64   `json:"id"`
	TrackName       string  `json:"trackName"`
	ArtistName      string  `json:"artistName"`
	AlbumName       string  `json:"albumName"`
	Duration        float64 `json:"duration"`
	Instrumental    bool    `json:"instrumental"`
	HasWordSync     bool    `json:"hasWordSync"`
	HasPlainLyrics  bool    `json:"hasPlainLyrics"`
	HasSyncedLyrics bool    `json:"hasSyncedLyrics"`
}

// Fetch retrieves lyrics for a track. It prefers synced (LRC) lyrics and
// falls back to plain lyrics when timing data is unavailable. When an exact
// lookup against /api/get returns not found (e.g. due to Apple Music
// "(Deluxe Edition)" or "(feat. ...)" suffixes), it falls back to search with
// normalized names. duration is used as a search hint; pass 0 if unknown.
func (c *Client) Fetch(ctx context.Context, artist, title, album string, duration time.Duration) (*Result, error) {
	key := lyricsCacheKey(artist, title, album, duration)
	if res, err, ok := c.cacheGet(key, time.Now()); ok {
		return res, err
	}

	res, err := c.fetchExact(ctx, artist, title, album, duration)
	if err == nil {
		c.cachePut(key, res, false, time.Now())
		return res, nil
	}
	if !errors.Is(err, ErrNotFound) {
		// Transient HTTP/rate-limit/network failure: do not fire extra search
		// requests or negative-cache the miss.
		return nil, err
	}

	// Fall back to search when exact match is not found.
	searchRes, searchErr := c.fetchSearch(ctx, artist, title, duration)
	if searchErr == nil {
		c.cachePut(key, searchRes, false, time.Now())
		return searchRes, nil
	}
	if errors.Is(searchErr, ErrNotFound) {
		c.cachePut(key, nil, true, time.Now())
		return nil, ErrNotFound
	}
	return nil, searchErr
}

func (c *Client) base() string {
	if c.baseURL != "" {
		return strings.TrimRight(c.baseURL, "/")
	}
	return defaultBaseURL
}

func (c *Client) fetchExact(ctx context.Context, artist, title, album string, duration time.Duration) (*Result, error) {
	base, err := c.validatedBaseURL()
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(base + "/api/get")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("artist_name", artist)
	q.Set("track_name", title)
	if album != "" {
		q.Set("album_name", album)
	}
	if sec := int64(math.Round(duration.Seconds())); sec >= minLRCLIBDurationSec && sec <= maxLRCLIBDurationSec {
		q.Set("duration", strconv.FormatInt(sec, 10))
	}
	u.RawQuery = q.Encode()

	resp, err := c.doRequest(ctx, u.String())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("lrclib: status %d", resp.StatusCode)
	}

	var data lrclibTrack
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxLyricsResponseBytes)).Decode(&data); err != nil {
		return nil, err
	}
	return buildResult(data)
}

func (c *Client) fetchByID(ctx context.Context, id int64) (*Result, error) {
	base, err := c.validatedBaseURL()
	if err != nil {
		return nil, err
	}
	endpoint := base + "/api/get/" + strconv.FormatInt(id, 10)
	resp, err := c.doRequest(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("lrclib get/%d: status %d", id, resp.StatusCode)
	}

	var data lrclibTrack
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxLyricsResponseBytes)).Decode(&data); err != nil {
		return nil, err
	}
	return buildResult(data)
}

func buildSearchQuery(cleanedArtist, cleanedTitle string) url.Values {
	q := url.Values{}
	if cleanedTitle != "" {
		q.Set("track_name", cleanedTitle)
		if cleanedArtist != "" {
			q.Set("artist_name", cleanedArtist)
		}
	} else if cleanedArtist != "" {
		// LRCLIB requires either track_name or q to be present.
		q.Set("q", cleanedArtist)
	}
	return q
}

func (c *Client) fetchSearch(ctx context.Context, artist, title string, duration time.Duration) (*Result, error) {
	cleanedTitle := cleanSearchTerm(title)
	cleanedArtist := cleanSearchTerm(artist)
	if cleanedTitle == "" && cleanedArtist == "" {
		return nil, ErrNotFound
	}

	// Prefer lightweight /api/v2/search + /api/get/{id} to avoid downloading up
	// to 20 full YAML lyricsfile payloads (which can exceed 1 MiB on v1).
	res, err := c.fetchSearchV2(ctx, cleanedArtist, cleanedTitle, duration)
	if !errors.Is(err, errV2SearchUnavailable) {
		return res, err
	}
	return c.fetchSearchV1(ctx, cleanedArtist, cleanedTitle, duration)
}

func (c *Client) fetchSearchV2(ctx context.Context, cleanedArtist, cleanedTitle string, duration time.Duration) (*Result, error) {
	base, err := c.validatedBaseURL()
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(base + "/api/v2/search")
	if err != nil {
		return nil, err
	}
	u.RawQuery = buildSearchQuery(cleanedArtist, cleanedTitle).Encode()

	resp, err := c.doRequest(ctx, u.String())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound ||
		resp.StatusCode == http.StatusMethodNotAllowed ||
		resp.StatusCode == http.StatusNotImplemented {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, errV2SearchUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("lrclib v2 search: status %d", resp.StatusCode)
	}

	var summaries []lrclibSearchSummary
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxLyricsResponseBytes)).Decode(&summaries); err != nil {
		return nil, err
	}
	if len(summaries) == 0 {
		return nil, ErrNotFound
	}

	best := pickBestSummary(summaries, duration)
	if best == nil {
		return nil, ErrNotFound
	}
	return c.fetchByID(ctx, best.ID)
}

func (c *Client) fetchSearchV1(ctx context.Context, cleanedArtist, cleanedTitle string, duration time.Duration) (*Result, error) {
	base, err := c.validatedBaseURL()
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(base + "/api/search")
	if err != nil {
		return nil, err
	}
	u.RawQuery = buildSearchQuery(cleanedArtist, cleanedTitle).Encode()

	resp, err := c.doRequest(ctx, u.String())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("lrclib search: status %d", resp.StatusCode)
	}

	var candidates []lrclibTrack
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSearchResponseBytes)).Decode(&candidates); err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, ErrNotFound
	}

	best := pickBestCandidate(candidates, duration)
	if best == nil {
		return nil, ErrNotFound
	}
	return buildResult(*best)
}

func scoreCandidate(targetSec, candDur float64, synced, wordSync, plain, instrumental bool) (int, bool) {
	if !instrumental && !synced && !plain {
		return 0, false
	}
	score := 0
	if targetSec > 0 && candDur > 0 {
		diff := candDur - targetSec
		if diff < 0 {
			diff = -diff
		}
		switch {
		case diff <= 2:
			score += 40
		case diff <= 5:
			score += 25
		case diff <= 15:
			score += 10
		default:
			return 0, false // reject candidates whose duration differs by >15s
		}
	} else {
		score += 10
	}
	if synced {
		score += 20
		if wordSync {
			score += 5
		}
	} else if plain || instrumental {
		score += 5
	}
	return score, true
}

func pickBestSummary(candidates []lrclibSearchSummary, targetDur time.Duration) *lrclibSearchSummary {
	targetSec := targetDur.Seconds()
	var best *lrclibSearchSummary
	bestScore := -1

	for i := range candidates {
		cand := &candidates[i]
		if cand.ID <= 0 {
			continue
		}
		score, ok := scoreCandidate(targetSec, cand.Duration, cand.HasSyncedLyrics, cand.HasWordSync, cand.HasPlainLyrics, cand.Instrumental)
		if !ok {
			continue
		}
		if score > bestScore {
			bestScore = score
			best = cand
		}
	}
	return best
}

// pickBestCandidate selects the best matching track from a list of LRCLIB
// search results, preferring tracks whose duration is close to targetDur and
// that have time-synced lyrics.
func pickBestCandidate(candidates []lrclibTrack, targetDur time.Duration) *lrclibTrack {
	targetSec := targetDur.Seconds()
	var best *lrclibTrack
	bestScore := -1

	for i := range candidates {
		cand := &candidates[i]
		score, ok := scoreCandidate(targetSec, cand.Duration, cand.SyncedLyrics != "", cand.HasWordSync, cand.PlainLyrics != "", cand.Instrumental)
		if !ok {
			continue
		}
		if score > bestScore {
			bestScore = score
			best = cand
		}
	}
	return best
}

func buildResult(data lrclibTrack) (*Result, error) {
	if data.Instrumental {
		return &Result{Lines: []Line{{Text: "♪  Instrumental  ♪"}}, Plain: "♪ Instrumental ♪"}, nil
	}

	if data.SyncedLyrics != "" {
		lines, err := parseLRC(data.SyncedLyrics)
		if err == nil && len(lines) > 0 {
			return &Result{Lines: lines, Synced: true, Plain: provider.CleanLines(data.PlainLyrics)}, nil
		}
	}

	if data.PlainLyrics != "" {
		var lines []Line
		for l := range strings.SplitSeq(data.PlainLyrics, "\n") {
			lines = append(lines, Line{Text: strings.TrimSpace(provider.Clean(l))})
		}
		return &Result{Lines: lines, Plain: provider.CleanLines(data.PlainLyrics)}, nil
	}

	return nil, ErrNotFound
}

// cleanSearchTerm strips parenthetical/bracketed metadata suffixes commonly
// added by Apple Music (e.g. "(feat. ...)", "[Remastered 2021]", "- Single",
// "- Remastered 2011") so LRCLIB search can match the canonical song title.
func cleanSearchTerm(s string) string {
	s = strings.TrimSpace(s)
	for _, pair := range [][2]string{{"(", ")"}, {"[", "]"}} {
		for {
			start := strings.Index(s, pair[0])
			if start < 0 {
				break
			}
			end := strings.Index(s[start:], pair[1])
			if end < 0 {
				break
			}
			s = strings.TrimSpace(s[:start] + " " + s[start+end+len(pair[1]):])
		}
	}
	for _, suffix := range []string{" - Single", " - EP", " - Radio Edit"} {
		if idx := strings.Index(strings.ToLower(s), strings.ToLower(suffix)); idx > 0 {
			s = strings.TrimSpace(s[:idx])
		}
	}
	if idx := strings.LastIndex(s, " - "); idx > 0 {
		tail := strings.ToLower(s[idx+3:])
		if strings.Contains(tail, "remaster") {
			s = strings.TrimSpace(s[:idx])
		}
	}
	return strings.Join(strings.Fields(s), " ")
}

// parseLRC parses lines in standard LRC format ("[mm:ss.xx] text") as well as
// enhanced LRC format with inline word timestamps ("[mm:ss.xx] <mm:ss.xx>word ...").
func parseLRC(lrc string) ([]Line, error) {
	var lines []Line
	for raw := range strings.SplitSeq(lrc, "\n") {
		raw = strings.TrimSpace(raw)
		if raw == "" || !strings.HasPrefix(raw, "[") {
			continue
		}
		idx := strings.Index(raw, "]")
		if idx < 0 {
			continue
		}
		d, err := parseLRCTimestamp(raw[1:idx])
		if err != nil {
			continue
		}
		cleaned := strings.TrimSpace(provider.Clean(raw[idx+1:]))
		text, words := parseInlineWords(cleaned, d)
		lines = append(lines, Line{Start: d, Text: text, Words: words})
	}
	return lines, nil
}

// parseInlineWords extracts enhanced LRC word timestamps ("<mm:ss.xx>") from a
// cleaned lyric line. When no valid inline timestamps are present, it returns
// the original text and a nil Words slice.
func parseInlineWords(s string, lineStart time.Duration) (string, []Word) {
	if !strings.Contains(s, "<") || !strings.Contains(s, ">") {
		return s, nil
	}

	var words []Word
	var plainBuilder strings.Builder
	curStart := lineStart
	hasTimedWord := false
	rest := s

	appendSpan := func(span string) {
		if strings.TrimSpace(span) == "" {
			return
		}
		if len(words) == 0 {
			span = strings.TrimLeft(span, " \t")
		}
		words = append(words, Word{Start: curStart, Text: span})
		plainBuilder.WriteString(span)
	}

	for len(rest) > 0 {
		openIdx := strings.IndexByte(rest, '<')
		if openIdx < 0 {
			appendSpan(rest)
			break
		}
		if openIdx > 0 {
			appendSpan(rest[:openIdx])
		}
		closeIdx := strings.IndexByte(rest[openIdx:], '>')
		if closeIdx < 0 {
			// Unclosed '<': treat remainder as literal text.
			appendSpan(rest[openIdx:])
			break
		}
		tagContent := rest[openIdx+1 : openIdx+closeIdx]
		if ts, err := parseLRCTimestamp(tagContent); err == nil {
			curStart = ts
			hasTimedWord = true
			rest = rest[openIdx+closeIdx+1:]
		} else {
			// Not a valid timestamp tag — keep it as literal text up to '>'.
			appendSpan(rest[:openIdx+closeIdx+1])
			rest = rest[openIdx+closeIdx+1:]
		}
	}

	if !hasTimedWord {
		return s, nil
	}
	if len(words) > 0 {
		words[len(words)-1].Text = strings.TrimRight(words[len(words)-1].Text, " \t")
	}
	return strings.TrimSpace(plainBuilder.String()), words
}

// parseLRCTimestamp parses "mm:ss.xx" or "mm:ss" into a Duration.
func parseLRCTimestamp(s string) (time.Duration, error) {
	const maxLRCMinutes = 100_000
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 {
		return 0, fmt.Errorf("invalid timestamp")
	}
	mins, ok := parseASCIIDigits(parts[0], maxLRCMinutes)
	if !ok {
		return 0, fmt.Errorf("invalid timestamp minutes")
	}
	secParts := strings.SplitN(parts[1], ".", 2)
	secs, ok := parseASCIIDigits(secParts[0], 59)
	if !ok {
		return 0, fmt.Errorf("invalid timestamp seconds")
	}
	ms := 0
	if len(secParts) == 2 {
		raw := secParts[1]
		if len(raw) == 0 {
			return 0, fmt.Errorf("invalid timestamp fraction")
		}
		if len(raw) > 3 {
			raw = raw[:3]
		}
		for len(raw) < 3 {
			raw += "0"
		}
		ms, ok = parseASCIIDigits(raw, 999)
		if !ok {
			return 0, fmt.Errorf("invalid timestamp fraction")
		}
	}
	return time.Duration(mins)*time.Minute +
		time.Duration(secs)*time.Second +
		time.Duration(ms)*time.Millisecond, nil
}

func parseASCIIDigits(s string, maxVal int) (int, bool) {
	if s == "" || len(s) > 7 {
		return 0, false
	}
	val := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		val = val*10 + int(s[i]-'0')
		if val > maxVal {
			return 0, false
		}
	}
	return val, true
}
