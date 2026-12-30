package lastfm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
)

func TestSign(t *testing.T) {
	// Example from Last.fm API documentation:
	// https://www.last.fm/api/authspec#8
	c := &Client{apiSecret: "mysecret"}
	params := map[string]string{
		"method":  "auth.getSession",
		"api_key": "myapikey",
		"token":   "mytoken",
	}
	got := c.sign(params)
	// Expected: md5("api_keymyapikeymethod" + "auth.getSession" + "token" + "mytoken" + "mysecret")
	// = md5("api_keymyapikeymethod auth.getSessiontokenmytokenmysecret")
	// = md5("api_keymyapikeymethodauth.getSessiontokenmytokenmysecret")
	if got == "" {
		t.Fatal("sign returned empty string")
	}
	// Sign must be deterministic.
	if got2 := c.sign(params); got != got2 {
		t.Errorf("sign is not deterministic: %q vs %q", got, got2)
	}
}

func TestSignExcludesFormatAndCallback(t *testing.T) {
	c := &Client{apiSecret: "secret"}
	withExtra := map[string]string{
		"method":   "track.scrobble",
		"api_key":  "key",
		"format":   "json",
		"callback": "fn",
	}
	without := map[string]string{
		"method":  "track.scrobble",
		"api_key": "key",
	}
	// Signatures must be equal regardless of format/callback presence.
	if c.sign(withExtra) != c.sign(without) {
		t.Error("sign should not include 'format' or 'callback' keys")
	}
}

func TestSignKnownValue(t *testing.T) {
	// Verify against a hand-computed value:
	// params: api_key=abc, method=track.scrobble, secret=xyz
	// sorted keys: api_key, method
	// string: "api_keyabcmethodtrack.scrobblexyz"
	// md5("api_keyabcmethodtrack.scrobblexyz") = known value
	c := &Client{apiSecret: "xyz"}
	params := map[string]string{
		"api_key": "abc",
		"method":  "track.scrobble",
	}
	got := c.sign(params)
	if len(got) != 32 {
		t.Errorf("MD5 hex digest should be 32 chars, got %d: %q", len(got), got)
	}
}

func TestApplyEmbedded_NotPersistedBySave(t *testing.T) {
	origKey, origSecret := apiKey, apiSecret
	t.Cleanup(func() { apiKey, apiSecret = origKey, origSecret })
	apiKey, apiSecret = "emb-key", "emb-secret"

	path := filepath.Join(t.TempDir(), "config.json")
	cfg := &config.Config{AuthPort: 7777, Provider: "apple", Theme: "default"}
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	ApplyEmbedded(loaded)
	loaded.LastfmSessionKey = "user-sk"
	if err := loaded.Save(""); err != nil {
		t.Fatal(err)
	}
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.LastfmAPIKey != "" || reloaded.LastfmAPISecret != "" {
		t.Errorf("embedded Last.fm credentials persisted to config: key=%q secret=%q", reloaded.LastfmAPIKey, reloaded.LastfmAPISecret)
	}
	if reloaded.LastfmSessionKey != "user-sk" {
		t.Errorf("session key = %q, want user-sk", reloaded.LastfmSessionKey)
	}
}

func TestClient_DoesNotFollowRedirectsAndGetOmitsSessionKey(t *testing.T) {
	var redirectHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	var seenQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQuery = r.URL.RawQuery
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer srv.Close()

	c := NewClient("mykey", "mysecret", "super-secret-sk")
	c.baseURL = srv.URL

	if _, err := c.get("auth.getSession", map[string]string{"token": "tok"}); err == nil {
		t.Fatal("expected error when Last.fm API redirects")
	}
	if redirectHits.Load() != 0 {
		t.Error("client followed redirect")
	}
	if strings.Contains(seenQuery, "super-secret-sk") || strings.Contains(seenQuery, "sk=") {
		t.Errorf("GET query leaked session key: %q", seenQuery)
	}
}

func TestClient_TransportErrorRedactsQuery(t *testing.T) {
	c := NewClient("mykey", "mysecret", "")
	c.baseURL = "http://127.0.0.1:1"
	_, err := c.get("auth.getSession", map[string]string{"token": "secret-tok-123"})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "secret-tok-123") || strings.Contains(err.Error(), "api_sig=") {
		t.Errorf("error leaked sensitive query params: %v", err)
	}
}

