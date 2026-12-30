//go:build linux || darwin || windows

package cmd

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/auth"
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/ipc"
	"github.com/simone-vibes/vibez/internal/notify"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/player/browserless"
	localPlayer "github.com/simone-vibes/vibez/internal/player/local"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/provider/apple"
	localProvider "github.com/simone-vibes/vibez/internal/provider/local"
	"github.com/simone-vibes/vibez/internal/tui"
	"github.com/simone-vibes/vibez/internal/updater"
)

type stubCloser struct{ closed bool }

func (s *stubCloser) Close() error { s.closed = true; return nil }

type stubSubPlayer struct{ ch chan player.State }

func (s *stubSubPlayer) Subscribe() <-chan player.State { return s.ch }

type stubLastfmAuth struct {
	token      string
	tokenErr   error
	session    string
	sessionErr error
}

func (s *stubLastfmAuth) GetToken() (string, error) { return s.token, s.tokenErr }
func (s *stubLastfmAuth) AuthorizeURL(token string) string {
	return "https://last.fm/auth?token=" + token
}
func (s *stubLastfmAuth) GetSession(string) (string, error) {
	return s.session, s.sessionErr
}

type noopModel struct{}

func (m noopModel) Init() tea.Cmd                       { return nil }
func (m noopModel) Update(tea.Msg) (tea.Model, tea.Cmd) { return m, nil }
func (m noopModel) View() tea.View                      { return tea.NewView("") }

type fakeTeaProgram struct {
	mu      sync.Mutex
	msgs    []tea.Msg
	onSend  func(tea.Msg)
	runFn   func() (tea.Model, error)
	quitted bool
}

func (f *fakeTeaProgram) Run() (tea.Model, error) {
	if f.runFn != nil {
		return f.runFn()
	}
	return nil, nil
}

func (f *fakeTeaProgram) Send(msg tea.Msg) {
	f.mu.Lock()
	f.msgs = append(f.msgs, msg)
	cb := f.onSend
	f.mu.Unlock()
	if cb != nil {
		cb(msg)
	}
}

func (f *fakeTeaProgram) Quit() {
	f.mu.Lock()
	f.quitted = true
	f.mu.Unlock()
}

func makeJWTWithExp(exp int64) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"ES256"}`))
	pay := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":%d}`, exp))
	return hdr + "." + pay + ".sig"
}

func TestVersionAndPlatformHelpers(t *testing.T) {
	versionCmd.Run(versionCmd, nil)
	if lbl := browserlessBackendLabel(256); !strings.Contains(lbl, "256 kbps") {
		t.Fatalf("browserlessBackendLabel = %q", lbl)
	}
	p := &browserless.Player{}
	setupBrowserlessPlatform(p, func(string) {})
	_ = p.Close()
}

func TestAuthCommandsCoverage(t *testing.T) {
	setIsolatedConfigEnv(t)
	origCfg := cfgFile
	origLogin := authLogin
	origLogout := authLogout
	origResolve := authResolveDeveloperToken
	origCheck := authCheckTokens
	t.Cleanup(func() {
		cfgFile = origCfg
		authLogin = origLogin
		authLogout = origLogout
		authResolveDeveloperToken = origResolve
		authCheckTokens = origCheck
	})

	// Bad config JSON for load errors
	badCfg := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(badCfg, []byte("{bad"), 0o600)
	cfgFile = badCfg
	if err := authLoginCmd.RunE(authLoginCmd, nil); err == nil {
		t.Fatal("expected auth login config error")
	}
	if err := authLogoutCmd.RunE(authLogoutCmd, nil); err == nil {
		t.Fatal("expected auth logout config error")
	}
	if err := authStatusCmd.RunE(authStatusCmd, nil); err == nil {
		t.Fatal("expected auth status config error")
	}

	goodCfg := filepath.Join(t.TempDir(), "config.json")
	cfgFile = goodCfg

	authLogin = func(*config.Config) error { return nil }
	authLogout = func(*config.Config) error { return nil }
	if err := authLoginCmd.RunE(authLoginCmd, nil); err != nil {
		t.Fatalf("auth login err: %v", err)
	}
	if err := authLogoutCmd.RunE(authLogoutCmd, nil); err != nil {
		t.Fatalf("auth logout err: %v", err)
	}

	authResolveDeveloperToken = func(*config.Config) error { return nil }

	// 1) Valid dev token, no user token
	c := &config.Config{AppleDeveloperToken: makeJWTWithExp(time.Now().Add(time.Hour).Unix())}
	_ = c.Save(goodCfg)
	if err := authStatusCmd.RunE(authStatusCmd, nil); err != nil {
		t.Fatalf("auth status (no user) err: %v", err)
	}

	// 2) Expired dev token + UserTokenRejected
	c.AppleDeveloperToken = makeJWTWithExp(time.Now().Add(-time.Hour).Unix())
	c.AppleUserToken = "usr"
	_ = c.Save(goodCfg)
	authCheckTokens = func(string, string) (auth.TokenStatus, string) { return auth.UserTokenRejected, "" }
	if err := authStatusCmd.RunE(authStatusCmd, nil); err != nil {
		t.Fatalf("auth status (user rejected) err: %v", err)
	}

	// 3) DeveloperTokenRejected
	authCheckTokens = func(string, string) (auth.TokenStatus, string) { return auth.DeveloperTokenRejected, "" }
	if err := authStatusCmd.RunE(authStatusCmd, nil); err != nil {
		t.Fatalf("auth status (dev rejected) err: %v", err)
	}

	// 4) TokensValid with new storefront
	authCheckTokens = func(string, string) (auth.TokenStatus, string) { return auth.TokensValid, "us" }
	if err := authStatusCmd.RunE(authStatusCmd, nil); err != nil {
		t.Fatalf("auth status (valid new sf) err: %v", err)
	}

	// 5) TokensValid with empty storefront -> auto-detected
	c.StoreFront = ""
	_ = c.Save(goodCfg)
	authCheckTokens = func(string, string) (auth.TokenStatus, string) { return auth.TokensValid, "" }
	if err := authStatusCmd.RunE(authStatusCmd, nil); err != nil {
		t.Fatalf("auth status (valid auto-detected) err: %v", err)
	}

	// 6) Unknown TokenStatus falls through switch
	authCheckTokens = func(string, string) (auth.TokenStatus, string) { return auth.TokenStatus(99), "" }
	if err := authStatusCmd.RunE(authStatusCmd, nil); err != nil {
		t.Fatalf("auth status (unknown status) err: %v", err)
	}
}

