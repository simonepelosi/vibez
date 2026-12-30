package apple

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/provider"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newMockProvider(sf string, rt roundTripFunc) *AppleProvider {
	p := New(&config.Config{ //nolint:gosec // G101: test tokens, not real secrets
		AppleDeveloperToken: "dev",
		AppleUserToken:      "usr",
		StoreFront:          sf,
	})
	p.client = &http.Client{
		Transport:     rt,
		CheckRedirect: sameOriginRedirectPolicy,
	}
	p.baseURL = defaultBaseURL
	p.catalogBaseURL = defaultBaseURL
	p.retryBaseDelay = time.Millisecond
	return p
}

func mockResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func mockJSONResponse(t *testing.T, status int, payload any) *http.Response {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal mock payload: %v", err)
	}
	return mockResponse(status, string(raw))
}

func withMaxPaginatedItems(t *testing.T, n int) {
	t.Helper()
	prev := maxPaginatedItems
	maxPaginatedItems = n
	t.Cleanup(func() { maxPaginatedItems = prev })
}

func withParseURL(t *testing.T, fn func(string) (*url.URL, error)) {
	t.Helper()
	prev := parseURL
	parseURL = fn
	t.Cleanup(func() { parseURL = prev })
}

func withJSONMarshal(t *testing.T, fn func(any) ([]byte, error)) {
	t.Helper()
	prev := jsonMarshal
	jsonMarshal = fn
	t.Cleanup(func() { jsonMarshal = prev })
}

func TestCoverage_URLRedirectAndMediaHelpers(t *testing.T) {
	// resolveURL: invalid base URLs.
	for _, base := range []string{"://bad", "/nohost", "https://user@api.music.apple.com/v1"} {
		if _, err := resolveURL(base, "/me/library/songs"); err == nil {
			t.Errorf("resolveURL(%q, ...) = nil, want error", base)
		}
	}
	// resolveURL: exact "/v1" endpoint normalizes to "/".
	if got, err := resolveURL("https://api.music.apple.com/v1", "/v1"); err != nil || got != "https://api.music.apple.com/v1/" {
		t.Errorf("resolveURL(/v1) = %q, %v; want https://api.music.apple.com/v1/", got, err)
	}
	// resolveURL: joined URL failing url.Parse.
	if _, err := resolveURL("https://api.music.apple.com/v1", "/%zz"); err == nil {
		t.Error("resolveURL(/%zz) = nil, want error")
	}

	// sameOriginRedirectPolicy: empty via, same-origin redirect, and >= 10 hops.
	reqSame, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.music.apple.com/v1/b", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqOrig, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://api.music.apple.com/v1/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := sameOriginRedirectPolicy(reqSame, nil); err != nil {
		t.Errorf("sameOriginRedirectPolicy(empty via) = %v, want nil", err)
	}
	if err := sameOriginRedirectPolicy(reqSame, []*http.Request{reqOrig}); err != nil {
		t.Errorf("sameOriginRedirectPolicy(same origin) = %v, want nil", err)
	}
	tenVia := make([]*http.Request, 10)
	for i := range tenVia {
		tenVia[i] = reqOrig
	}
	if err := sameOriginRedirectPolicy(reqSame, tenVia); err == nil {
		t.Error("sameOriginRedirectPolicy(10 redirects) = nil, want error")
	}

	// isSafeMediaURL: localhost loopback http and non-http(s) scheme with host.
	if !isSafeMediaURL("http://localhost/cover.jpg") {
		t.Error("expected http://localhost/cover.jpg to be safe")
	}
	if !isSafeMediaURL("http://127.0.0.1/cover.jpg") {
		t.Error("expected http://127.0.0.1/cover.jpg to be safe")
	}
	if isSafeMediaURL("ftp://example.com/cover.jpg") {
		t.Error("expected ftp://example.com/cover.jpg to be rejected")
	}

	// normalizeHexColor: invalid hex characters.
	if got := normalizeHexColor("zzzzzz"); got != "" {
		t.Errorf("normalizeHexColor(zzzzzz) = %q, want empty", got)
	}
	if got := normalizeHexColor("#12g"); got != "" {
		t.Errorf("normalizeHexColor(#12g) = %q, want empty", got)
	}

	// withAudioVariants / withoutAudioVariants: invalid URL returned unchanged.
	if got := withAudioVariants("://bad"); got != "://bad" {
		t.Errorf("withAudioVariants(://bad) = %q", got)
	}
	if got := withoutAudioVariants("://bad"); got != "://bad" {
		t.Errorf("withoutAudioVariants(://bad) = %q", got)
	}

	// toAlbum: carries CatalogID from PlayParams.
	alb := toAlbum(albumResource{
		ID: "l.1",
		Attributes: albumAttributes{
			Name:       "Album",
			PlayParams: &playParams{CatalogID: "cat-9"},
		},
	})
	if alb.CatalogID != "cat-9" {
		t.Errorf("toAlbum CatalogID = %q, want cat-9", alb.CatalogID)
	}

	// now() fallback when nowFn is nil.
	if (&AppleProvider{}).now().IsZero() {
		t.Error("expected non-zero time from nil nowFn")
	}

	// compactNonEmptyTracks / compactNonEmptyPlaylists shift non-empty elements over gaps.
	tracks := compactNonEmptyTracks([]provider.Track{{ID: ""}, {ID: "t1"}})
	if len(tracks) != 1 || tracks[0].ID != "t1" {
		t.Errorf("compactNonEmptyTracks = %+v, want [t1]", tracks)
	}
	playlists := compactNonEmptyPlaylists([]provider.Playlist{{ID: ""}, {ID: "p1"}})
	if len(playlists) != 1 || playlists[0].ID != "p1" {
		t.Errorf("compactNonEmptyPlaylists = %+v, want [p1]", playlists)
	}
}

func TestCoverage_CacheInvalidationAndTimerReplacement(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	p := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/me/library/songs":
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "i.1", "attributes": map[string]any{"name": "S1"}}},
			}), nil
		case "/v1/me/library/playlists":
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "Favorites"}}},
			}), nil
		default:
			return mockResponse(http.StatusNotFound, ""), nil
		}
	})
	p.nowFn = func() time.Time { return now }
	t.Cleanup(p.InvalidateLibraryCache)

	// Pre-populate stale eviction timers while valid=false to exercise timer replacement.
	p.libCacheMu.Lock()
	p.tracksEvictTimer = time.AfterFunc(time.Hour, func() {})
	p.playlistsEvictTimer = time.AfterFunc(time.Hour, func() {})
	p.libCacheMu.Unlock()

	if _, err := p.GetLibraryTracks(t.Context()); err != nil {
		t.Fatalf("GetLibraryTracks: %v", err)
	}
	if _, err := p.GetLibraryPlaylists(t.Context()); err != nil {
		t.Fatalf("GetLibraryPlaylists: %v", err)
	}

	// Expire playlists cache so GetLibraryPlaylists runs clearPlaylistsCacheLocked.
	now = now.Add(p.cacheTTL + time.Second)
	if _, err := p.GetLibraryPlaylists(t.Context()); err != nil {
		t.Fatalf("GetLibraryPlaylists after TTL: %v", err)
	}

	// InvalidateLibraryCache clears both caches and stops both timers.
	p.InvalidateLibraryCache()
	p.libCacheMu.Lock()
	valid := p.tracksCacheValid || p.playlistsCacheValid || p.tracksEvictTimer != nil || p.playlistsEvictTimer != nil
	p.libCacheMu.Unlock()
	if valid {
		t.Fatal("expected InvalidateLibraryCache to clear caches and timers")
	}
}