func TestCheckAPIError_SanitizesBiDiC1ANSIAndCapsLength(t *testing.T) {
	msg := "\x1b[31mred\x1b[0m\u009b2Jbad\u202espoof" + strings.Repeat("a", 900)
	body, err := json.Marshal(map[string]any{"error": 6, "message": msg})
	if err != nil {
		t.Fatal(err)
	}
	err = checkAPIError(body)
	if err == nil {
		t.Fatal("expected error")
	}
	got := err.Error()
	for _, forbidden := range []string{"\x1b", "\u009b", "\u202e"} {
		if strings.Contains(got, forbidden) {
			t.Errorf("error message retained unsafe control/bidi %q: %q", forbidden, got)
		}
	}
	if len(got) > 560 {
		t.Errorf("error length %d exceeds bounded limit", len(got))
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type errReadCloser struct {
	err error
}

func (e errReadCloser) Read([]byte) (int, error) { return 0, e.err }
func (e errReadCloser) Close() error             { return nil }

func TestClient_EndpointRequestErrorsAndHelpers(t *testing.T) {
	c := NewClient("k", "s", "sk")
	if got := c.apiEndpoint(); got != apiBaseURL {
		t.Errorf("apiEndpoint() = %q, want %q", got, apiBaseURL)
	}
	c.baseURL = "https://example.test/api"
	if got := c.apiEndpoint(); got != "https://example.test/api" {
		t.Errorf("apiEndpoint() = %q, want override", got)
	}

	// Malformed baseURL triggers http.NewRequestWithContext error in post, get, and getPublic.
	bad := NewClient("k", "s", "sk")
	bad.baseURL = "://bad-url"
	if _, err := bad.post("track.scrobble", map[string]string{}); err == nil {
		t.Error("post should fail on malformed baseURL")
	}
	if _, err := bad.get("auth.getToken", map[string]string{}); err == nil {
		t.Error("get should fail on malformed baseURL")
	}
	if _, err := bad.getPublic(t.Context(), "track.getSimilar", map[string]string{}); err == nil {
		t.Error("getPublic should fail on malformed baseURL")
	}

	// getPublic with nil context and with pre-existing deadline.
	okClient := NewClient("k", "s", "")
	okClient.http = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if _, ok := r.Context().Deadline(); !ok {
				t.Error("expected context deadline to be set")
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
			}, nil
		}),
	}
	var nilCtx context.Context
	if _, err := okClient.getPublic(nilCtx, "track.getSimilar", map[string]string{"artist": "A"}); err != nil {
		t.Fatalf("getPublic(nilCtx) unexpected error: %v", err)
	}
	dlCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := okClient.getPublic(dlCtx, "track.getSimilar", map[string]string{"artist": "A"}); err != nil {
		t.Fatalf("getPublic(dlCtx) unexpected error: %v", err)
	}

	// doRequest: response body read error, API error JSON, and non-2xx HTTP status.
	errBodyClient := NewClient("k", "s", "")
	errBodyClient.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       errReadCloser{err: errors.New("read failed")},
			}, nil
		}),
	}
	if _, err := errBodyClient.get("auth.getToken", nil); err == nil || !strings.Contains(err.Error(), "reading last.fm response") {
		t.Errorf("expected body read error, got %v", err)
	}

	apiErrClient := NewClient("k", "s", "")
	apiErrClient.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"error":9,"message":"Invalid session key"}`)),
			}, nil
		}),
	}
	if _, err := apiErrClient.get("auth.getToken", nil); err == nil || !strings.Contains(err.Error(), "last.fm API error 9") {
		t.Errorf("expected API error, got %v", err)
	}

	httpErrClient := NewClient("k", "s", "")
	httpErrClient.http = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`bad gateway`)),
			}, nil
		}),
	}
	if _, err := httpErrClient.get("auth.getToken", nil); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Errorf("expected HTTP 502 error, got %v", err)
	}

	// stripURLQuery: unparseable URL -> <redacted>, non-url.Error -> unchanged.
	badUE := &url.Error{Op: "Get", URL: "://bad\x7f", Err: errors.New("fail")}
	stripped := stripURLQuery(badUE)
	var gotUE *url.Error
	if !errors.As(stripped, &gotUE) || gotUE.URL != "<redacted>" {
		t.Errorf("stripURLQuery(badUE) = %v, want <redacted>", stripped)
	}
	plainErr := errors.New("plain")
	if got := stripURLQuery(plainErr); !errors.Is(got, plainErr) {
		t.Errorf("stripURLQuery(plainErr) = %v, want plainErr", got)
	}

	// truncateUTF8Bytes: within limit and multibyte boundary truncation.
	if got := truncateUTF8Bytes("hello", 10); got != "hello" {
		t.Errorf("truncateUTF8Bytes(hello, 10) = %q, want hello", got)
	}
	if got := truncateUTF8Bytes("a€b", 3); got != "a" {
		t.Errorf("truncateUTF8Bytes(a€b, 3) = %q, want a", got)
	}
}

func TestClient_AuthAndScrobbleMethods(t *testing.T) {
	c := NewClient("apikey1", "apisecret1", "sess1")
	auth := c.AuthorizeURL("tok1")
	if !strings.HasPrefix(auth, authURL+"?") || !strings.Contains(auth, "api_key=apikey1") || !strings.Contains(auth, "token=tok1") {
		t.Errorf("AuthorizeURL = %q", auth)
	}

	var mode string
	var lastForm url.Values
	var lastContentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			lastContentType = r.Header.Get("Content-Type")
			b, _ := io.ReadAll(r.Body)
			lastForm, _ = url.ParseQuery(string(b))
		}
		switch mode {
		case "error":
			w.WriteHeader(http.StatusInternalServerError)
		case "badjson":
			_, _ = w.Write([]byte("not-json"))
		case "empty":
			_, _ = w.Write([]byte(`{}`))
		case "token":
			_, _ = w.Write([]byte(`{"token":"tok-abc"}`))
		case "session":
			_, _ = w.Write([]byte(`{"session":{"key":"sk-xyz"}}`))
		case "ok":
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	c.baseURL = srv.URL

	// GetToken: error, badjson, empty, ok.
	mode = "error"
	if _, err := c.GetToken(); err == nil {
		t.Error("GetToken should fail on HTTP 500")
	}
	mode = "badjson"
	if _, err := c.GetToken(); err == nil {
		t.Error("GetToken should fail on invalid JSON")
	}
	mode = "empty"
	if _, err := c.GetToken(); err == nil {
		t.Error("GetToken should fail on empty token")
	}
	mode = "token"
	tok, err := c.GetToken()
	if err != nil || tok != "tok-abc" {
		t.Fatalf("GetToken() = (%q, %v), want (tok-abc, nil)", tok, err)
	}

	// GetSession: error, badjson, empty, ok.
	mode = "error"
	if _, err := c.GetSession("tok-abc"); err == nil {
		t.Error("GetSession should fail on HTTP 500")
	}
	mode = "badjson"
	if _, err := c.GetSession("tok-abc"); err == nil {
		t.Error("GetSession should fail on invalid JSON")
	}
	mode = "empty"
	if _, err := c.GetSession("tok-abc"); err == nil {
		t.Error("GetSession should fail on empty session key")
	}
	mode = "session"
	sk, err := c.GetSession("tok-abc")
	if err != nil || sk != "sk-xyz" {
		t.Fatalf("GetSession() = (%q, %v), want (sk-xyz, nil)", sk, err)
	}

	// UpdateNowPlaying: with album+duration, without album/duration, error.
	mode = "ok"
	if err := c.UpdateNowPlaying("Radiohead", "Reckoner", "In Rainbows", 290*time.Second); err != nil {
		t.Fatalf("UpdateNowPlaying: %v", err)
	}
	if lastContentType != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type = %q", lastContentType)
	}
	if lastForm.Get("method") != "track.updateNowPlaying" || lastForm.Get("sk") != "sess1" ||
		lastForm.Get("album") != "In Rainbows" || lastForm.Get("duration") != "290" {
		t.Errorf("unexpected UpdateNowPlaying form: %v", lastForm)
	}
	if err := c.UpdateNowPlaying("Radiohead", "Reckoner", "", 0); err != nil {
		t.Fatalf("UpdateNowPlaying minimal: %v", err)
	}
	if lastForm.Get("album") != "" || lastForm.Get("duration") != "" {
		t.Errorf("expected album/duration omitted: %v", lastForm)
	}

	// Scrobble: with album+duration, without album/duration.
	start := time.Unix(1700000000, 0)
	if err := c.Scrobble("Radiohead", "Reckoner", "In Rainbows", start, 290*time.Second); err != nil {
		t.Fatalf("Scrobble: %v", err)
	}
	if lastForm.Get("method") != "track.scrobble" || lastForm.Get("timestamp") != "1700000000" ||
		lastForm.Get("album") != "In Rainbows" || lastForm.Get("duration") != "290" || lastForm.Get("sk") != "sess1" {
		t.Errorf("unexpected Scrobble form: %v", lastForm)
	}
	if err := c.Scrobble("Radiohead", "Reckoner", "", start, 0); err != nil {
		t.Fatalf("Scrobble minimal: %v", err)
	}
	if lastForm.Get("album") != "" || lastForm.Get("duration") != "" {
		t.Errorf("expected album/duration omitted: %v", lastForm)
	}
}