func TestLastfmCommandsAndScrobblerCoverage(t *testing.T) {
	setIsolatedConfigEnv(t)
	origCfg := cfgFile
	origOpen := openURL
	origStdin := cmdStdin
	origAuth := newLastfmAuth
	origSave := saveConfigFn
	t.Cleanup(func() {
		cfgFile = origCfg
		openURL = origOpen
		cmdStdin = origStdin
		newLastfmAuth = origAuth
		saveConfigFn = origSave
	})

	// Exercise default newLastfmAuth without making HTTP calls
	if cli := origAuth("k", "s"); cli == nil {
		t.Fatal("origAuth returned nil")
	}

	badCfg := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(badCfg, []byte("{bad"), 0o600)
	cfgFile = badCfg
	if err := lastfmLoginCmd.RunE(lastfmLoginCmd, nil); err == nil {
		t.Fatal("expected lastfm login load error")
	}
	if err := lastfmLogoutCmd.RunE(lastfmLogoutCmd, nil); err == nil {
		t.Fatal("expected lastfm logout load error")
	}
	if err := lastfmStatusCmd.RunE(lastfmStatusCmd, nil); err == nil {
		t.Fatal("expected lastfm status load error")
	}

	goodCfg := filepath.Join(t.TempDir(), "config.json")
	cfgFile = goodCfg

	// Missing API keys: login error & status unconfigured
	_ = (&config.Config{}).Save(goodCfg)
	if err := lastfmLoginCmd.RunE(lastfmLoginCmd, nil); err == nil {
		t.Fatal("expected missing API credentials error")
	}
	if err := lastfmStatusCmd.RunE(lastfmStatusCmd, nil); err != nil {
		t.Fatalf("lastfm status unconfigured err: %v", err)
	}

	// API keys present, no session: status not authenticated
	c := &config.Config{LastfmAPIKey: "k", LastfmAPISecret: "s"}
	_ = c.Save(goodCfg)
	if err := lastfmStatusCmd.RunE(lastfmStatusCmd, nil); err != nil {
		t.Fatalf("lastfm status unauth err: %v", err)
	}

	// Login: GetToken err, GetSession err, Save err, Success
	openURL = func(string) error { return nil }
	newLastfmAuth = func(string, string) lastfmAuthClient {
		return &stubLastfmAuth{tokenErr: errors.New("tok boom")}
	}
	if err := lastfmLoginCmd.RunE(lastfmLoginCmd, nil); err == nil {
		t.Fatal("expected GetToken error")
	}

	cmdStdin = strings.NewReader("\n")
	newLastfmAuth = func(string, string) lastfmAuthClient {
		return &stubLastfmAuth{token: "t1", sessionErr: errors.New("sess boom")}
	}
	if err := lastfmLoginCmd.RunE(lastfmLoginCmd, nil); err == nil {
		t.Fatal("expected GetSession error")
	}

	cmdStdin = strings.NewReader("\n")
	newLastfmAuth = func(string, string) lastfmAuthClient {
		return &stubLastfmAuth{token: "t1", session: "sk1"}
	}
	saveConfigFn = func(*config.Config, string) error { return errors.New("save boom") }
	if err := lastfmLoginCmd.RunE(lastfmLoginCmd, nil); err == nil {
		t.Fatal("expected login save error")
	}
	if err := lastfmLogoutCmd.RunE(lastfmLogoutCmd, nil); err == nil {
		t.Fatal("expected logout save error")
	}

	saveConfigFn = origSave
	cmdStdin = strings.NewReader("\n")
	if err := lastfmLoginCmd.RunE(lastfmLoginCmd, nil); err != nil {
		t.Fatalf("lastfm login success err: %v", err)
	}
	if err := lastfmStatusCmd.RunE(lastfmStatusCmd, nil); err != nil {
		t.Fatalf("lastfm status connected err: %v", err)
	}
	if err := lastfmLogoutCmd.RunE(lastfmLogoutCmd, nil); err != nil {
		t.Fatalf("lastfm logout success err: %v", err)
	}

	// startLastfmScrobbler: missing creds (no-op) + valid creds consuming 1 paused state
	startLastfmScrobbler(&config.Config{}, &stubSubPlayer{ch: make(chan player.State)}, nil)
	ch := make(chan player.State, 1)
	ch <- player.State{Playing: false}
	close(ch)
	startLastfmScrobbler(&config.Config{LastfmAPIKey: "k", LastfmAPISecret: "s", LastfmSessionKey: "sk"}, &stubSubPlayer{ch: ch}, func(string) {})
	time.Sleep(10 * time.Millisecond)
}

