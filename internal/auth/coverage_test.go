package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
)

type stubListener struct {
	mu        sync.Mutex
	addr      net.Addr
	acceptErr error
	closed    bool
}

func (s *stubListener) Accept() (net.Conn, error) {
	s.mu.Lock()
	closed := s.closed
	err := s.acceptErr
	s.mu.Unlock()
	if closed {
		return nil, net.ErrClosed
	}
	return nil, err
}

func (s *stubListener) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

func (s *stubListener) Addr() net.Addr { return s.addr }

type errResponseWriter struct {
	header http.Header
	code   int
}

func (e *errResponseWriter) Header() http.Header {
	if e.header == nil {
		e.header = make(http.Header)
	}
	return e.header
}

func (e *errResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func (e *errResponseWriter) WriteHeader(code int) {
	e.code = code
}

func TestDevTokenCoverageExtras(t *testing.T) {
	origDev := devToken
	origURL := tokenURL
	origKey := clientKey
	origRetry := retryBackoff
	t.Cleanup(func() {
		devToken = origDev
		tokenURL = origURL
		clientKey = origKey
		retryBackoff = origRetry
	})
	retryBackoff = time.Millisecond

	const validJWT = "aaa.bbb.ccc"
	now := time.Now()

	// ApplyEmbedded + ResolveDeveloperTokenAsync + resolveDeveloperToken broker success
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      validJWT,
			"expires_at": now.Add(7 * 24 * time.Hour).Unix(),
		})
	}))
	defer srv.Close()

	devToken = ""
	tokenURL = srv.URL
	clientKey = "k"
	cfg := &config.Config{}
	ApplyEmbedded(cfg)
	if cfg.DeveloperToken() != validJWT {
		t.Fatalf("ApplyEmbedded token = %q, want %q", cfg.DeveloperToken(), validJWT)
	}

	done, err := ResolveDeveloperTokenAsync(cfg)
	<-done
	if err != nil {
		t.Fatalf("ResolveDeveloperTokenAsync err = %v", err)
	}

	// nonRetryableError.Unwrap
	inner := errors.New("inner")
	if !errors.Is(nonRetryableError{inner}.Unwrap(), inner) {
		t.Fatal("nonRetryableError.Unwrap mismatch")
	}

	// brokerTokenWithCallback: cached valid + onToken
	cacheFile := filepath.Join(t.TempDir(), "devtoken.json")
	if err := writeCache(cacheFile, cachedToken{Token: validJWT, ExpiresAt: now.Add(5 * 24 * time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	var gotCb string
	tok, done, err := brokerTokenWithCallback(srv.URL, "k", cacheFile, now, false, func(s string) { gotCb = s })
	<-done
	if err != nil || tok != validJWT || gotCb != validJWT {
		t.Fatalf("cached callback = (%q, %q, %v)", tok, gotCb, err)
	}

	// brokerTokenWithCallback: async refresh failure
	if err := writeCache(cacheFile, cachedToken{Token: validJWT, ExpiresAt: now.Add(2 * time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer badSrv.Close()

	tok, done, err = brokerTokenWithCallback(badSrv.URL, "k", cacheFile, now, true, nil)
	<-done
	if err != nil || tok != validJWT {
		t.Fatalf("async fail fallback = (%q, %v)", tok, err)
	}

	// brokerTokenWithCallback: synchronous fetch failure with unexpired fallback + onToken
	gotCb = ""
	tok, done, err = brokerTokenWithCallback(badSrv.URL, "k", cacheFile, now, false, func(s string) { gotCb = s })
	<-done
	if err != nil || tok != validJWT || gotCb != validJWT {
		t.Fatalf("sync fail fallback = (%q, %q, %v)", tok, gotCb, err)
	}

	// fetchTokenWithTimeout error paths
	if _, err := fetchTokenWithTimeout("://bad", "k", now, time.Second); err == nil {
		t.Fatal("expected url.Parse error")
	}

	origNewReq := httpNewRequestWithContext
	httpNewRequestWithContext = func(context.Context, string, string, io.Reader) (*http.Request, error) {
		return nil, errors.New("req err")
	}
	if _, err := fetchTokenWithTimeout("https://example.com/v1/token", "k", now, time.Second); err == nil {
		t.Fatal("expected NewRequestWithContext error")
	}
	httpNewRequestWithContext = origNewReq

	closedSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()
	if _, err := fetchTokenWithTimeout(closedURL, "k", now, time.Second); err == nil {
		t.Fatal("expected Do error on closed server")
	}

	// isLoopback("localhost"), sanitizeURLForLog invalid, redactURLError non-url.Error + url.Error
	if !isLoopback("localhost") {
		t.Fatal("isLoopback(localhost) = false")
	}
	if got := sanitizeURLForLog("not-a-url"); got != "<invalid-url>" {
		t.Fatalf("sanitizeURLForLog = %q", got)
	}
	plainErr := errors.New("plain")
	if redactURLError(plainErr) != plainErr {
		t.Fatal("redactURLError altered non-url.Error")
	}
	uErr := &url.Error{Op: "Get", URL: "https://u:p@example.com/x?secret=1", Err: plainErr} //nolint:gosec // G101: synthetic URL fixture for redaction test
	if got := redactURLError(uErr).Error(); strings.Contains(got, "secret") {
		t.Fatalf("redactURLError leaked query: %s", got)
	}

	// cachePath when UserCacheDir fails
	origCacheDir := osUserCacheDir
	osUserCacheDir = func() (string, error) { return "", errors.New("no cache dir") }
	if got := cachePath(); got != "" {
		t.Fatalf("cachePath = %q, want empty", got)
	}
	osUserCacheDir = origCacheDir

	// readCache error paths
	if _, err := readCache(""); err == nil {
		t.Fatal("readCache('') succeeded")
	}
	dirPath := t.TempDir()
	if _, err := readCache(dirPath); err == nil {
		t.Fatal("readCache(dir) succeeded")
	}
	origReadAll := readAllCache
	readAllCache = func(io.Reader) ([]byte, error) { return nil, errors.New("read boom") }
	if _, err := readCache(cacheFile); err == nil {
		t.Fatal("readCache(read err) succeeded")
	}
	readAllCache = origReadAll

	// writeCache error paths
	if err := writeCache("", cachedToken{}); err == nil {
		t.Fatal("writeCache('') succeeded")
	}
	blockingFile := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(blockingFile, []byte("x"), 0o600)
	if err := writeCache(filepath.Join(blockingFile, "sub", "tok.json"), cachedToken{}); err == nil {
		t.Fatal("writeCache(MkdirAll err) succeeded")
	}

	origMarshal := jsonMarshal
	jsonMarshal = func(any) ([]byte, error) { return nil, errors.New("marshal boom") }
	if err := writeCache(cacheFile, cachedToken{}); err == nil {
		t.Fatal("writeCache(marshal err) succeeded")
	}
	jsonMarshal = origMarshal

	origCreateTemp := osCreateTemp
	osCreateTemp = func(string, string) (*os.File, error) { return nil, errors.New("temp boom") }
	if err := writeCache(cacheFile, cachedToken{}); err == nil {
		t.Fatal("writeCache(CreateTemp err) succeeded")
	}
	osCreateTemp = origCreateTemp

	origChmod := fileChmod
	fileChmod = func(*os.File, os.FileMode) error { return errors.New("chmod boom") }
	if err := writeCache(cacheFile, cachedToken{}); err == nil {
		t.Fatal("writeCache(chmod err) succeeded")
	}
	fileChmod = origChmod

	origWrite := fileWrite
	fileWrite = func(*os.File, []byte) (int, error) { return 0, errors.New("write boom") }
	if err := writeCache(cacheFile, cachedToken{}); err == nil {
		t.Fatal("writeCache(write err) succeeded")
	}
	fileWrite = origWrite

	origClose := fileClose
	fileClose = func(f *os.File) error {
		_ = f.Close()
		return errors.New("close boom")
	}
	if err := writeCache(cacheFile, cachedToken{}); err == nil {
		t.Fatal("writeCache(close err) succeeded")
	}
	fileClose = origClose
}

func TestMusicKitCoverageExtras(t *testing.T) {
	origDev := devToken
	origURL := tokenURL
	origOpen := openBrowser
	origTimeout := loginTimeout
	origFallback := fallbackDelay
	origSave := saveConfig
	origListen := listenTCP
	origRetry := retryBackoff
	t.Cleanup(func() {
		devToken = origDev
		tokenURL = origURL
		openBrowser = origOpen
		loginTimeout = origTimeout
		fallbackDelay = origFallback
		saveConfig = origSave
		listenTCP = origListen
		retryBackoff = origRetry
	})
	retryBackoff = time.Millisecond

	// LoginWithContext: nil parentCtx, nil logf, ResolveDeveloperToken error with empty dev token
	origCacheDir := osUserCacheDir
	osUserCacheDir = func() (string, error) { return t.TempDir(), nil }
	t.Cleanup(func() { osUserCacheDir = origCacheDir })
	devToken = ""
	tokenURL = "http://not-https.example.com/v1/token" //nolint:gosec // G101: synthetic non-HTTPS test URL
	var nilCtx context.Context
	if err := LoginWithContext(nilCtx, &config.Config{}, nil); err == nil {
		t.Fatal("expected broker resolution error")
	}
	tokenURL = ""

	// bindAuthListeners error in LoginWithContext
	listenTCP = func(context.Context, string, string) (net.Listener, error) {
		return nil, errors.New("bind failed")
	}
	cfg := &config.Config{AppleDeveloperToken: "aaa.bbb.ccc"}
	if err := LoginWithContext(t.Context(), cfg, nil); err == nil {
		t.Fatal("expected bind error")
	}
	// bindAuthListeners(0) and bindAuthListeners(8888) failing completely
	if _, _, err := bindAuthListeners(0); err == nil {
		t.Fatal("expected bindAuthListeners(0) error")
	}
	if _, _, err := bindAuthListeners(8888); err == nil {
		t.Fatal("expected bindAuthListeners(8888) error")
	}

	// Non-TCP listener address
	listenTCP = func(context.Context, string, string) (net.Listener, error) {
		return &stubListener{addr: &net.UnixAddr{Name: "/tmp/x", Net: "unix"}, acceptErr: net.ErrClosed}, nil
	}
	if _, _, err := tryBindLoopbackPair(0); err == nil {
		t.Fatal("expected non-TCP error")
	}

	// IPv6 unavailable falls back to IPv4-only listener
	listenTCP = func(ctx context.Context, network, addr string) (net.Listener, error) {
		if strings.HasPrefix(addr, "[::1]") {
			return nil, syscall.EAFNOSUPPORT
		}
		return origListen(ctx, network, addr)
	}
	lns, _, err := tryBindLoopbackPair(0)
	if err != nil || len(lns) != 1 {
		t.Fatalf("IPv6 fallback = (%d, %v), want (1, nil)", len(lns), err)
	}
	_ = lns[0].Close()

	// Serve error -> errCh -> auth flow error (non-cancelled) AND cancelled
	listenTCP = func(_ context.Context, _, addr string) (net.Listener, error) {
		if strings.HasPrefix(addr, "[::1]") {
			return nil, syscall.EAFNOSUPPORT
		}
		return &stubListener{addr: &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 12345}, acceptErr: errors.New("accept boom")}, nil
	}
	openBrowser = func(string) error { return nil }
	if err := LoginWithContext(t.Context(), cfg, nil); err == nil || !strings.Contains(err.Error(), "auth flow error") {
		t.Fatalf("expected auth flow error, got %v", err)
	}

	// errCh with already-cancelled parentCtx -> ErrLoginCancelled:
	// post an invalid callback synchronously inside openBrowser so errCh is
	// buffered before select runs, then cancel parentCtx so both cases are ready.
	listenTCP = origListen
	for range 24 {
		cancelCtx, cancelFn := context.WithCancel(t.Context())
		openBrowser = func(loginURL string) error {
			u, _ := url.Parse(loginURL)
			state := u.Query().Get("state")
			req, _ := http.NewRequest(http.MethodPost, "http://"+u.Host+"/callback", strings.NewReader("{bad"))
			req.Header.Set(stateHeader, state)
			if resp, postErr := http.DefaultClient.Do(req); postErr == nil {
				_ = resp.Body.Close()
			}
			cancelFn()
			return nil
		}
		if err := LoginWithContext(cancelCtx, cfg, nil); !errors.Is(err, ErrLoginCancelled) {
			t.Fatalf("expected ErrLoginCancelled on errCh, got %v", err)
		}
	}

	// Restore real listener for timeout, fallback timer, and tokenCh save/cancel branches
	listenTCP = origListen
	loginTimeout = 40 * time.Millisecond
	fallbackDelay = 5 * time.Millisecond
	var fallbackLogged atomic.Bool
	openBrowser = func(string) error { return nil }
	err = LoginWithContext(t.Context(), cfg, func(msg string) {
		if strings.Contains(msg, "If your browser did not open") {
			fallbackLogged.Store(true)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}
	if !fallbackLogged.Load() {
		t.Fatal("expected fallback URL log message")
	}

	// tokenCh cases:
	loginTimeout = 5 * time.Second
	fallbackDelay = 5 * time.Second
	postToken := func(loginURL string) {
		u, _ := url.Parse(loginURL)
		state := u.Query().Get("state")
		cbURL := "http://" + u.Host + "/callback"
		req, _ := http.NewRequest(http.MethodPost, cbURL, strings.NewReader(`{"user_token":"tok-123"}`))
		req.Header.Set(stateHeader, state)
		resp, postErr := http.DefaultClient.Do(req)
		if postErr == nil {
			_ = resp.Body.Close()
		}
	}

	// 1) saveConfig returns error
	saveConfig = func(*config.Config, string) error { return errors.New("save boom") }
	openBrowser = func(u string) error {
		go postToken(u)
		return nil
	}
	if err := LoginWithContext(t.Context(), cfg, nil); err == nil || !strings.Contains(err.Error(), "saving config") {
		t.Fatalf("expected saving config error, got %v", err)
	}

	// 2) parentCtx cancelled during saveConfig -> clears user token and returns ErrLoginCancelled
	c2, cancel2 := context.WithCancel(t.Context())
	saveConfig = func(_ *config.Config, _ string) error {
		cancel2()
		return nil
	}
	if err := LoginWithContext(c2, cfg, nil); !errors.Is(err, ErrLoginCancelled) {
		t.Fatalf("expected ErrLoginCancelled after save, got %v", err)
	}

	// 3) parentCtx cancelled before select runs while tokenCh is already buffered:
	// calling postToken and cancel3 synchronously inside openBrowser makes both
	// tokenCh and ctx.Done() ready simultaneously when select is entered.
	saveConfig = origSave
	for range 24 {
		c3, cancel3 := context.WithCancel(t.Context())
		openBrowser = func(u string) error {
			postToken(u)
			cancel3()
			return nil
		}
		if err := LoginWithContext(c3, cfg, nil); !errors.Is(err, ErrLoginCancelled) {
			t.Fatalf("expected ErrLoginCancelled, got %v", err)
		}
	}

	// Logout save error
	saveConfig = func(*config.Config, string) error { return errors.New("logout save boom") }
	if err := Logout(cfg); err == nil {
		t.Fatal("expected Logout save error")
	}
	saveConfig = origSave

	// buildMux template execute error + full tokenCh default branch
	badTmpl := template.Must(template.New("x").Parse("hello {{.State}}"))
	tokCh := make(chan string, 1)
	tokCh <- "already-full"
	errCh := make(chan error, 1)
	mux := buildMux("dev", "st", badTmpl, tokCh, errCh)

	reqLoginPost := httptest.NewRequest(http.MethodPost, "/login?state=st", nil)
	recPost := httptest.NewRecorder()
	mux.ServeHTTP(recPost, reqLoginPost)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /login status = %d, want 405", recPost.Code)
	}

	reqLogin := httptest.NewRequest(http.MethodGet, "/login?state=st", nil)
	mux.ServeHTTP(&errResponseWriter{}, reqLogin)

	reqCB := httptest.NewRequest(http.MethodPost, "/callback", bytes.NewBufferString(`{"user_token":"second-tok"}`))
	reqCB.Header.Set(stateHeader, "st")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, reqCB)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback with full tokenCh status = %d, want 200", rec.Code)
	}
}

func TestValidateCoverageExtras(t *testing.T) {
	// probe invalid URL
	if res, sf := probe("://bad", "dev", "usr"); res != probeInconclusive || sf != "" {
		t.Fatalf("probe(bad url) = (%v, %q)", res, sf)
	}

	// DeveloperTokenExpiry edge cases
	if _, ok := DeveloperTokenExpiry(""); ok {
		t.Fatal("empty token should not have expiry")
	}
	if _, ok := DeveloperTokenExpiry(strings.Repeat("a", maxJWTSize+1)); ok {
		t.Fatal("oversized token should not have expiry")
	}
	if _, ok := DeveloperTokenExpiry("a.!!!.c"); ok {
		t.Fatal("invalid base64 payload should not have expiry")
	}
	noExp := "a." + base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"x"}`)) + ".c"
	if _, ok := DeveloperTokenExpiry(noExp); ok {
		t.Fatal("payload without exp should not have expiry")
	}
}