func TestCoverage_StorefrontErrors(t *testing.T) {
	// newRequest failure (bad baseURL).
	pBad := newMockProvider("", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{}`), nil
	})
	pBad.baseURL = "://bad"
	if _, err := pBad.storefront(t.Context()); err == nil {
		t.Error("storefront with bad baseURL = nil, want error")
	}

	// HTTP error from /me/storefront.
	pErr := newMockProvider("", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, err := pErr.storefront(t.Context()); err == nil {
		t.Error("storefront on 500 = nil, want error")
	}

	// Empty data array.
	pEmpty := newMockProvider("", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{"data":[]}`), nil
	})
	if _, err := pEmpty.storefront(t.Context()); err == nil {
		t.Error("storefront on empty data = nil, want error")
	}

	// Invalid storefront value.
	pInvalid := newMockProvider("", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{"data":[{"id":"../bad"}]}`), nil
	})
	if _, err := pInvalid.storefront(t.Context()); err == nil {
		t.Error("storefront on invalid ID = nil, want error")
	}

	// Double-checked lock hit: when another goroutine populated a.sf before
	// this caller acquired sfMu.Lock, storefrontLocked returns it without an HTTP call.
	pDCL := newMockProvider("", func(_ *http.Request) (*http.Response, error) {
		t.Error("unexpected HTTP call when storefront is already cached")
		return mockResponse(http.StatusInternalServerError, ""), nil
	})
	pDCL.sfMu.Lock()
	pDCL.sf = "gb"
	gotSF, err := pDCL.storefrontLocked(t.Context())
	pDCL.sfMu.Unlock()
	if err != nil || gotSF != "gb" {
		t.Errorf("storefrontLocked(cached) = %q, %v; want gb, nil", gotSF, err)
	}
}

func TestCoverage_RequestBuildersAndGetExtended(t *testing.T) {
	p := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusBadRequest, `{"errors":[]}`), nil
	})

	if _, err := p.newRequestWithBody(t.Context(), http.MethodGet, "", "", nil); err == nil {
		t.Error("newRequestWithBody(empty endpoint) = nil, want error")
	}
	if _, err := p.newRequestWithBody(t.Context(), "BAD METHOD", "/me/library/songs", "", nil); err == nil {
		t.Error("newRequestWithBody(invalid method) = nil, want error")
	}
	if _, err := p.newCatalogRequest(t.Context(), http.MethodGet, ""); err == nil {
		t.Error("newCatalogRequest(empty endpoint) = nil, want error")
	}
	if _, err := p.newCatalogRequest(t.Context(), "BAD METHOD", "/catalog/us/songs"); err == nil {
		t.Error("newCatalogRequest(invalid method) = nil, want error")
	}

	// getExtended: first build fails.
	var dst map[string]any
	if _, err := p.getExtended(t.Context(), func(context.Context, string, string) (*http.Request, error) {
		return nil, errors.New("build fail 1")
	}, "/catalog/us/songs?extend=audioVariants", &dst); err == nil {
		t.Error("getExtended first build fail = nil, want error")
	}

	// getExtended: first call returns 400, retry build fails.
	var calls int
	if _, err := p.getExtended(t.Context(), func(ctx context.Context, method, ep string) (*http.Request, error) {
		calls++
		if calls == 2 {
			return nil, errors.New("build fail 2")
		}
		return p.newRequest(ctx, method, ep)
	}, "/catalog/us/songs?extend=audioVariants", &dst); err == nil {
		t.Error("getExtended second build fail = nil, want error")
	}
}

func TestCoverage_ParseRetryAfterAndDoEdgeCases(t *testing.T) {
	// parseRetryAfter branches.
	if got := parseRetryAfter("2", time.Millisecond); got != 2*time.Second {
		t.Errorf("parseRetryAfter(2) = %v, want 2s", got)
	}
	past := time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(past, time.Second); got != 0 {
		t.Errorf("parseRetryAfter(past date) = %v, want 0", got)
	}
	farFuture := time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(farFuture, time.Second); got != maxRetryAfter {
		t.Errorf("parseRetryAfter(far future) = %v, want %v", got, maxRetryAfter)
	}
	nearFuture := time.Now().Add(4 * time.Second).UTC().Format(http.TimeFormat)
	if got := parseRetryAfter(nearFuture, time.Second); got <= 0 || got > maxRetryAfter {
		t.Errorf("parseRetryAfter(near future) = %v, want (0, %v]", got, maxRetryAfter)
	}
	if got := parseRetryAfter("", 30*time.Second); got != maxRetryAfter {
		t.Errorf("parseRetryAfter(clamped fallback) = %v, want %v", got, maxRetryAfter)
	}

	// do: retryBaseDelay <= 0 falls back to defaultRetryBaseDelay, and empty 200 body decodes cleanly via io.EOF.
	pZeroDelay := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, ""), nil
	})
	pZeroDelay.retryBaseDelay = 0
	req, err := pZeroDelay.newRequest(t.Context(), http.MethodGet, "/me/library/songs")
	if err != nil {
		t.Fatal(err)
	}
	var out paginatedSongs
	if err := pZeroDelay.do(req, &out); err != nil {
		t.Errorf("do(empty 200 body) = %v, want nil", err)
	}

	// do: GetBody returns error on retry attempt 1 -> breaks and returns API error.
	pGetBodyErr := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		resp := mockResponse(http.StatusTooManyRequests, "slow down")
		resp.Header.Set("Retry-After", "0")
		return resp, nil
	})
	reqBodyErr, err := pGetBodyErr.newRequestWithBody(t.Context(), http.MethodPost, "/me/library/playlists", "application/json", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	reqBodyErr.GetBody = func() (io.ReadCloser, error) {
		return nil, errors.New("rewind failed")
	}
	if err := pGetBodyErr.do(reqBodyErr, nil); err == nil {
		t.Error("do(GetBody error on retry) = nil, want error")
	}

	// do: DeadlineExceeded wraps as "request timed out".
	pTimeout := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return nil, context.DeadlineExceeded
	})
	reqTimeout, err := pTimeout.newRequest(t.Context(), http.MethodGet, "/me/library/songs")
	if err != nil {
		t.Fatal(err)
	}
	if err := pTimeout.do(reqTimeout, nil); err == nil || !strings.Contains(err.Error(), "request timed out") {
		t.Errorf("do(DeadlineExceeded) = %v, want request timed out", err)
	}

	// do: context canceled while waiting on Retry-After timer (delay > 0).
	ctxWait, cancelWait := context.WithCancel(t.Context())
	defer cancelWait()
	pWaitCancel := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		go cancelWait()
		resp := mockResponse(http.StatusTooManyRequests, "rate limited")
		resp.Header.Set("Retry-After", "5")
		return resp, nil
	})
	reqWait, err := pWaitCancel.newRequest(ctxWait, http.MethodGet, "/me/library/songs")
	if err != nil {
		t.Fatal(err)
	}
	if err := pWaitCancel.do(reqWait, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("do(cancel during retry timer) = %v, want context.Canceled", err)
	}

	// do: delay == 0 with already-canceled context hits else-if ctx.Err().
	ctxZero, cancelZero := context.WithCancel(t.Context())
	defer cancelZero()
	pZeroCancel := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		cancelZero()
		resp := mockResponse(http.StatusTooManyRequests, "rate limited")
		resp.Header.Set("Retry-After", "0")
		return resp, nil
	})
	reqZero, err := pZeroCancel.newRequest(ctxZero, http.MethodGet, "/me/library/songs")
	if err != nil {
		t.Fatal(err)
	}
	if err := pZeroCancel.do(reqZero, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("do(cancel with Retry-After 0) = %v, want context.Canceled", err)
	}
}

func TestCoverage_SearchBranches(t *testing.T) {
	// Bad baseURL hits newRequest errors in lib and catColl legs (and getExtended in catSongs).
	pBad := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{}`), nil
	})
	pBad.baseURL = "://bad"
	if _, err := pBad.Search(t.Context(), "daft"); err == nil {
		t.Error("Search(bad baseURL) = nil, want error")
	}

	// Storefront error hits catSongs & catColl storefront error paths + catColl warning; lib playlists populated.
	pNoSF := newMockProvider("", func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/me/storefront":
			return mockResponse(http.StatusInternalServerError, "sf down"), nil
		case "/v1/me/library/search":
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"results": map[string]any{
					"library-playlists": map[string]any{
						"data": []any{map[string]any{"id": "p.lib", "attributes": map[string]any{"name": "Lib PL"}}},
					},
				},
			}), nil
		default:
			return mockResponse(http.StatusNotFound, ""), nil
		}
	})
	resNoSF, err := pNoSF.Search(t.Context(), "daft")
	if err != nil {
		t.Fatalf("Search(storefront error) = %v, want partial result", err)
	}
	if len(resNoSF.Playlists) != 1 || len(resNoSF.Warnings) != 2 {
		t.Errorf("Search(storefront error) playlists=%d warnings=%v", len(resNoSF.Playlists), resNoSF.Warnings)
	}

	// Library leg fails while catalog legs succeed -> lib warning recorded.
	pLibFail := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/me/library/search" {
			return mockResponse(http.StatusInternalServerError, "lib down"), nil
		}
		return mockResponse(http.StatusOK, `{"results":{}}`), nil
	})
	resLibFail, err := pLibFail.Search(t.Context(), "daft")
	if err != nil || len(resLibFail.Warnings) != 1 {
		t.Errorf("Search(lib fail) warnings=%v err=%v", resLibFail, err)
	}

	// Library playlist deduplicated against catalog playlist.
	pDedup := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/me/library/search" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"results": map[string]any{
					"library-playlists": map[string]any{
						"data": []any{map[string]any{"id": "p.dup", "attributes": map[string]any{"name": "Dup"}}},
					},
				},
			}), nil
		}
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"results": map[string]any{
				"playlists": map[string]any{
					"data": []any{
						map[string]any{"id": "p.dup", "attributes": map[string]any{"name": "Dup"}},
						map[string]any{"id": "p.cat", "attributes": map[string]any{"name": "Cat"}},
					},
				},
			},
		}), nil
	})
	resDedup, err := pDedup.Search(t.Context(), "daft")
	if err != nil || len(resDedup.Playlists) != 2 {
		t.Fatalf("Search(playlist dedup) = %+v, err=%v", resDedup, err)
	}
}