func TestDiscordNotifyPlayActivityAndMCPCoverage(t *testing.T) {
	origNoDiscord := noDiscord
	origDiscordStart := discordStart
	origNotifyFlag := desktopNotifications
	origNotifyStart := notifyStart
	origMCPFlag := mcpIPC
	origMCPSock := mcpSocket
	t.Cleanup(func() {
		noDiscord = origNoDiscord
		discordStart = origDiscordStart
		desktopNotifications = origNotifyFlag
		notifyStart = origNotifyStart
		mcpIPC = origMCPFlag
		mcpSocket = origMCPSock
	})

	// Discord: disabled, enabled with default clientID (real discordStart), enabled with custom clientID
	noDiscord = true
	stop := startDiscordRPC(&config.Config{}, &stubSubPlayer{ch: make(chan player.State)}, nil)
	stop()

	noDiscord = false
	chD := make(chan player.State)
	close(chD)
	stop = startDiscordRPC(&config.Config{}, &stubSubPlayer{ch: chD}, nil)
	stop()

	var gotID string
	discordStart = func(clientID string, _ interface{ Subscribe() <-chan player.State }, _ func(string)) closer {
		gotID = clientID
		return &stubCloser{}
	}
	stop = startDiscordRPC(&config.Config{DiscordClientID: "custom-id"}, &stubSubPlayer{ch: chD}, nil)
	stop()
	if gotID != "custom-id" {
		t.Fatalf("discord clientID = %q, want custom-id", gotID)
	}

	// Notify: disabled, enabled with real notifyStart (no playing track -> zero OS notification), and stubbed
	desktopNotifications = false
	stop = startDesktopNotifications(&config.Config{}, &stubSubPlayer{ch: chD}, "", nil)
	stop()

	desktopNotifications = true
	chN := make(chan player.State)
	stop = startDesktopNotifications(&config.Config{}, &stubSubPlayer{ch: chN}, "", nil)
	stop()
	close(chN)

	notifyStart = func(interface{ Subscribe() <-chan player.State }, notify.Options) closer { return &stubCloser{} }
	stop = startDesktopNotifications(&config.Config{}, &stubSubPlayer{ch: chD}, "", nil)
	stop()

	// PlayActivity: disabled + enabled (empty tokens -> no network call, covers creds callback!)
	f := false
	stop = startPlayActivity(&config.Config{ListeningHistory: &f}, &stubSubPlayer{ch: chD}, nil)
	stop()

	chPA := make(chan player.State, 1)
	chPA <- player.State{Playing: true, Track: &provider.Track{ID: "123", Title: "T", Artist: "A"}}
	close(chPA)
	var logDone sync.WaitGroup
	logDone.Add(1)
	var once sync.Once
	stop = startPlayActivity(&config.Config{}, &stubSubPlayer{ch: chPA}, func(string) {
		once.Do(logDone.Done)
	})
	logDone.Wait()
	stop()

	// MCP: disabled, start error (invalid socket path), and mcpCmd RunE (EOF stdin + closed reader error)
	mcpIPC = false
	stop, logLine := startControlIPC(&config.Config{}, nil, nil, nil)
	stop()
	if logLine != "" {
		t.Fatalf("disabled MCP log = %q", logLine)
	}
	mcpIPC = true
	mcpSocket = filepath.Join(t.TempDir(), "no-such-dir", "c.sock")
	stop, logLine = startControlIPC(&config.Config{}, nil, nil, nil)
	stop()
	if !strings.Contains(logLine, "failed to start") {
		t.Fatalf("bad socket MCP log = %q", logLine)
	}

	origOSStdin := os.Stdin
	origOSStdout := os.Stdout
	t.Cleanup(func() {
		os.Stdin = origOSStdin
		os.Stdout = origOSStdout
	})
	rEOF, wEOF, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = wEOF.Close()
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin = rEOF
	os.Stdout = wOut
	if err := mcpCmd.RunE(mcpCmd, nil); err != nil {
		t.Fatalf("mcpCmd EOF err: %v", err)
	}
	// Closed stdin causes read error -> exercises error return branch
	_ = rEOF.Close()
	if err := mcpCmd.RunE(mcpCmd, nil); err == nil {
		t.Fatal("expected mcpCmd closed-stdin error")
	}
	_ = wOut.Close()
	_ = rOut.Close()
}

