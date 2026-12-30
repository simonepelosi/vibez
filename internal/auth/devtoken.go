package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
)

// devToken is the Apple Music developer JWT injected at build time via -ldflags:
//
//	-X 'github.com/simone-vibes/vibez/internal/auth.devToken=<jwt>'
//
// When empty the user must set apple_developer_token in their config file or
// use a build configured with tokenURL.
var devToken string //nolint:gochecknoglobals // intentionally set via ldflags

// tokenURL and clientKey are injected at build time via -ldflags by release
// builds, which fetch a short-lived developer token from the vibez token
// broker instead of embedding one:
//
//	-X 'github.com/simone-vibes/vibez/internal/auth.tokenURL=https://…/v1/token'
//	-X 'github.com/simone-vibes/vibez/internal/auth.clientKey=<shared header value>'
//
// The token is not secret from whoever runs vibez (MusicKit JS needs it in the
// page); fetching it keeps the signing key off the binary, lets a leaked token
// expire within days and lets the Apple key rotate without a release.
var (
	tokenURL  string //nolint:gochecknoglobals // intentionally set via ldflags
	clientKey string //nolint:gochecknoglobals // intentionally set via ldflags
)

const (
	// refreshBefore is how close to expiry a cached token stops being reused
	// without trying the broker first. With a 7-day Worker TTL, refreshing at
	// 3 days guarantees every session starts with at least 3 days of token life.
	refreshBefore = 72 * time.Hour
	// fetchTimeout bounds a cold-start round trip when no valid cached token exists.
	fetchTimeout = 5 * time.Second
	// refreshTimeout bounds an opportunistic refresh when a valid cached token
	// is available to fall back on, keeping offline/slow-broker startup fast.
	refreshTimeout = 2 * time.Second
	// maxTokenResponse bounds the broker response body.
	maxTokenResponse = 8 << 10
	// maxFetchAttempts is the maximum number of attempts for cold-start broker requests.
	maxFetchAttempts = 3
	// maxJWTSize caps developer token size before splitting or templating.
	maxJWTSize = 4096
)

var (
	retryBackoff              = 300 * time.Millisecond //nolint:gochecknoglobals // modified in tests
	brokerLogsMu              sync.Mutex               //nolint:gochecknoglobals
	lastBrokerLogs            []string                 //nolint:gochecknoglobals
	httpNewRequestWithContext = http.NewRequestWithContext
	osUserCacheDir            = os.UserCacheDir
	readAllCache              = io.ReadAll
	jsonMarshal               = json.Marshal
	osCreateTemp              = os.CreateTemp
	fileChmod                 = (*os.File).Chmod
	fileWrite                 = (*os.File).Write
	fileClose                 = (*os.File).Close
	// brokerHTTPClient is shared across broker requests so retries and refreshes
	// reuse connections without following redirects (which must never carry clientKey).
	brokerHTTPClient = &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

const asyncRefreshMinMargin = 5 * time.Minute

func logBroker(msg string) {
	brokerLogsMu.Lock()
	defer brokerLogsMu.Unlock()
	lastBrokerLogs = append(lastBrokerLogs, msg)
}

func resetBrokerLogs() {
	brokerLogsMu.Lock()
	defer brokerLogsMu.Unlock()
	lastBrokerLogs = nil
}

// BrokerLogs returns a copy of the log messages produced during the most
// recent developer token resolution.
func BrokerLogs() []string {
	brokerLogsMu.Lock()
	defer brokerLogsMu.Unlock()
	out := make([]string, len(lastBrokerLogs))
	copy(out, lastBrokerLogs)
	return out
}

// ApplyEmbedded sets cfg.AppleDeveloperToken from the build-time embedded
// token, or from the token broker when the build points at one. The result
// always takes priority over any value in the config file, ensuring release
// binaries use the canonical token rather than a stale one.
//
// Failures are not reported here; callers that need the reason use
// ResolveDeveloperToken.
func ApplyEmbedded(cfg *config.Config) {
	_ = ResolveDeveloperToken(cfg)
}

func closedChan() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// ResolveDeveloperToken is ApplyEmbedded with the failure reason. A broker
// error is returned only when no usable token was found; a fetch that failed
// but left a still-valid cached token succeeds.
func ResolveDeveloperToken(cfg *config.Config) error {
	done, err := resolveDeveloperToken(cfg, false)
	<-done
	return err
}

// ResolveDeveloperTokenAsync resolves the developer token immediately when
// possible and, when a still-usable cached token is within the proactive
// refresh window (with at least 5 minutes left), returns it without blocking
// startup while refreshing the on-disk cache in a background goroutine.
// The returned channel closes once any background refresh finishes.
func ResolveDeveloperTokenAsync(cfg *config.Config) (<-chan struct{}, error) {
	return resolveDeveloperToken(cfg, true)
}

func resolveDeveloperToken(cfg *config.Config, allowAsyncRefresh bool) (<-chan struct{}, error) {
	resetBrokerLogs()
	if devToken != "" {
		logBroker("[broker] using build-time embedded developer token")
		cfg.SetRuntimeDeveloperToken(devToken)
		return closedChan(), nil
	}
	if tokenURL == "" {
		if cfg.DeveloperToken() != "" {
			logBroker("[broker] using developer token from config file")
		}
		return closedChan(), nil
	}
	tok, done, err := brokerTokenWithCallback(tokenURL, clientKey, cachePath(), time.Now(), allowAsyncRefresh, cfg.SetRuntimeDeveloperToken)
	if err != nil {
		if cfg.DeveloperToken() != "" {
			logBroker(fmt.Sprintf("[broker] falling back to configured apple_developer_token after broker error: %v", err))
		}
		return done, err
	}
	_ = tok
	return done, nil
}

type cachedToken struct {
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expires_at"`
}

func (c cachedToken) validFor(now time.Time, d time.Duration) bool {
	return isValidJWT(c.Token) && time.Unix(c.ExpiresAt, 0).After(now.Add(d))
}

// isValidJWT checks that tok is bounded in size and has three non-empty base64url
// segments. Because the developer token is rendered into login.html, restricting
// it to the base64url alphabet prevents template/JS injection.
func isValidJWT(tok string) bool {
	if len(tok) > maxJWTSize {
		return false
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			c := p[i]
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
				return false
			}
		}
	}
	return true
}

