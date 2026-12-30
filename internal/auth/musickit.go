package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	_ "embed"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/openurl"
)

//go:embed web/login.html
var loginHTML []byte

var loginTemplate = template.Must(template.New("login").Parse(string(loginHTML)))

// stateHeader carries the per-login state on the /callback request. A custom
// header also forces a CORS preflight, so a page on another origin cannot
// post a token to the callback even if it learns the port.
const stateHeader = "X-Vibez-State"

// maxCallbackBody bounds the /callback request body.
const maxCallbackBody = 64 << 10

// openBrowser opens the login URL; a variable so tests can capture the URL.
var (
	openBrowser   = openurl.Open
	loginTimeout  = 5 * time.Minute
	fallbackDelay = 4 * time.Second
	saveConfig    = func(cfg *config.Config, path string) error { return cfg.Save(path) }
	listenTCP     = func(ctx context.Context, network, addr string) (net.Listener, error) {
		var lc net.ListenConfig
		return lc.Listen(ctx, network, addr)
	}
)

type callbackPayload struct {
	UserToken string `json:"user_token"`
}

// ErrLoginCancelled indicates an active login flow was aborted (e.g. by :logout).
var ErrLoginCancelled = errors.New("login cancelled")

// Login starts the MusicKit auth flow: serves a local web page, opens the browser,
// waits for the user token, then saves it to config.
func Login(cfg *config.Config) error {
	return LoginWithLogger(cfg, func(msg string) {
		fmt.Println(msg)
	})
}

// LoginWithLogger behaves like Login but delivers human-readable status and
// fallback-URL messages to logf instead of writing directly to stdout. Callers
// running an interactive TUI pass a TUI-safe logger so stdout stays clean.
func LoginWithLogger(cfg *config.Config, logf func(string)) error {
	return LoginWithContext(context.Background(), cfg, logf)
}

// LoginWithContext behaves like LoginWithLogger and aborts the local callback
// server if parentCtx is cancelled (for example when :logout interrupts re-auth).
func LoginWithContext(parentCtx context.Context, cfg *config.Config, logf func(string)) error {
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	if logf == nil {
		logf = func(string) {}
	}
	if err := ResolveDeveloperToken(cfg); err != nil && cfg.DeveloperToken() == "" {
		return err
	}

	devTok := cfg.DeveloperToken()
	if devTok == "" {
		return errors.New(`apple developer token is not set.

To get one:
  1. Go to https://developer.apple.com/account/resources/authkeys/list
  2. Create a key with "MusicKit" capability
  3. Download the .p8 key file
  4. Run: go run ./scripts/gen-devtoken with the required env vars
  5. Set apple_developer_token in the vibez config file (see vibez --help for its platform path)`)
	}

	tokenCh := make(chan string, 1)
	errCh := make(chan error, 1)

	// state ties /login and /callback to this login attempt, so another
	// program or website cannot post a token of its own.
	state := rand.Text()
	mux := buildMux(devTok, state, loginTemplate, tokenCh, errCh)

	// Loopback only: the page carries the developer token and /callback
	// accepts a user token, neither of which belongs on the network.
	// "localhost" may resolve to ::1, so bind both families or move to a free
	// dual-stack port to prevent another local user from squatting ::1.
	listeners, port, err := bindAuthListeners(cfg.AuthPort)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           hostGuard(port, mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	for _, l := range listeners {
		go func() {
			if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				sendErr(errCh, err)
			}
		}()
	}

	loginURL := fmt.Sprintf("http://localhost:%d/login?state=%s", port, state)
	logf("Connecting to Apple Music — opening browser for login...")

	_ = openBrowser(loginURL) // intentional best-effort browser open

	ctx, cancel := context.WithTimeout(parentCtx, loginTimeout)
	defer cancel()

	// Print the fallback URL after a short delay only if Login is still waiting
	// so fast logins neither leak a goroutine nor emit messages after completion.
	fallbackTimer := time.NewTimer(fallbackDelay)
	defer fallbackTimer.Stop()
	go func() {
		select {
		case <-fallbackTimer.C:
			logf(fmt.Sprintf("If your browser did not open, visit: %s", loginURL))
		case <-ctx.Done():
		}
	}()

	shutdownSrv := func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	}

	select {
	case token := <-tokenCh:
		shutdownSrv()
		if parentCtx.Err() != nil {
			return ErrLoginCancelled
		}
		cfg.SetUserToken(token)
		if err := saveConfig(cfg, ""); err != nil {
			return fmt.Errorf("saving config: %w", err)
		}
		if parentCtx.Err() != nil {
			cfg.SetUserToken("")
			_ = saveConfig(cfg, "")
			return ErrLoginCancelled
		}
		logf("Apple Music connected successfully!")
		return nil
	case err := <-errCh:
		shutdownSrv()
		if parentCtx.Err() != nil {
			return ErrLoginCancelled
		}
		return fmt.Errorf("auth flow error: %w", err)
	case <-ctx.Done():
		shutdownSrv()
		if parentCtx.Err() != nil {
			return ErrLoginCancelled
		}
		return errors.New("auth timed out after 5 minutes")
	}
}