func TestRootAndExecuteCoverage(t *testing.T) {
	setIsolatedConfigEnv(t)
	origExit := osExit
	origExecRoot := executeRoot
	origCfgFile := cfgFile
	origDebug := debug
	origDemo := demo
	origLocal := local
	origHybrid := hybrid
	origMusicDir := musicDir
	origMCP := mcpIPC
	origMCPSock := mcpSocket
	origNoDiscord := noDiscord
	origNotify := desktopNotifications
	origNotifyStart := notifyStart
	origDiscordStart := discordStart
	origCfgPath := configPathFn
	origCfgLoad := configLoadFn
	origSave := saveConfigFn
	origStdin := cmdStdin
	origLocalPlyr := newLocalPlayer
	origLocalTracks := getLocalTracks
	origTea := newTeaProgram
	origResolveAsync := authResolveDeveloperTokenAsy
	origFlow := runBrowserlessFlowFn
	t.Cleanup(func() {
		osExit = origExit
		executeRoot = origExecRoot
		cfgFile = origCfgFile
		debug = origDebug
		demo = origDemo
		local = origLocal
		hybrid = origHybrid
		musicDir = origMusicDir
		mcpIPC = origMCP
		mcpSocket = origMCPSock
		noDiscord = origNoDiscord
		desktopNotifications = origNotify
		notifyStart = origNotifyStart
		discordStart = origDiscordStart
		configPathFn = origCfgPath
		configLoadFn = origCfgLoad
		saveConfigFn = origSave
		cmdStdin = origStdin
		newLocalPlayer = origLocalPlyr
		getLocalTracks = origLocalTracks
		newTeaProgram = origTea
		authResolveDeveloperTokenAsy = origResolveAsync
		runBrowserlessFlowFn = origFlow
		rootCmd.SetArgs(nil)
	})

	// Exercise default newTeaProgram safely (no Run)
	if p := origTea(noopModel{}, tea.WithInput(nil), tea.WithOutput(io.Discard)); p == nil {
		t.Fatal("origTea returned nil")
	}

	// Execute() success via real rootCmd.Execute() ("version") & failure calling osExit(1)
	rootCmd.SetArgs([]string{"version"})
	var exitCode int
	osExit = func(code int) { exitCode = code }
	Execute()
	if exitCode != 0 {
		t.Fatalf("Execute(version) exited %d", exitCode)
	}
	executeRoot = func() error { return errors.New("cli boom") }
	Execute()
	if exitCode != 1 {
		t.Fatalf("Execute(err) exited %d, want 1", exitCode)
	}
	executeRoot = origExecRoot

	// Reset flags
	debug = true
	demo = false
	local = false
	hybrid = false
	musicDir = ""
	mcpIPC = false
	noDiscord = true
	desktopNotifications = false
	notifyStart = func(_ interface{ Subscribe() <-chan player.State }, opts notify.Options) closer {
		if opts.Log != nil {
			opts.Log("notify-log")
		}
		return &stubCloser{}
	}
	discordStart = func(_ string, _ interface{ Subscribe() <-chan player.State }, logFn func(string)) closer {
		if logFn != nil {
			logFn("discord-log")
		}
		return &stubCloser{}
	}

	// 1) configPathFn error
	configPathFn = func(string) (string, error) { return "", errors.New("path err") }
	if err := runTUI(rootCmd, nil); err == nil {
		t.Fatal("expected configPath error")
	}
	configPathFn = origCfgPath

	// 2) configLoadFn error
	configLoadFn = func(string) (*config.Config, error) { return nil, errors.New("load err") }
	if err := runTUI(rootCmd, nil); err == nil {
		t.Fatal("expected configLoad error")
	}
	configLoadFn = origCfgLoad

	// 3) invalid AudioBitrateKbps error
	cfgPath := filepath.Join(t.TempDir(), "cfg.json")
	cfgFile = cfgPath
	_ = (&config.Config{AudioQuality: "lossless"}).Save(cfgPath)
	if err := runTUI(rootCmd, nil); err == nil {
		t.Fatal("expected audio quality error")
	}

	// 4) --demo mode with invalid theme warning, !local musicDir save error, hybrid flag, MCP IPC enabled, notify enabled
	_ = (&config.Config{Theme: "nonexistent-custom-theme"}).Save(cfgPath)
	demo = true
	hybrid = true
	musicDir = t.TempDir()
	saveConfigFn = func(*config.Config, string) error { return errors.New("save err") }
	mcpIPC = true
	mcpSocket = testIPCEndpoint(t, "demo")
	desktopNotifications = true
	newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
		return &fakeTeaProgram{}
	}
	if err := runTUI(rootCmd, nil); err != nil {
		t.Fatalf("demo runTUI err: %v", err)
	}

	// Also exercise demo OnQueueChanged callback by firing IPC play_tracks or direct hook
	// Trigger via mcpSocket invalid path so ipcLog is non-empty too
	demo = false
	hybrid = false
	mcpIPC = false
	desktopNotifications = false

	// 5) --local mode error paths: empty stdin prompt, invalid music dir, localPlayer.New error, getLocalTracks error, success
	local = true
	musicDir = ""
	_ = (&config.Config{}).Save(cfgPath)
	cmdStdin = strings.NewReader("\n")
	if err := runTUI(rootCmd, nil); err == nil {
		t.Fatal("expected empty music dir prompt error")
	}

	// Non-existent dir via stdin prompt + save error in debug mode
	cmdStdin = strings.NewReader(filepath.Join(t.TempDir(), "missing") + "\n")
	if err := runTUI(rootCmd, nil); err == nil {
		t.Fatal("expected localProvider.New error")
	}

	// Valid dir via --music-dir flag + save error + localPlayer.New error
	validDir := t.TempDir()
	musicDir = validDir
	newLocalPlayer = func(logFn func(string)) (*localPlayer.Player, error) {
		if logFn != nil {
			logFn("lp-log")
		}
		return nil, errors.New("lp err")
	}
	if err := runTUI(rootCmd, nil); err == nil {
		t.Fatal("expected localPlayer.New error")
	}

	// Valid localPlayer (falls back to zero-value stub when CGO_ENABLED=0) + getLocalTracks error
	newLocalPlayer = func(logFn func(string)) (*localPlayer.Player, error) {
		p, err := origLocalPlyr(logFn)
		if err != nil {
			return &localPlayer.Player{}, nil
		}
		return p, nil
	}
	getLocalTracks = func(context.Context, provider.Provider) ([]provider.Track, error) {
		return nil, errors.New("tracks err")
	}
	if err := runTUI(rootCmd, nil); err == nil {
		t.Fatal("expected getLocalTracks error")
	}

	// Full --local success with IPC, Discord, Notify active
	getLocalTracks = origLocalTracks
	noDiscord = false
	desktopNotifications = true
	mcpIPC = true
	mcpSocket = testIPCEndpoint(t, "local")
	if err := runTUI(rootCmd, nil); err != nil {
		t.Fatalf("local runTUI success err: %v", err)
	}

	// Exercise demo & local OnQueueChanged callback when IPC server receives a queue change
	// by verifying runTUI with demo + real IPC server + queue_tracks call
	local = false
	demo = true
	musicDir = ""
	{
		sockPath := testIPCEndpoint(t, "cb1")
		mcpSocket = sockPath
		mcpIPC = true
		var gotSync bool
		newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
			fp := &fakeTeaProgram{}
			fp.onSend = func(msg tea.Msg) {
				if _, ok := msg.(tui.QueueSyncMsg); ok {
					gotSync = true
				}
			}
			fp.runFn = func() (tea.Model, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = sendTestIPCPlay(ctx, sockPath)
				return nil, nil
			}
			return fp
		}
		if err := runTUI(rootCmd, nil); err != nil {
			t.Fatalf("demo IPC callback err: %v", err)
		}
		if !gotSync {
			t.Fatal("expected QueueSyncMsg from demo IPC")
		}

		// Same for local OnQueueChanged
		demo = false
		local = true
		musicDir = validDir
		gotSync = false
		sockPath2 := testIPCEndpoint(t, "cb2")
		mcpSocket = sockPath2
		newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
			fp := &fakeTeaProgram{}
			fp.onSend = func(msg tea.Msg) {
				if _, ok := msg.(tui.QueueSyncMsg); ok {
					gotSync = true
				}
			}
			fp.runFn = func() (tea.Model, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = sendTestIPCQueue(ctx, sockPath2)
				return nil, nil
			}
			return fp
		}
		if err := runTUI(rootCmd, nil); err != nil {
			t.Fatalf("local IPC callback err: %v", err)
		}
		_ = gotSync
	}

	// 6) Apple / browserless branch in runTUI: tokenErr, empty devToken, success invoking onUserToken & onStorefront
	local = false
	demo = false
	musicDir = ""
	mcpIPC = false
	_ = (&config.Config{}).Save(cfgPath)

	closedCh := func() <-chan struct{} { ch := make(chan struct{}); close(ch); return ch }
	authResolveDeveloperTokenAsy = func(*config.Config) (<-chan struct{}, error) {
		return closedCh(), errors.New("broker boom")
	}
	if err := runTUI(rootCmd, nil); err == nil {
		t.Fatal("expected tokenErr")
	}

	authResolveDeveloperTokenAsy = func(*config.Config) (<-chan struct{}, error) {
		return closedCh(), nil
	}
	if err := runTUI(rootCmd, nil); err == nil {
		t.Fatal("expected empty devToken error")
	}

	// With devToken set -> reaches runBrowserlessFlowFn + invokes onUserToken and onStorefront (including save errors)
	_ = (&config.Config{AppleDeveloperToken: "aaa.bbb.ccc"}).Save(cfgPath)
	authResolveDeveloperTokenAsy = auth.ResolveDeveloperTokenAsync // populates BrokerLogs()
	saveConfigFn = func(*config.Config, string) error { return errors.New("save boom") }
	runBrowserlessFlowFn = func(_ *config.Config, _ tui.Options, onUserToken, onStorefront func(string), _ int) error {
		onUserToken("u1")
		onStorefront("")
		onStorefront("gb")
		return nil
	}
	if err := runTUI(rootCmd, nil); err != nil {
		t.Fatalf("browserless dispatch err: %v", err)
	}
}