type nonRetryableError struct{ error }

func (e nonRetryableError) Unwrap() error { return e.error }

func isPermanentError(err error) bool {
	var nonRetryable nonRetryableError
	return errors.As(err, &nonRetryable)
}

// brokerToken returns a developer token from the on-disk cache when it has
// time left, otherwise from the broker. If the broker is unreachable it falls
// back to a cached token that has not yet expired.
func brokerToken(endpoint, key, cache string, now time.Time) (string, error) {
	tok, done, err := brokerTokenWithOptions(endpoint, key, cache, now, false)
	<-done
	return tok, err
}

func brokerTokenWithOptions(endpoint, key, cache string, now time.Time, allowAsyncRefresh bool) (string, <-chan struct{}, error) {
	return brokerTokenWithCallback(endpoint, key, cache, now, allowAsyncRefresh, nil)
}

func brokerTokenWithCallback(endpoint, key, cache string, now time.Time, allowAsyncRefresh bool, onToken func(string)) (string, <-chan struct{}, error) {
	cached, _ := readCache(cache)
	if cached.validFor(now, refreshBefore) {
		remaining := time.Unix(cached.ExpiresAt, 0).Sub(now).Round(time.Minute)
		logBroker(fmt.Sprintf("[broker] using cached developer token (valid for %v)", remaining))
		if onToken != nil {
			onToken(cached.Token)
		}
		return cached.Token, closedChan(), nil
	}

	if allowAsyncRefresh && cached.validFor(now, asyncRefreshMinMargin) {
		remaining := time.Unix(cached.ExpiresAt, 0).Sub(now).Round(time.Minute)
		logBroker(fmt.Sprintf("[broker] using cached developer token (valid for %v); refreshing in background", remaining))
		if onToken != nil {
			onToken(cached.Token)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			fetched, err := fetchTokenWithTimeout(endpoint, key, now, refreshTimeout)
			if err != nil {
				logBroker(fmt.Sprintf("[broker] background refresh failed: %v", err))
				return
			}
			_ = writeCache(cache, fetched)
			if onToken != nil {
				onToken(fetched.Token)
			}
			logBroker("[broker] background refresh updated developer token")
		}()
		return cached.Token, done, nil
	}

	safeEndpoint := sanitizeURLForLog(endpoint)
	hasFallback := cached.validFor(now, 0)
	if hasFallback {
		remaining := time.Unix(cached.ExpiresAt, 0).Sub(now).Round(time.Minute)
		logBroker(fmt.Sprintf("[broker] cached token expiring soon (%v remaining), fetching fresh token from %s", remaining, safeEndpoint))
	} else {
		logBroker(fmt.Sprintf("[broker] fetching fresh developer token from %s", safeEndpoint))
	}

	var (
		fetched cachedToken
		err     error
	)
	if hasFallback {
		// When a working cached token is available, make a single fast attempt
		// rather than blocking startup across multiple retries and backoffs.
		fetched, err = fetchTokenWithTimeout(endpoint, key, now, refreshTimeout)
		if err != nil {
			logBroker(fmt.Sprintf("[broker] refresh attempt failed: %v", err))
		}
	} else {
		fetched, err = fetchTokenWithRetry(endpoint, key, now)
	}
	if err == nil {
		validity := time.Unix(fetched.ExpiresAt, 0).Sub(now).Round(time.Minute)
		logBroker(fmt.Sprintf("[broker] fresh developer token received (valid for %v)", validity))
		_ = writeCache(cache, fetched)
		if onToken != nil {
			onToken(fetched.Token)
		}
		return fetched.Token, closedChan(), nil
	}

	if hasFallback {
		remaining := time.Unix(cached.ExpiresAt, 0).Sub(now).Round(time.Minute)
		logBroker(fmt.Sprintf("[broker] fetch failed, falling back to unexpired cached token (valid for %v)", remaining))
		if onToken != nil {
			onToken(cached.Token)
		}
		return cached.Token, closedChan(), nil
	}

	logBroker(fmt.Sprintf("[broker] all fetch attempts failed and no valid cache available: %v", err))
	return "", closedChan(), fmt.Errorf("fetching developer token from broker: %w", err)
}

