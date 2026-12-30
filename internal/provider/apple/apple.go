package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/provider"
)

const (
	defaultBaseURL         = "https://api.music.apple.com/v1"
	defaultCatalogURL      = "https://amp-api.music.apple.com/v1" // no longer used by search; see newCatalogRequest
	favoritesPlaylistID    = "vibez:favorites"
	favoritesPlaylistName  = "Favorites"
	ratingBatchSize        = 100
	ratingBatchConcurrency = 5
	// maxResponseBody bounds how much of any API response is read.
	maxResponseBody = 32 << 20
	// maxPaginationPages caps sequential "next" cursor hops so a looping cursor terminates.
	maxPaginationPages = 1000
	// Retry settings for HTTP 429 and transient 502/503/504 responses.
	defaultMaxRetries      = 2
	defaultRetryBaseDelay  = 250 * time.Millisecond
	maxRetryAfter          = 10 * time.Second
	defaultLibraryCacheTTL = 2 * time.Minute
	// defaultArtworkSize matches internal/tui/art.MaxDecodedArtworkDim (256) so
	// Apple's CDN delivers 256x256 covers directly without client-side downsampling.
	defaultArtworkSize = 256
)

// Package-level vars overridden in tests to exercise pagination caps and
// defensive error paths without altering production behavior.
var (
	// maxPaginatedItems caps slice pre-allocation and total items collected from
	// paginated endpoints so an untrusted meta.total or runaway cursor cannot OOM.
	maxPaginatedItems = 100_000
	parseURL          = url.Parse
	jsonMarshal       = json.Marshal
)

// resolveURL turns an endpoint into the URL to request. A relative endpoint
// must start with a single "/" and is joined to base. An absolute one, which
// is how Apple's "next" pagination links may arrive, is accepted only on
// base's own scheme and host without userinfo: every request carries the
// developer and user tokens, so it must not be possible for a response to
// steer them to another server.
func resolveURL(base, endpoint string) (string, error) {
	if endpoint == "" {
		return "", errors.New("empty endpoint")
	}
	for i := 0; i < len(endpoint); i++ {
		if endpoint[i] <= 0x20 || endpoint[i] == 0x7f {
			return "", fmt.Errorf("invalid control or whitespace character in endpoint")
		}
	}
	b, err := url.Parse(base)
	if err != nil || b.Scheme == "" || b.Host == "" || b.User != nil {
		return "", fmt.Errorf("invalid base URL %q", base)
	}
	if strings.HasPrefix(endpoint, "/") {
		if strings.HasPrefix(endpoint, "//") {
			return "", fmt.Errorf("refusing protocol-relative endpoint %q", endpoint)
		}
		if endpoint == "/v1" || strings.HasPrefix(endpoint, "/v1/") {
			endpoint = strings.TrimPrefix(endpoint, "/v1")
			if endpoint == "" {
				endpoint = "/"
			}
		}
		joined := strings.TrimRight(base, "/") + endpoint
		u, err := url.Parse(joined)
		if err != nil || u.User != nil || !strings.EqualFold(u.Scheme, b.Scheme) || !strings.EqualFold(u.Host, b.Host) {
			return "", fmt.Errorf("refusing to send credentials to %q", endpoint)
		}
		return joined, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil {
		return "", fmt.Errorf("refusing invalid endpoint %q", endpoint)
	}
	if !strings.EqualFold(u.Scheme, b.Scheme) || !strings.EqualFold(u.Host, b.Host) {
		return "", fmt.Errorf("refusing to send credentials to %s://%s", u.Scheme, u.Host)
	}
	return endpoint, nil
}

// sameOriginRedirectPolicy refuses cross-origin or scheme-downgrading HTTP
// redirects so custom headers like Music-User-Token (which net/http does not
// strip on cross-domain redirects) and Authorization never leave the configured
// Apple Music origin.
func sameOriginRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if len(via) == 0 {
		return nil
	}
	orig := via[0].URL
	if req.URL.User != nil || !strings.EqualFold(req.URL.Scheme, orig.Scheme) || !strings.EqualFold(req.URL.Host, orig.Host) {
		return fmt.Errorf("refusing cross-origin redirect to %s://%s", req.URL.Scheme, req.URL.Host)
	}
	return nil
}

// validateStorefront ensures a storefront code is a safe path segment (e.g. "us", "it", "en-gb")
// before interpolating it into /catalog/{sf}/... URLs.
func validateStorefront(sf string) (string, error) {
	sf = strings.TrimSpace(sf)
	if len(sf) < 2 || len(sf) > 16 {
		return "", fmt.Errorf("invalid storefront %q", sf)
	}
	for i := 0; i < len(sf); i++ {
		c := sf[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '-' {
			return "", fmt.Errorf("invalid storefront %q", sf)
		}
	}
	return sf, nil
}

// validateResourceID rejects empty, dot-segment, path-separator, or control
// bytes in Apple Music resource identifiers before interpolating into API paths.
func validateResourceID(id string) error {
	if id == "" || id == "." || id == ".." || len(id) > 256 {
		return errors.New("invalid resource ID")
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c <= 0x20 || c >= 0x7f || c == '/' || c == '\\' || c == '?' || c == '#' || c == '%' {
			return errors.New("invalid character in resource ID")
		}
	}
	return nil
}

func isSafeMediaURL(raw string) bool {
	if raw == "" {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	if strings.EqualFold(u.Scheme, "https") {
		return true
	}
	if strings.EqualFold(u.Scheme, "http") {
		if strings.EqualFold(host, "localhost") {
			return true
		}
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
	return false
}

type AppleProvider struct {
	cfg            *config.Config
	client         *http.Client
	baseURL        string
	catalogBaseURL string
	retryBaseDelay time.Duration
	cacheTTL       time.Duration
	nowFn          func() time.Time

	sfMu sync.RWMutex
	sf   string // cached storefront, populated on first use

	libCacheMu          sync.Mutex
	tracksCacheGen      uint64
	tracksCache         []provider.Track
	tracksCacheValid    bool
	tracksCachedAt      time.Time
	tracksEvictTimer    *time.Timer
	playlistsCacheGen   uint64
	playlistsCache      []provider.Playlist
	playlistsCacheValid bool
	playlistsCachedAt   time.Time
	playlistsEvictTimer *time.Timer
}

func newAppleHTTPClient() *http.Client {
	var transport http.RoundTripper
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		cloned := base.Clone()
		cloned.MaxIdleConns = 32
		cloned.MaxIdleConnsPerHost = 16
		transport = cloned
	}
	return &http.Client{
		Timeout:       15 * time.Second,
		Transport:     transport,
		CheckRedirect: sameOriginRedirectPolicy,
	}
}

func New(cfg *config.Config) *AppleProvider {
	return &AppleProvider{
		cfg:            cfg,
		client:         newAppleHTTPClient(),
		baseURL:        defaultBaseURL,
		catalogBaseURL: defaultCatalogURL,
		retryBaseDelay: defaultRetryBaseDelay,
		cacheTTL:       defaultLibraryCacheTTL,
		nowFn:          time.Now,
	}
}

func (a *AppleProvider) now() time.Time {
	if a.nowFn != nil {
		return a.nowFn()
	}
	return time.Now()
}

// InvalidateLibraryCache clears any cached library tracks and playlists so the
// next query re-fetches from the Apple Music API.
func (a *AppleProvider) InvalidateLibraryCache() {
	a.libCacheMu.Lock()
	a.tracksCacheGen++
	a.playlistsCacheGen++
	a.clearTracksCacheLocked()
	a.clearPlaylistsCacheLocked()
	a.libCacheMu.Unlock()
}

func (a *AppleProvider) invalidateTracksCache() {
	a.libCacheMu.Lock()
	a.tracksCacheGen++
	a.clearTracksCacheLocked()
	a.libCacheMu.Unlock()
}

func (a *AppleProvider) invalidatePlaylistsCache() {
	a.libCacheMu.Lock()
	a.playlistsCacheGen++
	a.clearPlaylistsCacheLocked()
	a.libCacheMu.Unlock()
}

func (a *AppleProvider) clearTracksCacheLocked() {
	if a.tracksEvictTimer != nil {
		a.tracksEvictTimer.Stop()
		a.tracksEvictTimer = nil
	}
	a.tracksCache = nil
	a.tracksCacheValid = false
	a.tracksCachedAt = time.Time{}
}

func (a *AppleProvider) clearPlaylistsCacheLocked() {
	if a.playlistsEvictTimer != nil {
		a.playlistsEvictTimer.Stop()
		a.playlistsEvictTimer = nil
	}
	a.playlistsCache = nil
	a.playlistsCacheValid = false
	a.playlistsCachedAt = time.Time{}
}

func (a *AppleProvider) evictTracksCacheIfGen(gen uint64) {
	a.libCacheMu.Lock()
	if a.tracksCacheGen == gen {
		a.tracksEvictTimer = nil
		a.clearTracksCacheLocked()
	}
	a.libCacheMu.Unlock()
}

func (a *AppleProvider) evictPlaylistsCacheIfGen(gen uint64) {
	a.libCacheMu.Lock()
	if a.playlistsCacheGen == gen {
		a.playlistsEvictTimer = nil
		a.clearPlaylistsCacheLocked()
	}
	a.libCacheMu.Unlock()
}

type storefrontResponse struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
}

// storefront returns the user's Apple Music storefront ID: the one the startup
// session check saved to config, or failing that the value reported by Apple's
// /v1/me/storefront endpoint, fetched once and cached safely across goroutines.
func (a *AppleProvider) storefront(ctx context.Context) (string, error) {
	if sf := a.cfg.Storefront(); sf != "" {
		return validateStorefront(sf)
	}
	a.sfMu.RLock()
	cached := a.sf
	a.sfMu.RUnlock()
	if cached != "" {
		return cached, nil
	}

	a.sfMu.Lock()
	defer a.sfMu.Unlock()
	return a.storefrontLocked(ctx)
}

func (a *AppleProvider) storefrontLocked(ctx context.Context) (string, error) {
	if a.sf != "" {
		return a.sf, nil
	}
	req, err := a.newRequest(ctx, http.MethodGet, "/me/storefront")
	if err != nil {
		return "", fmt.Errorf("storefront request: %w", err)
	}
	var resp storefrontResponse
	if err := a.do(req, &resp); err != nil {
		return "", fmt.Errorf("storefront: %w", err)
	}
	if len(resp.Data) == 0 {
		return "", fmt.Errorf("storefront: empty response from Apple")
	}
	sf, err := validateStorefront(resp.Data[0].ID)
	if err != nil {
		return "", fmt.Errorf("storefront: %w", err)
	}
	a.sf = sf
	return a.sf, nil
}

func (a *AppleProvider) Name() string { return "apple" }

// SetBaseURL overrides the API base URL. Intended for use in tests only.
// It also sets catalogBaseURL to the same value so both sub-requests hit the
// same test server, and shortens retry backoff so error-path tests stay fast.
func (a *AppleProvider) SetBaseURL(url string) {
	a.baseURL = url
	a.catalogBaseURL = url
	a.retryBaseDelay = 5 * time.Millisecond
}

func (a *AppleProvider) IsAuthenticated() bool {
	devTok, userTok := a.cfg.GetAppleTokens()
	return devTok != "" && userTok != ""
}

func (a *AppleProvider) setAuthHeaders(req *http.Request) {
	devTok, userTok := a.cfg.GetAppleTokens()
	req.Header.Set("Authorization", "Bearer "+devTok)
	req.Header.Set("Music-User-Token", userTok)
}

func (a *AppleProvider) newRequest(ctx context.Context, method, endpoint string) (*http.Request, error) {
	return a.newRequestWithBody(ctx, method, endpoint, "", nil)
}

func (a *AppleProvider) newRequestWithBody(ctx context.Context, method, endpoint, contentType string, body []byte) (*http.Request, error) {
	u, err := resolveURL(a.baseURL, endpoint)
	if err != nil {
		return nil, err
	}
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bodyReader) //nolint:gosec // G107: URL is validated by resolveURL against configured baseURL
	if err != nil {
		return nil, err
	}
	a.setAuthHeaders(req)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req, nil
}

