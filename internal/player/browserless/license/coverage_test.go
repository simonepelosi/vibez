package license

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/simone-vibes/vibez/internal/config"
)

type stubRT struct {
	fn func(*http.Request) (*http.Response, error)
}

func (s stubRT) RoundTrip(r *http.Request) (*http.Response, error) { return s.fn(r) }

type errBody struct{}

func (errBody) Read([]byte) (int, error) { return 0, errors.New("read boom") }
func (errBody) Close() error             { return nil }

func jsonResp(code int, body string) *http.Response {
	return &http.Response{
		StatusCode: code,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     make(http.Header),
	}
}

func TestLicenseClientFullCoverage(t *testing.T) {
	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "usr"}

	// NewClient & nil Client.HTTPClient & non-*http.Transport DefaultTransport
	cDefault := NewClient(cfg)
	if cDefault.HTTPClient() == nil {
		t.Fatal("NewClient.HTTPClient() == nil")
	}
	var nilClient *Client
	if nilClient.HTTPClient() == nil {
		t.Fatal("nil Client.HTTPClient() == nil")
	}
	origTransport := http.DefaultTransport
	http.DefaultTransport = stubRT{fn: func(*http.Request) (*http.Response, error) { return nil, errors.New("x") }}
	if defaultHTTPClient() == nil {
		t.Fatal("defaultHTTPClient with custom DefaultTransport returned nil")
	}
	http.DefaultTransport = origTransport

	// redirectPolicy (both AppleService and generic)
	mustURL := func(s string) *url.URL {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	applePol := redirectPolicy(true)
	upPol := redirectPolicy(false)
	reqApple := &http.Request{URL: mustURL("https://play.itunes.apple.com/a"), Header: http.Header{
		"Authorization":            []string{"Bearer x"},
		"X-Apple-Music-User-Token": []string{"u"},
		"Music-User-Token":         []string{"u"},
		"Cookie":                   []string{"c=1"},
	}}
	reqOtherApple := &http.Request{URL: mustURL("https://api.music.apple.com/b"), Header: reqApple.Header.Clone()}
	reqEvil := &http.Request{URL: mustURL("https://evil.example.com/x")}
	reqBad := &http.Request{URL: mustURL("ftp://evil.example.com/x")}

	if err := applePol(reqApple, make([]*http.Request, 5)); err == nil {
		t.Fatal("expected max redirects error")
	}
	if err := applePol(reqEvil, nil); err == nil {
		t.Fatal("expected non-Apple redirect rejection")
	}
	if err := upPol(reqBad, nil); err == nil {
		t.Fatal("expected bad scheme redirect rejection")
	}
	if err := applePol(reqOtherApple, []*http.Request{reqApple}); err != nil {
		t.Fatalf("expected cross-subdomain apple redirect to pass: %v", err)
	}
	if reqOtherApple.Header.Get("Authorization") != "" || reqOtherApple.Header.Get("Cookie") != "" {
		t.Fatal("expected auth headers stripped on cross-host redirect")
	}

	// truncateRunes + formatWebPlaybackFailure
	if got := truncateRunes("abcdef", 3); got != "abc…" {
		t.Fatalf("truncateRunes = %q", got)
	}
	if got := formatWebPlaybackFailure(nil, ""); got != "" {
		t.Fatalf("formatWebPlaybackFailure(nil, '') = %q", got)
	}
	if got := formatWebPlaybackFailure("ERR_CODE", "msg"); got != "failureType ERR_CODE: msg" {
		t.Fatalf("formatWebPlaybackFailure(str, msg) = %q", got)
	}
	if got := formatWebPlaybackFailure(float64(42), ""); got != "failureType 42" {
		t.Fatalf("formatWebPlaybackFailure(float64, '') = %q", got)
	}
	if got := formatWebPlaybackFailure(true, ""); got != "failureType true" {
		t.Fatalf("formatWebPlaybackFailure(bool, '') = %q", got)
	}
	if got := formatWebPlaybackFailure(nil, "only message"); got != "only message" {
		t.Fatalf("formatWebPlaybackFailure(nil, msg) = %q", got)
	}

	// ValidateUpstreamURL / ValidateAppleServiceURL errors
	if err := validateUpstreamURL("http://example.com/a", false); err == nil {
		t.Fatal("expected error for plain http upstream")
	}
	if err := validateAppleServiceURL("http://play.itunes.apple.com/a", false); err == nil {
		t.Fatal("expected error for plain http apple service")
	}
	if err := validateAppleServiceURL("https://example.com/a", false); err == nil {
		t.Fatal("expected error for non-apple host")
	}

	var nilCtx context.Context
	var rtFn func(*http.Request) (*http.Response, error)
	cli := NewClientWithHTTP(cfg, &http.Client{Transport: stubRT{fn: func(r *http.Request) (*http.Response, error) {
		return rtFn(r)
	}}})

	// --- FetchPlaybackInfo ---
	if _, err := cli.FetchPlaybackInfo(t.Context(), "", true); err == nil {
		t.Fatal("expected invalid songID error")
	}
	if _, err := cli.FetchPlaybackInfo(nilCtx, "123", true); err == nil {
		t.Fatal("expected nil ctx error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return nil, errors.New("net err") }
	if _, err := cli.FetchPlaybackInfo(t.Context(), "123", true); err == nil {
		t.Fatal("expected transport error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(401, "unauth"), nil }
	if _, err := cli.FetchPlaybackInfo(t.Context(), "123", true); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(500, "boom"), nil }
	if _, err := cli.FetchPlaybackInfo(t.Context(), "123", true); err == nil {
		t.Fatal("expected 500 error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(200, "{bad"), nil }
	if _, err := cli.FetchPlaybackInfo(t.Context(), "123", true); err == nil {
		t.Fatal("expected decode error")
	}
	rtFn = func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `{"failureType":1009,"customerMessage":"geo","songList":[]}`), nil
	}
	if _, err := cli.FetchPlaybackInfo(t.Context(), "123", true); !errors.Is(err, ErrTrackUnavailable) {
		t.Fatalf("expected ErrTrackUnavailable with detail, got %v", err)
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(200, `{"songList":[]}`), nil }
	if _, err := cli.FetchPlaybackInfo(t.Context(), "123", true); !errors.Is(err, ErrTrackUnavailable) {
		t.Fatalf("expected ErrTrackUnavailable without detail, got %v", err)
	}
	// Invalid HLS playlist URL
	rtFn = func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `{"songList":[{"songId":"123","assets":[{"flavor":"32:ctrp64","URL":"ftp://bad"}]}]}`), nil
	}
	if _, err := cli.FetchPlaybackInfo(t.Context(), "123", false); err == nil {
		t.Fatal("expected invalid HLS playlist URL error")
	}
	// Invalid HLS key server URL
	rtFn = func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `{"songList":[{"songId":"123","hls-key-server-url":"https://evil.example.com/k","assets":[{"flavor":"other","URL":"https://cdn.example.com/a.m3u8"}]}]}`), nil
	}
	if _, err := cli.FetchPlaybackInfo(t.Context(), "123", true); err == nil {
		t.Fatal("expected invalid key server URL error")
	}
	// Invalid Widevine cert URL
	rtFn = func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `{"songList":[{"songId":"123","hls-key-server-url":"https://play.itunes.apple.com/k","widevine-cert-url":"https://evil.example.com/c","assets":[{"flavor":"28:ctrp256","URL":"https://cdn.example.com/a.m3u8"}]}]}`), nil
	}
	if _, err := cli.FetchPlaybackInfo(t.Context(), "123", true); err == nil {
		t.Fatal("expected invalid cert URL error")
	}
	// Success with all valid URLs
	rtFn = func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `{"songList":[{"songId":"123","hls-key-server-url":"https://play.itunes.apple.com/k","widevine-cert-url":"https://play.itunes.apple.com/c","assets":[{"flavor":"28:ctrp256","URL":"https://cdn.example.com/a.m3u8"}]}]}`), nil
	}
	if info, err := cli.FetchPlaybackInfo(t.Context(), "123", true); err != nil || info.Flavor != "28:ctrp256" {
		t.Fatalf("FetchPlaybackInfo success = (%+v, %v)", info, err)
	}

	// --- FetchLibraryAssetURL ---
	if _, err := cli.FetchLibraryAssetURL(t.Context(), ""); err == nil {
		t.Fatal("expected invalid library ID error")
	}
	if _, err := cli.FetchLibraryAssetURL(nilCtx, "i.abc"); err == nil {
		t.Fatal("expected nil ctx error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return nil, errors.New("net err") }
	if _, err := cli.FetchLibraryAssetURL(t.Context(), "i.abc"); err == nil {
		t.Fatal("expected transport error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(403, "denied"), nil }
	if _, err := cli.FetchLibraryAssetURL(t.Context(), "i.abc"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(502, "bad gw"), nil }
	if _, err := cli.FetchLibraryAssetURL(t.Context(), "i.abc"); err == nil {
		t.Fatal("expected 502 error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(200, "{bad"), nil }
	if _, err := cli.FetchLibraryAssetURL(t.Context(), "i.abc"); err == nil {
		t.Fatal("expected decode error")
	}
	rtFn = func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `{"failureType":"NO_ASSET","songList":[]}`), nil
	}
	if _, err := cli.FetchLibraryAssetURL(t.Context(), "i.abc"); !errors.Is(err, ErrTrackUnavailable) {
		t.Fatalf("expected ErrTrackUnavailable with detail, got %v", err)
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(200, `{"songList":[]}`), nil }
	if _, err := cli.FetchLibraryAssetURL(t.Context(), "i.abc"); !errors.Is(err, ErrTrackUnavailable) {
		t.Fatalf("expected ErrTrackUnavailable, got %v", err)
	}
	rtFn = func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `{"songList":[{"assets":[{"URL":"ftp://bad"}]}]}`), nil
	}
	if _, err := cli.FetchLibraryAssetURL(t.Context(), "i.abc"); err == nil {
		t.Fatal("expected invalid library asset URL error")
	}
	rtFn = func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `{"songList":[{"assets":[{"URL":"https://cdn.example.com/lib.m4a"}]}]}`), nil
	}
	if got, err := cli.FetchLibraryAssetURL(t.Context(), "i.abc"); err != nil || got != "https://cdn.example.com/lib.m4a" {
		t.Fatalf("FetchLibraryAssetURL = (%q, %v)", got, err)
	}

	// --- FetchServerCertificate ---
	if _, err := cli.FetchServerCertificate(t.Context(), "https://evil.example.com/cert"); err == nil {
		t.Fatal("expected invalid cert URL error")
	}
	if _, err := cli.FetchServerCertificate(nilCtx, ""); err == nil {
		t.Fatal("expected nil ctx error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return nil, errors.New("net err") }
	if _, err := cli.FetchServerCertificate(t.Context(), ""); err == nil {
		t.Fatal("expected transport error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(500, ""), nil }
	if _, err := cli.FetchServerCertificate(t.Context(), "https://play.itunes.apple.com/cert"); err == nil {
		t.Fatal("expected non-200 error")
	}
	rtFn = func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: errBody{}}, nil
	}
	if _, err := cli.FetchServerCertificate(t.Context(), ""); err == nil {
		t.Fatal("expected read error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(200, ""), nil }
	if _, err := cli.FetchServerCertificate(t.Context(), ""); err == nil {
		t.Fatal("expected empty cert error")
	}
	rtFn = func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(make([]byte, maxCertResponseBytes+2)))}, nil
	}
	if _, err := cli.FetchServerCertificate(t.Context(), ""); err == nil {
		t.Fatal("expected oversized cert error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(200, "CERTDATA"), nil }
	if cert, err := cli.FetchServerCertificate(t.Context(), ""); err != nil || string(cert) != "CERTDATA" {
		t.Fatalf("FetchServerCertificate = (%q, %v)", string(cert), err)
	}

	// --- AcquireLicense ---
	if _, err := cli.AcquireLicense(t.Context(), "https://evil.example.com/lic", []byte("ch"), "k", "1"); err == nil {
		t.Fatal("expected invalid license URL error")
	}
	if _, err := cli.AcquireLicense(nilCtx, "", []byte("ch"), "k", "1"); err == nil {
		t.Fatal("expected nil ctx error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return nil, errors.New("net err") }
	if _, err := cli.AcquireLicense(t.Context(), "", []byte("ch"), "k", "1"); err == nil {
		t.Fatal("expected transport error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(401, "nope"), nil }
	if _, err := cli.AcquireLicense(t.Context(), "", []byte("ch"), "k", "1"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(500, "err"), nil }
	if _, err := cli.AcquireLicense(t.Context(), "", []byte("ch"), "k", "1"); err == nil {
		t.Fatal("expected 500 error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(200, "{bad"), nil }
	if _, err := cli.AcquireLicense(t.Context(), "", []byte("ch"), "k", "1"); err == nil {
		t.Fatal("expected decode error")
	}
	rtFn = func(*http.Request) (*http.Response, error) { return jsonResp(200, `{"status":1,"errorCode":9}`), nil }
	if _, err := cli.AcquireLicense(t.Context(), "", []byte("ch"), "k", "1"); err == nil {
		t.Fatal("expected license rejected error")
	}
	rtFn = func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `{"status":0,"license":"!!!not-b64!!!"}`), nil
	}
	if _, err := cli.AcquireLicense(t.Context(), "", []byte("ch"), "k", "1"); err == nil {
		t.Fatal("expected base64 decode error")
	}
	goodB64 := base64.StdEncoding.EncodeToString([]byte("LICENSEBYTES"))
	rtFn = func(*http.Request) (*http.Response, error) {
		return jsonResp(200, `{"status":0,"license":"`+goodB64+`"}`), nil
	}
	if lic, err := cli.AcquireLicense(t.Context(), "https://play.itunes.apple.com/lic", []byte("ch"), "k", "1"); err != nil || string(lic) != "LICENSEBYTES" {
		t.Fatalf("AcquireLicense = (%q, %v)", string(lic), err)
	}
}