func TestCoverage_FetchSongsPaginated(t *testing.T) {
	// isCatalog=true selects newCatalogRequest.
	pCat := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Origin") != "https://music.apple.com" {
			t.Errorf("expected Origin header on catalog request, got %q", r.Header.Get("Origin"))
		}
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
		}), nil
	})
	if tracks, err := pCat.fetchSongsPaginated(t.Context(), "/catalog/us/songs", true); err != nil || len(tracks) != 1 {
		t.Fatalf("fetchSongsPaginated(isCatalog=true) = %+v, %v", tracks, err)
	}

	// total==0: cap hit in firstPage.Data loop.
	t.Run("cap in first page", func(t *testing.T) {
		withMaxPaginatedItems(t, 1)
		p := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{
					map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}},
					map[string]any{"id": "2", "attributes": map[string]any{"name": "S2"}},
				},
			}), nil
		})
		tracks, err := p.fetchSongsPaginated(t.Context(), "/me/library/songs", false)
		if err != nil || len(tracks) != 1 {
			t.Fatalf("got %d tracks, err=%v; want 1", len(tracks), err)
		}
	})

	// total==0: invalid next link hits reqBuilder error.
	pBadNext := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
			"next": "https://evil.example/v1/steal",
		}), nil
	})
	if _, err := pBadNext.fetchSongsPaginated(t.Context(), "/me/library/songs", false); err == nil {
		t.Error("expected error on cross-origin next URL")
	}

	// total==0: page 1 empty + next -> page 2 returns 404 -> nil, nil.
	pEmpty404 := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{},
				"next": "/me/library/songs?offset=1",
			}), nil
		}
		return mockResponse(http.StatusNotFound, "missing"), nil
	})
	if tracks, err := pEmpty404.fetchSongsPaginated(t.Context(), "/me/library/songs", false); err != nil || tracks != nil {
		t.Errorf("empty page 1 + 404 page 2 = %v, %v; want nil, nil", tracks, err)
	}

	// total==0: page 2 returns 500 -> error.
	pPage2Err := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
				"next": "/me/library/songs?offset=1",
			}), nil
		}
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, err := pPage2Err.fetchSongsPaginated(t.Context(), "/me/library/songs", false); err == nil {
		t.Error("expected 500 error on page 2")
	}

	// total==0: page 2 returns empty data -> stops cleanly.
	pPage2Empty := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
				"next": "/me/library/songs?offset=1",
			}), nil
		}
		return mockJSONResponse(t, http.StatusOK, map[string]any{"data": []any{}}), nil
	})
	if tracks, err := pPage2Empty.fetchSongsPaginated(t.Context(), "/me/library/songs", false); err != nil || len(tracks) != 1 {
		t.Errorf("empty page 2 = %d, %v; want 1, nil", len(tracks), err)
	}

	// total==0: cap hit in page 2 loop.
	t.Run("cap in next page", func(t *testing.T) {
		withMaxPaginatedItems(t, 2)
		p := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
			if r.URL.Query().Get("offset") == "" {
				return mockJSONResponse(t, http.StatusOK, map[string]any{
					"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
					"next": "/me/library/songs?offset=1",
				}), nil
			}
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{
					map[string]any{"id": "2", "attributes": map[string]any{"name": "S2"}},
					map[string]any{"id": "3", "attributes": map[string]any{"name": "S3"}},
				},
			}), nil
		})
		tracks, err := p.fetchSongsPaginated(t.Context(), "/me/library/songs", false)
		if err != nil || len(tracks) != 2 {
			t.Fatalf("got %d tracks, %v; want 2", len(tracks), err)
		}
	})

	// Offset pagination: parseURL error via seam.
	t.Run("offset parseURL error", func(t *testing.T) {
		p := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
				"meta": map[string]any{"total": 2},
			}), nil
		})
		withParseURL(t, func(string) (*url.URL, error) {
			return nil, errors.New("bad endpoint url")
		})
		if _, err := p.fetchSongsPaginated(t.Context(), "/me/library/songs?limit=1", false); err == nil {
			t.Error("expected parseURL error")
		}
	})

	// Offset pagination: reqBuilder error in worker goroutine.
	var pReqFail *AppleProvider
	pReqFail = newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		pReqFail.baseURL = "://bad"
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
			"meta": map[string]any{"total": 2},
		}), nil
	})
	if _, err := pReqFail.fetchSongsPaginated(t.Context(), "/me/library/songs?limit=1", false); err == nil {
		t.Error("expected reqBuilder error in offset goroutine")
	}

	// Offset pagination: 404 on an offset page is skipped + extra items beyond pageSize break cleanly.
	pOffset404 := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		switch r.URL.Query().Get("offset") {
		case "":
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
				"meta": map[string]any{"total": 3},
			}), nil
		case "1":
			return mockResponse(http.StatusNotFound, "gone"), nil
		default:
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{
					map[string]any{"id": "3", "attributes": map[string]any{"name": "S3"}},
					map[string]any{"id": "extra", "attributes": map[string]any{"name": "Extra"}},
				},
			}), nil
		}
	})
	tracks404, err := pOffset404.fetchSongsPaginated(t.Context(), "/me/library/songs?limit=1", false)
	if err != nil || len(tracks404) != 2 || tracks404[1].ID != "3" {
		t.Fatalf("offset 404 + overflow = %+v, err=%v", tracks404, err)
	}

	// Offset pagination: 500 error propagates.
	pOffset500 := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
				"meta": map[string]any{"total": 2},
			}), nil
		}
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, err := pOffset500.fetchSongsPaginated(t.Context(), "/me/library/songs?limit=1", false); err == nil {
		t.Error("expected 500 error from offset page")
	}

	// Offset pagination: cancel while semaphore is full hits <-ctx.Done() and returns partial tracks.
	ctxSem, cancelSem := context.WithCancel(t.Context())
	defer cancelSem()
	var entered atomic.Int32
	pSemCancel := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
				"meta": map[string]any{"total": 20},
			}), nil
		}
		if entered.Add(1) == 10 {
			cancelSem()
		}
		<-ctxSem.Done()
		return nil, ctxSem.Err()
	})
	tracksPartial, err := pSemCancel.fetchSongsPaginated(ctxSem, "/me/library/songs?limit=1", false)
	if err != nil || len(tracksPartial) != 1 {
		t.Fatalf("cancel during offset pagination = %d, err=%v; want 1, nil", len(tracksPartial), err)
	}

	// Offset pagination: context canceled immediately after page 1 hits post-semaphore ctx.Err() check.
	ctxEarly, cancelEarly := context.WithCancel(t.Context())
	defer cancelEarly()
	pEarlyCancel := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			cancelEarly()
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "1", "attributes": map[string]any{"name": "S1"}}},
				"meta": map[string]any{"total": 60},
			}), nil
		}
		return nil, ctxEarly.Err()
	})
	if tracks, err := pEarlyCancel.fetchSongsPaginated(ctxEarly, "/me/library/songs?limit=1", false); err != nil || len(tracks) != 1 {
		t.Fatalf("early cancel offset pagination = %d, %v; want 1, nil", len(tracks), err)
	}
}