// newCatalogRequest builds a request against the catalog (amp-api) base URL.
// amp-api.music.apple.com is the endpoint used by the Apple Music web player,
// and the only one that returns extendedAssetUrls in search responses.
//
// Nothing reaches this any more: #82 moved album and playlist tracks to the
// standard host, and #93 moved catalog search there too, so every
// fetchSongsPaginated caller now passes isCatalog=false. Kept rather than
// deleted because removing it is a judgement call about whether vibez is done
// with amp-api, not a consequence of either change.
func (a *AppleProvider) newCatalogRequest(ctx context.Context, method, endpoint string) (*http.Request, error) {
	u, err := resolveURL(a.catalogBaseURL, endpoint)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, nil) //nolint:gosec // G107: URL is validated by resolveURL against configured catalogBaseURL
	if err != nil {
		return nil, err
	}
	a.setAuthHeaders(req)
	req.Header.Set("Origin", "https://music.apple.com")
	return req, nil
}

func isIdempotentMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete:
		return true
	default:
		return false
	}
}

func shouldRetryStatus(method string, statusCode int) bool {
	if statusCode == http.StatusTooManyRequests {
		return true
	}
	if !isIdempotentMethod(method) {
		return false
	}
	switch statusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func parseRetryAfter(val string, fallback time.Duration) time.Duration {
	val = strings.TrimSpace(val)
	if val != "" {
		if secs, err := strconv.Atoi(val); err == nil {
			if secs <= 0 {
				return 0
			}
			d := time.Duration(secs) * time.Second
			if d > maxRetryAfter {
				return maxRetryAfter
			}
			return d
		}
		if t, err := http.ParseTime(val); err == nil {
			d := time.Until(t)
			if d <= 0 {
				return 0
			}
			if d > maxRetryAfter {
				return maxRetryAfter
			}
			return d
		}
	}
	if fallback > maxRetryAfter {
		return maxRetryAfter
	}
	return fallback
}

func (a *AppleProvider) do(req *http.Request, dst any) error {
	baseDelay := a.retryBaseDelay
	if baseDelay <= 0 {
		baseDelay = defaultRetryBaseDelay
	}

	var body []byte
	var lastStatus int
	var lastStatusText string

	for attempt := 0; attempt <= defaultMaxRetries; attempt++ {
		curReq := req
		if attempt > 0 {
			curReq = req.Clone(req.Context())
			if req.Body != nil {
				// req.GetBody != nil is guaranteed by the retry condition below.
				rc, err := req.GetBody()
				if err != nil {
					break
				}
				curReq.Body = rc
			}
		}

		resp, err := a.client.Do(curReq) //nolint:gosec // G704: URL is validated by resolveURL and sameOriginRedirectPolicy
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("request timed out: %w", err)
			}
			return fmt.Errorf("http request: %w", err)
		}
		lastStatus = resp.StatusCode
		lastStatusText = resp.Status

		if resp.StatusCode < 400 {
			if dst == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBody))
				_ = resp.Body.Close()
				return nil
			}
			decErr := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBody)).Decode(dst)
			if decErr == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			}
			_ = resp.Body.Close()
			if errors.Is(decErr, io.EOF) {
				return nil
			}
			return decErr
		}

		body, _ = io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
		_ = resp.Body.Close()

		if attempt < defaultMaxRetries && shouldRetryStatus(req.Method, resp.StatusCode) && (req.Body == nil || req.GetBody != nil) {
			delay := parseRetryAfter(resp.Header.Get("Retry-After"), baseDelay<<attempt)
			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-req.Context().Done():
					timer.Stop()
					return req.Context().Err()
				}
			} else if err := req.Context().Err(); err != nil {
				return err
			}
			continue
		}
		break
	}

	return &apiError{status: lastStatus, msg: formatAPIError(lastStatus, lastStatusText, body)}
}

// apiError is an HTTP error response from the Apple Music API. It keeps the
// status code so callers can branch on it without parsing the message.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

const maxAPIErrorBody = 256

func sanitizeErrorBody(body []byte) string {
	trimmed := provider.Clean(strings.TrimSpace(string(body)))
	if len(trimmed) <= maxAPIErrorBody {
		return trimmed
	}
	return string([]rune(trimmed)[:min(len([]rune(trimmed)), maxAPIErrorBody)]) + "…"
}

func formatAPIError(statusCode int, status string, body []byte) string {
	msg := fmt.Sprintf("apple music api %s", provider.Clean(status))
	trimmed := sanitizeErrorBody(body)
	if trimmed != "" {
		msg += ": " + trimmed
	}
	if statusCode == http.StatusUnauthorized {
		msg += ". Re-run `vibez login`; if you're using a local build, also refresh apple_developer_token."
	}
	return msg
}

// --- Apple Music API response types ---