func testIPCEndpoint(t *testing.T, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return fmt.Sprintf(`\\.\pipe\vibez-cmd-test-%d-%s-%d`, os.Getpid(), name, time.Now().UnixNano())
	}
	return filepath.Join(t.TempDir(), name+".sock")
}

func sendTestIPCPlay(ctx context.Context, sock string) error {
	_, err := ipc.NewClient(sock).PlayTracks(ctx, ipc.PlayTracksParams{TrackIDs: []string{"demo-1"}})
	return err
}

func sendTestIPCQueue(ctx context.Context, sock string) error {
	_, err := ipc.NewClient(sock).QueueTracks(ctx, ipc.QueueTracksParams{TrackIDs: []string{"x"}})
	return err
}

func TestBrowserlessFlowFullCoverage(t *testing.T) {
	setIsolatedConfigEnv(t)
	origCheckUpd := updaterCheckAndUpdate
	origUpdNow := updaterUpdateNow
	origAuthCheck := authCheckTokens
	origLoginCtx := authLoginWithContext
	origDevExp := authIsDeveloperTokenExpired
	origNewBL := newBrowserlessPlayer
	origRestart := restartProcessFn
	origTea := newTeaProgram
	origStartIPC := startControlIPCFn
	origStartNotify := startDesktopNotifyFn
	origDiscordStart := discordStart
	origNoDiscord := noDiscord
	origNewTUI := newBrowserlessTUI
	t.Cleanup(func() {
		updaterCheckAndUpdate = origCheckUpd
		updaterUpdateNow = origUpdNow
		authCheckTokens = origAuthCheck
		authLoginWithContext = origLoginCtx
		authIsDeveloperTokenExpired = origDevExp
		newBrowserlessPlayer = origNewBL
		restartProcessFn = origRestart
		newTeaProgram = origTea
		startControlIPCFn = origStartIPC
		startDesktopNotifyFn = origStartNotify
		discordStart = origDiscordStart
		noDiscord = origNoDiscord
		newBrowserlessTUI = origNewTUI
	})

	// 1. reauthCoordinator & hybridCoordinator edge cases not yet covered
	coord := &reauthCoordinator{cfg: &config.Config{}}
	// Double-check loggedOut after acquiring authCommitMu
	coord.authCommitMu.Lock()
	doneBegin := make(chan bool, 1)
	go func() {
		_, _, _, ok := coord.beginLogin(false, false)
		doneBegin <- ok
	}()
	// Wait until goroutine claims reauthInFlight and blocks on authCommitMu
	for !coord.reauthInFlight.Load() {
		time.Sleep(time.Millisecond)
	}
	coord.loggedOut.Store(true)
	coord.authCommitMu.Unlock()
	if <-doneBegin {
		t.Fatal("expected beginLogin false after double-check loggedOut")
	}
	if cmdNil := coord.prepareReauth(false, func(context.Context, uint64) {}); cmdNil != nil {
		t.Fatal("expected nil cmd from prepareReauth when logged out")
	}

	// startReauth hooks: login err -> onErr, commitLogin fail after login, nil onSuccess
	coord2 := &reauthCoordinator{cfg: &config.Config{}}
	var errGot error
	cmdErr := coord2.startReauth(true, reauthHooks{
		login: func(context.Context) error { return errors.New("login fail") },
		onErr: func(err error) { errGot = err },
	})
	cmdErr()
	if errGot == nil {
		t.Fatal("expected onErr called")
	}
	cmdAbort := coord2.startReauth(true, reauthHooks{
		login: func(context.Context) error {
			coord2.logout()
			return nil
		},
	})
	cmdAbort()

	// hybridCoordinator edge cases: nil sendMsg, cancelled ctx in emit, nil player attach, triggerScan with nil ctx, cancelled ctx during scan, scanFn nil default (using empty temp dir), nil matcher, emitProgressLog all phases
	hNil := &hybridCoordinator{}
	hNil.emit(tui.DebugLogMsg("x"))
	hNil.attachPlayer(nil)
	hNil.startStartupScan()

	cancelledCtx, cancelC := context.WithCancel(context.Background())
	cancelC()
	hCancel := &hybridCoordinator{cfg: &config.Config{HybridPlayback: true, MusicDir: t.TempDir()}, scanCtx: cancelledCtx, sendMsg: func(tea.Msg) {}}
	hCancel.emit(tui.DebugLogMsg("x"))
	if ok, _ := hCancel.triggerScan(); ok {
		t.Fatal("expected cancelled triggerScan false")
	}

	// triggerScan with nil scanCtx, default scanFn (real empty dir), and progress log all phases
	hDefault := &hybridCoordinator{
		cfg:     &config.Config{HybridPlayback: true, MusicDir: t.TempDir()},
		sendMsg: func(tea.Msg) {},
	}
	if ok, _ := hDefault.triggerScan(); !ok {
		t.Fatal("expected default triggerScan true")
	}
	hDefault.closeAndWait()
	if ok, _ := hDefault.triggerScan(); ok {
		t.Fatal("expected triggerScan false after closeAndWait")
	}

	// Scan cancelled inside scanFn
	ctx2, cancel2 := context.WithCancel(context.Background())
	hMidCancel := &hybridCoordinator{
		cfg:     &config.Config{HybridPlayback: true, MusicDir: t.TempDir()},
		scanCtx: ctx2,
		sendMsg: func(tea.Msg) {},
		scanFn: func(context.Context, string, func(localProvider.ScanProgress)) (*localProvider.Matcher, error) {
			cancel2()
			return nil, nil
		},
	}
	_, _ = hMidCancel.triggerScan()
	hMidCancel.closeAndWait()

	// emitProgressLog: ScanPhaseParseStart with TotalToParse==0 && Found==0, and TotalToParse==0 && Found>0
	hDefault.emitProgressLog("/dir", localProvider.ScanProgress{Phase: localProvider.ScanPhaseParseStart, TotalToParse: 0, Found: 0})
	hDefault.emitProgressLog("/dir", localProvider.ScanProgress{Phase: localProvider.ScanPhaseParseStart, TotalToParse: 0, Found: 3, Cached: 3})
	hDefault.emitProgressLog("/dir", localProvider.ScanProgress{Phase: localProvider.ScanPhaseParse, TotalToParse: 10, Parsed: 5})

	// 2. Full runBrowserlessFlow scenarios
	noDiscord = true
	startDesktopNotifyFn = func(*config.Config, interface{ Subscribe() <-chan player.State }, string, func(string)) func() {
		return func() {}
	}
	startControlIPCFn = func(_ *config.Config, _ provider.Provider, _ player.Player, onQ func([]provider.Track)) (func(), string) {
		if onQ != nil {
			onQ(nil)
		}
		return func() {}, "[mcp-ipc] stub"
	}

	// Scenario A: CheckAndUpdate installs update -> RestartMsg + restartProcess error
	updaterCheckAndUpdate = func(_ string, _ bool, logFn func(string)) string {
		logFn("updating...")
		return "/tmp/new-vibez"
	}
	restartProcessFn = func(string) error { return errors.New("exec failed") }
	newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
		gotRestart := make(chan struct{}, 1)
		return &fakeTeaProgram{
			onSend: func(msg tea.Msg) {
				if _, ok := msg.(tui.RestartMsg); ok {
					select {
					case gotRestart <- struct{}{}:
					default:
					}
				}
			},
			runFn: func() (tea.Model, error) {
				<-gotRestart
				return nil, nil
			},
		}
	}
	if err := runBrowserlessFlow(&config.Config{AppleDeveloperToken: "d"}, tui.Options{}, nil, nil, 256); err == nil || !strings.Contains(err.Error(), "restarting") {
		t.Fatalf("Scenario A err = %v", err)
	}

	// Scenario B: DeveloperTokenRejected -> UpdateNow OutcomeInstalled -> RestartMsg
	updaterCheckAndUpdate = func(string, bool, func(string)) string { return "" }
	authCheckTokens = func(string, string) (auth.TokenStatus, string) { return auth.DeveloperTokenRejected, "" }
	updaterUpdateNow = func(_ string, _ bool, logFn func(string)) updater.Result {
		logFn("updating now...")
		return updater.Result{Outcome: updater.OutcomeInstalled, Exe: "/tmp/new2"}
	}
	restartProcessFn = func(string) error { return nil }
	if err := runBrowserlessFlow(&config.Config{AppleDeveloperToken: "d", AppleUserToken: "u"}, tui.Options{}, nil, nil, 256); err != nil {
		t.Fatalf("Scenario B err = %v", err)
	}

	// Scenario C: DeveloperTokenRejected -> UpdateNow not installed (with Advice) -> browserless.New error
	updaterUpdateNow = func(string, bool, func(string)) updater.Result {
		return updater.Result{Outcome: updater.OutcomeDisabled}
	}
	newBrowserlessPlayer = func(_ *config.Config, _ *apple.AppleProvider, progress ...func(string)) (*browserless.Player, error) {
		for _, fn := range progress {
			fn("init...")
		}
		return nil, errors.New("cdm fail")
	}
	newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
		gotErr := make(chan struct{}, 1)
		return &fakeTeaProgram{
			onSend: func(msg tea.Msg) {
				if _, ok := msg.(tui.InitErrMsg); ok {
					select {
					case gotErr <- struct{}{}:
					default:
					}
				}
			},
			runFn: func() (tea.Model, error) {
				<-gotErr
				return nil, nil
			},
		}
	}
	if err := runBrowserlessFlow(&config.Config{AppleDeveloperToken: "d", AppleUserToken: "u"}, tui.Options{}, nil, nil, 256); err != nil {
		t.Fatalf("Scenario C err = %v", err)
	}

	// Scenario D: UserTokenRejected -> startup Login fails (non-cancelled error)
	authCheckTokens = func(string, string) (auth.TokenStatus, string) { return auth.UserTokenRejected, "" }
	authLoginWithContext = func(_ context.Context, _ *config.Config, logf func(string)) error {
		logf("opening auth...")
		return errors.New("auth boom")
	}
	if err := runBrowserlessFlow(&config.Config{AppleDeveloperToken: "d", AppleUserToken: "u"}, tui.Options{}, nil, nil, 256); err != nil {
		t.Fatalf("Scenario D err = %v", err)
	}

	// Scenario E: Non-optimistic TokensValid + HybridPlayback startup scan + OnReauth + OnSessionExpired (err then ok, synchronized!) + SaveQueue error
	var capturedOpts tui.Options
	newBrowserlessTUI = func(c *config.Config, p provider.Provider, pl player.Player, o tui.Options) *tui.Model {
		capturedOpts = o
		return origNewTUI(c, p, pl, o)
	}
	authCheckTokens = func(string, string) (auth.TokenStatus, string) { return auth.TokensValid, "us" }
	newBrowserlessPlayer = func(_ *config.Config, _ *apple.AppleProvider, progress ...func(string)) (*browserless.Player, error) {
		for _, fn := range progress {
			fn("starting...")
		}
		return &browserless.Player{}, nil
	}
	var loginCall int
	var loginMu sync.Mutex
	reauthErrDone := make(chan struct{}, 1)
	reauthOKDone := make(chan struct{}, 1)
	authLoginWithContext = func(_ context.Context, c *config.Config, logf func(string)) error {
		logf("reauth...")
		loginMu.Lock()
		n := loginCall
		loginCall++
		loginMu.Unlock()
		if n == 0 {
			return errors.New("reauth fail")
		}
		c.SetUserToken("u2")
		return nil
	}
	var gotSF string
	newTeaProgram = func(m tea.Model, _ ...tea.ProgramOption) teaProgram {
		ready := make(chan tui.EngineReadyMsg, 1)
		fp := &fakeTeaProgram{
			onSend: func(msg tea.Msg) {
				switch v := msg.(type) {
				case tui.EngineReadyMsg:
					select {
					case ready <- v:
					default:
					}
				case tui.InitErrMsg:
					select {
					case reauthErrDone <- struct{}{}:
					default:
					}
				case tui.SessionRestoredMsg:
					select {
					case reauthOKDone <- struct{}{}:
					default:
					}
				}
			},
		}
		fp.runFn = func() (tea.Model, error) {
			er := <-ready
			bl := er.Player.(*browserless.Player)

			// 1) First OnSessionExpired fails -> InitErrMsg
			bl.OnSessionExpired()
			<-reauthErrDone
			// Wait for finishLogin to clear reauthInFlight before next reauth
			time.Sleep(15 * time.Millisecond)

			// 2) Interactive OnReauth succeeds -> SessionRestoredMsg
			if cmd := capturedOpts.OnReauth(); cmd != nil {
				cmd()
			}
			<-reauthOKDone

			// 3) Return *tui.Model with queue tracks & blocking file at SessionsDir so SaveQueue() fails
			_ = bl.RestoreQueue(player.QueueSnapshot{Tracks: []provider.Track{{ID: "1", Title: "T"}}})
			tm := m.(*tui.Model)
			tm.Update(er)
			tm.Update(tui.QueueSyncMsg{Tracks: []provider.Track{{ID: "1", Title: "T"}}})
			return tm, nil
		}
		return fp
	}
	sessDirParent := t.TempDir()
	cfgEPath := filepath.Join(sessDirParent, "config.json")
	cfgE := &config.Config{
		AppleDeveloperToken: "d",
		AppleUserToken:      "u",
		HybridPlayback:      true,
		MusicDir:            t.TempDir(),
	}
	if err := cfgE.Save(cfgEPath); err != nil {
		t.Fatal(err)
	}
	// Put a regular file where SessionsDir() expects a directory so session.Save returns ENOTDIR.
	if err := os.WriteFile(cfgE.SessionsDir(), []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runBrowserlessFlow(cfgE, tui.Options{}, func(string) {}, func(sf string) { gotSF = sf }, 256); err != nil || gotSF != "us" {
		t.Fatalf("Scenario E = (%v, sf=%q)", err, gotSF)
	}

	// Scenario E2: Startup login cancelled via OnLogout right before commitLogin -> returns early
	authLoginWithContext = func(_ context.Context, _ *config.Config, _ func(string)) error {
		capturedOpts.OnLogout()
		return nil
	}
	newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
		return &fakeTeaProgram{
			runFn: func() (tea.Model, error) {
				time.Sleep(25 * time.Millisecond)
				return nil, nil
			},
		}
	}
	if err := runBrowserlessFlow(&config.Config{AppleDeveloperToken: "d"}, tui.Options{}, nil, nil, 256); err != nil {
		t.Fatalf("Scenario E2 err = %v", err)
	}

	// Scenario F: Startup login succeeds with empty initialStorefront -> CheckTokens -> onStorefront
	authLoginWithContext = func(_ context.Context, c *config.Config, _ func(string)) error {
		c.SetUserToken("u-fresh")
		return nil
	}
	newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
		ready := make(chan struct{}, 1)
		return &fakeTeaProgram{
			onSend: func(msg tea.Msg) {
				if _, ok := msg.(tui.EngineReadyMsg); ok {
					select {
					case ready <- struct{}{}:
					default:
					}
				}
			},
			runFn: func() (tea.Model, error) {
				<-ready
				return nil, nil
			},
		}
	}
	gotSF = ""
	if err := runBrowserlessFlow(&config.Config{AppleDeveloperToken: "d"}, tui.Options{}, func(string) {}, func(sf string) { gotSF = sf }, 256); err != nil || gotSF != "us" {
		t.Fatalf("Scenario F = (%v, sf=%q)", err, gotSF)
	}

	// Scenario G: Optimistic session branches (TokensValid, UserTokenRejected, DeveloperTokenRejected, loggedOut) + servicesClosed race + SaveQueue error
	authIsDeveloperTokenExpired = func(string) bool { return false }
	for _, st := range []auth.TokenStatus{auth.TokensValid, auth.UserTokenRejected, auth.DeveloperTokenRejected} {
		status := st
		checked := make(chan struct{}, 1)
		authCheckTokens = func(string, string) (auth.TokenStatus, string) {
			select {
			case checked <- struct{}{}:
			default:
			}
			return status, "jp"
		}
		authLoginWithContext = func(context.Context, *config.Config, func(string)) error { return auth.ErrLoginCancelled }
		newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
			ready := make(chan struct{}, 1)
			return &fakeTeaProgram{
				onSend: func(msg tea.Msg) {
					if _, ok := msg.(tui.EngineReadyMsg); ok {
						select {
						case ready <- struct{}{}:
						default:
						}
					}
				},
				runFn: func() (tea.Model, error) {
					<-ready
					<-checked
					time.Sleep(15 * time.Millisecond)
					return nil, nil
				},
			}
		}
		cfgG := &config.Config{AppleDeveloperToken: "d", AppleUserToken: "u", StoreFront: "us"}
		if err := runBrowserlessFlow(cfgG, tui.Options{}, func(string) {}, func(string) {}, 256); err != nil {
			t.Fatalf("Scenario G(%v) err = %v", status, err)
		}
	}

	// Scenario G2: Optimistic session early returns: loggedOut before check, empty uTok, loggedOut during check
	// 1) loggedOut before check (call OnLogout inside newBrowserlessPlayer)
	newBrowserlessPlayer = func(_ *config.Config, _ *apple.AppleProvider, _ ...func(string)) (*browserless.Player, error) {
		capturedOpts.OnLogout()
		return &browserless.Player{}, nil
	}
	newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
		ready := make(chan struct{}, 1)
		return &fakeTeaProgram{
			onSend: func(msg tea.Msg) {
				if _, ok := msg.(tui.EngineReadyMsg); ok {
					select {
					case ready <- struct{}{}:
					default:
					}
				}
			},
			runFn: func() (tea.Model, error) {
				<-ready
				time.Sleep(15 * time.Millisecond)
				return nil, nil
			},
		}
	}
	if err := runBrowserlessFlow(&config.Config{AppleDeveloperToken: "d", AppleUserToken: "u", StoreFront: "us"}, tui.Options{}, nil, nil, 256); err != nil {
		t.Fatalf("Scenario G2-1 err = %v", err)
	}

	// 2) empty uTok when optimistic goroutine reads GetAppleTokens
	newBrowserlessPlayer = func(c *config.Config, _ *apple.AppleProvider, _ ...func(string)) (*browserless.Player, error) {
		c.SetUserToken("")
		return &browserless.Player{}, nil
	}
	if err := runBrowserlessFlow(&config.Config{AppleDeveloperToken: "d", AppleUserToken: "u", StoreFront: "us"}, tui.Options{}, nil, nil, 256); err != nil {
		t.Fatalf("Scenario G2-2 err = %v", err)
	}

	// 3) loggedOut while authCheckTokens is executing
	newBrowserlessPlayer = func(_ *config.Config, _ *apple.AppleProvider, _ ...func(string)) (*browserless.Player, error) {
		return &browserless.Player{}, nil
	}
	checkedLogout := make(chan struct{}, 1)
	authCheckTokens = func(string, string) (auth.TokenStatus, string) {
		capturedOpts.OnLogout()
		select {
		case checkedLogout <- struct{}{}:
		default:
		}
		return auth.TokensValid, "fr"
	}
	newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
		ready := make(chan struct{}, 1)
		return &fakeTeaProgram{
			onSend: func(msg tea.Msg) {
				if _, ok := msg.(tui.EngineReadyMsg); ok {
					select {
					case ready <- struct{}{}:
					default:
					}
				}
			},
			runFn: func() (tea.Model, error) {
				<-ready
				<-checkedLogout
				time.Sleep(15 * time.Millisecond)
				return nil, nil
			},
		}
	}
	if err := runBrowserlessFlow(&config.Config{AppleDeveloperToken: "d", AppleUserToken: "u", StoreFront: "us"}, tui.Options{}, nil, nil, 256); err != nil {
		t.Fatalf("Scenario G2-3 err = %v", err)
	}

	// Scenario H: Program exits BEFORE init finishes -> exercises servicesClosed==true inside registerStop!
	gate := make(chan struct{})
	initDone := make(chan struct{})
	newBrowserlessPlayer = func(_ *config.Config, _ *apple.AppleProvider, _ ...func(string)) (*browserless.Player, error) {
		<-gate
		return &browserless.Player{}, nil
	}
	var cleanupAfterClose atomicBool
	startDesktopNotifyFn = func(*config.Config, interface{ Subscribe() <-chan player.State }, string, func(string)) func() {
		return func() {
			cleanupAfterClose.set()
			select {
			case <-initDone:
			default:
				close(initDone)
			}
		}
	}
	newTeaProgram = func(tea.Model, ...tea.ProgramOption) teaProgram {
		return &fakeTeaProgram{
			runFn: func() (tea.Model, error) {
				return nil, nil // exit immediately before init creates player
			},
		}
	}
	// Run with optimisticSession=false and empty userToken? Use non-optimistic valid token so it blocks in newBrowserlessPlayer
	authIsDeveloperTokenExpired = func(string) bool { return true }
	authCheckTokens = func(string, string) (auth.TokenStatus, string) { return auth.TokensValid, "us" }
	if err := runBrowserlessFlow(&config.Config{AppleDeveloperToken: "d", AppleUserToken: "u"}, tui.Options{}, nil, nil, 256); err != nil {
		t.Fatalf("Scenario H err = %v", err)
	}
	close(gate)
	select {
	case <-initDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for late-registered service cleanup")
	}
	if !cleanupAfterClose.get() {
		t.Fatal("expected late cleanup to run immediately")
	}
}

type atomicBool struct {
	mu sync.Mutex
	v  bool
}

func (a *atomicBool) set() {
	a.mu.Lock()
	a.v = true
	a.mu.Unlock()
}

func (a *atomicBool) get() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.v
}