func fetchTokenWithRetry(endpoint, key string, now time.Time) (cachedToken, error) {
	var lastErr error
	backoff := retryBackoff

	for attempt := 1; attempt <= maxFetchAttempts; attempt++ {
		tok, err := fetchToken(endpoint, key, now)
		if err == nil {
			return tok, nil
		}
		lastErr = err
		logBroker(fmt.Sprintf("[broker] attempt %d/%d failed: %v", attempt, maxFetchAttempts, err))

		if isPermanentError(err) || attempt == maxFetchAttempts {
			break
		}

		logBroker(fmt.Sprintf("[broker] retrying in %v...", backoff))
		time.Sleep(backoff)
		backoff *= 2
	}
	return cachedToken{}, lastErr
}

// fetchToken asks the broker for a token using the default cold-start timeout.
func fetchToken(endpoint, key string, now time.Time) (cachedToken, error) {
	return fetchTokenWithTimeout(endpoint, key, now, fetchTimeout)
}

// fetchTokenWithTimeout asks the broker for a token. The endpoint must be HTTPS,
// or HTTP on a loopback host so tests can use httptest. Redirects are refused:
// the client key must not follow a redirect to another host.
func fetchTokenWithTimeout(endpoint, key string, now time.Time, timeout time.Duration) (cachedToken, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return cachedToken{}, nonRetryableError{fmt.Errorf("token url: %w", err)}
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname())) {
		return cachedToken{}, nonRetryableError{errors.New("token url must be https")}
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := httpNewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return cachedToken{}, err
	}
	req.Header.Set("X-Vibez-Client", key)
	req.Header.Set("Accept", "application/json")

	resp, err := brokerHTTPClient.Do(req)
	if err != nil {
		return cachedToken{}, redactURLError(err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
		return cachedToken{}, nonRetryableError{fmt.Errorf("token broker returned %s", resp.Status)}
	}
	if resp.StatusCode != http.StatusOK {
		return cachedToken{}, fmt.Errorf("token broker returned %s", resp.Status)
	}

	var out struct {
		Token     string `json:"token"`
		ExpiresAt int64  `json:"expires_at"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxTokenResponse)).Decode(&out); err != nil {
		return cachedToken{}, fmt.Errorf("token broker response: %w", err)
	}
	if !isValidJWT(out.Token) {
		return cachedToken{}, nonRetryableError{errors.New("token broker returned a malformed token")}
	}
	if !time.Unix(out.ExpiresAt, 0).After(now) {
		return cachedToken{}, nonRetryableError{errors.New("token broker returned an expired token")}
	}
	return cachedToken{Token: out.Token, ExpiresAt: out.ExpiresAt}, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// cachePath is where the fetched token is kept between runs, or "" when the
// platform has no user cache directory.
func cachePath() string {
	d, err := osUserCacheDir()
	if err != nil || d == "" {
		return ""
	}
	return filepath.Join(d, "vibez", "devtoken.json")
}

func sanitizeURLForLog(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "<invalid-url>"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

func redactURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return &url.Error{Op: ue.Op, URL: sanitizeURLForLog(ue.URL), Err: ue.Err}
	}
	return err
}

func readCache(path string) (cachedToken, error) {
	var c cachedToken
	if path == "" {
		return c, errors.New("no cache dir")
	}
	f, err := os.Open(path) //nolint:gosec // G304: fixed path under the user cache dir
	if err != nil {
		return c, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return c, errors.New("invalid cache file")
	}
	b, err := readAllCache(io.LimitReader(f, maxTokenResponse))
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

func writeCache(path string, c cachedToken) error {
	if path == "" {
		return errors.New("no cache dir")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := jsonMarshal(c)
	if err != nil {
		return err
	}
	f, err := osCreateTemp(dir, "devtoken-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()

	if err := fileChmod(f, 0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := fileWrite(f, b); err != nil {
		_ = f.Close()
		return err
	}
	if err := fileClose(f); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