type artworkAttrs struct {
	URL        string `json:"url"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	BgColor    string `json:"bgColor"`
	TextColor1 string `json:"textColor1"`
	TextColor2 string `json:"textColor2"`
	TextColor3 string `json:"textColor3"`
	TextColor4 string `json:"textColor4"`
}

func (a artworkAttrs) formatted(size int) string {
	s := strconv.Itoa(size)
	u := strings.ReplaceAll(a.URL, "{w}", s)
	u = strings.ReplaceAll(u, "{h}", s)
	if !isSafeMediaURL(u) {
		return ""
	}
	return u
}

func (a artworkAttrs) palette() provider.ArtworkPalette {
	return provider.ArtworkPalette{
		BgColor:    normalizeHexColor(a.BgColor),
		TextColor1: normalizeHexColor(a.TextColor1),
		TextColor2: normalizeHexColor(a.TextColor2),
		TextColor3: normalizeHexColor(a.TextColor3),
		TextColor4: normalizeHexColor(a.TextColor4),
	}
}

func normalizeHexColor(s string) string {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 3 && len(s) != 6 {
		return ""
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return ""
		}
	}
	return "#" + strings.ToLower(s)
}

type playParams struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	IsLibrary bool   `json:"isLibrary"`
	CatalogID string `json:"catalogId"` // catalog ID for library songs — use this for playback
}

type songAttributes struct {
	Name       string       `json:"name"`
	ArtistName string       `json:"artistName"`
	AlbumName  string       `json:"albumName"`
	DurationMs int          `json:"durationInMillis"`
	Artwork    artworkAttrs `json:"artwork"`
	Previews   []struct {
		URL string `json:"url"`
	} `json:"previews"`
	GenreNames           []string    `json:"genreNames"`
	PlayParams           *playParams `json:"playParams"`
	DiscNumber           int         `json:"discNumber"`
	TrackNumber          int         `json:"trackNumber"`
	ContentRating        string      `json:"contentRating"`
	IsAppleDigitalMaster bool        `json:"isAppleDigitalMaster"`
	ReleaseDate          string      `json:"releaseDate"`
	ISRC                 string      `json:"isrc"`
	// AudioVariants arrives only when the request asks for
	// extend=audioVariants. AudioTraits is amp-api's name for the same data.
	AudioVariants []string `json:"audioVariants"`
	AudioTraits   []string `json:"audioTraits"`
}

type songResource struct {
	ID         string         `json:"id"`
	Attributes songAttributes `json:"attributes"`
}

type albumAttributes struct {
	Name        string       `json:"name"`
	ArtistName  string       `json:"artistName"`
	Artwork     artworkAttrs `json:"artwork"`
	TrackCount  int          `json:"trackCount"`
	ReleaseDate string       `json:"releaseDate"`
	PlayParams  *playParams  `json:"playParams"`
}

type albumResource struct {
	ID         string          `json:"id"`
	Attributes albumAttributes `json:"attributes"`
}

type artistResource struct {
	ID         string `json:"id"`
	Attributes struct {
		Name string `json:"name"`
	} `json:"attributes"`
}

type playlistAttributes struct {
	Name       string       `json:"name"`
	Artwork    artworkAttrs `json:"artwork"`
	TrackCount int          `json:"trackCount"`
}

type playlistResource struct {
	ID         string             `json:"id"`
	Attributes playlistAttributes `json:"attributes"`
}

type paginatedSongs struct {
	Data []songResource `json:"data"`
	Next string         `json:"next"`
	Meta struct {
		Total int `json:"total"`
	} `json:"meta"`
}

type paginatedAlbums struct {
	Data []albumResource `json:"data"`
	Next string          `json:"next"`
}

type paginatedPlaylists struct {
	Data []playlistResource `json:"data"`
	Next string             `json:"next"`
	Meta struct {
		Total int `json:"total"`
	} `json:"meta"`
}

type playlistWithTracksResponse struct {
	Data []struct {
		ID            string             `json:"id"`
		Attributes    playlistAttributes `json:"attributes"`
		Relationships struct {
			Tracks struct {
				Data []songResource `json:"data"`
				Next string         `json:"next"`
			} `json:"tracks"`
		} `json:"relationships"`
	} `json:"data"`
}

type searchResponse struct {
	Results struct {
		Songs struct {
			Data []songResource `json:"data"`
		} `json:"songs"`
		Albums struct {
			Data []albumResource `json:"data"`
		} `json:"albums"`
		Artists struct {
			Data []artistResource `json:"data"`
		} `json:"artists"`
		Playlists struct {
			Data []playlistResource `json:"data"`
		} `json:"playlists"`
	} `json:"results"`
}

// librarySearchResponse matches /v1/me/library/search (keys differ from catalog).
type librarySearchResponse struct {
	Results struct {
		Songs struct {
			Data []songResource `json:"data"`
		} `json:"library-songs"`
		Albums struct {
			Data []albumResource `json:"data"`
		} `json:"library-albums"`
		Playlists struct {
			Data []playlistResource `json:"data"`
		} `json:"library-playlists"`
	} `json:"results"`
}

// --- Converters ---

func toTrack(s songResource) provider.Track {
	var preview string
	if len(s.Attributes.Previews) > 0 && isSafeMediaURL(s.Attributes.Previews[0].URL) {
		preview = s.Attributes.Previews[0].URL
	}
	// Keep the original resource ID. Library songs have IDs like "i.AbCdEfGh";
	// catalog songs (search results) have numeric IDs like "1234567890".
	// The JS layer detects library IDs by the "i." prefix and uses the
	// /v1/me/library/songs/ URL queue format, which plays the full owned track.
	// Catalog IDs use { song: id } which triggers the preview limit if the
	// user doesn't own the track — so we never map library IDs to catalog IDs.
	t := provider.Track{
		ID:                   s.ID,
		Title:                provider.Clean(s.Attributes.Name),
		Artist:               provider.Clean(s.Attributes.ArtistName),
		Album:                provider.Clean(s.Attributes.AlbumName),
		Duration:             time.Duration(s.Attributes.DurationMs) * time.Millisecond,
		ArtworkURL:           s.Attributes.Artwork.formatted(defaultArtworkSize),
		PreviewURL:           preview,
		Genres:               provider.CleanAll(slices.Clone(s.Attributes.GenreNames)),
		DiscNumber:           s.Attributes.DiscNumber,
		TrackNumber:          s.Attributes.TrackNumber,
		ContentRating:        strings.ToLower(strings.TrimSpace(provider.Clean(s.Attributes.ContentRating))),
		IsAppleDigitalMaster: s.Attributes.IsAppleDigitalMaster,
		ReleaseDate:          strings.TrimSpace(provider.Clean(s.Attributes.ReleaseDate)),
		ArtworkPalette:       s.Attributes.Artwork.palette(),
		AudioVariants:        normalizeAudioVariants(s.Attributes.AudioVariants, s.Attributes.AudioTraits),
		ISRC:                 provider.NormalizeISRC(s.Attributes.ISRC),
	}
	if s.Attributes.PlayParams != nil && s.Attributes.PlayParams.CatalogID != "" {
		t.CatalogID = provider.Clean(s.Attributes.PlayParams.CatalogID)
	}
	return t
}

// normalizeAudioVariants merges the audioVariants and audioTraits lists into
// one lowercase, de-duplicated list in audioVariants' vocabulary, so callers
// need not care which host answered. amp-api says "atmos" where the standard
// API says "dolby-atmos".
func normalizeAudioVariants(lists ...[]string) []string {
	var out []string
	for _, list := range lists {
		for _, v := range list {
			v = strings.ToLower(strings.TrimSpace(v))
			if v == "atmos" {
				v = "dolby-atmos"
			}
			if v != "" && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out
}

// audioVariantsExtend is the extend value that adds audioVariants to catalog
// song resources on api.music.apple.com. That host rejects amp-api's
// "audioTraits" with a 400. Library resources carry no audio variants, so only
// catalog song requests ask for it.
const audioVariantsExtend = "audioVariants"

// withAudioVariants returns endpoint with extend=audioVariants set. An
// endpoint that does not parse is returned unchanged.
func withAudioVariants(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return endpoint
	}
	q := u.Query()
	q.Set("extend", audioVariantsExtend)
	u.RawQuery = q.Encode()
	return u.String()
}

// withoutAudioVariants undoes withAudioVariants.
func withoutAudioVariants(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return endpoint
	}
	q := u.Query()
	q.Del("extend")
	u.RawQuery = q.Encode()
	return u.String()
}

func hasAudioVariants(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && u.Query().Get("extend") == audioVariantsExtend
}

// isBadRequest reports whether err is an HTTP 400 from do.
func isBadRequest(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.status == http.StatusBadRequest
}

// getExtended fetches endpoint into dst. If the request asked for
// extend=audioVariants and Apple answered 400, it retries once without the
// extension, so an endpoint that refuses it costs the format badge rather
// than the whole call. It returns the endpoint that was used last.
func (a *AppleProvider) getExtended(ctx context.Context, build func(context.Context, string, string) (*http.Request, error), endpoint string, dst any) (string, error) {
	req, err := build(ctx, http.MethodGet, endpoint)
	if err != nil {
		return endpoint, err
	}
	err = a.do(req, dst)
	if !isBadRequest(err) || !hasAudioVariants(endpoint) {
		return endpoint, err
	}
	endpoint = withoutAudioVariants(endpoint)
	req, err = build(ctx, http.MethodGet, endpoint)
	if err != nil {
		return endpoint, err
	}
	return endpoint, a.do(req, dst)
}

func toAlbum(r albumResource) provider.Album {
	a := provider.Album{
		ID:          r.ID,
		Title:       provider.Clean(r.Attributes.Name),
		Artist:      provider.Clean(r.Attributes.ArtistName),
		ArtworkURL:  r.Attributes.Artwork.formatted(defaultArtworkSize),
		TrackCount:  r.Attributes.TrackCount,
		ReleaseDate: provider.Clean(r.Attributes.ReleaseDate),
	}
	if r.Attributes.PlayParams != nil && r.Attributes.PlayParams.CatalogID != "" {
		a.CatalogID = provider.Clean(r.Attributes.PlayParams.CatalogID)
	}
	return a
}

func toPlaylist(r playlistResource) provider.Playlist {
	return provider.Playlist{
		ID:         r.ID,
		Name:       provider.Clean(r.Attributes.Name),
		ArtworkURL: r.Attributes.Artwork.formatted(defaultArtworkSize),
		TrackCount: r.Attributes.TrackCount,
	}
}

// --- Provider interface ---

// Search returns results from both the user's library and the catalog.
// Library tracks appear first (guaranteed playable); catalog tracks follow,
// deduplicated by (artist, title).  Any catalog track that MusicKit.js
// cannot resolve is silently skipped at enqueue time — not shown as an error.
func (a *AppleProvider) Search(ctx context.Context, query string) (*provider.SearchResult, error) {
	type libOut struct {
		songs     []songResource
		playlists []playlistResource
		err       error
	}
	type catSongsOut struct {
		songs []songResource
		err   error
	}
	type catCollOut struct {
		albums    []albumResource
		artists   []artistResource
		playlists []playlistResource
		err       error
	}

	libCh := make(chan libOut, 1)
	catSongsCh := make(chan catSongsOut, 1)
	catCollCh := make(chan catCollOut, 1)

	// Library: songs the user owns (guaranteed playable) + user playlists.
	// Library albums are intentionally excluded: a library album only contains
	// tracks the user has added, which may be a subset of the full release.
	// Albums come exclusively from the catalog search below.
	go func() {
		ep := fmt.Sprintf("/me/library/search?term=%s&types=library-songs,library-playlists&limit=25",
			url.QueryEscape(query))
		req, err := a.newRequest(ctx, http.MethodGet, ep)
		if err != nil {
			libCh <- libOut{err: err}
			return
		}
		var resp librarySearchResponse
		if err := a.do(req, &resp); err != nil {
			libCh <- libOut{err: err}
			return
		}
		libCh <- libOut{
			songs:     resp.Results.Songs.Data,
			playlists: resp.Results.Playlists.Data,
		}
	}()

	// Catalog songs via the standard API, the same host albums and playlists
	// use. amp-api.music.apple.com answered this leg until #118 made it a
	// fallback, because it alone returns extendedAssetUrls. It is an
	// undocumented web-player endpoint, it has now spent months rejecting
	// token pairs the supported endpoints accept, and a leg that 401s leaves
	// discovery with only the user's library to refill from.
	go func() {
		sf, err := a.storefront(ctx)
		if err != nil {
			catSongsCh <- catSongsOut{err: err}
			return
		}
		ep := withAudioVariants(fmt.Sprintf("/catalog/%s/search?term=%s&types=songs&limit=25",
			sf, url.QueryEscape(query)))
		var resp searchResponse
		if _, err := a.getExtended(ctx, a.newRequest, ep, &resp); err != nil {
			catSongsCh <- catSongsOut{err: err}
			return
		}
		catSongsCh <- catSongsOut{songs: resp.Results.Songs.Data}
	}()

	// Catalog albums, artists and playlists via the standard API.
	// amp-api.music.apple.com is a web-player endpoint that only reliably
	// returns songs; albums and playlists must be fetched from the standard
	// api.music.apple.com catalog endpoint.
	go func() {
		sf, err := a.storefront(ctx)
		if err != nil {
			catCollCh <- catCollOut{err: err}
			return
		}
		ep := fmt.Sprintf("/catalog/%s/search?term=%s&types=albums,artists,playlists&limit=10",
			sf, url.QueryEscape(query))
		req, err := a.newRequest(ctx, http.MethodGet, ep)
		if err != nil {
			catCollCh <- catCollOut{err: err}
			return
		}
		var resp searchResponse
		if err := a.do(req, &resp); err != nil {
			catCollCh <- catCollOut{err: err}
			return
		}
		catCollCh <- catCollOut{
			albums:    resp.Results.Albums.Data,
			artists:   resp.Results.Artists.Data,
			playlists: resp.Results.Playlists.Data,
		}
	}()

	lib := <-libCh
	catSongs := <-catSongsCh
	catColl := <-catCollCh

	if lib.err != nil && catSongs.err != nil && catColl.err != nil {
		return nil, fmt.Errorf("search: lib=%v cat=%v coll=%v", lib.err, catSongs.err, catColl.err)
	}

	result := &provider.SearchResult{}

	// A single failing leg is not fatal: the other two still carry usable
	// results. Record it so callers can report an incomplete search instead of
	// presenting it as an empty one.
	if lib.err != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("library search: %v", lib.err))
	}
	if catSongs.err != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("catalog song search: %v", catSongs.err))
	}
	if catColl.err != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("catalog album/artist/playlist search: %v", catColl.err))
	}

	// Library songs first — guaranteed playable.
	seen := make(map[string]bool)
	if lib.err == nil {
		for _, s := range lib.songs {
			t := toTrack(s)
			result.Tracks = append(result.Tracks, t)
			seen[strings.ToLower(t.Artist)+"§"+strings.ToLower(t.Title)] = true
		}
		for _, r := range lib.playlists {
			result.Playlists = append(result.Playlists, toPlaylist(r))
		}
	}

	// Catalog songs — skip duplicates already covered by library.
	// Songs without PlayParams are radio-only / unavailable and will always fail
	// in MusicKit, so we drop them here before they can pollute the queue.
	// We also require kind == "song" to exclude music videos, radio episodes, etc.
	// This is the whole filter: the standard catalog endpoint returns no
	// extendedAssetUrls, so streamability cannot be checked here, and playback
	// is the final authority on storefront availability. Catalog album and
	// playlist tracks have reached the queue on exactly these terms since #82
	// flipped them off amp-api.
	if catSongs.err == nil {
		for _, s := range catSongs.songs {
			if s.Attributes.PlayParams == nil {
				continue
			}
			if s.Attributes.PlayParams.Kind != "song" {
				continue
			}
			t := toTrack(s)
			key := strings.ToLower(t.Artist) + "§" + strings.ToLower(t.Title)
			if !seen[key] {
				result.Tracks = append(result.Tracks, t)
				seen[key] = true
			}
		}
	}

	// Catalog albums, artists and playlists. Playlists are deduplicated
	// against library playlists.
	if catColl.err == nil {
		for _, r := range catColl.albums {
			result.Albums = append(result.Albums, toAlbum(r))
		}
		// The search limit applies to every type at once. An artist is a way
		// into their albums rather than a result in itself, so a short list
		// is enough.
		for _, r := range catColl.artists[:min(len(catColl.artists), searchArtistLimit)] {
			result.Artists = append(result.Artists, provider.Artist{ID: r.ID, Name: provider.Clean(r.Attributes.Name)})
		}

		seenPlaylists := make(map[string]bool, len(result.Playlists))
		for _, pl := range result.Playlists {
			seenPlaylists[pl.ID] = true
		}
		for _, r := range catColl.playlists {
			if !seenPlaylists[r.ID] {
				result.Playlists = append(result.Playlists, toPlaylist(r))
			}
		}
	}

	return result, nil
}

func (a *AppleProvider) fetchSongsPaginated(ctx context.Context, baseEndpoint string, isCatalog bool) ([]provider.Track, error) {
	reqBuilder := a.newRequest
	if isCatalog {
		reqBuilder = a.newCatalogRequest
	}

	var firstPage paginatedSongs
	baseEndpoint, err := a.getExtended(ctx, reqBuilder, baseEndpoint, &firstPage)
	if err != nil {
		return nil, err
	}
	extended := hasAudioVariants(baseEndpoint)

	total := min(max(firstPage.Meta.Total, 0), maxPaginatedItems)
	if total == 0 {
		tracks := make([]provider.Track, 0, min(len(firstPage.Data), maxPaginatedItems))
		for _, s := range firstPage.Data {
			if len(tracks) >= maxPaginatedItems {
				internTrackStrings(tracks)
				return tracks, nil
			}
			tracks = append(tracks, toTrack(s))
		}
		if firstPage.Next == "" {
			internTrackStrings(tracks)
			return tracks, nil
		}
		endpoint := firstPage.Next
		for range maxPaginationPages {
			if endpoint == "" || len(tracks) >= maxPaginatedItems {
				break
			}
			rawNext := endpoint
			// Apple's next links need not repeat the request's extend.
			if extended {
				endpoint = withAudioVariants(endpoint)
			}
			req, err := reqBuilder(ctx, http.MethodGet, endpoint)
			if err != nil {
				return nil, err
			}
			var page paginatedSongs
			if err := a.do(req, &page); err != nil {
				if len(tracks) > 0 && (strings.Contains(err.Error(), "404 Not Found") || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil) {
					break
				}
				if strings.Contains(err.Error(), "404 Not Found") {
					return nil, nil
				}
				return nil, err
			}
			if len(page.Data) == 0 {
				break
			}
			for _, s := range page.Data {
				if len(tracks) >= maxPaginatedItems {
					break
				}
				tracks = append(tracks, toTrack(s))
			}
			if page.Next == rawNext || page.Next == endpoint {
				break
			}
			endpoint = page.Next
		}
		internTrackStrings(tracks)
		return tracks, nil
	}

	tracks, pageSize, done := initPaginatedPage(firstPage.Data, total, maxPaginatedItems, toTrack)
	if done {
		internTrackStrings(tracks)
		return tracks, nil
	}

	offsets := []int{}
	for offset := pageSize; offset < total; offset += pageSize {
		offsets = append(offsets, offset)
	}

	var wg sync.WaitGroup
	errChan := make(chan error, len(offsets))
	sem := make(chan struct{}, 10)

	for _, offset := range offsets {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			if ctx.Err() != nil {
				return
			}

			u, err := parseURL(baseEndpoint)
			if err != nil {
				select {
				case errChan <- err:
				default:
				}
				return
			}
			q := u.Query()
			q.Set("offset", strconv.Itoa(offset))
			q.Set("limit", strconv.Itoa(pageSize))
			u.RawQuery = q.Encode()

			req, err := reqBuilder(ctx, http.MethodGet, u.String())
			if err != nil {
				select {
				case errChan <- err:
				default:
				}
				return
			}
			var page paginatedSongs
			if err := a.do(req, &page); err != nil {
				if strings.Contains(err.Error(), "404 Not Found") {
					return
				}
				select {
				case errChan <- err:
				default:
				}
				return
			}

			for j, s := range page.Data {
				if j >= pageSize {
					break
				}
				idx := offset + j
				if idx < len(tracks) {
					tracks[idx] = toTrack(s)
				}
			}
		}(offset)
	}

	wg.Wait()

	select {
	case err := <-errChan:
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			filtered := compactNonEmptyTracks(tracks)
			if len(filtered) > 0 {
				internTrackStrings(filtered)
				return filtered, nil
			}
		}
		return nil, err
	default:
	}

	finalTracks := compactNonEmptyTracks(tracks)
	internTrackStrings(finalTracks)
	return finalTracks, nil
}

func compactNonEmptyTracks(tracks []provider.Track) []provider.Track {
	w := 0
	for i := range tracks {
		if tracks[i].ID != "" {
			if w != i {
				tracks[w] = tracks[i]
			}
			w++
		}
	}
	clear(tracks[w:])
	return tracks[:w]
}

// internTrackStrings deduplicates repeated immutable strings across a fetched
// track list so large libraries do not keep separate heap copies of identical
// artist, album, artwork URL, palette, genre, and audio-variant strings.
func internTrackStrings(tracks []provider.Track) {
	if len(tracks) < 2 {
		return
	}
	pool := make(map[string]string, min(len(tracks), 256))
	intern := func(s string) string {
		if s == "" {
			return ""
		}
		if existing, ok := pool[s]; ok {
			return existing
		}
		pool[s] = s
		return s
	}
	for i := range tracks {
		t := &tracks[i]
		t.Artist = intern(t.Artist)
		t.Album = intern(t.Album)
		t.ArtworkURL = intern(t.ArtworkURL)
		t.ContentRating = intern(t.ContentRating)
		t.ArtworkPalette.BgColor = intern(t.ArtworkPalette.BgColor)
		t.ArtworkPalette.TextColor1 = intern(t.ArtworkPalette.TextColor1)
		t.ArtworkPalette.TextColor2 = intern(t.ArtworkPalette.TextColor2)
		t.ArtworkPalette.TextColor3 = intern(t.ArtworkPalette.TextColor3)
		t.ArtworkPalette.TextColor4 = intern(t.ArtworkPalette.TextColor4)
		for j, g := range t.Genres {
			t.Genres[j] = intern(g)
		}
		for j, v := range t.AudioVariants {
			t.AudioVariants[j] = intern(v)
		}
	}
}

func (a *AppleProvider) GetLibraryTracks(ctx context.Context) ([]provider.Track, error) {
	a.libCacheMu.Lock()
	startGen := a.tracksCacheGen
	if a.tracksCacheValid {
		if a.cacheTTL > 0 && a.now().Sub(a.tracksCachedAt) < a.cacheTTL {
			cached := slices.Clone(a.tracksCache)
			a.libCacheMu.Unlock()
			return cached, nil
		}
		a.clearTracksCacheLocked()
	}
	a.libCacheMu.Unlock()

	endpoint := "/me/library/songs?limit=100"
	tracks, err := a.fetchSongsPaginated(ctx, endpoint, false)
	if err != nil {
		if strings.Contains(err.Error(), "404 Not Found") {
			tracks = nil
		} else {
			return nil, err
		}
	}

	a.libCacheMu.Lock()
	if a.tracksCacheGen == startGen && a.cacheTTL > 0 {
		a.tracksCache = slices.Clone(tracks)
		a.tracksCacheValid = true
		a.tracksCachedAt = a.now()
		gen := a.tracksCacheGen
		if a.tracksEvictTimer != nil {
			a.tracksEvictTimer.Stop()
		}
		a.tracksEvictTimer = time.AfterFunc(a.cacheTTL, func() {
			a.evictTracksCacheIfGen(gen)
		})
	}
	a.libCacheMu.Unlock()
	return tracks, nil
}

// initPaginatedPage allocates the output slice for offset pagination and copies
// the first page safely even when meta.total underreports len(first).
func initPaginatedPage[R, T any](first []R, total, maxItems int, convert func(R) T) ([]T, int, bool) {
	pageSize := len(first)
	if pageSize == 0 {
		return nil, 0, true
	}
	firstCount := min(pageSize, maxItems)
	out := make([]T, max(max(total, 0), firstCount))
	for i := range firstCount {
		out[i] = convert(first[i])
	}
	if total <= pageSize {
		return out[:firstCount], pageSize, true
	}
	return out, pageSize, false
}

func (a *AppleProvider) fetchPlaylistsPaginated(ctx context.Context, baseEndpoint string) ([]provider.Playlist, error) {
	req, err := a.newRequest(ctx, http.MethodGet, baseEndpoint)
	if err != nil {
		return nil, err
	}
	var firstPage paginatedPlaylists
	if err := a.do(req, &firstPage); err != nil {
		return nil, err
	}

	total := min(max(firstPage.Meta.Total, 0), maxPaginatedItems)
	if total == 0 {
		playlists := make([]provider.Playlist, 0, min(len(firstPage.Data), maxPaginatedItems))
		for _, r := range firstPage.Data {
			if len(playlists) >= maxPaginatedItems {
				return playlists, nil
			}
			playlists = append(playlists, toPlaylist(r))
		}
		if firstPage.Next == "" {
			return playlists, nil
		}
		endpoint := firstPage.Next
		for range maxPaginationPages {
			if endpoint == "" || len(playlists) >= maxPaginatedItems {
				break
			}
			req, err := a.newRequest(ctx, http.MethodGet, endpoint)
			if err != nil {
				return nil, err
			}
			var page paginatedPlaylists
			if err := a.do(req, &page); err != nil {
				if len(playlists) > 0 && (strings.Contains(err.Error(), "404 Not Found") || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil) {
					break
				}
				if strings.Contains(err.Error(), "404 Not Found") {
					return nil, nil
				}
				return nil, err
			}
			if len(page.Data) == 0 {
				break
			}
			for _, r := range page.Data {
				if len(playlists) >= maxPaginatedItems {
					break
				}
				playlists = append(playlists, toPlaylist(r))
			}
			if page.Next == endpoint {
				break
			}
			endpoint = page.Next
		}
		return playlists, nil
	}

	playlists, pageSize, done := initPaginatedPage(firstPage.Data, total, maxPaginatedItems, toPlaylist)
	if done {
		return playlists, nil
	}

	offsets := []int{}
	for offset := pageSize; offset < total; offset += pageSize {
		offsets = append(offsets, offset)
	}

	var wg sync.WaitGroup
	errChan := make(chan error, len(offsets))
	sem := make(chan struct{}, 10)

	for _, offset := range offsets {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			if ctx.Err() != nil {
				return
			}

			u, err := parseURL(baseEndpoint)
			if err != nil {
				select {
				case errChan <- err:
				default:
				}
				return
			}
			q := u.Query()
			q.Set("offset", strconv.Itoa(offset))
			q.Set("limit", strconv.Itoa(pageSize))
			u.RawQuery = q.Encode()

			req, err := a.newRequest(ctx, http.MethodGet, u.String())
			if err != nil {
				select {
				case errChan <- err:
				default:
				}
				return
			}
			var page paginatedPlaylists
			if err := a.do(req, &page); err != nil {
				if strings.Contains(err.Error(), "404 Not Found") {
					return
				}
				select {
				case errChan <- err:
				default:
				}
				return
			}

			for j, r := range page.Data {
				if j >= pageSize {
					break
				}
				idx := offset + j
				if idx < len(playlists) {
					playlists[idx] = toPlaylist(r)
				}
			}
		}(offset)
	}

	wg.Wait()

	select {
	case err := <-errChan:
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || ctx.Err() != nil {
			filtered := compactNonEmptyPlaylists(playlists)
			if len(filtered) > 0 {
				return filtered, nil
			}
		}
		return nil, err
	default:
	}

	return compactNonEmptyPlaylists(playlists), nil
}

func compactNonEmptyPlaylists(playlists []provider.Playlist) []provider.Playlist {
	w := 0
	for i := range playlists {
		if playlists[i].ID != "" {
			if w != i {
				playlists[w] = playlists[i]
			}
			w++
		}
	}
	clear(playlists[w:])
	return playlists[:w]
}

func (a *AppleProvider) GetLibraryPlaylists(ctx context.Context) ([]provider.Playlist, error) {
	a.libCacheMu.Lock()
	startGen := a.playlistsCacheGen
	if a.playlistsCacheValid {
		if a.cacheTTL > 0 && a.now().Sub(a.playlistsCachedAt) < a.cacheTTL {
			cached := slices.Clone(a.playlistsCache)
			a.libCacheMu.Unlock()
			return cached, nil
		}
		a.clearPlaylistsCacheLocked()
	}
	a.libCacheMu.Unlock()

	endpoint := "/me/library/playlists?limit=100"
	playlists, err := a.fetchPlaylistsPaginated(ctx, endpoint)
	if err != nil {
		if strings.Contains(err.Error(), "404 Not Found") {
			playlists = nil
		} else {
			return nil, err
		}
	}
	if !hasFavoritesPlaylist(playlists) {
		playlists = append([]provider.Playlist{{ID: favoritesPlaylistID, Name: favoritesPlaylistName, ReadOnly: true}}, playlists...)
	}

	a.libCacheMu.Lock()
	if a.playlistsCacheGen == startGen && a.cacheTTL > 0 {
		a.playlistsCache = slices.Clone(playlists)
		a.playlistsCacheValid = true
		a.playlistsCachedAt = a.now()
		gen := a.playlistsCacheGen
		if a.playlistsEvictTimer != nil {
			a.playlistsEvictTimer.Stop()
		}
		a.playlistsEvictTimer = time.AfterFunc(a.cacheTTL, func() {
			a.evictPlaylistsCacheIfGen(gen)
		})
	}
	a.libCacheMu.Unlock()
	return playlists, nil
}

func hasFavoritesPlaylist(playlists []provider.Playlist) bool {
	for _, pl := range playlists {
		name := strings.ToLower(strings.TrimSpace(pl.Name))
		// Apple localizes the built-in Favorites playlist name. MusicKit library
		// playlist responses do not expose a stable built-in Favorites identifier,
		// so v1 only suppresses the synthetic playlist for known localized names.
		switch name {
		case "favorites", "favorite songs", "brani preferiti", "preferiti", "lieblingstitel", "favoriten", "starred", "starred songs", "favoritas", "favoritos", "canciones favoritas", "músicas favoritas", "morceaux préférés":
			return true
		}
	}
	return false
}

func (a *AppleProvider) GetPlaylistTracks(ctx context.Context, playlistID string) ([]provider.Track, error) {
	if playlistID == favoritesPlaylistID {
		return a.getFavoriteTracks(ctx)
	}
	if err := validateResourceID(playlistID); err != nil {
		return nil, fmt.Errorf("GetPlaylistTracks: %w", err)
	}

	endpoint := fmt.Sprintf("/me/library/playlists/%s/tracks?limit=100", url.PathEscape(playlistID))
	tracks, err := a.fetchSongsPaginated(ctx, endpoint, false)
	if err != nil {
		if strings.Contains(err.Error(), "404 Not Found") {
			fallbackReq, reqErr := a.newRequest(ctx, http.MethodGet, fmt.Sprintf("/me/library/playlists/%s?include=tracks", url.PathEscape(playlistID)))
			if reqErr != nil {
				return nil, reqErr
			}
			var playlistResp playlistWithTracksResponse
			if doErr := a.do(fallbackReq, &playlistResp); doErr != nil {
				return nil, err
			}
			if len(playlistResp.Data) == 0 {
				return nil, err
			}
			for _, s := range playlistResp.Data[0].Relationships.Tracks.Data {
				if len(tracks) >= maxPaginatedItems {
					return tracks, nil
				}
				tracks = append(tracks, toTrack(s))
			}
			nextEndpoint := playlistResp.Data[0].Relationships.Tracks.Next
			for range maxPaginationPages {
				if nextEndpoint == "" || len(tracks) >= maxPaginatedItems {
					break
				}
				pageReq, pageReqErr := a.newRequest(ctx, http.MethodGet, nextEndpoint)
				if pageReqErr != nil {
					return nil, pageReqErr
				}
				var page paginatedSongs
				if pageErr := a.do(pageReq, &page); pageErr != nil {
					if len(tracks) > 0 && (strings.Contains(pageErr.Error(), "404 Not Found") || errors.Is(pageErr, context.DeadlineExceeded) || errors.Is(pageErr, context.Canceled) || ctx.Err() != nil) {
						break
					}
					return nil, pageErr
				}
				if len(page.Data) == 0 {
					break
				}
				for _, s := range page.Data {
					if len(tracks) >= maxPaginatedItems {
						break
					}
					tracks = append(tracks, toTrack(s))
				}
				if page.Next == nextEndpoint {
					break
				}
				nextEndpoint = page.Next
			}
			return tracks, nil
		}
		return nil, err
	}
	return tracks, nil
}

func (a *AppleProvider) GetAlbumTracks(ctx context.Context, albumID string) ([]provider.Track, error) {
	if err := validateResourceID(albumID); err != nil {
		return nil, fmt.Errorf("GetAlbumTracks: %w", err)
	}
	sf, err := a.storefront(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetAlbumTracks: %w", err)
	}
	endpoint := withAudioVariants(fmt.Sprintf("/catalog/%s/albums/%s/tracks?limit=100", sf, url.PathEscape(albumID)))
	return a.fetchSongsPaginated(ctx, endpoint, false)
}

// searchArtistLimit caps the artists a search returns.
const searchArtistLimit = 5

// maxArtistAlbumPages bounds GetArtistAlbums at 2,000 albums, far past any
// real discography, so a "next" link that never ends can't loop forever.
const maxArtistAlbumPages = 20

// GetArtistAlbums pages through the artist's catalog albums. Apple returns
// them in no useful order, so they are sorted newest first here; that needs
// every page, so a failed page fails the whole call rather than returning a
// list that looks complete and isn't.
func (a *AppleProvider) GetArtistAlbums(ctx context.Context, artistID string) ([]provider.Album, error) {
	if err := validateResourceID(artistID); err != nil {
		return nil, fmt.Errorf("GetArtistAlbums: %w", err)
	}
	sf, err := a.storefront(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetArtistAlbums: %w", err)
	}
	var albums []provider.Album
	endpoint := fmt.Sprintf("/catalog/%s/artists/%s/albums?limit=100", sf, url.PathEscape(artistID))
	for pages := 0; endpoint != ""; pages++ {
		if pages == maxArtistAlbumPages {
			return nil, fmt.Errorf("GetArtistAlbums: more than %d pages", maxArtistAlbumPages)
		}
		req, err := a.newRequest(ctx, http.MethodGet, endpoint)
		if err != nil {
			return nil, err
		}
		var page paginatedAlbums
		if err := a.do(req, &page); err != nil {
			return nil, fmt.Errorf("GetArtistAlbums: %w", err)
		}
		for _, r := range page.Data {
			albums = append(albums, toAlbum(r))
		}
		endpoint = page.Next
	}
	// ISO dates sort as strings; a bare "YYYY" sorts before that year's dates.
	slices.SortStableFunc(albums, func(x, y provider.Album) int { return strings.Compare(y.ReleaseDate, x.ReleaseDate) })
	return albums, nil
}

func (a *AppleProvider) GetLibraryAlbumTracks(ctx context.Context, albumID string) ([]provider.Track, error) {
	if err := validateResourceID(albumID); err != nil {
		return nil, fmt.Errorf("GetLibraryAlbumTracks: %w", err)
	}
	endpoint := fmt.Sprintf("/me/library/albums/%s/tracks?limit=100", url.PathEscape(albumID))
	return a.fetchSongsPaginated(ctx, endpoint, false)
}

func (a *AppleProvider) GetCatalogPlaylistTracks(ctx context.Context, playlistID string) ([]provider.Track, error) {
	if err := validateResourceID(playlistID); err != nil {
		return nil, fmt.Errorf("GetCatalogPlaylistTracks: %w", err)
	}
	sf, err := a.storefront(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetCatalogPlaylistTracks: %w", err)
	}
	endpoint := withAudioVariants(fmt.Sprintf("/catalog/%s/playlists/%s/tracks?limit=100", sf, url.PathEscape(playlistID)))
	return a.fetchSongsPaginated(ctx, endpoint, false)
}

func (a *AppleProvider) getFavoriteTracks(ctx context.Context) ([]provider.Track, error) {
	tracks, err := a.GetLibraryTracks(ctx)
	if err != nil {
		return nil, fmt.Errorf("favorites: library tracks: %w", err)
	}
	catalogIDs := make([]string, 0, len(tracks))
	trackCatalogID := make(map[string]string, len(tracks))
	seen := make(map[string]bool, len(tracks))
	for _, track := range tracks {
		catalogID := track.CatalogID
		if catalogID == "" && !strings.HasPrefix(track.ID, "i.") {
			catalogID = track.ID
		}
		if catalogID == "" {
			continue
		}
		trackCatalogID[track.ID] = catalogID
		if !seen[catalogID] {
			catalogIDs = append(catalogIDs, catalogID)
			seen[catalogID] = true
		}
	}
	if len(catalogIDs) == 0 {
		return nil, nil
	}
	loved, err := a.getSongRatings(ctx, catalogIDs)
	if err != nil {
		return nil, fmt.Errorf("favorites: ratings: %w", err)
	}
	favorites := make([]provider.Track, 0, len(tracks))
	for _, track := range tracks {
		if loved[trackCatalogID[track.ID]] {
			favorites = append(favorites, track)
		}
	}
	return favorites, nil
}

type ratingsResponse struct {
	Data []struct {
		ID         string `json:"id"`
		Attributes struct {
			Value int `json:"value"`
		} `json:"attributes"`
	} `json:"data"`
}

func (a *AppleProvider) getSongRatings(ctx context.Context, ids []string) (map[string]bool, error) {
	loved := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return loved, nil
	}

	type batch struct {
		ids []string
	}
	batchCount := (len(ids) + ratingBatchSize - 1) / ratingBatchSize
	jobs := make(chan batch, batchCount)
	errs := make(chan error, 1)
	var mu sync.Mutex
	var wg sync.WaitGroup

	workerCount := min(ratingBatchConcurrency, batchCount)
	for range workerCount {
		wg.Go(func() {
			for job := range jobs {
				ratings, err := a.fetchSongRatingsBatch(ctx, job.ids)
				if err != nil {
					select {
					case errs <- err:
					default:
					}
					continue
				}
				mu.Lock()
				for id := range ratings {
					loved[id] = true
				}
				mu.Unlock()
			}
		})
	}

	for start := 0; start < len(ids); start += ratingBatchSize {
		end := min(start+ratingBatchSize, len(ids))
		select {
		case jobs <- batch{ids: ids[start:end]}:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return nil, ctx.Err()
		}
	}
	close(jobs)
	wg.Wait()

	select {
	case err := <-errs:
		return nil, err
	default:
	}
	return loved, nil
}

func (a *AppleProvider) fetchSongRatingsBatch(ctx context.Context, ids []string) (map[string]bool, error) {
	ep := "/me/ratings/songs?ids=" + url.QueryEscape(strings.Join(ids, ","))
	req, err := a.newRequest(ctx, http.MethodGet, ep)
	if err != nil {
		return nil, err
	}
	resp, err := a.client.Do(req) //nolint:gosec // G704: URL is constructed from config, not user input
	if err != nil {
		return nil, fmt.Errorf("http request: %w", err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNoContent {
		return map[string]bool{}, nil
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("apple music api %s: %s", provider.Clean(resp.Status), sanitizeErrorBody(body))
	}
	var ratings ratingsResponse
	if len(body) > 0 {
		if err := json.Unmarshal(body, &ratings); err != nil {
			return nil, err
		}
	}
	loved := make(map[string]bool, len(ratings.Data))
	for _, rating := range ratings.Data {
		if rating.Attributes.Value == 1 {
			// GET /v1/me/ratings/songs?ids=<catalog ids> has been observed to return
			// rating resource IDs prefixed as "r.<catalog id>". Apple's public docs do
			// not document the wrapper prefix, so only strip that exact prefix.
			loved[strings.TrimPrefix(rating.ID, "r.")] = true
		}
	}
	return loved, nil
}

// createPlaylistRequest is the JSON body for POST /v1/me/library/playlists.
type createPlaylistRequest struct {
	Attributes    createPlaylistAttributes     `json:"attributes"`
	Relationships *createPlaylistRelationships `json:"relationships,omitempty"`
}

type createPlaylistAttributes struct {
	Name string `json:"name"`
}

type createPlaylistRelationships struct {
	Tracks createPlaylistTracks `json:"tracks"`
}

type createPlaylistTracks struct {
	Data []createPlaylistTrackRef `json:"data"`
}

type createPlaylistTrackRef struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

// createPlaylistResponse wraps the newly created playlist.
type createPlaylistResponse struct {
	Data []playlistResource `json:"data"`
}

func (a *AppleProvider) CreatePlaylist(ctx context.Context, name string, trackIDs []string) (provider.Playlist, error) {
	refs := make([]createPlaylistTrackRef, 0, len(trackIDs))
	for _, id := range trackIDs {
		typ := "songs"
		if strings.HasPrefix(id, "i.") {
			typ = "library-songs"
		}
		refs = append(refs, createPlaylistTrackRef{ID: id, Type: typ})
	}

	body := createPlaylistRequest{
		Attributes: createPlaylistAttributes{Name: name},
	}
	if len(refs) > 0 {
		body.Relationships = &createPlaylistRelationships{
			Tracks: createPlaylistTracks{Data: refs},
		}
	}

	raw, err := jsonMarshal(body)
	if err != nil {
		return provider.Playlist{}, fmt.Errorf("CreatePlaylist: marshal: %w", err)
	}

	req, err := a.newRequestWithBody(ctx, http.MethodPost, "/me/library/playlists", "application/json", raw)
	if err != nil {
		return provider.Playlist{}, err
	}

	var resp createPlaylistResponse
	if err := a.do(req, &resp); err != nil {
		return provider.Playlist{}, fmt.Errorf("CreatePlaylist: %w", err)
	}
	a.invalidatePlaylistsCache()
	// Some API versions return 201 with no body — treat as success without data.
	if len(resp.Data) == 0 {
		return provider.Playlist{Name: provider.Clean(name)}, nil
	}
	return toPlaylist(resp.Data[0]), nil
}

// addPlaylistTracksBody is the JSON body for POST /v1/me/library/playlists/{id}/tracks.
type addPlaylistTracksBody struct {
	Data []createPlaylistTrackRef `json:"data"`
}

func (a *AppleProvider) AddToPlaylist(ctx context.Context, playlistID, trackID string) error {
	if err := validateResourceID(playlistID); err != nil {
		return fmt.Errorf("AddToPlaylist: playlistID: %w", err)
	}
	if err := validateResourceID(trackID); err != nil {
		return fmt.Errorf("AddToPlaylist: trackID: %w", err)
	}
	typ := "songs"
	if strings.HasPrefix(trackID, "i.") {
		typ = "library-songs"
	}
	body := addPlaylistTracksBody{Data: []createPlaylistTrackRef{{ID: trackID, Type: typ}}}
	raw, err := jsonMarshal(body)
	if err != nil {
		return fmt.Errorf("AddToPlaylist: marshal: %w", err)
	}
	ep := "/me/library/playlists/" + url.PathEscape(playlistID) + "/tracks"
	req, err := a.newRequestWithBody(ctx, http.MethodPost, ep, "application/json", raw)
	if err != nil {
		return err
	}
	return a.do(req, nil)
}

type stationTracksResponse struct {
	Data []songResource `json:"data"`
}

// stationBatchTarget/stationMaxCalls bound how many upcoming tracks a single
// refill pulls. Apple's next-tracks endpoint returns only ~2 tracks per call,
// so we page a few times (each POST advances the station) to give the queue
// meaningful runway, without issuing an unbounded number of requests.
const (
	stationBatchTarget = 10
	stationMaxCalls    = 6
)

// ResolveCatalogSongID maps a library song ID ("i.XXXX") to its Apple Music
// catalog ID using the /v1/me/library/songs/{id} endpoint.
func (a *AppleProvider) ResolveCatalogSongID(ctx context.Context, libraryID string) (string, error) {
	return a.resolveCatalogSongID(ctx, libraryID)
}

// resolveCatalogSongID maps a library song ID ("i.XXXX") to its Apple Music
// catalog song ID via the song's playParams.catalogId. A station can only be
// seeded by a catalog ID — seeding with a library ID returns HTTP 500. Returns
// an error if the song has no catalog equivalent (e.g. an uploaded/unmatched
// track), for which no per-song station exists.
func (a *AppleProvider) resolveCatalogSongID(ctx context.Context, libraryID string) (string, error) {
	if err := validateResourceID(libraryID); err != nil {
		return "", err
	}
	endpoint := "/me/library/songs/" + url.PathEscape(libraryID)
	req, err := a.newRequest(ctx, http.MethodGet, endpoint)
	if err != nil {
		return "", err
	}

	var resp stationTracksResponse // same shape: { data: [songResource] }
	if err := a.do(req, &resp); err != nil {
		return "", err
	}
	if len(resp.Data) == 0 || resp.Data[0].Attributes.PlayParams == nil || resp.Data[0].Attributes.PlayParams.CatalogID == "" {
		return "", fmt.Errorf("library song %q has no Apple Music catalog equivalent", provider.Clean(libraryID))
	}
	resolved := resp.Data[0].Attributes.PlayParams.CatalogID
	if err := validateResourceID(resolved); err != nil {
		return "", fmt.Errorf("invalid resolved catalog ID: %w", err)
	}
	return resolved, nil
}

// equivalentDurationSlack is how far a replacement song's length may drift
// from the library copy before it counts as a different recording.
const equivalentDurationSlack = 5 * time.Second

func normalizeContentRating(r string) string {
	return strings.ToLower(strings.TrimSpace(provider.Clean(r)))
}

// EquivalentCatalogSongID finds the current catalog song for a catalog ID
// Apple has withdrawn. When a release is re-issued its songs get new IDs, but
// library entries keep the old ones, which then fail playback as unavailable
// (#297). want is the library copy's length: Apple can map an extended mix and
// the single to the same equivalent, so a candidate whose length differs by
// more than equivalentDurationSlack is not accepted. wantRating (e.g.
// "explicit" or "clean") prefers a candidate with the same content rating so
// an explicit library song is not silently swapped for a clean cut when both
// are returned with identical lengths. When want is unknown (a track queued by
// ID alone), the library song's length and content rating are fetched instead.
func (a *AppleProvider) EquivalentCatalogSongID(ctx context.Context, libraryID, catalogID string, want time.Duration, wantRating string) (string, error) {
	if err := validateResourceID(catalogID); err != nil {
		return "", err
	}
	wantRating = normalizeContentRating(wantRating)
	if want <= 0 {
		d, rating, err := a.librarySongInfo(ctx, libraryID)
		if err != nil {
			return "", err
		}
		want = d
		if wantRating == "" {
			wantRating = rating
		}
	}
	sf, err := a.storefront(ctx)
	if err != nil {
		return "", err
	}
	ep := fmt.Sprintf("/catalog/%s/songs?filter[equivalents]=%s", sf, url.QueryEscape(catalogID))
	req, err := a.newRequest(ctx, http.MethodGet, ep)
	if err != nil {
		return "", err
	}
	var resp struct {
		Data []songResource `json:"data"`
	}
	if err := a.do(req, &resp); err != nil {
		return "", err
	}
	// Only playable songs count (the same test Search applies). Within the
	// duration slack, prefer candidates matching wantRating first, then the
	// closest length so an exact match wins even when it follows a near one.
	best, bestDiff, bestRatingMatch := "", equivalentDurationSlack+1, false
	for _, s := range resp.Data {
		if s.ID == catalogID || validateResourceID(s.ID) != nil {
			continue
		}
		if pp := s.Attributes.PlayParams; pp == nil || pp.Kind != "song" {
			continue
		}
		if s.Attributes.DurationMs <= 0 {
			continue
		}
		diff := (time.Duration(s.Attributes.DurationMs)*time.Millisecond - want).Abs()
		if diff > equivalentDurationSlack {
			continue
		}
		ratingMatch := wantRating != "" && normalizeContentRating(s.Attributes.ContentRating) == wantRating
		if best == "" || (ratingMatch && !bestRatingMatch) || (ratingMatch == bestRatingMatch && diff < bestDiff) {
			best, bestDiff, bestRatingMatch = s.ID, diff, ratingMatch
		}
	}
	if best == "" {
		return "", fmt.Errorf("no current catalog song matches %q", provider.Clean(catalogID))
	}
	return best, nil
}

// librarySongInfo returns the length and normalized content rating of library
// song libraryID.
func (a *AppleProvider) librarySongInfo(ctx context.Context, libraryID string) (time.Duration, string, error) {
	if err := validateResourceID(libraryID); err != nil {
		return 0, "", err
	}
	req, err := a.newRequest(ctx, http.MethodGet, "/me/library/songs/"+url.PathEscape(libraryID))
	if err != nil {
		return 0, "", err
	}
	var resp stationTracksResponse // { data: [songResource] }
	if err := a.do(req, &resp); err != nil {
		return 0, "", err
	}
	if len(resp.Data) == 0 || resp.Data[0].Attributes.DurationMs <= 0 {
		return 0, "", fmt.Errorf("library song %q has no length", provider.Clean(libraryID))
	}
	attrs := resp.Data[0].Attributes
	return time.Duration(attrs.DurationMs) * time.Millisecond, normalizeContentRating(attrs.ContentRating), nil
}

// stationNextTracksPage fetches one batch (~2 tracks) of upcoming tracks for the
// station ID (e.g. "ra.<catalogID>" or "ra.u-..."). Each POST advances the station.
func (a *AppleProvider) stationNextTracksPage(ctx context.Context, stationID string) ([]provider.Track, error) {
	if err := validateResourceID(stationID); err != nil {
		return nil, err
	}
	endpoint := "/me/stations/next-tracks/" + url.PathEscape(stationID)
	req, err := a.newRequestWithBody(ctx, http.MethodPost, endpoint, "application/json", []byte("{}"))
	if err != nil {
		return nil, err
	}

	var resp stationTracksResponse
	if err := a.do(req, &resp); err != nil {
		return nil, err
	}
	tracks := make([]provider.Track, 0, len(resp.Data))
	for _, s := range resp.Data {
		tracks = append(tracks, toTrack(s))
	}
	return tracks, nil
}

func (a *AppleProvider) resolveStationEndpointID(ctx context.Context, seed string) (string, error) {
	if err := validateResourceID(seed); err != nil {
		return "", err
	}
	if strings.HasPrefix(seed, "ra.") {
		return seed, nil
	}
	if strings.HasPrefix(seed, "i.") {
		catalogID, err := a.resolveCatalogSongID(ctx, seed)
		if err != nil {
			return "", fmt.Errorf("resolve catalog id: %w", err)
		}
		seed = catalogID
	}
	return "ra." + seed, nil
}

// GetStationTracks returns a batch of upcoming tracks for an Apple Music radio
// station. seed may be a full station ID ("ra.XXXX"), a catalog song ID, or a
// library song ID ("i.XXXX") resolved to its catalog ID before seeding.
// Because each next-tracks call yields only ~2 tracks, several pages are
// accumulated (deduped) up to stationBatchTarget so refills have runway.
func (a *AppleProvider) GetStationTracks(ctx context.Context, seed string) ([]provider.Track, error) {
	stationID, err := a.resolveStationEndpointID(ctx, seed)
	if err != nil {
		return nil, fmt.Errorf("GetStationTracks: %w", err)
	}

	var out []provider.Track
	seen := make(map[string]bool)
	for calls := 0; len(out) < stationBatchTarget && calls < stationMaxCalls; calls++ {
		page, err := a.stationNextTracksPage(ctx, stationID)
		if err != nil {
			if len(out) > 0 {
				break // return what we already have rather than fail the refill
			}
			return nil, fmt.Errorf("GetStationTracks: %w", err)
		}
		added := 0
		for _, t := range page {
			key := t.ID
			if key == "" {
				key = t.CatalogID
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, t)
			added++
		}
		if added == 0 {
			break // station returned nothing new — stop paging
		}
	}
	return out, nil
}

// ratingRequest is the body for PUT /v1/me/ratings/songs/{id}.
type ratingRequest struct {
	Type       string           `json:"type"`
	Attributes ratingAttributes `json:"attributes"`
}

type ratingAttributes struct {
	Value int `json:"value"` // 1 = love, -1 = dislike, 0 = neutral
}

// SetSongRating sets the user's rating for a song. RatingLoved adds the song
// to the user's Apple Music library and marks it as Loved (value = 1),
// RatingDisliked marks it as "Suggest Less" (value = -1), and RatingNone
// removes the rating. If catalogID is a library ID ("i.XXXX"), it resolves the
// catalog ID first and falls back to the library song ratings endpoint if the
// track has no catalog equivalent.
func (a *AppleProvider) SetSongRating(ctx context.Context, catalogID string, rating provider.Rating) error {
	if err := validateResourceID(catalogID); err != nil {
		return fmt.Errorf("SetSongRating: %w", err)
	}
	switch rating {
	case provider.RatingNone, provider.RatingLoved, provider.RatingDisliked:
	default:
		return fmt.Errorf("SetSongRating: invalid rating %d", rating)
	}

	ratingEndpoint := "/me/ratings/songs/" + url.PathEscape(catalogID)
	if strings.HasPrefix(catalogID, "i.") {
		if resolved, err := a.resolveCatalogSongID(ctx, catalogID); err == nil && resolved != "" {
			catalogID = resolved
			ratingEndpoint = "/me/ratings/songs/" + url.PathEscape(catalogID)
		} else {
			ratingEndpoint = "/me/ratings/library-songs/" + url.PathEscape(catalogID)
		}
	}

	// Add to library first when loving (idempotent — safe to call even if
	// already in library). "Suggest Less" never adds to the library, matching
	// the Apple Music web player.
	if rating == provider.RatingLoved && !strings.HasPrefix(catalogID, "i.") {
		addReq, err := a.newRequest(ctx, http.MethodPost, "/me/library?ids[songs]="+url.QueryEscape(catalogID))
		if err != nil {
			return fmt.Errorf("SetSongRating: add to library: %w", err)
		}
		if err := a.do(addReq, nil); err != nil {
			// Non-fatal: song may already be in library.
			_ = err
		} else {
			a.invalidateTracksCache()
		}
	}

	if rating == provider.RatingNone {
		delReq, err := a.newRequest(ctx, http.MethodDelete, ratingEndpoint)
		if err != nil {
			return fmt.Errorf("SetSongRating: delete rating: %w", err)
		}
		if err := a.do(delReq, nil); err != nil {
			// Deleting a rating that wasn't set returns 404; treat as success.
			if strings.Contains(err.Error(), "404") {
				return nil
			}
			return err
		}
		return nil
	}

	body := ratingRequest{
		Type:       "ratings",
		Attributes: ratingAttributes{Value: int(rating)},
	}
	raw, err := jsonMarshal(body)
	if err != nil {
		return fmt.Errorf("SetSongRating: marshal: %w", err)
	}
	putReq, err := a.newRequestWithBody(ctx, http.MethodPut, ratingEndpoint, "application/json", raw)
	if err != nil {
		return fmt.Errorf("SetSongRating: %w", err)
	}
	return a.do(putReq, nil)
}

// ratingResponse wraps GET /v1/me/ratings/songs/{id}.
type ratingResponse struct {
	Data []struct {
		Attributes struct {
			Value int `json:"value"` // 1=loved, -1=disliked
		} `json:"attributes"`
	} `json:"data"`
}

// GetSongRating returns the user's rating for the given song: RatingLoved,
// RatingDisliked ("Suggest Less"), or RatingNone. If catalogID is a library ID
// ("i.XXXX"), it resolves the catalog ID first and falls back to
// /me/ratings/library-songs/{id}.
func (a *AppleProvider) GetSongRating(ctx context.Context, catalogID string) (provider.Rating, error) {
	if err := validateResourceID(catalogID); err != nil {
		return provider.RatingNone, fmt.Errorf("GetSongRating: %w", err)
	}
	ep := "/me/ratings/songs/" + url.PathEscape(catalogID)
	if strings.HasPrefix(catalogID, "i.") {
		if resolved, err := a.resolveCatalogSongID(ctx, catalogID); err == nil && resolved != "" {
			catalogID = resolved
			ep = "/me/ratings/songs/" + url.PathEscape(catalogID)
		} else {
			ep = "/me/ratings/library-songs/" + url.PathEscape(catalogID)
		}
	}
	req, err := a.newRequest(ctx, http.MethodGet, ep)
	if err != nil {
		return provider.RatingNone, fmt.Errorf("GetSongRating: %w", err)
	}
	// Use the raw client so we can distinguish 404 (not rated) from real errors.
	resp, err := a.client.Do(req) //nolint:gosec // G704: URL is constructed from config, not user input
	if err != nil {
		return provider.RatingNone, fmt.Errorf("GetSongRating: http: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusNoContent {
		return provider.RatingNone, nil
	}
	if resp.StatusCode >= 400 {
		return provider.RatingNone, nil // treat all errors as "not rated" — non-fatal
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	var rating ratingResponse
	if err := json.Unmarshal(body, &rating); err != nil || len(rating.Data) == 0 {
		return provider.RatingNone, nil
	}
	switch rating.Data[0].Attributes.Value {
	case 1:
		return provider.RatingLoved, nil
	case -1:
		return provider.RatingDisliked, nil
	default:
		return provider.RatingNone, nil
	}
}

// ── Recommendations ────────────────────────────────────────────────────────

type recommendationContent struct {
	ID         string `json:"id"`
	Type       string `json:"type"` // "albums", "playlists", or "stations"
	Attributes struct {
		Name           string       `json:"name"`
		ArtistName     string       `json:"artistName"`
		CuratorName    string       `json:"curatorName"`
		IsLive         bool         `json:"isLive"`
		Artwork        artworkAttrs `json:"artwork"`
		EditorialNotes *struct {
			Short    string `json:"short"`
			Standard string `json:"standard"`
		} `json:"editorialNotes"`
		PlayParams *struct {
			Format string `json:"format"`
			Kind   string `json:"kind"`
		} `json:"playParams"`
	} `json:"attributes"`
}

type recommendationResource struct {
	Attributes struct {
		Title struct {
			StringForDisplay string `json:"stringForDisplay"`
		} `json:"title"`
	} `json:"attributes"`
	Relationships struct {
		Contents struct {
			Data []recommendationContent `json:"data"`
		} `json:"contents"`
	} `json:"relationships"`
}

type recommendationsResponse struct {
	Data []recommendationResource `json:"data"`
	Next string                   `json:"next"`
}

type stationsListResponse struct {
	Data []recommendationContent `json:"data"`
}

func recommendationItemFromContent(c recommendationContent) (provider.RecommendationItem, bool) {
	if validateResourceID(c.ID) != nil {
		return provider.RecommendationItem{}, false
	}
	title := provider.Clean(c.Attributes.Name)
	if title == "" {
		return provider.RecommendationItem{}, false
	}
	item := provider.RecommendationItem{
		ID:    c.ID,
		Title: title,
	}
	switch c.Type {
	case "albums":
		item.Kind = "album"
		item.Subtitle = provider.Clean(c.Attributes.ArtistName)
	case "playlists":
		item.Kind = "playlist"
		item.Subtitle = provider.Clean(c.Attributes.CuratorName)
	case "stations":
		// Live broadcast streams (e.g. Apple Music 1) do not expose next-tracks queues.
		if c.Attributes.IsLive || (c.Attributes.PlayParams != nil && c.Attributes.PlayParams.Format == "stream") {
			return provider.RecommendationItem{}, false
		}
		item.Kind = "station"
		switch {
		case c.Attributes.EditorialNotes != nil && strings.TrimSpace(c.Attributes.EditorialNotes.Short) != "":
			item.Subtitle = provider.Clean(c.Attributes.EditorialNotes.Short)
		case strings.TrimSpace(c.Attributes.CuratorName) != "":
			item.Subtitle = provider.Clean(c.Attributes.CuratorName)
		}
	default:
		return provider.RecommendationItem{}, false
	}
	return item, true
}

func (a *AppleProvider) fetchPersonalStation(ctx context.Context) ([]provider.RecommendationItem, error) {
	sf, err := a.storefront(ctx)
	if err != nil {
		return nil, fmt.Errorf("storefront: %w", err)
	}
	endpoint := "/catalog/" + url.PathEscape(sf) + "/stations?filter[identity]=personal"
	req, err := a.newRequest(ctx, http.MethodGet, endpoint)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	var resp stationsListResponse
	if err := a.do(req, &resp); err != nil {
		return nil, err
	}
	var items []provider.RecommendationItem
	for _, c := range resp.Data {
		if c.Type == "" {
			c.Type = "stations"
		}
		if item, ok := recommendationItemFromContent(c); ok && item.Kind == "station" {
			items = append(items, item)
		}
	}
	return items, nil
}

// GetRecommendations fetches personalised recommendation groups from
// GET /v1/me/recommendations and returns them as provider-level structs.
func (a *AppleProvider) GetRecommendations(ctx context.Context) ([]provider.RecommendationGroup, error) {
	groups, _, err := a.getRecommendations(ctx)
	return groups, err
}

// GetRecommendationsWithWarnings behaves like GetRecommendations and also
// returns non-fatal fallback or pagination warnings for diagnostic logging.
func (a *AppleProvider) GetRecommendationsWithWarnings(ctx context.Context) ([]provider.RecommendationGroup, []string, error) {
	return a.getRecommendations(ctx)
}

func (a *AppleProvider) getRecommendations(ctx context.Context) ([]provider.RecommendationGroup, []string, error) {
	const maxRecommendationPages = 3
	var (
		groups   []provider.RecommendationGroup
		warnings []string
	)
	hasStations := false
	endpoint := "/me/recommendations?limit=10"

	for pageNum := range maxRecommendationPages {
		req, err := a.newRequest(ctx, http.MethodGet, endpoint)
		if err != nil {
			if pageNum == 0 {
				return nil, nil, fmt.Errorf("GetRecommendations: %w", err)
			}
			warnings = append(warnings, fmt.Sprintf("recommendations page %d: %v", pageNum+1, err))
			break
		}
		var resp recommendationsResponse
		if err := a.do(req, &resp); err != nil {
			if pageNum == 0 {
				return nil, nil, fmt.Errorf("GetRecommendations: %w", err)
			}
			warnings = append(warnings, fmt.Sprintf("recommendations page %d: %v", pageNum+1, err))
			break
		}

		for _, r := range resp.Data {
			title := provider.Clean(r.Attributes.Title.StringForDisplay)
			if title == "" {
				continue
			}
			var items []provider.RecommendationItem
			for _, c := range r.Relationships.Contents.Data {
				item, ok := recommendationItemFromContent(c)
				if !ok {
					continue
				}
				if item.Kind == "station" {
					hasStations = true
				}
				items = append(items, item)
			}
			if len(items) == 0 {
				continue
			}
			groups = append(groups, provider.RecommendationGroup{Title: title, Items: items})
		}

		// Stop once stations have already appeared so accounts with "Stations for You"
		// on page 1 avoid extra round-trips and oversized Feeds.
		if hasStations || resp.Next == "" || resp.Next == endpoint {
			break
		}
		endpoint = resp.Next
	}

	if !hasStations {
		personal, err := a.fetchPersonalStation(ctx)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("personal station fallback: %v", err))
		} else if len(personal) > 0 {
			groups = append(groups, provider.RecommendationGroup{
				Title: "Stations for You",
				Items: personal,
			})
		}
	}
	return groups, warnings, nil
}

// GetCatalogTracks fetches track metadata for a list of catalog song IDs.
func (a *AppleProvider) GetCatalogTracks(ctx context.Context, ids []string) ([]provider.Track, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	sf, err := a.storefront(ctx)
	if err != nil {
		return nil, err
	}
	ep := withAudioVariants(fmt.Sprintf("/catalog/%s/songs?ids=%s", sf, url.QueryEscape(strings.Join(ids, ","))))
	var resp struct {
		Data []songResource `json:"data"`
	}
	if _, err := a.getExtended(ctx, a.newRequest, ep, &resp); err != nil {
		return nil, err
	}
	tracks := make([]provider.Track, len(resp.Data))
	for i, s := range resp.Data {
		tracks[i] = toTrack(s)
	}
	return tracks, nil
}

const maxSimilarLimit = 25

// GetSongArtistID resolves the primary catalog artist ID for a song (accepting
// either a catalog song ID or a library "i.*" song ID).
func (a *AppleProvider) GetSongArtistID(ctx context.Context, songID string) (string, error) {
	if err := validateResourceID(songID); err != nil {
		return "", fmt.Errorf("GetSongArtistID: %w", err)
	}
	catalogID := songID
	if strings.HasPrefix(catalogID, "i.") {
		resolved, err := a.resolveCatalogSongID(ctx, catalogID)
		if err != nil {
			return "", fmt.Errorf("GetSongArtistID: %w", err)
		}
		catalogID = resolved
	}
	sf, err := a.storefront(ctx)
	if err != nil {
		return "", fmt.Errorf("GetSongArtistID: %w", err)
	}
	ep := fmt.Sprintf("/catalog/%s/songs/%s?include=artists", sf, url.PathEscape(catalogID))
	req, err := a.newRequest(ctx, http.MethodGet, ep)
	if err != nil {
		return "", fmt.Errorf("GetSongArtistID: %w", err)
	}
	var resp struct {
		Data []struct {
			Relationships struct {
				Artists struct {
					Data []artistResource `json:"data"`
				} `json:"artists"`
			} `json:"relationships"`
		} `json:"data"`
	}
	if err := a.do(req, &resp); err != nil {
		return "", fmt.Errorf("GetSongArtistID: %w", err)
	}
	if len(resp.Data) == 0 || len(resp.Data[0].Relationships.Artists.Data) == 0 {
		return "", fmt.Errorf("GetSongArtistID: no artist relationship for %q", provider.Clean(catalogID))
	}
	artistID := resp.Data[0].Relationships.Artists.Data[0].ID
	if err := validateResourceID(artistID); err != nil {
		return "", fmt.Errorf("GetSongArtistID: %w", err)
	}
	return artistID, nil
}

// GetSimilarArtists returns Apple Music's catalog similar artists for artistID.
func (a *AppleProvider) GetSimilarArtists(ctx context.Context, artistID string, limit int) ([]provider.Artist, error) {
	if err := validateResourceID(artistID); err != nil {
		return nil, fmt.Errorf("GetSimilarArtists: %w", err)
	}
	if limit <= 0 {
		limit = 15
	}
	if limit > maxSimilarLimit {
		limit = maxSimilarLimit
	}
	sf, err := a.storefront(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetSimilarArtists: %w", err)
	}
	ep := fmt.Sprintf("/catalog/%s/artists/%s/view/similar-artists?limit=%d", sf, url.PathEscape(artistID), limit)
	req, err := a.newRequest(ctx, http.MethodGet, ep)
	if err != nil {
		return nil, fmt.Errorf("GetSimilarArtists: %w", err)
	}
	var resp struct {
		Data []artistResource `json:"data"`
	}
	if err := a.do(req, &resp); err != nil {
		return nil, fmt.Errorf("GetSimilarArtists: %w", err)
	}
	out := make([]provider.Artist, 0, len(resp.Data))
	for _, r := range resp.Data {
		if validateResourceID(r.ID) != nil {
			continue
		}
		name := strings.TrimSpace(provider.Clean(r.Attributes.Name))
		if name == "" {
			continue
		}
		out = append(out, provider.Artist{ID: r.ID, Name: name})
	}
	return out, nil
}

// GetSimilarArtistsForSong resolves the song's primary catalog artist and
// returns Apple Music's catalog similar artists for that artist.
func (a *AppleProvider) GetSimilarArtistsForSong(ctx context.Context, songID string, limit int) ([]provider.Artist, error) {
	artistID, err := a.GetSongArtistID(ctx, songID)
	if err != nil {
		return nil, err
	}
	return a.GetSimilarArtists(ctx, artistID, limit)
}

// GetArtistTopSongs returns the catalog artist's top playable songs.
func (a *AppleProvider) GetArtistTopSongs(ctx context.Context, artistID string, limit int) ([]provider.Track, error) {
	if err := validateResourceID(artistID); err != nil {
		return nil, fmt.Errorf("GetArtistTopSongs: %w", err)
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > maxSimilarLimit {
		limit = maxSimilarLimit
	}
	sf, err := a.storefront(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetArtistTopSongs: %w", err)
	}
	ep := withAudioVariants(fmt.Sprintf("/catalog/%s/artists/%s/view/top-songs?limit=%d", sf, url.PathEscape(artistID), limit))
	var resp struct {
		Data []songResource `json:"data"`
	}
	if _, err := a.getExtended(ctx, a.newRequest, ep, &resp); err != nil {
		return nil, fmt.Errorf("GetArtistTopSongs: %w", err)
	}
	out := make([]provider.Track, 0, len(resp.Data))
	for _, s := range resp.Data {
		if s.Attributes.PlayParams == nil || s.Attributes.PlayParams.Kind != "song" {
			continue
		}
		out = append(out, toTrack(s))
	}
	return out, nil
}