// Logout clears saved tokens from config.
func Logout(cfg *config.Config) error {
	cfg.SetUserToken("")
	if err := saveConfig(cfg, ""); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}
	fmt.Println("Logged out. Apple Music user token cleared.")
	return nil
}

// stateMatches reports whether got equals the login state, in constant time.
func stateMatches(want, got string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

// hostGuard refuses requests addressed to any host other than the loopback
// names on port, so a page elsewhere cannot reach the server through a DNS
// name rebound to 127.0.0.1.
func hostGuard(port int, next http.Handler) http.Handler {
	p := strconv.Itoa(port)
	allowed := []string{
		net.JoinHostPort("localhost", p),
		net.JoinHostPort("127.0.0.1", p),
		net.JoinHostPort("::1", p),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, a := range allowed {
			if strings.EqualFold(r.Host, a) {
				next.ServeHTTP(w, r)
				return
			}
		}
		http.NotFound(w, r)
	})
}

func sendErr(ch chan<- error, err error) {
	select {
	case ch <- err:
	default:
	}
}

func bindAuthListeners(port int) ([]net.Listener, int, error) {
	if listeners, boundPort, err := tryBindLoopbackPair(port); err == nil {
		return listeners, boundPort, nil
	} else if port == 0 {
		return nil, 0, err
	} else {
		// If IPv6 ::1 on the configured port is squatted by another process,
		// fall back to a fresh ephemeral port bound cleanly on both families.
		if listeners, boundPort, ephErr := tryBindLoopbackEphemeral(); ephErr == nil {
			return listeners, boundPort, nil
		}
		return nil, 0, err
	}
}

func tryBindLoopbackEphemeral() ([]net.Listener, int, error) {
	var lastErr error
	for range 8 {
		listeners, port, err := tryBindLoopbackPair(0)
		if err == nil {
			return listeners, port, nil
		}
		lastErr = err
	}
	return nil, 0, lastErr
}

func tryBindLoopbackPair(port int) ([]net.Listener, int, error) {
	addr4 := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	ln4, err := listenTCP(context.Background(), "tcp", addr4)
	if err != nil {
		return nil, 0, fmt.Errorf("starting auth server on %s: %w", addr4, err)
	}
	tcpAddr, ok := ln4.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln4.Close()
		return nil, 0, errors.New("unexpected non-TCP listener address")
	}
	boundPort := tcpAddr.Port
	addr6 := net.JoinHostPort("::1", strconv.Itoa(boundPort))
	ln6, err := listenTCP(context.Background(), "tcp", addr6)
	if err != nil {
		if isIPv6Unavailable(err) {
			return []net.Listener{ln4}, boundPort, nil
		}
		_ = ln4.Close()
		return nil, 0, fmt.Errorf("binding matching IPv6 loopback %s: %w", addr6, err)
	}
	return []net.Listener{ln4, ln6}, boundPort, nil
}

// buildMux constructs the HTTP mux for the auth flow. Extracted for testability.
// Both routes require state, which only the page opened by Login knows.
func buildMux(devToken, state string, tmpl *template.Template, tokenCh chan string, errCh chan error) *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !stateMatches(state, r.URL.Query().Get("state")) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		nonce := rand.Text()
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		// strict-origin strips the path and ?state= query from Referer while
		// still sending the origin to https://authorize.music.apple.com so the
		// popup's document.referrer check records the caller origin in
		// sessionStorage["ac"] for postMessage token delivery (see #182).
		h.Set("Referrer-Policy", "strict-origin")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'nonce-"+nonce+"'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		if err := tmpl.Execute(w, map[string]string{
			"DeveloperToken": devToken,
			"State":          state,
			"Nonce":          nonce,
		}); err != nil {
			http.Error(w, "template error", http.StatusInternalServerError)
		}
	})

	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// Checked before the body is read, and without touching errCh, so an
		// unauthenticated request can neither plant a token nor abort the login.
		if !stateMatches(state, r.Header.Get(stateHeader)) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		var payload callbackPayload
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCallbackBody)).Decode(&payload); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			sendErr(errCh, fmt.Errorf("decoding callback: %w", err))
			return
		}
		if !isPlausibleUserToken(payload.UserToken) {
			http.Error(w, "empty token", http.StatusBadRequest)
			sendErr(errCh, errors.New("received empty user token"))
			return
		}
		w.WriteHeader(http.StatusOK)
		select {
		case tokenCh <- payload.UserToken:
		default:
		}
	})

	return mux
}

func isPlausibleUserToken(tok string) bool {
	if tok == "" || strings.TrimSpace(tok) == "" {
		return false
	}
	for i := 0; i < len(tok); i++ {
		if tok[i] < 0x20 || tok[i] == 0x7f {
			return false
		}
	}
	return true
}
