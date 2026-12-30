package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/simone-vibes/vibez/internal/audioquality"
)

var (
	saveMu sync.Mutex

	runtimeGOOS      = runtime.GOOS
	userConfigDir    = os.UserConfigDir
	userHomeDir      = os.UserHomeDir
	createTempConfig = func(dir, pattern string) (tempConfigFile, error) {
		return os.CreateTemp(dir, pattern)
	}
	renameConfig = os.Rename
)

type tempConfigFile interface {
	Name() string
	Chmod(os.FileMode) error
	Write([]byte) (int, error)
	Sync() error
	Close() error
}

type Config struct {
	// path remembers where this config was loaded from. It is deliberately not
	// serialized; it only ensures that Save("") persists back to the selected
	// --config file instead of silently falling back to the default profile.
	path    string
	tokenMu sync.RWMutex
	stateMu sync.RWMutex

	// Runtime-injected credentials (embedded via ldflags or fetched from a token
	// broker) and the values read from disk, so Save() never writes ephemeral or
	// build-embedded secrets into config.json.
	runtimeAppleDevToken string
	diskAppleDevToken    string
	runtimeLastfmKey     string
	runtimeLastfmSecret  string
	diskLastfmKey        string
	diskLastfmSecret     string

	AppleDeveloperToken string `json:"apple_developer_token"`
	AppleUserToken      string `json:"apple_user_token"`
	AppleKeyID          string `json:"apple_key_id"`
	AppleTeamID         string `json:"apple_team_id"`
	StoreFront          string `json:"storefront"`
	AuthPort            int    `json:"auth_port"`
	Provider            string `json:"provider"`
	Theme               string `json:"theme"`
	AudioQuality        string `json:"audio_quality,omitempty"`
	// Volume is the last user-set playback volume (0.0–1.0). nil means
	// "not yet saved" and the player default (1.0) is used on startup.
	Volume *float64 `json:"volume,omitempty"`
	// Last.fm scrobbling. LastfmAPIKey and LastfmAPISecret are typically
	// embedded in the binary at build time via ldflags; set them manually here
	// only when building from source without the embedded keys.
	LastfmAPIKey     string `json:"lastfm_api_key,omitempty"`
	LastfmAPISecret  string `json:"lastfm_api_secret,omitempty"`
	LastfmSessionKey string `json:"lastfm_session_key,omitempty"`
	// EQBands stores the last saved 10-band equalizer settings. nil means flat.
	EQBands []EQBand `json:"eq_bands,omitempty"`
	// WSL enables audio tuning workarounds for WSL2 environments where Hyper-V
	// scheduler jitter causes audio underruns with default Chrome buffer sizes.
	WSL bool `json:"wsl,omitempty"`
	// AlbumArt starts the now-playing panel in the album-art view (the :art
	// command toggles it at runtime and persists the choice here).
	AlbumArt bool `json:"album_art,omitempty"`
	// ReducedMotion disables continuous 10 Hz glow animations during steady
	// playback to reduce TUI wakeups and CPU usage on battery-powered devices.
	ReducedMotion bool `json:"reduced_motion,omitempty"`
	// DesktopNotifications enables standalone OS toast notifications on track
	// transitions (opt-in, independent of MPRIS/SMTC media widgets).
	DesktopNotifications bool `json:"desktop_notifications,omitempty"`
	// MusicDir is the local directory to scan for audio files
	// Supports MP3, FLAC, M4A. Scanned recursively.
	MusicDir string `json:"music_dir,omitempty"`
	// HybridPlayback substitutes matching lossless files from MusicDir for
	// tracks in Apple Music queues. Off by default.
	HybridPlayback bool `json:"hybrid_playback,omitempty"`
	// DiscordRPC enables Discord Rich Presence (defaults to true).
	DiscordRPC *bool `json:"discord_rpc,omitempty"`
	// DiscordClientID overrides the default Discord application client ID.
	DiscordClientID string `json:"discord_client_id,omitempty"`
	// ListeningHistory reports plays to Apple Music so they appear in Recently
	// Played and shape recommendations (defaults to true; #298).
	ListeningHistory *bool `json:"listening_history,omitempty"`
	// DiscoveryLastfm enables querying Last.fm's public similarity/tag API
	// during Discovery Mode using the embedded/configured Last.fm API key
	// (defaults to true; never used in --local or --demo modes).
	DiscoveryLastfm *bool `json:"discovery_lastfm,omitempty"`
	// MCPIPC enables the opt-in local authenticated control socket/named pipe
	// used by `vibez mcp` so external AI agents can control a running instance.
	MCPIPC bool `json:"mcp_ipc,omitempty"`
	// VibeBackend selects the Vibe Mode planner backend ("auto", "ollama",
	// "lmstudio", "llamacpp", "apple-fm", "openai", CLI/ACP agents, or "keyword").
	// Defaults to "auto" (prefers local on-device runtimes and falls back to KeywordAgent).
	VibeBackend string `json:"vibe_backend,omitempty"`
	// VibeACP enables warm idle-reaped ACP (Agent Client Protocol) sessions
	// when VibeBackend selects an ACP-capable CLI agent ("gemini", "opencode").
	VibeACP bool `json:"vibe_acp,omitempty"`
	// VibePrivacy controls whether "auto" stays strictly on-device
	// ("local-only", default) or may use external/cloud backends ("auto").
	VibePrivacy string `json:"vibe_privacy,omitempty"`
	// VibeModel optionally pins the model name used by the Vibe planner.
	VibeModel string `json:"vibe_model,omitempty"`
	// VibeEndpoint optionally overrides the local HTTP runtime base URL
	// (e.g. "http://127.0.0.1:11434" or "http://127.0.0.1:8080/v1").
	VibeEndpoint string `json:"vibe_endpoint,omitempty"`
	// VibeTimeout optionally overrides how long Vibe Mode waits for the AI
	// planner to return a plan (e.g. "30s", "1m", or "45" for seconds).
	// Unset or invalid values fall back to the planner default (30s).
	VibeTimeout string `json:"vibe_timeout,omitempty"`
}