func TestCoverage_FetchPlaylistsPaginated(t *testing.T) {
	// Invalid baseEndpoint hits initial newRequest error.
	pInitErr := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{}`), nil
	})
	if _, err := pInitErr.fetchPlaylistsPaginated(t.Context(), ""); err == nil {
		t.Error("fetchPlaylistsPaginated(empty endpoint) = nil, want error")
	}

	// total==0: cap hit in firstPage.Data loop.
	t.Run("cap in first page", func(t *testing.T) {
		withMaxPaginatedItems(t, 1)
		p := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{
					map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}},
					map[string]any{"id": "p.2", "attributes": map[string]any{"name": "P2"}},
				},
			}), nil
		})
		pls, err := p.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists")
		if err != nil || len(pls) != 1 {
			t.Fatalf("got %d playlists, %v; want 1", len(pls), err)
		}
	})

	// total==0: normal multi-page next cursor pagination.
	pNextOK := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
				"next": "/me/library/playlists?offset=1",
			}), nil
		}
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{"id": "p.2", "attributes": map[string]any{"name": "P2"}}},
		}), nil
	})
	if pls, err := pNextOK.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists"); err != nil || len(pls) != 2 {
		t.Fatalf("next pagination = %+v, %v; want 2", pls, err)
	}

	// total==0: invalid next URL hits newRequest error.
	pBadNext := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
			"next": "https://evil.example/v1/steal",
		}), nil
	})
	if _, err := pBadNext.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists"); err == nil {
		t.Error("expected error on cross-origin next URL")
	}

	// total==0: page 2 returns 404 with existing playlists -> breaks with partial results.
	pPartial404 := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
				"next": "/me/library/playlists?offset=1",
			}), nil
		}
		return mockResponse(http.StatusNotFound, "missing"), nil
	})
	if pls, err := pPartial404.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists"); err != nil || len(pls) != 1 {
		t.Errorf("partial 404 = %+v, %v; want 1", pls, err)
	}

	// total==0: empty page 1 + next -> page 2 returns 404 -> nil, nil.
	pEmpty404 := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{},
				"next": "/me/library/playlists?offset=1",
			}), nil
		}
		return mockResponse(http.StatusNotFound, "missing"), nil
	})
	if pls, err := pEmpty404.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists"); err != nil || pls != nil {
		t.Errorf("empty page 1 + 404 = %v, %v; want nil, nil", pls, err)
	}

	// total==0: page 2 returns 500 -> error.
	pPage2Err := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
				"next": "/me/library/playlists?offset=1",
			}), nil
		}
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, err := pPage2Err.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists"); err == nil {
		t.Error("expected 500 error on playlist page 2")
	}

	// total==0: page 2 returns empty data -> stops cleanly.
	pPage2Empty := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
				"next": "/me/library/playlists?offset=1",
			}), nil
		}
		return mockJSONResponse(t, http.StatusOK, map[string]any{"data": []any{}}), nil
	})
	if pls, err := pPage2Empty.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists"); err != nil || len(pls) != 1 {
		t.Errorf("empty playlist page 2 = %d, %v; want 1", len(pls), err)
	}

	// total==0: self-referential next cursor breaks.
	pSelfNext := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
			"next": "/me/library/playlists?offset=1",
		}), nil
	})
	if pls, err := pSelfNext.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists"); err != nil || len(pls) != 2 {
		t.Errorf("self-referential playlist cursor = %d, %v; want 2", len(pls), err)
	}

	// total==0: cap hit in page 2 loop.
	t.Run("cap in next page", func(t *testing.T) {
		withMaxPaginatedItems(t, 2)
		p := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
			if r.URL.Query().Get("offset") == "" {
				return mockJSONResponse(t, http.StatusOK, map[string]any{
					"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
					"next": "/me/library/playlists?offset=1",
				}), nil
			}
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{
					map[string]any{"id": "p.2", "attributes": map[string]any{"name": "P2"}},
					map[string]any{"id": "p.3", "attributes": map[string]any{"name": "P3"}},
				},
			}), nil
		})
		pls, err := p.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists")
		if err != nil || len(pls) != 2 {
			t.Fatalf("got %d playlists, %v; want 2", len(pls), err)
		}
	})

	// Offset pagination: parseURL error via seam.
	t.Run("offset parseURL error", func(t *testing.T) {
		p := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
				"meta": map[string]any{"total": 2},
			}), nil
		})
		withParseURL(t, func(string) (*url.URL, error) {
			return nil, errors.New("bad endpoint url")
		})
		if _, err := p.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists?limit=1"); err == nil {
			t.Error("expected parseURL error")
		}
	})

	// Offset pagination: newRequest error in worker goroutine.
	var pReqFail *AppleProvider
	pReqFail = newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		pReqFail.baseURL = "://bad"
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
			"meta": map[string]any{"total": 2},
		}), nil
	})
	if _, err := pReqFail.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists?limit=1"); err == nil {
		t.Error("expected newRequest error in playlist offset goroutine")
	}

	// Offset pagination: 404 skipped + extra items beyond pageSize break cleanly.
	pOffset404 := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		switch r.URL.Query().Get("offset") {
		case "":
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
				"meta": map[string]any{"total": 3},
			}), nil
		case "1":
			return mockResponse(http.StatusNotFound, "gone"), nil
		default:
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{
					map[string]any{"id": "p.3", "attributes": map[string]any{"name": "P3"}},
					map[string]any{"id": "extra", "attributes": map[string]any{"name": "Extra"}},
				},
			}), nil
		}
	})
	pls404, err := pOffset404.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists?limit=1")
	if err != nil || len(pls404) != 2 || pls404[1].ID != "p.3" {
		t.Fatalf("playlist offset 404 + overflow = %+v, err=%v", pls404, err)
	}

	// Offset pagination: 500 error propagates.
	pOffset500 := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
				"meta": map[string]any{"total": 2},
			}), nil
		}
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, err := pOffset500.fetchPlaylistsPaginated(t.Context(), "/me/library/playlists?limit=1"); err == nil {
		t.Error("expected 500 error from playlist offset page")
	}

	// Offset pagination: cancel while semaphore is full hits <-ctx.Done() and returns partial playlists.
	ctxSem, cancelSem := context.WithCancel(t.Context())
	defer cancelSem()
	var entered atomic.Int32
	pSemCancel := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
				"meta": map[string]any{"total": 20},
			}), nil
		}
		if entered.Add(1) == 10 {
			cancelSem()
		}
		<-ctxSem.Done()
		return nil, ctxSem.Err()
	})
	plsPartial, err := pSemCancel.fetchPlaylistsPaginated(ctxSem, "/me/library/playlists?limit=1")
	if err != nil || len(plsPartial) != 1 {
		t.Fatalf("cancel during playlist offset pagination = %d, %v; want 1, nil", len(plsPartial), err)
	}

	// Offset pagination: context canceled immediately after page 1 hits post-semaphore ctx.Err() check.
	ctxEarly, cancelEarly := context.WithCancel(t.Context())
	defer cancelEarly()
	pEarlyCancel := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("offset") == "" {
			cancelEarly()
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "p.1", "attributes": map[string]any{"name": "P1"}}},
				"meta": map[string]any{"total": 60},
			}), nil
		}
		return nil, ctxEarly.Err()
	})
	if pls, err := pEarlyCancel.fetchPlaylistsPaginated(ctxEarly, "/me/library/playlists?limit=1"); err != nil || len(pls) != 1 {
		t.Fatalf("early cancel playlist offset pagination = %d, %v; want 1, nil", len(pls), err)
	}
}

func TestCoverage_GetPlaylistTracksFallbackAndErrors(t *testing.T) {
	// Invalid playlistID.
	p := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, err := p.GetPlaylistTracks(t.Context(), "../bad"); err == nil {
		t.Error("GetPlaylistTracks(../bad) = nil, want error")
	}

	// Non-404 error propagates directly.
	if _, err := p.GetPlaylistTracks(t.Context(), "p.1"); err == nil {
		t.Error("GetPlaylistTracks(500) = nil, want error")
	}

	// 404 -> fallback newRequest fails.
	var pFallbackReqErr *AppleProvider
	pFallbackReqErr = newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		pFallbackReqErr.baseURL = "://bad"
		return mockResponse(http.StatusNotFound, "missing"), nil
	})
	if _, err := pFallbackReqErr.GetPlaylistTracks(t.Context(), "p.1"); err == nil {
		t.Error("expected fallback newRequest error")
	}

	// 404 -> fallback returns empty data -> returns original 404 error.
	pEmptyData := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/tracks") {
			return mockResponse(http.StatusNotFound, "missing"), nil
		}
		return mockResponse(http.StatusOK, `{"data":[]}`), nil
	})
	if _, err := pEmptyData.GetPlaylistTracks(t.Context(), "p.1"); err == nil {
		t.Error("expected error when fallback data is empty")
	}

	// 404 -> fallback relationship data hits maxPaginatedItems cap.
	t.Run("cap in relationship tracks", func(t *testing.T) {
		withMaxPaginatedItems(t, 1)
		pCap := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/tracks") {
				return mockResponse(http.StatusNotFound, "missing"), nil
			}
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{
					"id": "p.1",
					"relationships": map[string]any{
						"tracks": map[string]any{
							"data": []any{
								map[string]any{"id": "i.1", "attributes": map[string]any{"name": "S1"}},
								map[string]any{"id": "i.2", "attributes": map[string]any{"name": "S2"}},
							},
						},
					},
				}},
			}), nil
		})
		tracks, err := pCap.GetPlaylistTracks(t.Context(), "p.1")
		if err != nil || len(tracks) != 1 {
			t.Fatalf("got %d tracks, %v; want 1", len(tracks), err)
		}
	})

	// 404 -> fallback relationship next URL invalid hits newRequest error.
	pBadNext := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/tracks") {
			return mockResponse(http.StatusNotFound, "missing"), nil
		}
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{
				"id": "p.1",
				"relationships": map[string]any{
					"tracks": map[string]any{
						"data": []any{map[string]any{"id": "i.1", "attributes": map[string]any{"name": "S1"}}},
						"next": "https://evil.example/v1/steal",
					},
				},
			}},
		}), nil
	})
	if _, err := pBadNext.GetPlaylistTracks(t.Context(), "p.1"); err == nil {
		t.Error("expected error on invalid fallback next URL")
	}

	// 404 -> fallback next page returns 404 with existing tracks -> breaks cleanly.
	pNext404 := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/tracks") {
			return mockResponse(http.StatusNotFound, "missing"), nil
		}
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{
				"id": "p.1",
				"relationships": map[string]any{
					"tracks": map[string]any{
						"data": []any{map[string]any{"id": "i.1", "attributes": map[string]any{"name": "S1"}}},
						"next": "/me/library/playlists/p.1/tracks?offset=1",
					},
				},
			}},
		}), nil
	})
	if tracks, err := pNext404.GetPlaylistTracks(t.Context(), "p.1"); err != nil || len(tracks) != 1 {
		t.Errorf("fallback next 404 = %d, %v; want 1, nil", len(tracks), err)
	}

	// 404 -> fallback next page returns 500 -> returns error.
	pNext500 := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/tracks") && r.URL.Query().Get("offset") == "" {
			return mockResponse(http.StatusNotFound, "missing"), nil
		}
		if strings.HasSuffix(r.URL.Path, "/tracks") {
			return mockResponse(http.StatusInternalServerError, "boom"), nil
		}
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{
				"id": "p.1",
				"relationships": map[string]any{
					"tracks": map[string]any{
						"data": []any{map[string]any{"id": "i.1", "attributes": map[string]any{"name": "S1"}}},
						"next": "/me/library/playlists/p.1/tracks?offset=1",
					},
				},
			}},
		}), nil
	})
	if _, err := pNext500.GetPlaylistTracks(t.Context(), "p.1"); err == nil {
		t.Error("expected 500 error from fallback next page")
	}

	// 404 -> fallback next page returns empty data -> breaks cleanly.
	pNextEmpty := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/tracks") && r.URL.Query().Get("offset") == "" {
			return mockResponse(http.StatusNotFound, "missing"), nil
		}
		if strings.HasSuffix(r.URL.Path, "/tracks") {
			return mockResponse(http.StatusOK, `{"data":[]}`), nil
		}
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{
				"id": "p.1",
				"relationships": map[string]any{
					"tracks": map[string]any{
						"data": []any{map[string]any{"id": "i.1", "attributes": map[string]any{"name": "S1"}}},
						"next": "/me/library/playlists/p.1/tracks?offset=1",
					},
				},
			}},
		}), nil
	})
	if tracks, err := pNextEmpty.GetPlaylistTracks(t.Context(), "p.1"); err != nil || len(tracks) != 1 {
		t.Errorf("fallback next empty = %d, %v; want 1, nil", len(tracks), err)
	}

	// 404 -> fallback next page self-referential cursor breaks cleanly.
	pNextSelf := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/tracks") && r.URL.Query().Get("offset") == "" {
			return mockResponse(http.StatusNotFound, "missing"), nil
		}
		if strings.HasSuffix(r.URL.Path, "/tracks") {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{"id": "i.2", "attributes": map[string]any{"name": "S2"}}},
				"next": "/me/library/playlists/p.1/tracks?offset=1",
			}), nil
		}
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{map[string]any{
				"id": "p.1",
				"relationships": map[string]any{
					"tracks": map[string]any{
						"data": []any{map[string]any{"id": "i.1", "attributes": map[string]any{"name": "S1"}}},
						"next": "/me/library/playlists/p.1/tracks?offset=1",
					},
				},
			}},
		}), nil
	})
	if tracks, err := pNextSelf.GetPlaylistTracks(t.Context(), "p.1"); err != nil || len(tracks) != 2 {
		t.Errorf("fallback self-next = %d, %v; want 2, nil", len(tracks), err)
	}

	// 404 -> fallback next page hits maxPaginatedItems cap.
	t.Run("cap in fallback next page", func(t *testing.T) {
		withMaxPaginatedItems(t, 2)
		pCap := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/tracks") && r.URL.Query().Get("offset") == "" {
				return mockResponse(http.StatusNotFound, "missing"), nil
			}
			if strings.HasSuffix(r.URL.Path, "/tracks") {
				return mockJSONResponse(t, http.StatusOK, map[string]any{
					"data": []any{
						map[string]any{"id": "i.2", "attributes": map[string]any{"name": "S2"}},
						map[string]any{"id": "i.3", "attributes": map[string]any{"name": "S3"}},
					},
				}), nil
			}
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{map[string]any{
					"id": "p.1",
					"relationships": map[string]any{
						"tracks": map[string]any{
							"data": []any{map[string]any{"id": "i.1", "attributes": map[string]any{"name": "S1"}}},
							"next": "/me/library/playlists/p.1/tracks?offset=1",
						},
					},
				}},
			}), nil
		})
		tracks, err := pCap.GetPlaylistTracks(t.Context(), "p.1")
		if err != nil || len(tracks) != 2 {
			t.Fatalf("got %d tracks, %v; want 2", len(tracks), err)
		}
	})
}

func TestCoverage_AlbumArtistAndCatalogTrackErrors(t *testing.T) {
	pNoSF := newMockProvider("", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusInternalServerError, "sf error"), nil
	})
	if _, err := pNoSF.GetAlbumTracks(t.Context(), "../bad"); err == nil {
		t.Error("GetAlbumTracks(../bad) = nil, want error")
	}
	if _, err := pNoSF.GetAlbumTracks(t.Context(), "a1"); err == nil {
		t.Error("GetAlbumTracks(storefront err) = nil, want error")
	}
	if _, err := pNoSF.GetArtistAlbums(t.Context(), "../bad"); err == nil {
		t.Error("GetArtistAlbums(../bad) = nil, want error")
	}
	if _, err := pNoSF.GetArtistAlbums(t.Context(), "art1"); err == nil {
		t.Error("GetArtistAlbums(storefront err) = nil, want error")
	}
	if _, err := pNoSF.GetCatalogPlaylistTracks(t.Context(), "pl.1"); err == nil {
		t.Error("GetCatalogPlaylistTracks(storefront err) = nil, want error")
	}
	if tracks, err := pNoSF.GetCatalogTracks(t.Context(), nil); err != nil || tracks != nil {
		t.Errorf("GetCatalogTracks(nil) = %v, %v; want nil, nil", tracks, err)
	}
	if _, err := pNoSF.GetCatalogTracks(t.Context(), []string{"1"}); err == nil {
		t.Error("GetCatalogTracks(storefront err) = nil, want error")
	}

	pBadBase := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{}`), nil
	})
	pBadBase.baseURL = "://bad"
	if _, err := pBadBase.GetArtistAlbums(t.Context(), "art1"); err == nil {
		t.Error("GetArtistAlbums(bad baseURL) = nil, want error")
	}
}

func TestCoverage_FavoritesAndRatings(t *testing.T) {
	// getFavoriteTracks: GetLibraryTracks error.
	pLibErr := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, err := pLibErr.getFavoriteTracks(t.Context()); err == nil {
		t.Error("getFavoriteTracks(library err) = nil, want error")
	}

	// getFavoriteTracks: catalog-ID track without PlayParams + unmatched i.* track + ratings error.
	pFavMixed := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/me/library/songs" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{
					map[string]any{"id": "12345", "attributes": map[string]any{"name": "Direct Catalog"}},
					map[string]any{"id": "i.unmatched", "attributes": map[string]any{"name": "Uploaded"}},
				},
			}), nil
		}
		return mockResponse(http.StatusInternalServerError, "ratings down"), nil
	})
	t.Cleanup(pFavMixed.InvalidateLibraryCache)
	if _, err := pFavMixed.getFavoriteTracks(t.Context()); err == nil {
		t.Error("getFavoriteTracks(ratings err) = nil, want error")
	}

	// getFavoriteTracks: only unmatched tracks -> empty catalogIDs returns nil, nil.
	pOnlyUnmatched := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockJSONResponse(t, http.StatusOK, map[string]any{
			"data": []any{
				map[string]any{"id": "i.unmatched", "attributes": map[string]any{"name": "Uploaded"}},
			},
		}), nil
	})
	t.Cleanup(pOnlyUnmatched.InvalidateLibraryCache)
	if favs, err := pOnlyUnmatched.getFavoriteTracks(t.Context()); err != nil || favs != nil {
		t.Errorf("getFavoriteTracks(unmatched only) = %v, %v; want nil, nil", favs, err)
	}

	// getSongRatings: empty ids returns empty map.
	loved, err := pOnlyUnmatched.getSongRatings(t.Context(), nil)
	if err != nil || len(loved) != 0 {
		t.Errorf("getSongRatings(nil) = %v, %v; want empty, nil", loved, err)
	}

	// getSongRatings: canceled context hits <-ctx.Done() in dispatch loop.
	ctxCanceled, cancel := context.WithCancel(t.Context())
	cancel()
	pCanceled := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return nil, context.Canceled
	})
	manyIDs := make([]string, 6400)
	for i := range manyIDs {
		manyIDs[i] = strconv.Itoa(i + 1)
	}
	if _, err := pCanceled.getSongRatings(ctxCanceled, manyIDs); !errors.Is(err, context.Canceled) {
		t.Errorf("getSongRatings(canceled) = %v, want context.Canceled", err)
	}

	// fetchSongRatingsBatch edge cases.
	pBadBase := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{}`), nil
	})
	pBadBase.baseURL = "://bad"
	if _, err := pBadBase.fetchSongRatingsBatch(t.Context(), []string{"1"}); err == nil {
		t.Error("fetchSongRatingsBatch(bad baseURL) = nil, want error")
	}

	pDoErr := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return nil, errors.New("network error")
	})
	if _, err := pDoErr.fetchSongRatingsBatch(t.Context(), []string{"1"}); err == nil {
		t.Error("fetchSongRatingsBatch(network err) = nil, want error")
	}

	for _, status := range []int{http.StatusNotFound, http.StatusNoContent} {
		pEmptyStatus := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
			return mockResponse(status, ""), nil
		})
		if got, err := pEmptyStatus.fetchSongRatingsBatch(t.Context(), []string{"1"}); err != nil || len(got) != 0 {
			t.Errorf("fetchSongRatingsBatch(%d) = %v, %v; want empty, nil", status, got, err)
		}
	}

	pBadJSON := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{invalid json`), nil
	})
	if _, err := pBadJSON.fetchSongRatingsBatch(t.Context(), []string{"1"}); err == nil {
		t.Error("fetchSongRatingsBatch(bad json) = nil, want error")
	}
}