// VibePlanTimeout parses VibeTimeout as a Go duration or a positive number of
// seconds, returning 0 when unset or invalid so callers fall back to default.
func (c *Config) VibePlanTimeout() time.Duration {
	if c == nil {
		return 0
	}
	c.stateMu.RLock()
	raw := strings.TrimSpace(c.VibeTimeout)
	c.stateMu.RUnlock()
	if raw == "" {
		return 0
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return 0
}

type EQBand struct {
	Frequency float64 `json:"frequency"`
	Q         float64 `json:"q"`
	Gain      float64 `json:"gain"`
}

// Storefront returns the configured Apple Music storefront ID safely.
func (c *Config) Storefront() string {
	if c == nil {
		return ""
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.StoreFront
}

// SetStorefront updates the Apple Music storefront ID safely.
func (c *Config) SetStorefront(sf string) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.StoreFront = sf
	c.stateMu.Unlock()
}

// GetAlbumArt returns whether album-art view is enabled safely.
func (c *Config) GetAlbumArt() bool {
	if c == nil {
		return false
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.AlbumArt
}

// SetAlbumArt updates the album-art view flag safely.
func (c *Config) SetAlbumArt(on bool) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.AlbumArt = on
	c.stateMu.Unlock()
}

// GetReducedMotion returns whether reduced-motion mode is enabled safely.
func (c *Config) GetReducedMotion() bool {
	if c == nil {
		return false
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.ReducedMotion
}

// SetReducedMotion updates the reduced-motion flag safely.
func (c *Config) SetReducedMotion(on bool) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.ReducedMotion = on
	c.stateMu.Unlock()
}

// DesktopNotificationsEnabled reports whether standalone desktop track-change
// notifications are enabled in config.
func (c *Config) DesktopNotificationsEnabled() bool {
	if c == nil {
		return false
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.DesktopNotifications
}

// GetEQBands returns a detached copy of the saved equalizer bands safely.
func (c *Config) GetEQBands() []EQBand {
	if c == nil {
		return nil
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return slices.Clone(c.EQBands)
}

// SetEQBands replaces the saved equalizer bands safely.
func (c *Config) SetEQBands(bands []EQBand) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.EQBands = slices.Clone(bands)
	c.stateMu.Unlock()
}

// VibeConfig returns the configured Vibe backend and model safely.
func (c *Config) VibeConfig() (backend, model string) {
	if c == nil {
		return "", ""
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.VibeBackend, c.VibeModel
}

// SetVibeConfig updates the configured Vibe backend and model safely.
func (c *Config) SetVibeConfig(backend, model string) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.VibeBackend = backend
	c.VibeModel = model
	c.stateMu.Unlock()
}

// VibeACPEnabled reports whether warm ACP sessions are enabled for compatible
// Vibe CLI backends.
func (c *Config) VibeACPEnabled() bool {
	if c == nil {
		return false
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.VibeACP
}

// GetVibeEndpoint returns the configured Vibe endpoint safely.
func (c *Config) GetVibeEndpoint() string {
	if c == nil {
		return ""
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.VibeEndpoint
}

// HasVolume reports whether a playback volume preference is saved.
func (c *Config) HasVolume() bool {
	if c == nil {
		return false
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.Volume != nil
}

// VolumeOrDefault returns the saved volume, or 1.0 if none has been stored yet.
func (c *Config) VolumeOrDefault() float64 {
	if c == nil {
		return 1.0
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.Volume != nil {
		return *c.Volume
	}
	return 1.0
}

// DiscordRPCEnabled reports whether Discord Rich Presence is enabled (default true).
func (c *Config) DiscordRPCEnabled() bool {
	if c == nil {
		return true
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.DiscordRPC != nil {
		return *c.DiscordRPC
	}
	return true
}

// ListeningHistoryEnabled reports whether plays are reported to Apple Music
// (default true).
func (c *Config) ListeningHistoryEnabled() bool {
	if c == nil {
		return true
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.ListeningHistory != nil {
		return *c.ListeningHistory
	}
	return true
}

// DiscoveryLastfmEnabled reports whether Discovery Mode may query Last.fm's
// public read-only similarity endpoints (default true).
func (c *Config) DiscoveryLastfmEnabled() bool {
	if c == nil {
		return true
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.DiscoveryLastfm != nil {
		return *c.DiscoveryLastfm
	}
	return true
}

// MCPIPCEnabled reports whether the opt-in local MCP control IPC server is enabled.
func (c *Config) MCPIPCEnabled() bool {
	if c == nil {
		return false
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.MCPIPC
}

// SetVolume updates the in-memory volume field. Call Save to persist it.
func (c *Config) SetVolume(v float64) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.Volume = &v
	c.stateMu.Unlock()
}

// IsVibeLocalOnly reports whether vibe_privacy explicitly restricts Vibe Mode
// to on-device runtimes with external CLI agents disabled.
func (c *Config) IsVibeLocalOnly() bool {
	if c == nil {
		return false
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return strings.EqualFold(strings.TrimSpace(c.VibePrivacy), "local-only")
}

// HybridPlaybackEnabled reports whether hybrid local lossless playback is active.
func (c *Config) HybridPlaybackEnabled() bool {
	if c == nil {
		return false
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.HybridPlayback
}

// GetMusicDir returns the configured local music directory safely.
func (c *Config) GetMusicDir() string {
	if c == nil {
		return ""
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.MusicDir
}

// DeveloperToken returns the configured or runtime Apple developer token safely.
func (c *Config) DeveloperToken() string {
	if c == nil {
		return ""
	}
	c.tokenMu.RLock()
	defer c.tokenMu.RUnlock()
	return c.AppleDeveloperToken
}

// UserToken returns the saved Apple Music user token safely.
func (c *Config) UserToken() string {
	if c == nil {
		return ""
	}
	c.tokenMu.RLock()
	defer c.tokenMu.RUnlock()
	return c.AppleUserToken
}

// GetAppleTokens returns both the developer token and user token atomically.
func (c *Config) GetAppleTokens() (devToken, userToken string) {
	if c == nil {
		return "", ""
	}
	c.tokenMu.RLock()
	defer c.tokenMu.RUnlock()
	return c.AppleDeveloperToken, c.AppleUserToken
}

// SetUserToken updates the Apple Music user token in memory safely.
func (c *Config) SetUserToken(tok string) {
	if c == nil {
		return
	}
	c.tokenMu.Lock()
	c.AppleUserToken = tok
	c.tokenMu.Unlock()
}

// SetRuntimeDeveloperToken stores an embedded or broker-fetched developer
// token in memory so subsequent Save calls do not persist it into config.json.
func (c *Config) SetRuntimeDeveloperToken(tok string) {
	if tok == "" {
		return
	}
	c.tokenMu.Lock()
	c.AppleDeveloperToken = tok
	c.runtimeAppleDevToken = tok
	c.tokenMu.Unlock()
}

// SetRuntimeLastfmCredentials stores build-time Last.fm credentials in memory
// so subsequent Save calls do not persist them into config.json.
func (c *Config) SetRuntimeLastfmCredentials(apiKey, apiSecret string) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if apiKey != "" {
		c.LastfmAPIKey = apiKey
		c.runtimeLastfmKey = apiKey
	}
	if apiSecret != "" {
		c.LastfmAPISecret = apiSecret
		c.runtimeLastfmSecret = apiSecret
	}
}

// GetLastfmAPIKey returns the configured or build-embedded Last.fm API key safely.
func (c *Config) GetLastfmAPIKey() string {
	if c == nil {
		return ""
	}
	c.tokenMu.RLock()
	defer c.tokenMu.RUnlock()
	return c.LastfmAPIKey
}

func (c *Config) forPersistence() *Config {
	c.tokenMu.RLock()
	defer c.tokenMu.RUnlock()
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	var volCopy *float64
	if c.Volume != nil {
		v := *c.Volume
		volCopy = &v
	}
	var discordCopy *bool
	if c.DiscordRPC != nil {
		b := *c.DiscordRPC
		discordCopy = &b
	}
	var historyCopy *bool
	if c.ListeningHistory != nil {
		b := *c.ListeningHistory
		historyCopy = &b
	}
	var discoveryLastfmCopy *bool
	if c.DiscoveryLastfm != nil {
		b := *c.DiscoveryLastfm
		discoveryLastfmCopy = &b
	}
	out := &Config{
		AppleDeveloperToken:  c.AppleDeveloperToken,
		AppleUserToken:       c.AppleUserToken,
		AppleKeyID:           c.AppleKeyID,
		AppleTeamID:          c.AppleTeamID,
		StoreFront:           c.StoreFront,
		AuthPort:             c.AuthPort,
		Provider:             c.Provider,
		Theme:                c.Theme,
		AudioQuality:         c.AudioQuality,
		Volume:               volCopy,
		LastfmAPIKey:         c.LastfmAPIKey,
		LastfmAPISecret:      c.LastfmAPISecret,
		LastfmSessionKey:     c.LastfmSessionKey,
		EQBands:              slices.Clone(c.EQBands),
		WSL:                  c.WSL,
		AlbumArt:             c.AlbumArt,
		DesktopNotifications: c.DesktopNotifications,
		MusicDir:             c.MusicDir,
		HybridPlayback:       c.HybridPlayback,
		DiscordRPC:           discordCopy,
		DiscordClientID:      c.DiscordClientID,
		ListeningHistory:     historyCopy,
		DiscoveryLastfm:      discoveryLastfmCopy,
		MCPIPC:               c.MCPIPC,
		VibeBackend:          c.VibeBackend,
		VibeACP:              c.VibeACP,
		VibePrivacy:          c.VibePrivacy,
		VibeModel:            c.VibeModel,
		VibeEndpoint:         c.VibeEndpoint,
		VibeTimeout:          c.VibeTimeout,
	}
	if c.runtimeAppleDevToken != "" && c.AppleDeveloperToken == c.runtimeAppleDevToken {
		out.AppleDeveloperToken = c.diskAppleDevToken
	}
	if c.runtimeLastfmKey != "" && c.LastfmAPIKey == c.runtimeLastfmKey {
		out.LastfmAPIKey = c.diskLastfmKey
	}
	if c.runtimeLastfmSecret != "" && c.LastfmAPISecret == c.runtimeLastfmSecret {
		out.LastfmAPISecret = c.diskLastfmSecret
	}
	return out
}

func defaults() *Config {
	return &Config{
		AuthPort:     7777,
		Provider:     "apple",
		Theme:        "default",
		AudioQuality: "high",
	}
}

func (c *Config) AudioBitrateKbps() (int, error) {
	if c == nil {
		return audioquality.Parse("")
	}
	c.stateMu.RLock()
	q := c.AudioQuality
	c.stateMu.RUnlock()
	return audioquality.Parse(q)
}

func (c *Config) SetAudioBitrate(kbps int) error {
	value, err := audioquality.ConfigValue(kbps)
	if err != nil {
		return err
	}
	c.stateMu.Lock()
	c.AudioQuality = value
	c.stateMu.Unlock()
	return nil
}

func ConfigPath(override string) (string, error) {
	if override != "" {
		return override, nil
	}
	if runtimeGOOS == "windows" {
		dir, err := userConfigDir()
		if err != nil {
			return "", fmt.Errorf("could not determine config directory: %w", err)
		}
		return filepath.Join(dir, "vibez", "config.json"), nil
	}
	home, err := userHomeDir()
	if err != nil {
		return "", fmt.Errorf("could not determine home directory: %w", err)
	}
	return filepath.Join(home, ".config", "vibez", "config.json"), nil
}

// SessionsDir returns the directory saved sessions are kept in: next to the
// config file in use, or "" when the config was not loaded from or saved to one.
func (c *Config) SessionsDir() string {
	if c == nil {
		return ""
	}
	saveMu.Lock()
	defer saveMu.Unlock()
	if c.path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(c.path), "sessions")
}

func Load(override string) (*Config, error) {
	path, err := ConfigPath(override)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(path) //nolint:gosec // path comes from user config, not external input
	if os.IsNotExist(err) {
		cfg := defaults()
		cfg.path = path
		if saveErr := cfg.save(path); saveErr != nil {
			return nil, fmt.Errorf("creating default config: %w", saveErr)
		}
		fmt.Printf("Created default config at %s\n", path)
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}

	ensurePrivatePermissions(path)

	cfg := defaults()
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	cfg.path = path
	cfg.diskAppleDevToken = cfg.AppleDeveloperToken
	cfg.diskLastfmKey = cfg.LastfmAPIKey
	cfg.diskLastfmSecret = cfg.LastfmAPISecret
	cfg.normalize()
	return cfg, nil
}

// normalize replaces zero values with defaults so that an existing config file
// with missing or empty fields still behaves correctly.
func (c *Config) normalize() {
	if c.AuthPort == 0 {
		c.AuthPort = 7777
	}
	if c.Provider == "" {
		c.Provider = "apple"
	}
	if c.AudioQuality == "" {
		c.AudioQuality = "high"
	}
}

func (c *Config) Save(override string) error {
	saveMu.Lock()
	defer saveMu.Unlock()

	path := override
	if path == "" {
		path = c.path
	}
	if path == "" {
		var err error
		path, err = ConfigPath("")
		if err != nil {
			return err
		}
	}
	if err := c.save(path); err != nil {
		return err
	}
	c.path = path
	return nil
}

func (c *Config) save(path string) error {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating config dir: %w", err)
	}
	toSave := c.forPersistence()
	data, err := json.MarshalIndent(toSave, "", "  ")
	if err != nil {
		return fmt.Errorf("marshalling config: %w", err)
	}
	tmp, err := createTempConfig(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if runtimeGOOS != "windows" {
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("chmod temp config: %w", err)
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing temp config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("syncing temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing temp config: %w", err)
	}
	if err := renameConfig(tmpPath, path); err != nil {
		return fmt.Errorf("replacing config: %w", err)
	}
	c.tokenMu.Lock()
	c.diskAppleDevToken = toSave.AppleDeveloperToken
	c.diskLastfmKey = toSave.LastfmAPIKey
	c.diskLastfmSecret = toSave.LastfmAPISecret
	c.tokenMu.Unlock()
	cleanup = false
	return nil
}