func TestCoverage_CreateAndAddToPlaylist(t *testing.T) {
	// CreatePlaylist: marshal error via seam.
	t.Run("CreatePlaylist marshal error", func(t *testing.T) {
		withJSONMarshal(t, func(any) ([]byte, error) {
			return nil, errors.New("marshal boom")
		})
		p := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
			return mockResponse(http.StatusCreated, `{}`), nil
		})
		if _, err := p.CreatePlaylist(t.Context(), "Test", nil); err == nil {
			t.Error("CreatePlaylist(marshal err) = nil, want error")
		}
	})

	// CreatePlaylist: bad baseURL hits newRequestWithBody error.
	pBadBase := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusCreated, `{}`), nil
	})
	pBadBase.baseURL = "://bad"
	if _, err := pBadBase.CreatePlaylist(t.Context(), "Test", nil); err == nil {
		t.Error("CreatePlaylist(bad baseURL) = nil, want error")
	}

	// AddToPlaylist: validation, catalog track, library track, marshal error, newRequestWithBody error.
	var gotBodies []string
	pAdd := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		gotBodies = append(gotBodies, string(raw))
		return mockResponse(http.StatusNoContent, ""), nil
	})
	if err := pAdd.AddToPlaylist(t.Context(), "../bad", "123"); err == nil {
		t.Error("AddToPlaylist(bad playlistID) = nil, want error")
	}
	if err := pAdd.AddToPlaylist(t.Context(), "p.1", "../bad"); err == nil {
		t.Error("AddToPlaylist(bad trackID) = nil, want error")
	}
	if err := pAdd.AddToPlaylist(t.Context(), "p.1", "123"); err != nil {
		t.Fatalf("AddToPlaylist(catalog) = %v", err)
	}
	if err := pAdd.AddToPlaylist(t.Context(), "p.1", "i.456"); err != nil {
		t.Fatalf("AddToPlaylist(library) = %v", err)
	}
	if len(gotBodies) != 2 || !strings.Contains(gotBodies[0], `"type":"songs"`) || !strings.Contains(gotBodies[1], `"type":"library-songs"`) {
		t.Errorf("AddToPlaylist bodies = %v", gotBodies)
	}

	t.Run("AddToPlaylist marshal error", func(t *testing.T) {
		withJSONMarshal(t, func(any) ([]byte, error) {
			return nil, errors.New("marshal boom")
		})
		if err := pAdd.AddToPlaylist(t.Context(), "p.1", "123"); err == nil {
			t.Error("AddToPlaylist(marshal err) = nil, want error")
		}
	})

	if err := pBadBase.AddToPlaylist(t.Context(), "p.1", "123"); err == nil {
		t.Error("AddToPlaylist(bad baseURL) = nil, want error")
	}
}

func TestCoverage_ResolveEquivalentAndStations(t *testing.T) {
	// ResolveCatalogSongID happy path + error branches.
	pResolve := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/me/library/songs/i.ok":
			return mockResponse(http.StatusOK, `{"data":[{"id":"i.ok","attributes":{"playParams":{"catalogId":"999"}}}]}`), nil
		case "/v1/me/library/songs/i.evil":
			return mockResponse(http.StatusOK, `{"data":[{"id":"i.evil","attributes":{"playParams":{"catalogId":"../evil"}}}]}`), nil
		default:
			return mockResponse(http.StatusInternalServerError, "boom"), nil
		}
	})
	if id, err := pResolve.ResolveCatalogSongID(t.Context(), "i.ok"); err != nil || id != "999" {
		t.Fatalf("ResolveCatalogSongID(i.ok) = %q, %v; want 999, nil", id, err)
	}
	if _, err := pResolve.ResolveCatalogSongID(t.Context(), "../bad"); err == nil {
		t.Error("ResolveCatalogSongID(../bad) = nil, want error")
	}
	if _, err := pResolve.ResolveCatalogSongID(t.Context(), "i.err"); err == nil {
		t.Error("ResolveCatalogSongID(500) = nil, want error")
	}
	if _, err := pResolve.ResolveCatalogSongID(t.Context(), "i.evil"); err == nil {
		t.Error("ResolveCatalogSongID(invalid catalogId) = nil, want error")
	}

	pBadBase := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{}`), nil
	})
	pBadBase.baseURL = "://bad"
	if _, err := pBadBase.ResolveCatalogSongID(t.Context(), "i.ok"); err == nil {
		t.Error("ResolveCatalogSongID(bad baseURL) = nil, want error")
	}

	// EquivalentCatalogSongID & librarySongInfo error branches.
	pNoSF := newMockProvider("", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, err := pNoSF.EquivalentCatalogSongID(t.Context(), "i.1", "../bad", time.Second, ""); err == nil {
		t.Error("EquivalentCatalogSongID(bad catalogID) = nil, want error")
	}
	if _, err := pNoSF.EquivalentCatalogSongID(t.Context(), "i.1", "100", time.Second, ""); err == nil {
		t.Error("EquivalentCatalogSongID(storefront err) = nil, want error")
	}
	if _, err := pBadBase.EquivalentCatalogSongID(t.Context(), "i.1", "100", time.Second, ""); err == nil {
		t.Error("EquivalentCatalogSongID(bad baseURL) = nil, want error")
	}
	pEqErr := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, err := pEqErr.EquivalentCatalogSongID(t.Context(), "i.1", "100", time.Second, ""); err == nil {
		t.Error("EquivalentCatalogSongID(500) = nil, want error")
	}

	if _, _, err := pEqErr.librarySongInfo(t.Context(), "../bad"); err == nil {
		t.Error("librarySongInfo(../bad) = nil, want error")
	}
	if _, _, err := pBadBase.librarySongInfo(t.Context(), "i.1"); err == nil {
		t.Error("librarySongInfo(bad baseURL) = nil, want error")
	}
	pNoDur := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{"data":[{"id":"i.1","attributes":{"durationInMillis":0}}]}`), nil
	})
	if _, _, err := pNoDur.librarySongInfo(t.Context(), "i.1"); err == nil {
		t.Error("librarySongInfo(0 duration) = nil, want error")
	}

	// Stations: stationNextTracksPage validation & bad baseURL; GetStationTracks invalid seed, catalogId dedup key, and page 2 partial break.
	if _, err := pNoDur.stationNextTracksPage(t.Context(), "../bad"); err == nil {
		t.Error("stationNextTracksPage(../bad) = nil, want error")
	}
	if _, err := pBadBase.stationNextTracksPage(t.Context(), "ra.1"); err == nil {
		t.Error("stationNextTracksPage(bad baseURL) = nil, want error")
	}
	if _, err := pNoDur.GetStationTracks(t.Context(), "../bad"); err == nil {
		t.Error("GetStationTracks(../bad) = nil, want error")
	}

	var stationCalls int
	pStation := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		stationCalls++
		if stationCalls == 1 {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{
					map[string]any{"id": "", "attributes": map[string]any{"name": "NoID", "playParams": map[string]any{"catalogId": "cat1"}}},
				},
			}), nil
		}
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	stTracks, err := pStation.GetStationTracks(t.Context(), "ra.1")
	if err != nil || len(stTracks) != 1 || stTracks[0].CatalogID != "cat1" {
		t.Fatalf("GetStationTracks(partial error + empty id) = %+v, %v", stTracks, err)
	}
}

func TestCoverage_SetAndGetSongRating(t *testing.T) {
	// SetSongRating error & fallback branches.
	pBadBase := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{}`), nil
	})
	pBadBase.baseURL = "://bad"
	if err := pBadBase.SetSongRating(t.Context(), "../bad", provider.RatingLoved); err == nil {
		t.Error("SetSongRating(../bad) = nil, want error")
	}
	if err := pBadBase.SetSongRating(t.Context(), "123", provider.RatingLoved); err == nil {
		t.Error("SetSongRating(RatingLoved bad baseURL) = nil, want error")
	}
	if err := pBadBase.SetSongRating(t.Context(), "123", provider.RatingNone); err == nil {
		t.Error("SetSongRating(RatingNone bad baseURL) = nil, want error")
	}
	if err := pBadBase.SetSongRating(t.Context(), "123", provider.RatingDisliked); err == nil {
		t.Error("SetSongRating(RatingDisliked bad baseURL) = nil, want error")
	}

	// Library ID with no catalog equivalent falls back to /me/ratings/library-songs/{id}.
	var sawLibRatingPut bool
	pFallback := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/me/library/songs/i.unmatched":
			return mockResponse(http.StatusOK, `{"data":[{"id":"i.unmatched","attributes":{}}]}`), nil
		case r.Method == http.MethodPut && r.URL.Path == "/v1/me/ratings/library-songs/i.unmatched":
			sawLibRatingPut = true
			return mockResponse(http.StatusOK, `{}`), nil
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/me/ratings/songs/404id":
			return mockResponse(http.StatusNotFound, "not rated"), nil
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/me/ratings/songs/500id":
			return mockResponse(http.StatusInternalServerError, "boom"), nil
		default:
			return mockResponse(http.StatusNotFound, ""), nil
		}
	})
	if err := pFallback.SetSongRating(t.Context(), "i.unmatched", provider.RatingDisliked); err != nil || !sawLibRatingPut {
		t.Errorf("SetSongRating(i.unmatched fallback) err=%v sawLibRatingPut=%v", err, sawLibRatingPut)
	}
	if err := pFallback.SetSongRating(t.Context(), "404id", provider.RatingNone); err != nil {
		t.Errorf("SetSongRating(DELETE 404) = %v, want nil", err)
	}
	if err := pFallback.SetSongRating(t.Context(), "500id", provider.RatingNone); err == nil {
		t.Error("SetSongRating(DELETE 500) = nil, want error")
	}

	t.Run("SetSongRating marshal error", func(t *testing.T) {
		withJSONMarshal(t, func(any) ([]byte, error) {
			return nil, errors.New("marshal boom")
		})
		if err := pFallback.SetSongRating(t.Context(), "123", provider.RatingDisliked); err == nil {
			t.Error("SetSongRating(marshal err) = nil, want error")
		}
	})

	// GetSongRating error, fallback, and default value branches.
	if _, err := pBadBase.GetSongRating(t.Context(), "../bad"); err == nil {
		t.Error("GetSongRating(../bad) = nil, want error")
	}
	if _, err := pBadBase.GetSongRating(t.Context(), "123"); err == nil {
		t.Error("GetSongRating(bad baseURL) = nil, want error")
	}

	pDoErr := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return nil, errors.New("network failure")
	})
	if _, err := pDoErr.GetSongRating(t.Context(), "123"); err == nil {
		t.Error("GetSongRating(network err) = nil, want error")
	}

	var sawLibRatingGet bool
	pGetRating := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/me/library/songs/i.unmatched":
			return mockResponse(http.StatusOK, `{"data":[]}`), nil
		case "/v1/me/ratings/library-songs/i.unmatched":
			sawLibRatingGet = true
			return mockResponse(http.StatusOK, `{"data":[{"attributes":{"value":0}}]}`), nil
		default:
			return mockResponse(http.StatusNotFound, ""), nil
		}
	})
	gotRating, err := pGetRating.GetSongRating(t.Context(), "i.unmatched")
	if err != nil || gotRating != provider.RatingNone || !sawLibRatingGet {
		t.Errorf("GetSongRating(i.unmatched value=0) = %v, %v, saw=%v", gotRating, err, sawLibRatingGet)
	}
}

func TestCoverage_Recommendations(t *testing.T) {
	// recommendationItemFromContent branches: empty title, playlists, station with curatorName, unknown type.
	if _, ok := recommendationItemFromContent(recommendationContent{ID: "a1", Type: "albums"}); ok {
		t.Error("expected empty title item to be rejected")
	}
	plContent := recommendationContent{ID: "pl.1", Type: "playlists"}
	plContent.Attributes.Name = "Chill"
	plContent.Attributes.CuratorName = "Apple Music"
	if item, ok := recommendationItemFromContent(plContent); !ok || item.Kind != "playlist" || item.Subtitle != "Apple Music" {
		t.Errorf("playlist content = %+v, %v", item, ok)
	}
	stContent := recommendationContent{ID: "ra.1", Type: "stations"}
	stContent.Attributes.Name = "Discovery"
	stContent.Attributes.CuratorName = "Apple Music Radio"
	if item, ok := recommendationItemFromContent(stContent); !ok || item.Kind != "station" || item.Subtitle != "Apple Music Radio" {
		t.Errorf("station curator content = %+v, %v", item, ok)
	}
	mvContent := recommendationContent{ID: "mv.1", Type: "music-videos"}
	mvContent.Attributes.Name = "Video"
	if _, ok := recommendationItemFromContent(mvContent); ok {
		t.Error("expected unknown recommendation type to be rejected")
	}

	// fetchPersonalStation: storefront error, bad baseURL, and empty type defaulting to "stations".
	pNoSF := newMockProvider("", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusInternalServerError, "sf down"), nil
	})
	if _, err := pNoSF.fetchPersonalStation(t.Context()); err == nil {
		t.Error("fetchPersonalStation(storefront err) = nil, want error")
	}
	pBadBase := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{}`), nil
	})
	pBadBase.baseURL = "://bad"
	if _, err := pBadBase.fetchPersonalStation(t.Context()); err == nil {
		t.Error("fetchPersonalStation(bad baseURL) = nil, want error")
	}
	pEmptyType := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{"data":[{"id":"ra.u-1","type":"","attributes":{"name":"My Station"}}]}`), nil
	})
	if items, err := pEmptyType.fetchPersonalStation(t.Context()); err != nil || len(items) != 1 || items[0].Kind != "station" {
		t.Errorf("fetchPersonalStation(empty type) = %+v, %v", items, err)
	}

	// getRecommendations: page 0 newRequest error, page 0 do error.
	if _, _, err := pBadBase.getRecommendations(t.Context()); err == nil {
		t.Error("getRecommendations(page 0 newRequest err) = nil, want error")
	}
	pPage0Err := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, _, err := pPage0Err.getRecommendations(t.Context()); err == nil {
		t.Error("getRecommendations(page 0 500) = nil, want error")
	}

	// getRecommendations: page 0 skips empty-title group & empty-items group, then page 1 has invalid next URL.
	pPage1ReqErr := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/me/recommendations" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{
					map[string]any{
						"attributes": map[string]any{"title": map[string]any{"stringForDisplay": ""}},
					},
					map[string]any{
						"attributes": map[string]any{"title": map[string]any{"stringForDisplay": "Only Live"}},
						"relationships": map[string]any{
							"contents": map[string]any{
								"data": []any{
									map[string]any{"id": "ra.live", "type": "stations", "attributes": map[string]any{"name": "Live", "isLive": true}},
								},
							},
						},
					},
					map[string]any{
						"attributes": map[string]any{"title": map[string]any{"stringForDisplay": "Albums"}},
						"relationships": map[string]any{
							"contents": map[string]any{
								"data": []any{
									map[string]any{"id": "alb1", "type": "albums", "attributes": map[string]any{"name": "Discovery"}},
								},
							},
						},
					},
				},
				"next": "https://evil.example/v1/steal",
			}), nil
		}
		return mockResponse(http.StatusOK, `{"data":[]}`), nil
	})
	groups, warnings, err := pPage1ReqErr.GetRecommendationsWithWarnings(t.Context())
	if err != nil || len(groups) != 1 || len(warnings) == 0 {
		t.Fatalf("getRecommendations(page 1 newRequest err) groups=%d warnings=%v err=%v", len(groups), warnings, err)
	}

	// getRecommendations: page 1 do error records warning and breaks.
	pPage1DoErr := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/me/recommendations" && r.URL.Query().Get("offset") == "" {
			return mockJSONResponse(t, http.StatusOK, map[string]any{
				"data": []any{
					map[string]any{
						"attributes": map[string]any{"title": map[string]any{"stringForDisplay": "Albums"}},
						"relationships": map[string]any{
							"contents": map[string]any{
								"data": []any{
									map[string]any{"id": "alb1", "type": "albums", "attributes": map[string]any{"name": "Discovery"}},
								},
							},
						},
					},
				},
				"next": "/me/recommendations?offset=10",
			}), nil
		}
		if r.URL.Path == "/v1/me/recommendations" {
			return mockResponse(http.StatusInternalServerError, "page 2 failed"), nil
		}
		return mockResponse(http.StatusOK, `{"data":[]}`), nil
	})
	groups2, warnings2, err := pPage1DoErr.GetRecommendationsWithWarnings(t.Context())
	if err != nil || len(groups2) != 1 || len(warnings2) == 0 {
		t.Fatalf("getRecommendations(page 1 do err) groups=%d warnings=%v err=%v", len(groups2), warnings2, err)
	}
}

func TestCoverage_SimilarArtistsAndTopSongs(t *testing.T) {
	// GetSongArtistID error branches.
	pNoSF := newMockProvider("", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusInternalServerError, "boom"), nil
	})
	if _, err := pNoSF.GetSongArtistID(t.Context(), "i.missing"); err == nil {
		t.Error("GetSongArtistID(resolve fail) = nil, want error")
	}
	if _, err := pNoSF.GetSongArtistID(t.Context(), "123"); err == nil {
		t.Error("GetSongArtistID(storefront fail) = nil, want error")
	}
	if _, err := pNoSF.GetSimilarArtistsForSong(t.Context(), "../bad", 5); err == nil {
		t.Error("GetSimilarArtistsForSong(../bad) = nil, want error")
	}

	pBadBase := newMockProvider("us", func(_ *http.Request) (*http.Response, error) {
		return mockResponse(http.StatusOK, `{}`), nil
	})
	pBadBase.baseURL = "://bad"
	if _, err := pBadBase.GetSongArtistID(t.Context(), "123"); err == nil {
		t.Error("GetSongArtistID(bad baseURL) = nil, want error")
	}

	pSongArtist := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/catalog/us/songs/500":
			return mockResponse(http.StatusInternalServerError, "boom"), nil
		case "/v1/catalog/us/songs/empty":
			return mockResponse(http.StatusOK, `{"data":[{"relationships":{"artists":{"data":[]}}}]}`), nil
		case "/v1/catalog/us/songs/evil":
			return mockResponse(http.StatusOK, `{"data":[{"relationships":{"artists":{"data":[{"id":"../evil"}]}}}]}`), nil
		default:
			return mockResponse(http.StatusNotFound, ""), nil
		}
	})
	if _, err := pSongArtist.GetSongArtistID(t.Context(), "500"); err == nil {
		t.Error("GetSongArtistID(500) = nil, want error")
	}
	if _, err := pSongArtist.GetSongArtistID(t.Context(), "empty"); err == nil {
		t.Error("GetSongArtistID(empty artists) = nil, want error")
	}
	if _, err := pSongArtist.GetSongArtistID(t.Context(), "evil"); err == nil {
		t.Error("GetSongArtistID(invalid artistID) = nil, want error")
	}

	// GetSimilarArtists: limit clamping (<=0 and >maxSimilarLimit), storefront error, bad baseURL, 500 error, empty name skipped.
	if _, err := pNoSF.GetSimilarArtists(t.Context(), "art1", 0); err == nil {
		t.Error("GetSimilarArtists(storefront err) = nil, want error")
	}
	if _, err := pBadBase.GetSimilarArtists(t.Context(), "art1", 100); err == nil {
		t.Error("GetSimilarArtists(bad baseURL) = nil, want error")
	}

	var gotLimits []string
	pSimilar := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		gotLimits = append(gotLimits, r.URL.Query().Get("limit"))
		if r.URL.Path == "/v1/catalog/us/artists/fail/view/similar-artists" {
			return mockResponse(http.StatusInternalServerError, "boom"), nil
		}
		return mockResponse(http.StatusOK, `{"data":[{"id":"a1","attributes":{"name":"   "}},{"id":"a2","attributes":{"name":"Air"}}]}`), nil
	})
	if _, err := pSimilar.GetSimilarArtists(t.Context(), "fail", 5); err == nil {
		t.Error("GetSimilarArtists(500) = nil, want error")
	}
	artists1, err := pSimilar.GetSimilarArtists(t.Context(), "art1", 0)
	if err != nil || len(artists1) != 1 || artists1[0].ID != "a2" {
		t.Fatalf("GetSimilarArtists(limit=0) = %+v, %v", artists1, err)
	}
	if _, err := pSimilar.GetSimilarArtists(t.Context(), "art1", 100); err != nil {
		t.Fatalf("GetSimilarArtists(limit=100) = %v", err)
	}
	if strings.Join(gotLimits, ",") != "5,15,25" {
		t.Errorf("GetSimilarArtists limits = %v, want [5 15 25]", gotLimits)
	}

	// GetArtistTopSongs: limit clamping (<=0 and >maxSimilarLimit), storefront error, getExtended error.
	if _, err := pNoSF.GetArtistTopSongs(t.Context(), "art1", 0); err == nil {
		t.Error("GetArtistTopSongs(storefront err) = nil, want error")
	}
	var topLimits []string
	pTop := newMockProvider("us", func(r *http.Request) (*http.Response, error) {
		topLimits = append(topLimits, r.URL.Query().Get("limit"))
		if r.URL.Path == "/v1/catalog/us/artists/fail/view/top-songs" {
			return mockResponse(http.StatusInternalServerError, "boom"), nil
		}
		return mockResponse(http.StatusOK, `{"data":[]}`), nil
	})
	if _, err := pTop.GetArtistTopSongs(t.Context(), "fail", 100); err == nil {
		t.Error("GetArtistTopSongs(500) = nil, want error")
	}
	if _, err := pTop.GetArtistTopSongs(t.Context(), "art1", 0); err != nil {
		t.Fatalf("GetArtistTopSongs(limit=0) = %v", err)
	}
	if strings.Join(topLimits, ",") != "25,10" {
		t.Errorf("GetArtistTopSongs limits = %v, want [25 10]", topLimits)
	}
}
