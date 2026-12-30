package tui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"maps"
	"math"
	"math/rand"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/simone-vibes/vibez/internal/audioquality"
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/discovery"
	"github.com/simone-vibes/vibez/internal/lastfm"
	"github.com/simone-vibes/vibez/internal/lyrics"
	"github.com/simone-vibes/vibez/internal/openurl"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/provider/local"
	"github.com/simone-vibes/vibez/internal/tui/art"
	"github.com/simone-vibes/vibez/internal/tui/styles"
	"github.com/simone-vibes/vibez/internal/tui/views"
	"github.com/simone-vibes/vibez/internal/vibe"
)

var openURL = openurl.Open

// ── Modal modes (vim-inspired) ────────────────────────────────────────────

type viewMode int

const (
	modeNormal         viewMode = iota
	modeSearch                  // '/' opens — query accumulates in searchQuery
	modeCommand                 // ':' opens — command accumulates in cmdBuf
	modePlaylistPicker          // 'p' in queue / ctrl+p in search
)

// ── ContentView interface ─────────────────────────────────────────────────

// ContentView is the interface every content panel must implement.
// To register a new panel: implement this interface and append to m.panels in New().
// Nothing else in the model needs to change.
type ContentView interface {
	NavKey() string   // normal-mode key to activate this panel
	NavLabel() string // short label shown in the status bar
	SetSize(w, h int)
	Update(msg tea.KeyPressMsg) tea.Cmd
	View() string
	Back() bool
}

// libraryPanel wraps views.LibraryModel to satisfy ContentView.
type libraryPanel struct{ m *views.LibraryModel }

func (p *libraryPanel) NavKey() string   { return "l" }
func (p *libraryPanel) NavLabel() string { return "library" }
func (p *libraryPanel) SetSize(w, h int) { p.m.SetSize(w, h) }
func (p *libraryPanel) Update(msg tea.KeyPressMsg) tea.Cmd {
	updated, cmd := p.m.Update(msg)
	p.m = updated
	return cmd
}
func (p *libraryPanel) View() string  { return p.m.View() }
func (p *libraryPanel) Back() bool    { return p.m.Back() }
func (p *libraryPanel) Init() tea.Cmd { return p.m.Init() }

// queuePanel wraps views.QueueModel to satisfy ContentView.
type queuePanel struct{ m *views.QueueModel }

func (p *queuePanel) NavKey() string   { return "q" }
func (p *queuePanel) NavLabel() string { return "queue" }
func (p *queuePanel) SetSize(w, h int) { p.m.SetSize(w, h) }
func (p *queuePanel) Update(msg tea.KeyPressMsg) tea.Cmd {
	p.m.Update(msg)
	return nil
}
func (p *queuePanel) View() string                          { return p.m.View() }
func (p *queuePanel) Back() bool                            { return false }
func (p *queuePanel) SetTracks(tracks []provider.Track)     { p.m.SetTracks(tracks) }
func (p *queuePanel) SelectedTrack() (int, *provider.Track) { return p.m.SelectedTrack() }
func (p *queuePanel) Select(idx int)                        { p.m.Select(idx) }

// lyricsPanel wraps views.LyricsModel to satisfy ContentView.
type lyricsPanel struct{ m *views.LyricsModel }

func (p *lyricsPanel) NavKey() string                     { return "y" }
func (p *lyricsPanel) NavLabel() string                   { return "lyrics" }
func (p *lyricsPanel) SetSize(w, h int)                   { p.m.SetSize(w, h) }
func (p *lyricsPanel) Update(msg tea.KeyPressMsg) tea.Cmd { return p.m.Update(msg) }
func (p *lyricsPanel) View() string                       { return p.m.View() }
func (p *lyricsPanel) Back() bool                         { return p.m.Back() }

// feedPanel wraps views.FeedModel to satisfy ContentView.
type feedPanel struct{ m *views.FeedModel }

func (p *feedPanel) NavKey() string                     { return "F" }
func (p *feedPanel) NavLabel() string                   { return "feed" }
func (p *feedPanel) SetSize(w, h int)                   { p.m.SetSize(w, h) }
func (p *feedPanel) Update(msg tea.KeyPressMsg) tea.Cmd { return p.m.Update(msg) }
func (p *feedPanel) View() string                       { return p.m.View() }
func (p *feedPanel) Back() bool                         { return false }

// eqPanel wraps views.EQModel to satisfy ContentView.
type eqPanel struct{ m *views.EQModel }

func (p *eqPanel) NavKey() string   { return "e" }
func (p *eqPanel) NavLabel() string { return "equalizer" }
func (p *eqPanel) SetSize(w, h int) { p.m.SetSize(w, h) }
func (p *eqPanel) Update(msg tea.KeyPressMsg) tea.Cmd {
	if msg.String() == "e" {
		return nil
	}
	return p.m.Update(msg)
}
func (p *eqPanel) View() string { return p.m.View() }
func (p *eqPanel) Back() bool   { return false }

// aboutPanel wraps views.AboutModel to satisfy ContentView.
type aboutPanel struct{ m *views.AboutModel }

func (p *aboutPanel) NavKey() string   { return "?" }
func (p *aboutPanel) NavLabel() string { return "about" }
func (p *aboutPanel) SetSize(w, h int) { p.m.SetSize(w, h) }
func (p *aboutPanel) Update(msg tea.KeyPressMsg) tea.Cmd {
	if msg.String() == "?" {
		return nil
	}
	return p.m.Update(msg)
}
func (p *aboutPanel) View() string { return p.m.View() }
func (p *aboutPanel) Back() bool   { return false }

// ── Messages ──────────────────────────────────────────────────────────────

type playerStateMsg player.State
type artworkLoadedMsg struct {
	url string
	gen int
	img image.Image
	err error
}
type artworkPrefetchMsg struct {
	url string
	img image.Image
}
type searchResultMsg struct {
	result  *provider.SearchResult
	query   string
	err     error
	authGen uint64
}

// searchDebounceMsg is emitted after the debounce delay. The gen field lets
// Update discard messages that belong to earlier keystrokes.
type searchDebounceMsg struct {
	query string
	gen   int
}
type vibeResultMsg struct {
	query           string
	tracks          []provider.Track
	action          string // vibe.ActionPlayNow, ActionQueueAppend, ActionPlayNext, ActionStartRadio
	explanation     string // curator explanation from VibePlan
	backend         string // planner backend that produced the plan
	fallbackReason  string // non-empty when primary planner fell back to keyword
	usage           vibe.TokenUsage
	err             error
	warnings        []string // non-fatal provider failures behind an incomplete result
	discovery       bool     // true when result is from a discovery auto-refill
	discoveryGen    int      // discovery generation that produced this result
	discoverySource string   // human-readable provenance of discovery refill
	radio           bool     // true when result is from a radio auto-refill
	radioGen        int      // radio generation that produced this result
	authGen         uint64
}
type vibePlannerDetectedMsg struct {
	planner vibe.Planner
}
type discoveryDebounceMsg struct {
	gen     int
	authGen uint64
}
type rateSongMsg struct {
	trackID   string
	catalogID string
	title     string
	track     provider.Track
	rating    provider.Rating // rating that was requested
	prev      provider.Rating // rating before the optimistic update, restored on error
	err       error
	authGen   uint64
}
type songRatingMsg struct {
	trackID   string
	catalogID string
	rating    provider.Rating
	err       error
	authGen   uint64
}
type tickMsg time.Time
type errTickMsg struct{ gen uint64 }
type glowTickMsg time.Time
type glowSlowTickMsg struct{ gen uint64 }
type introTickMsg time.Time
type memTickMsg struct{ stats string }
type errMsg struct{ err error }

type artworkCache struct {
	url           string
	img           image.Image
	rendered      map[art.Size][]string
	renderedOrder []art.Size
	failed        bool
}

func (c *artworkCache) touchSize(s art.Size) {
	n := len(c.renderedOrder)
	if n > 0 && c.renderedOrder[n-1] == s {
		return
	}
	for i, existing := range c.renderedOrder {
		if existing == s {
			copy(c.renderedOrder[i:], c.renderedOrder[i+1:])
			c.renderedOrder[n-1] = s
			return
		}
	}
	c.renderedOrder = append(c.renderedOrder, s)
}

// saveVolumeMsg is returned by volume-change commands to persist the new
// volume to the config file.
type saveVolumeMsg struct{ vol float64 }
type flushVolumeSaveMsg struct{ gen int }

const (
	maxArtworkLRUCache = 8
	maxCheckedRatings  = 1024
	maxCachedRatings   = 4096
	maxSkippedKeys     = 4096
	volumeSaveDebounce = 400 * time.Millisecond
)

type saveAudioQualityMsg struct {
	kbps      int
	savedOnly bool
}
type playlistCreatedMsg struct {
	name    string
	authGen uint64
}
type SessionExpiredMsg struct{}
type SessionRestoredMsg struct{}

// QueueSyncMsg replaces the TUI queue view when an external control channel
// (such as local MCP IPC) updates the player's queue.
type QueueSyncMsg struct {
	Tracks []provider.Track
}
type lyricsResultMsg struct {
	trackID string
	result  *lyrics.Result
	err     error
	authGen uint64
}
type feedResultMsg struct {
	groups   []provider.RecommendationGroup
	warnings []string
	err      error
	authGen  uint64
}
type feedTracksMsg struct {
	item     provider.RecommendationItem
	tracks   []provider.Track
	play     bool // true = replace queue & play; false = append
	playNext bool
	err      error
	authGen  uint64
}

type artistAlbumsMsg struct {
	artist  provider.Artist
	albums  []provider.Album
	err     error
	authGen uint64
}

type searchCollectionTracksMsg struct {
	label     string             // album/playlist name for log messages
	container provider.Container // the album or playlist itself
	tracks    []provider.Track
	play      bool // true = replace queue & play; false = append
	playNext  bool
	err       error
	authGen   uint64
}

// introFrames: logo types out letter-by-letter, then holds for 8 frames.
var introFrames = func() []string {
	logo := "♪ vibez"
	runes := []rune(logo)
	frames := make([]string, 0, len(runes)+16)
	for i := range runes {
		frames = append(frames, string(runes[:i+1]))
	}
	for range 8 {
		frames = append(frames, logo)
	}
	return frames
}()

const introDone = -1

// ── Discovery mode ─────────────────────────────────────────────────────────

// discoveryMode holds state for the continuous-discovery feature.
// When enabled, songs are queued according to autoMode and refillCap.
// The similarity value (0=very different, 1=very similar) controls how
// adventurous the search is and is set via the metric picker (d key).
type discoveryMode struct {
	enabled         bool
	autoMode        bool // true = auto-refill ahead of queue end; false = one-shot
	refillCap       int  // songs to add per cycle
	seed            *provider.Track
	originSeed      *provider.Track // initial seed track when discovery started
	prevSeed        *provider.Track // previous seed before the latest drift step
	drift           bool            // adaptive drift: follow played/loved tracks
	pendingDrop     map[string]int  // snapshot multiset of old tail IDs to replace once next refill succeeds
	similarity      float64         // 0.0–1.0; persists across stop/start
	refilling       bool            // background search in progress
	triggeredForID  string          // ID of track for which we already fired a search
	skipped         map[string]bool // IDs/keys of tracks skipped/unavailable/disliked
	played          map[string]bool // session history of played track IDs/keys
	dislikedTracks  map[string]string
	dislikedArtists map[string]bool // normalized artist keys derived from dislikedTracks
	lovedSeeds      []provider.Track
	recentArtists   map[string]int // normalized artist -> times queued in this session
	discoveredCount int
	lastSource      string
	retries         int       // consecutive failed refill attempts on the current track
	retryAfter      time.Time // backoff gate before retrying after a search error on the same track
	generation      int       // increments on start/stop/similarity-change to ignore stale results
	cancel          context.CancelFunc
	cache           *discovery.SessionCache
}

const (
	discoveryMaxRetries    = 5 // give up re-arming after this many consecutive failures
	discoveryDebounceDelay = 350 * time.Millisecond
)

const (
	discoverySimilarityStep = 0.1
	// discoverySameArtist is where discovery stops exploring and only queues
	// the seed artist. The picker's "same artist" option (0.95) is above it.
	discoverySameArtist = discovery.SameArtistThreshold
)

// ── Radio mode ──────────────────────────────────────────────────────────────

// radioMode holds state for the continuous radio feature: an Apple Music
// station seeded from a track, auto-refilled as the queue runs low. Mutually
// exclusive with discoveryMode — starting one stops the other, since both
// compete for the same last-track refill trigger.
type radioMode struct {
	enabled        bool
	seed           *provider.Track
	refilling      bool            // background search in progress
	triggeredForID string          // ID of track for which we already fired a search
	skipped        map[string]bool // IDs/keys of tracks skipped due to unavailability
	retries        int             // consecutive failed refill attempts (circuit breaker)
	generation     int             // increments whenever radio starts/stops to ignore stale results
}

const radioMaxRetries = 5 // give up re-arming after this many consecutive failures

// ── Model ─────────────────────────────────────────────────────────────────

type Model struct {
	cfg      *config.Config
	provider provider.Provider
	player   player.Player

	width, height int

	playerState player.State
	stateCh     <-chan player.State

	// Album art view (:art). artMode mirrors cfg.AlbumArt; the cover is
	// fetched per track and the rendered lines are cached per size so they
	// only re-render on a track change or a resize.
	artMode          bool
	fullArt          bool                                 // :art full, this session only; see fullArtActive
	renderArt        func(image.Image, art.Size) []string // cover renderer, see artRenderer
	artwork          artworkCache
	artworkGen       int
	artworkLRU       map[string]image.Image
	artworkLRUOrder  []string
	artHTTP          *http.Client
	supportsArtColor func() bool
	artCellAsp       float64          // terminal cell height/width ratio, for square art
	measureCellAsp   func() float64   // re-reads artCellAsp on resize, see cellAspect
	queueIDs         []string         // current playback queue (for "add to queue")
	queueTracks      []provider.Track // full track objects parallel to queueIDs
	queueMiniOffset  int              // scroll offset for the mini-queue in the split view

	// Discovery mode
	discovery discoveryMode

	// Radio mode
	radio radioMode

	// Panels
	panels      []ContentView // registered content panels; add new ones in New()
	activePanel int           // index into panels; -1 = none active
	library     *libraryPanel
	queue       *queuePanel
	lyricsP     *lyricsPanel
	feedP       *feedPanel
	eqP         *eqPanel
	aboutP      *aboutPanel

	// Terminal focus (#264). blurred is set by tea.BlurMsg and cleared by
	// tea.FocusMsg; focusedAt records the last FocusMsg. suppressNextFocus is
	// set when the focusing click arrived before its FocusMsg, so that late
	// FocusMsg does not open a second grace window. Terminals that do not
	// report focus never send either message, so all three stay zero.
	blurred           bool
	focusedAt         time.Time
	suppressNextFocus bool

	// Lyrics
	lyricsClient      *lyrics.Client
	lastLyricsTrackID string // ID of the track for which lyrics were last fetched

	// Vibe panel (always visible, right split)
	vibe *views.VibeModel

	// Search popup (not a panel)
	search *views.SearchModel

	// Modal state
	mode viewMode

	// Search accumulation (mode == modeSearch)
	searchQuery  string
	searchCursor int // rune index of the cursor within searchQuery
	searchGen    int // incremented on every keystroke; used to discard stale results

	// Command accumulation (mode == modeCommand)
	cmdBuf     string
	cmdSuggIdx int // currently highlighted suggestion (0-based)

	// Double-key tracking (for 'gg')
	lastKey string

	// Errors / status messages
	errMsg          string
	errExpiry       time.Time
	errTickEnabled  bool
	errTickRunning  bool
	errTickDeadline time.Time
	errTickGen      uint64

	// Debug log
	debugLog    []string
	debugView   bool
	debugScroll int // lines scrolled up from tail (0 = show latest)

	// Ratings: love / "Suggest Less" state per track ID (library and catalog),
	// kept in sync with Apple Music. Missing entries mean RatingNone.
	ratings        map[string]provider.Rating
	checkedRatings map[string]bool

	volSaveGen   int
	volSaveDirty bool

	// Animation
	glowStep    int
	glowRunning bool
	glowSlow    bool   // true when active glow loop is throttled to 1 Hz while blurred
	glowGen     uint64 // invalidates stale 1 Hz timers on refocus
	highFreqPos bool
	introStep   int    // introDone (-1) when complete
	initStatus  string // status text shown on the loading screen

	// Memory profiling (enabled with --mem-profiling)
	memProfiling bool
	memStats     string

	// Mute: preMuteVol holds the volume before mute so it can be restored.
	// -1 means not muted.
	preMuteVol float64

	// Playlist picker (modePlaylistPicker)
	playlistPickerTrack      *provider.Track
	playlistPickerItems      []provider.Playlist
	playlistPickerCursor     int
	playlistPickerLoading    bool
	playlistPickerReturnMode viewMode
	playlistPickerGen        int

	// Vibe planner (auto-detected on-device runtime or KeywordAgent fallback).
	vibePlanner vibe.Planner

	// Optional public Last.fm similarity client for Discovery v2 (read-only api_key).
	lastfmClient discovery.LastfmClient

	// Optional callbacks to trigger or tear down Apple Music login/re-auth.
	onReauth func() tea.Cmd
	onLogout func()
	onRescan func() (started bool, msg string)

	// Hybrid local-library status surfaced in the Now Playing header.
	hybrid hybridStatus

	// Auth generation and explicit-logout flag to fence stale async responses.
	authGen   uint64
	loggedOut bool

	// Frame-local render caches for static border/status segments.
	cachedHorizW    int
	cachedHoriz     string
	cardEdges       cardEdgeCache
	statusBarKey    statusCacheKey
	statusBarCached []string
	statusBarPadded []string
	layoutCache     layoutCacheState
}

type hybridStatus struct {
	enabled  bool
	scanning bool
	count    int
	err      string
}

type statusCacheKey struct {
	valid             bool
	w                 int
	mode              viewMode
	searchCtx         string
	cmdBuf            string
	debugView         bool
	vibeFocused       bool
	activePanel       int
	fullArt           bool
	libraryCanPlayAll bool
	discoveryEnabled  bool
	vibePicker        bool
	radioEnabled      bool
	themeGen          uint64
}

func New(cfg *config.Config, prov provider.Provider, plyr player.Player, opts Options) *Model {
	m := &Model{
		cfg:            cfg,
		provider:       prov,
		player:         plyr,
		activePanel:    -1,
		memProfiling:   opts.MemProfiling,
		onReauth:       opts.OnReauth,
		onLogout:       opts.OnLogout,
		onRescan:       opts.OnRescan,
		preMuteVol:     -1,
		artMode:        cfg.GetAlbumArt(),
		artwork:        artworkCache{rendered: map[art.Size][]string{}},
		artworkLRU:     make(map[string]image.Image),
		artHTTP:        art.NewSafeHTTPClient(5 * time.Second),
		checkedRatings: make(map[string]bool),
		// Album art needs at least a 256-colour terminal to look reasonable;
		// on 16-colour/ASCII terminals we skip it (and its download) entirely.
		supportsArtColor: art.SupportsColor,
		renderArt:        artRenderer(),
		// Measured cell height/width ratio, so album art renders as a true square.
		artCellAsp:     cellAspect(),
		measureCellAsp: cellAspect,
	}
	if plyr != nil {
		m.stateCh = plyr.Subscribe()
	}
	m.library = &libraryPanel{m: views.NewLibrary(prov)}
	m.queue = &queuePanel{m: views.NewQueue()}
	m.lyricsP = &lyricsPanel{m: views.NewLyrics()}
	m.lyricsClient = lyrics.NewClient()
	m.feedP = &feedPanel{m: views.NewFeed()}
	eqBands := configEQBandsToPlayer(cfg.GetEQBands())
	m.eqP = &eqPanel{m: views.NewEqualizer(eqBands)}
	m.vibe = views.NewVibe()
	m.search = views.NewSearch(prov)
	m.ratings = make(map[string]provider.Rating)
	m.aboutP = &aboutPanel{m: views.NewAbout()}
	m.panels = []ContentView{m.library, m.queue, m.lyricsP, m.feedP, m.eqP, m.aboutP}
	for _, line := range opts.InitialLogs {
		m.appendLog(line)
	}
	if opts.HybridEnabled {
		m.hybrid.enabled = true
		if strings.TrimSpace(opts.HybridDir) == "" {
			m.hybrid.err = "no dir"
		} else {
			m.hybrid.scanning = true
		}
	}
	if opts.Backend != "" {
		m.appendLog("[engine] backend: " + opts.Backend)
	}
	if opts.ScanNotice != "" {
		m.appendLog("[local] " + opts.ScanNotice)
		if len(opts.InitialTracks) == 0 {
			m.errMsg = opts.ScanNotice
			m.errExpiry = time.Now().Add(30 * time.Second)
		}
	}
	if len(opts.InitialTracks) > 0 {
		ids := make([]string, len(opts.InitialTracks))
		for i, t := range opts.InitialTracks {
			ids[i] = views.PlaybackID(t)
		}
		m.queueTracks = append([]provider.Track{}, opts.InitialTracks...)
		m.queueIDs = ids
		m.queue.SetTracks(m.queueTracks)
	}
	return m
}

func (m *Model) Init() tea.Cmd {
	m.errTickEnabled = true
	cmds := []tea.Cmd{
		introTick(),
	}
	m.ensureErrTick(&cmds)
	m.ensureGlow(&cmds)
	if m.provider != nil {
		cmds = append(cmds, m.library.Init())
	}
	if m.stateCh != nil {
		cmds = append(cmds, waitForState(m.stateCh))
	}
	if m.player != nil {
		cmds = append(cmds, m.restoreAudioSettings()...)
	}
	return tea.Batch(cmds...)
}

func (m *Model) restoreAudioSettings() []tea.Cmd {
	var cmds []tea.Cmd
	if m.cfg.HasVolume() {
		v := m.cfg.VolumeOrDefault()
		cmds = append(cmds, m.playerCmd(func(p player.Player) error {
			return p.SetVolume(v)
		}))
		m.appendLog(fmt.Sprintf("[vol] restored %.0f%% from config", v*100))
	} else if st, err := m.player.GetState(); err == nil && st != nil {
		// An idle player sends no state, so ask for its starting volume.
		m.playerState.Volume = st.Volume
	}
	if eqBands := m.cfg.GetEQBands(); len(eqBands) > 0 {
		bands := configEQBandsToPlayer(eqBands)
		cmds = append(cmds, m.playerCmd(func(p player.Player) error {
			return p.SetEqualizer(bands)
		}))
		m.appendLog("[eq] restored from config")
	}
	return cmds
}

// ── Timers ────────────────────────────────────────────────────────────────

func errTickDeadlineFor(now, expiry time.Time) (time.Time, time.Duration) {
	if expiry.IsZero() {
		return now.Add(time.Second), time.Second
	}
	d := expiry.Sub(now)
	switch {
	case d < 50*time.Millisecond:
		return now.Add(50 * time.Millisecond), 50 * time.Millisecond
	case d > time.Hour:
		// Cap very long expiries (e.g. session-expired banners) to avoid
		// overflowing or holding multi-year timers.
		return now.Add(time.Hour), time.Hour
	default:
		return expiry, d
	}
}

func (m *Model) armErrTick(cmds *[]tea.Cmd, now time.Time) {
	deadline, d := errTickDeadlineFor(now, m.errExpiry)
	m.errTickRunning = true
	m.errTickDeadline = deadline
	m.errTickGen++
	gen := m.errTickGen
	*cmds = append(*cmds, tea.Tick(d, func(time.Time) tea.Msg { return errTickMsg{gen: gen} }))
}

func (m *Model) ensureErrTick(cmds *[]tea.Cmd) {
	if !m.errTickEnabled {
		return
	}
	if m.errMsg == "" {
		if m.errTickRunning {
			m.errTickRunning = false
			m.errTickDeadline = time.Time{}
			m.errTickGen++
		}
		return
	}
	now := time.Now()
	target, _ := errTickDeadlineFor(now, m.errExpiry)
	if !m.errTickRunning || target.Before(m.errTickDeadline) {
		m.armErrTick(cmds, now)
	}
}

const (
	glowTickInterval        = 100 * time.Millisecond
	glowTickBlurredInterval = time.Second
)

func glowTick() tea.Cmd {
	return tea.Tick(glowTickInterval, func(t time.Time) tea.Msg { return glowTickMsg(t) })
}

func glowSlowTick(gen uint64) tea.Cmd {
	return tea.Tick(glowTickBlurredInterval, func(time.Time) tea.Msg { return glowSlowTickMsg{gen: gen} })
}

func (m *Model) shouldGlow() bool {
	if m.introStep != introDone || m.playerState.Loading || m.vibe.IsAnimating() {
		return true
	}
	return m.playerState.Playing && !m.cfg.GetReducedMotion()
}

func (m *Model) scheduleGlowTick() tea.Cmd {
	if m.blurred {
		m.glowGen++
		m.glowSlow = true
		return glowSlowTick(m.glowGen)
	}
	m.glowSlow = false
	return glowTick()
}

func (m *Model) ensureGlow(cmds *[]tea.Cmd) {
	if !m.glowRunning && m.shouldGlow() {
		m.glowRunning = true
		*cmds = append(*cmds, m.scheduleGlowTick())
	}
}

// resumeFastGlow restores the 10 Hz glow tick immediately upon regaining focus,
// invalidating any in-flight 1 Hz blurred timer so two loops never overlap.
func (m *Model) resumeFastGlow(cmds *[]tea.Cmd) {
	if m.glowSlow {
		m.glowGen++
		m.glowSlow = false
		if m.shouldGlow() {
			m.glowRunning = true
			*cmds = append(*cmds, glowTick())
		} else {
			m.glowRunning = false
		}
		return
	}
	m.ensureGlow(cmds)
}

func introTick() tea.Cmd {
	return tea.Tick(60*time.Millisecond, func(t time.Time) tea.Msg { return introTickMsg(t) })
}

func memTick() tea.Cmd {
	return tea.Tick(3*time.Second, func(_ time.Time) tea.Msg {
		return memTickMsg{stats: collectMemStats()}
	})
}

func waitForState(ch <-chan player.State) tea.Cmd {
	return func() tea.Msg {
		s, ok := <-ch
		if !ok {
			return nil
		}
		// Drain any additional buffered states, keeping only the most recent.
		// During a track transition the player fires a rapid burst of events
		// (paused → buffering → playing). Processing each one floods the event
		// loop and starves glowTick, causing the animation to freeze. Collapsing
		// the burst into a single Update cycle keeps the UI responsive.
		// A state carrying a one-off event is never collapsed: the states after
		// it don't repeat the event, so it would be lost.
		for !hasEvent(s) {
			select {
			case newer, ok := <-ch:
				if !ok {
					return playerStateMsg(s)
				}
				s = newer
			default:
				return playerStateMsg(s)
			}
		}
		return playerStateMsg(s)
	}
}

// hasEvent reports whether s carries something delivered only once: a skipped
// track, an error, or log lines.
func hasEvent(s player.State) bool {
	return s.SkippedID != "" || s.Error != "" || len(s.Logs) > 0
}

// ── Update ────────────────────────────────────────────────────────────────

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		// A terminal can start us before its window has a size: foot reports
		// 80x24 with zero pixels for the first few milliseconds, which leaves
		// the startup measurement at the 2.0 fallback. The resize that follows
		// carries the real pixel geometry, so measure again.
		if m.measureCellAsp != nil {
			m.artCellAsp = m.measureCellAsp()
		}
		contentW := m.activePanelInnerWidth()
		panelH := m.panelHeight()
		m.library.SetSize(contentW, panelH)
		m.search.SetSize(contentW, panelH)
		m.lyricsP.SetSize(contentW, panelH)
		m.feedP.SetSize(contentW, panelH)
		m.eqP.SetSize(contentW, panelH)
		m.aboutP.SetSize(contentW, panelH)

	case errTickMsg:
		if msg.gen != m.errTickGen {
			break
		}
		now := time.Now()
		if m.errMsg != "" && now.After(m.errExpiry) {
			m.errMsg = ""
		}
		if m.errMsg != "" {
			m.armErrTick(&cmds, now)
		} else {
			m.errTickRunning = false
			m.errTickDeadline = time.Time{}
		}

	case tickMsg:
		now := time.Now()
		if m.errMsg != "" && now.After(m.errExpiry) {
			m.errMsg = ""
		}
		if m.errMsg != "" {
			m.armErrTick(&cmds, now)
		} else {
			m.errTickRunning = false
			m.errTickDeadline = time.Time{}
		}

	case glowTickMsg:
		m.glowStep++
		if m.shouldGlow() {
			m.glowRunning = true
			cmds = append(cmds, m.scheduleGlowTick())
		} else {
			m.glowRunning = false
			m.glowSlow = false
		}

	case glowSlowTickMsg:
		if msg.gen != m.glowGen {
			break
		}
		m.glowStep++
		if m.shouldGlow() {
			m.glowRunning = true
			cmds = append(cmds, m.scheduleGlowTick())
		} else {
			m.glowRunning = false
			m.glowSlow = false
		}

	case introTickMsg:
		if m.introStep != introDone {
			m.introStep++
			if m.introStep >= len(introFrames) {
				if m.player == nil {
					// Hold at last frame until the engine signals ready.
					m.introStep = len(introFrames) - 1
				} else {
					m.introStep = introDone
				}
			}
			cmds = append(cmds, introTick())
		}

	case playerStateMsg:
		wasPlaying := m.playerState.Playing
		s := player.State(msg)
		if m.loggedOut {
			m.playerState = player.State{
				Volume:      s.Volume,
				RepeatMode:  s.RepeatMode,
				ShuffleMode: s.ShuffleMode,
			}
			if m.stateCh != nil {
				cmds = append(cmds, waitForState(m.stateCh))
			}
			break
		}
		for _, line := range s.Logs {
			m.appendLog(line)
		}
		s.Logs = nil
		if s.Error != "" {
			if strings.Contains(s.Error, "CONTENT_RESTRICTED") {
				// Track is region-locked or unavailable in this storefront.
				// Log it silently; playback moves on to the next track, as in
				// any streaming app encountering a restricted title.
				title := "track"
				if s.Track != nil {
					title = s.Track.Artist + " — " + s.Track.Title
					if s.Track.Artist == "" && s.Track.Title == "" {
						title = s.Track.ID // placeholder queued by ID only
					}
				}
				m.appendLog(fmt.Sprintf("[skip] restricted: %s", title))
				// A player that sets SkippedID has already moved on; another
				// Next would skip the playable track it moved to.
				if m.player != nil && s.SkippedID == "" {
					cmds = append(cmds, m.playerCmd(func(p player.Player) error { return p.Next() }))
				}
			} else {
				m.appendLog("[error] " + s.Error)
				m.errMsg = s.Error
				m.errExpiry = time.Now().Add(4 * time.Second)
			}
			s.Error = ""
		}
		if s.SkippedID != "" {
			// JS silently skipped a track (CONTENT_RESTRICTED / unavailable).
			// Record the ID in the discovery blacklist so it won't be proposed
			// again this session, purge ALL blacklisted entries from the queue
			// (there may be duplicates from earlier discovery cycles), then
			// re-arm discovery so music keeps flowing without interruption.
			skippedID := s.SkippedID
			s.SkippedID = ""
			markSkippedKey(&m.discovery.skipped, skippedID)
			markSkippedKey(&m.radio.skipped, skippedID)
			m.purgeSkippedFromQueue()
			if m.discovery.enabled && !m.discovery.refilling &&
				m.discovery.retries < discoveryMaxRetries {
				m.discovery.retries++
				m.discovery.triggeredForID = ""
				m.discovery.refilling = true
				m.syncDiscoveryView()
				cmds = append(cmds, m.runDiscoverySearch())
			} else if m.discovery.retries >= discoveryMaxRetries {
				m.appendLog("[discovery] max retries reached — giving up")
			}
			if m.radio.enabled && !m.radio.refilling &&
				m.radio.retries < radioMaxRetries {
				m.radio.retries++
				m.radio.triggeredForID = ""
				m.radio.refilling = true
				cmds = append(cmds, m.runRadioSearch())
			} else if m.radio.retries >= radioMaxRetries {
				m.appendLog("[radio] max retries reached — giving up")
			}
		}
		if s.Track != nil {
			t := *s.Track
			s.Track = &t
			m.enrichTrackFromQueue(s.Track)
		}
		if s.Track == nil {
			styles.ClearArtworkPalette()
		}
		if s.Track == nil || s.Track.ArtworkURL == "" {
			if m.artwork.url != "" || m.artwork.img != nil || m.artwork.failed {
				m.artworkGen++
			}
			m.artwork = artworkCache{rendered: map[art.Size][]string{}}
		} else if s.Track.ArtworkURL != m.artwork.url {
			m.artworkGen++
			if cachedImg, ok := m.getCachedArtwork(s.Track.ArtworkURL); ok {
				m.artwork = artworkCache{
					url:      s.Track.ArtworkURL,
					img:      cachedImg,
					rendered: map[art.Size][]string{},
				}
			} else {
				m.artwork = artworkCache{url: s.Track.ArtworkURL, rendered: map[art.Size][]string{}}
				// Only download covers while the art view is active; toggling
				// :art on fetches the current track's cover on demand.
				if m.wantsArt() {
					cmds = append(cmds, m.fetchArtworkCmd(s.Track.ArtworkURL, m.artworkGen))
				}
			}
			if m.wantsArt() {
				if cmd := m.prefetchNextArtworkCmd(s.Track); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}
		if s.Track != nil && (m.playerState.Track == nil ||
			views.PlaybackID(*m.playerState.Track) != views.PlaybackID(*s.Track) ||
			m.playerState.Track.Title != s.Track.Title) {
			m.applyTrackPalette(s.Track)
			m.appendLog("[playing] " + s.Track.Artist + " — " + s.Track.Title)
			// Log playParams so we can confirm which ID path is used.
			trackType := "catalog"
			if strings.HasPrefix(s.Track.ID, "i.") {
				trackType = "library"
			}
			pp := fmt.Sprintf("[playParams] id=%s type=%s", s.Track.ID, trackType)
			if s.Track.CatalogID != "" && s.Track.CatalogID != s.Track.ID {
				pp += " catalogId=" + s.Track.CatalogID
			}
			m.appendLog(pp)
			// Check whether the new track is already loved or disliked on Apple Music.
			if cmd := m.checkSongRatingCmd(s.Track); cmd != nil {
				cmds = append(cmds, cmd)
			}
			// visible, otherwise mark stale so the fetch is deferred until
			// the user opens the panel (lazy loading).
			if id := views.PlaybackID(*s.Track); id != m.lastLyricsTrackID {
				lyricsOpen := m.activePanel >= 0 && m.panels[m.activePanel] == m.lyricsP
				if lyricsOpen {
					m.lastLyricsTrackID = id
					m.lyricsP.m.SetLoading()
					cmds = append(cmds, m.fetchLyricsCmd(s.Track))
				} else {
					m.lastLyricsTrackID = "" // stale; will fetch on panel open
				}
			}
			// Record played tracks in Discovery session history, reset per-track
			// retry backoff so a transient outage never permanently stalls later
			// tracks, and optionally drift the active seed.
			if m.discovery.enabled {
				m.recordDiscoveryPlayed(*s.Track)
				m.discovery.retries = 0
				m.discovery.retryAfter = time.Time{}
			}
			if m.discovery.enabled && m.discovery.autoMode && m.discovery.drift &&
				m.discovery.seed != nil &&
				views.PlaybackID(*s.Track) != views.PlaybackID(*m.discovery.seed) {
				prev := *m.discovery.seed
				m.discovery.prevSeed = &prev
				seedSnap := *s.Track
				m.discovery.seed = &seedSnap
				m.syncDiscoveryView()
				m.appendLog(fmt.Sprintf("[discovery] seed drifted → %s — %s", s.Track.Artist, s.Track.Title))
			}
			// Auto-scroll mini-queue to keep the current track visible.
			for i, t := range m.queueTracks {
				if t.Title == s.Track.Title {
					visibleRows := max(1, m.panelHeight())
					if i < m.queueMiniOffset || i >= m.queueMiniOffset+visibleRows {
						m.queueMiniOffset = max(0, i-visibleRows/2)
					}
					break
				}
			}
		}
		// Always sync playback position so the current lyrics line stays highlighted.
		if s.Track != nil {
			m.lyricsP.m.SetPosition(s.Position)
		}
		// Compute how many queued tracks remain after the currently playing song.
		// Nothing is playing once the current track is removed from the queue,
		// so there is nothing to refill after.
		remainingAhead := -1
		if s.Track != nil {
			if curIdx := m.currentQueueIndex(s.Track); curIdx >= 0 {
				remainingAhead = len(m.queueTracks) - 1 - curIdx
			}
		}
		// Discovery: in auto mode, fire once <= AutoRefillThreshold tracks remain
		// ahead so the queue keeps a smooth lookahead buffer even across skips.
		// triggeredForID ensures we fire at most once per playing track.
		if m.discovery.enabled && m.discovery.autoMode && !m.discovery.refilling &&
			m.discovery.retries < discoveryMaxRetries &&
			(m.discovery.retryAfter.IsZero() || !time.Now().Before(m.discovery.retryAfter)) &&
			remainingAhead >= 0 && remainingAhead <= discovery.AutoRefillThreshold &&
			m.discovery.triggeredForID != views.PlaybackID(*s.Track) {
			m.discovery.triggeredForID = views.PlaybackID(*s.Track)
			m.discovery.refilling = true
			m.syncDiscoveryView()
			cmds = append(cmds, m.runDiscoverySearch())
		}
		// Radio: keep the last-track refill trigger (always continuous).
		isLastQueued := remainingAhead == 0
		if m.radio.enabled && !m.radio.refilling &&
			isLastQueued &&
			m.radio.triggeredForID != s.Track.ID {
			m.radio.triggeredForID = s.Track.ID
			m.radio.refilling = true
			cmds = append(cmds, m.runRadioSearch())
		}
		m.playerState = s
		m.ensureGlow(&cmds)
		if !wasPlaying && m.playerState.Playing {
			m.appendLog("[player] playing")
		} else if wasPlaying && !m.playerState.Playing && !m.playerState.Loading {
			m.appendLog("[player] paused")
		}
		if m.stateCh != nil {
			cmds = append(cmds, waitForState(m.stateCh))
		}

	case artworkLoadedMsg:
		if m.loggedOut || msg.url != m.artwork.url || msg.gen != m.artworkGen {
			break
		}
		if msg.err != nil {
			m.artwork.failed = true
			m.artwork.img = nil
			m.artwork.rendered = map[art.Size][]string{}
			m.artwork.renderedOrder = nil
			m.appendLog(fmt.Sprintf("[art] artwork unavailable: %v", msg.err))
			break
		}
		m.putCachedArtwork(msg.url, msg.img)
		m.artwork.img = msg.img
		m.artwork.failed = false
		m.artwork.rendered = map[art.Size][]string{}
		m.artwork.renderedOrder = nil

	case artworkPrefetchMsg:
		if !m.loggedOut {
			m.putCachedArtwork(msg.url, msg.img)
		}

	case songRatingMsg:
		if m.loggedOut || msg.authGen != m.authGen {
			break
		}
		// Update rating state to match what Apple Music reports.
		m.setRating(msg.trackID, msg.catalogID, msg.rating)
		if msg.err == nil {
			m.markRatingChecked(msg.trackID, msg.catalogID)
		}
	case DebugLogMsg:
		m.appendLog(string(msg))

	case HybridStatusMsg:
		m.hybrid = hybridStatus{
			enabled:  msg.Enabled,
			scanning: msg.Scanning,
			count:    msg.Count,
			err:      msg.Err,
		}

	case lyricsResultMsg:
		if m.loggedOut || msg.authGen != m.authGen {
			break
		}
		// Discard stale results if the user skipped to a different track.
		if msg.trackID == m.lastLyricsTrackID {
			m.lyricsP.m.SetLyrics(msg.result, msg.err)
			if msg.err != nil {
				if !errors.Is(msg.err, lyrics.ErrNotFound) {
					// Transient failure (rate limit, 503, timeout): allow
					// reopening the lyrics panel to retry automatically.
					m.lastLyricsTrackID = ""
					m.appendLog(fmt.Sprintf("[lyrics] fetch error: %v", msg.err))
				} else {
					m.appendLog(fmt.Sprintf("[lyrics] not found: %v", msg.err))
				}
			} else {
				m.lyricsP.m.SetPosition(m.playerState.Position)
				m.appendLog("[lyrics] loaded")
			}
		}

	case views.LyricsSeekMsg:
		m.playerState.Position = msg.Position
		m.lyricsP.m.SetPosition(msg.Position)
		m.appendLog(fmt.Sprintf("[lyrics] seek → %s", views.FormatDuration(msg.Position)))
		pos := msg.Position
		cmds = append(cmds, m.playerCmd(func(p player.Player) error { return p.Seek(pos) }))

	case feedResultMsg:
		if m.loggedOut || msg.authGen != m.authGen {
			break
		}
		for _, w := range msg.warnings {
			m.appendLog("[feed] " + provider.Clean(w))
		}
		if msg.err != nil {
			m.feedP.m.SetError(msg.err)
			m.appendLog(fmt.Sprintf("[feed] error: %v", msg.err))
		} else {
			m.feedP.m.SetRecommendations(msg.groups)
			m.appendLog(fmt.Sprintf("[feed] loaded %d groups", len(msg.groups)))
		}

	case views.EQChangeMsg:
		if m.player != nil {
			if err := m.player.SetEqualizer(msg.Bands); err != nil {
				m.appendLog(fmt.Sprintf("[eq] error: %v", err))
			}
		}
		m.cfg.SetEQBands(playerEQBandsToConfig(msg.Bands))
		if err := m.cfg.Save(""); err != nil {
			m.appendLog(fmt.Sprintf("[eq] config save error: %v", err))
		}

	case feedTracksMsg:
		if m.loggedOut || msg.authGen != m.authGen {
			break
		}
		if msg.err != nil {
			if msg.play {
				m.playerState.Loading = false
			}
			m.errMsg = fmt.Sprintf("feed: %v", msg.err)
			m.errExpiry = time.Now().Add(4 * time.Second)
			m.appendLog(fmt.Sprintf("[feed] track fetch error: %v", msg.err))
			break
		}
		if len(msg.tracks) == 0 {
			if msg.play {
				m.playerState.Loading = false
			}
			m.errMsg = "feed: no playable tracks"
			m.errExpiry = time.Now().Add(3 * time.Second)
			break
		}
		ids := make([]string, len(msg.tracks))
		for i, t := range msg.tracks {
			ids[i] = views.PlaybackID(t)
		}
		source := provider.Container{Kind: msg.item.Kind, ID: msg.item.ID}
		if msg.play {
			if msg.item.Kind == "station" {
				m.startStationRadio(msg.item.ID, msg.item.Title)
			} else {
				m.stopRadio()
			}
			tracks := msg.tracks
			if msg.item.Kind != "station" {
				tracks, ids = m.shuffleFirst(tracks, ids)
			}
			m.queueTracks = tracks
			m.queueIDs = ids
			m.queue.SetTracks(m.queueTracks)
			m.appendLog(fmt.Sprintf("[feed] playing %q (%d tracks)", msg.item.Title, len(ids)))
			return m, m.setQueueCmd(tracks, ids, source)
		}
		if msg.playNext {
			return m, m.playNextFromCmd(msg.item.Title, msg.tracks, ids, source)
		}
		m.queueTracks = append(m.queueTracks, msg.tracks...)
		m.queueIDs = append(m.queueIDs, ids...)
		m.queue.SetTracks(m.queueTracks)
		m.appendLog(fmt.Sprintf("[feed] queued %q (%d tracks)", msg.item.Title, len(ids)))
		return m, m.appendQueueCmd(msg.tracks, ids, source)

	case views.VibeQueryMsg:
		// User submitted a vibe description — start async provider search.
		m.vibe.SetSearching()
		m.ensureGlow(&cmds)
		cmds = append(cmds, m.runVibeSearch(msg.Query))

	case views.DiscoveryMetricSelectedMsg:
		// User confirmed a metric in the picker — store it and immediately start
		// discovery in continuous auto mode with lookahead buffering.
		m.discovery.similarity = msg.Similarity
		m.appendLog(fmt.Sprintf("[discovery] metric set: %.0f%% similarity", msg.Similarity*100))
		if m.playerState.Track != nil {
			cmds = append(cmds, m.startDiscovery(true, discovery.DefaultAutoRefillCap))
		}

	case discoveryDebounceMsg:
		if m.loggedOut || msg.authGen != m.authGen || !m.discovery.enabled ||
			msg.gen != m.discovery.generation || !m.discovery.refilling {
			break
		}
		cmds = append(cmds, m.runDiscoverySearch())

	case vibeResultMsg:
		if m.loggedOut || msg.authGen != m.authGen {
			break
		}
		if msg.discovery && msg.discoveryGen != m.discovery.generation {
			break
		}
		if msg.radio && (!m.radio.enabled || msg.radioGen != m.radio.generation) {
			break
		}
		if msg.fallbackReason != "" && !msg.discovery && !msg.radio {
			m.appendLog(fmt.Sprintf("[vibe] fallback to keyword (%s)", msg.fallbackReason))
		}
		if msg.err != nil {
			if msg.radio {
				m.appendLog(fmt.Sprintf("[radio] search error: %v", msg.err))
				m.radio.refilling = false
				break
			}
			if !msg.discovery {
				m.vibe.SetResult(0, msg.err)
			}
			m.appendLog(fmt.Sprintf("[vibe] search error: %v", msg.err))
			if msg.discovery {
				m.discovery.refilling = false
				m.discovery.pendingDrop = nil
				m.discovery.retries++
				m.discovery.triggeredForID = ""
				if m.discovery.retries >= discoveryMaxRetries {
					m.appendLog("[discovery] max retries reached for current track — will retry on next track")
				} else {
					backoff := min(30*time.Second, time.Duration(1<<(m.discovery.retries-1))*2*time.Second)
					m.discovery.retryAfter = time.Now().Add(backoff)
				}
				m.syncDiscoveryView()
			}
			break
		}
		// A result can succeed and still be incomplete when one provider backend
		// failed. Say so: otherwise a thin result set reads as a sparse catalog
		// rather than a broken backend.
		if len(msg.warnings) > 0 {
			m.appendLog(fmt.Sprintf("[search] partial results: %s", strings.Join(msg.warnings, "; ")))
		}

		// For discovery/radio results, drop any track that arrived in the
		// blacklist while the search was in flight (race between search
		// goroutine and a concurrent goSkipped notification), and also drop
		// any track already present in the queue (dedup by ID and
		// artist||title). When discovery has a pendingDrop, tracks strictly
		// after the current playing slot are about to be replaced and do not
		// block incoming results.
		tracks := msg.tracks
		if msg.discovery || msg.radio {
			skipped := m.discovery.skipped
			if msg.radio {
				skipped = m.radio.skipped
			}
			var dedupTracks []provider.Track
			var dedupIDs []string
			if msg.discovery && len(m.discovery.pendingDrop) > 0 {
				dedupTracks, dedupIDs = m.queueExcludingPendingDrop()
			} else {
				dedupTracks = m.queueTracks
				dedupIDs = m.queueIDs
			}

			filtered := tracks[:0]
			for _, t := range tracks {
				id := views.PlaybackID(t)
				key := strings.ToLower(t.Artist + "||" + t.Title)
				normKey := discovery.TrackKey(t.Artist, t.Title)
				if msg.radio {
					if skipped[id] {
						continue
					}
				} else {
					if skipped[id] || skipped[key] || skipped[normKey] {
						continue
					}
					if m.discovery.similarity < discoverySameArtist &&
						discovery.IsDislikedArtist(t.Artist, m.discovery.dislikedArtists) {
						continue
					}
				}
				dup := slices.Contains(dedupIDs, id)
				if !dup {
					for _, qt := range dedupTracks {
						if strings.ToLower(qt.Artist+"||"+qt.Title) == key {
							dup = true
							break
						}
						if msg.discovery && discovery.TrackKey(qt.Artist, qt.Title) == normKey {
							dup = true
							break
						}
					}
				}
				if !dup {
					filtered = append(filtered, t)
				}
			}
			tracks = filtered
		}
		if len(tracks) == 0 {
			switch {
			case msg.discovery && m.discovery.retries < discoveryMaxRetries:
				m.discovery.retries++
				m.discovery.refilling = true
				m.syncDiscoveryView()
				cmds = append(cmds, m.runDiscoverySearch())
			case msg.radio && m.radio.retries < radioMaxRetries:
				m.radio.retries++
				m.radio.refilling = true
				cmds = append(cmds, m.runRadioSearch())
			case msg.discovery:
				m.discovery.refilling = false
				m.discovery.pendingDrop = nil
				m.discovery.triggeredForID = ""
				m.syncDiscoveryView()
			case msg.radio:
				m.radio.refilling = false
			default:
				m.vibe.SetResult(0, fmt.Errorf("no streamable results"))
			}
			break
		}
		ids := make([]string, len(tracks))
		for i, t := range tracks {
			ids[i] = views.PlaybackID(t)
		}
		if msg.backend != "" {
			m.vibe.SetBackend(msg.backend)
		}
		isVibePrompt := !msg.discovery && !msg.radio
		if isVibePrompt {
			m.vibe.SetUsage(msg.usage.Format())
		}
		playerIdle := m.playerState.Track == nil && len(m.queueTracks) == 0 && !m.playerState.Playing && !m.playerState.Loading
		action := msg.action
		if isVibePrompt && action == "" && playerIdle {
			action = vibe.ActionPlayNow
		}

		if isVibePrompt && action == vibe.ActionStartRadio {
			m.vibe.SetResultWithSummary(len(tracks), msg.explanation, nil)
			m.appendLog(fmt.Sprintf("[vibe] starting radio from %s — %s for %q%s", tracks[0].Artist, tracks[0].Title, msg.query, vibeBackendTag(msg.backend, msg.usage)))
			seed := tracks[0]
			cmds = append(cmds, m.startRadioFrom(&seed))
			break
		}
		if isVibePrompt && action == vibe.ActionPlayNext && !playerIdle {
			m.vibe.SetResultWithSummary(len(tracks), msg.explanation, nil)
			cmds = append(cmds, m.playNextCmd(msg.query, tracks, ids))
			break
		}
		if isVibePrompt && (action == vibe.ActionPlayNow || playerIdle) {
			if m.player != nil {
				if err := setQueueTracks(m.player, tracks, ids, provider.Container{}); err != nil {
					m.vibe.SetResult(0, err)
					break
				}
			}
			first := tracks[0]
			m.queueTracks = tracks
			m.queueIDs = ids
			m.playerState.Track = &first
			m.playerState.Loading = true
			m.playerState.Playing = false
			m.playerState.Position = 0
			m.queue.SetTracks(m.queueTracks)
			m.vibe.SetResultWithSummary(len(tracks), msg.explanation, nil)
			m.appendLog(fmt.Sprintf("[vibe] playing %d tracks for %q%s", len(tracks), msg.query, vibeBackendTag(msg.backend, msg.usage)))
			break
		}

		// Atomically replace only the snapshotted old tail tracks once fresh
		// discovery tracks have arrived so a failed search never wipes the
		// queue and tracks manually queued mid-search are preserved.
		if msg.discovery && len(m.discovery.pendingDrop) > 0 {
			m.dropPendingDiscoveryTailNow(m.playerState.Track)
		}

		if m.player != nil {
			if err := appendQueueTracks(m.player, tracks, ids, m.radioContainer(msg.radio)); err != nil {
				if !msg.discovery && !msg.radio {
					m.vibe.SetResult(0, err)
				}
				break
			}
		}
		m.queueTracks = append(m.queueTracks, tracks...)
		m.queueIDs = append(m.queueIDs, ids...)
		m.queue.SetTracks(m.queueTracks)
		switch {
		case msg.discovery:
			m.discovery.refilling = false
			m.discovery.retries = 0 // successful refill — reset circuit breaker
			m.discovery.retryAfter = time.Time{}
			if m.playerState.Track != nil {
				m.discovery.triggeredForID = views.PlaybackID(*m.playerState.Track)
			}
			m.discovery.discoveredCount += len(tracks)
			if msg.discoverySource != "" {
				m.discovery.lastSource = msg.discoverySource
			}
			if m.discovery.recentArtists == nil {
				m.discovery.recentArtists = make(map[string]int)
			}
			for _, t := range tracks {
				if na := discovery.NormalizeArtist(t.Artist); na != "" {
					m.discovery.recentArtists[na]++
				}
			}
			if !m.discovery.autoMode {
				// One-shot: disable discovery after this successful refill.
				m.discovery.enabled = false
				m.discovery.seed = nil
			}
			m.syncDiscoveryView()
			if msg.discoverySource != "" {
				m.appendLog(fmt.Sprintf("[discovery] refilled %d tracks (%s)", len(tracks), msg.discoverySource))
			} else {
				m.appendLog(fmt.Sprintf("[discovery] refilled %d tracks", len(tracks)))
			}
		case msg.radio:
			m.radio.refilling = false
			m.radio.retries = 0 // successful refill — reset circuit breaker
			m.appendLog(fmt.Sprintf("[radio] refilled %d tracks", len(tracks)))
		default:
			m.vibe.SetResultWithSummary(len(tracks), msg.explanation, nil)
			m.appendLog(fmt.Sprintf("[vibe] added %d tracks for %q%s", len(tracks), msg.query, vibeBackendTag(msg.backend, msg.usage)))
		}

	case rateSongMsg:
		if m.loggedOut || msg.authGen != m.authGen {
			break
		}
		if msg.err != nil {
			// Revert optimistic update on failure.
			m.setRating(msg.trackID, msg.catalogID, msg.prev)
			action := "favorite"
			if msg.rating == provider.RatingDisliked || msg.prev == provider.RatingDisliked {
				action = "suggest less"
			}
			m.errMsg = fmt.Sprintf("%s failed: %v", action, msg.err)
			m.errExpiry = time.Now().Add(4 * time.Second)
			m.appendLog(fmt.Sprintf("[rating] ✗ %s: %v", msg.title, msg.err))
		} else {
			m.setRating(msg.trackID, msg.catalogID, msg.rating)
			m.markRatingChecked(msg.trackID, msg.catalogID)
			m.library.m.InvalidateTracksCache()
			m.appendLog(fmt.Sprintf("[rating] %s %s synced to Apple Music", ratingIcon(msg.rating), msg.title))
			m.errMsg = ratingStatusMessage(msg.rating, msg.prev, msg.title)
			m.errExpiry = time.Now().Add(3 * time.Second)
			var nextCmd tea.Cmd
			if msg.rating == provider.RatingDisliked && m.player != nil && m.isPlayingRatedTrack(msg.trackID, msg.catalogID) {
				nextCmd = m.playerCmd(func(p player.Player) error { return p.Next() })
			}
			feedbackRemoveCmd, feedbackRefillCmd := m.applyDiscoveryRatingFeedback(msg.track, msg.rating, msg.prev)
			// Order strictly: purge upcoming tracks by the disliked artist first,
			// then advance playback (so Next skips over them), and run any refill
			// after removals complete so RemoveFromQueue cannot race AppendQueue.
			if feedbackRemoveCmd != nil || nextCmd != nil || feedbackRefillCmd != nil {
				var seq []tea.Cmd
				if feedbackRemoveCmd != nil {
					seq = append(seq, feedbackRemoveCmd)
				}
				if nextCmd != nil {
					seq = append(seq, nextCmd)
				}
				if feedbackRefillCmd != nil {
					seq = append(seq, feedbackRefillCmd)
				}
				if len(seq) == 1 {
					cmds = append(cmds, seq[0])
				} else {
					cmds = append(cmds, tea.Sequence(seq...))
				}
			}
		}
	case searchDebounceMsg:
		// Drop stale debounce ticks — only the latest keystroke wins.
		if msg.gen != m.searchGen || m.loggedOut || m.provider == nil {
			return m, nil
		}
		m.appendLog(fmt.Sprintf("[search] %q…", msg.query))
		prov := m.provider
		query := msg.query
		authGen := m.authGen
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			result, err := prov.Search(ctx, query)
			return searchResultMsg{result: result, query: query, err: err, authGen: authGen}
		}

	case searchResultMsg:
		if m.loggedOut || msg.authGen != m.authGen || msg.query != m.searchQuery {
			break
		}
		if msg.err != nil {
			m.appendLog(fmt.Sprintf("[search] error: %v", msg.err))
			m.search.SetResults(nil, false, msg.err)
		} else {
			if msg.result != nil {
				if len(msg.result.Warnings) > 0 {
					m.appendLog(fmt.Sprintf("[search] partial results: %s",
						strings.Join(msg.result.Warnings, "; ")))
				}
				m.appendLog(fmt.Sprintf("[search] %d track(s), %d album(s), %d playlist(s)",
					len(msg.result.Tracks), len(msg.result.Albums), len(msg.result.Playlists)))
			}
			m.search.SetResults(msg.result, false, nil)
		}

	case artistAlbumsMsg:
		if m.loggedOut || msg.authGen != m.authGen {
			break
		}
		if msg.err != nil {
			m.appendLog(fmt.Sprintf("[search] artist %q albums error: %v", msg.artist.Name, msg.err))
		} else {
			m.appendLog(fmt.Sprintf("[search] artist %q: %d album(s)", msg.artist.Name, len(msg.albums)))
		}
		m.search.SetArtistAlbums(msg.artist.ID, msg.albums, msg.err)

	case searchCollectionTracksMsg:
		if m.loggedOut || msg.authGen != m.authGen {
			break
		}
		if msg.err != nil {
			m.errMsg = fmt.Sprintf("search: %v", msg.err)
			m.errExpiry = time.Now().Add(4 * time.Second)
			m.appendLog(fmt.Sprintf("[search] collection fetch error: %v", msg.err))
			break
		}
		if len(msg.tracks) == 0 {
			m.errMsg = "no playable tracks found"
			m.errExpiry = time.Now().Add(3 * time.Second)
			break
		}
		ids := make([]string, len(msg.tracks))
		for i, t := range msg.tracks {
			ids[i] = views.PlaybackID(t)
		}
		if msg.play {
			m.queueTracks, ids = m.shuffleFirst(msg.tracks, ids)
			m.queueIDs = ids
			m.queue.SetTracks(m.queueTracks)
			m.appendLog(fmt.Sprintf("[search] playing %q (%d tracks)", msg.label, len(ids)))
			m.mode = modeNormal
			m.playerState.Loading = true
			m.playerState.Playing = false
			m.playerState.Position = 0
			return m, m.setQueueCmd(m.queueTracks, ids, msg.container)
		}
		if msg.playNext {
			m.mode = modeNormal
			return m, m.playNextFromCmd(msg.label, msg.tracks, ids, msg.container)
		}
		m.queueTracks = append(m.queueTracks, msg.tracks...)
		m.queueIDs = append(m.queueIDs, ids...)
		m.queue.SetTracks(m.queueTracks)
		m.appendLog(fmt.Sprintf("[search] queued %q (%d tracks)", msg.label, len(ids)))
		return m, m.appendQueueCmd(msg.tracks, ids, msg.container)

	case views.QueueTracksMsg:
		if len(msg.Tracks) == 0 || len(msg.IDs) == 0 {
			break
		}
		if msg.PlayNext {
			return m, m.playNextFromCmd(msg.Label, msg.Tracks, msg.IDs, msg.Container)
		}
		m.queueTracks = append(m.queueTracks, msg.Tracks...)
		m.queueIDs = append(m.queueIDs, msg.IDs...)
		m.queue.SetTracks(m.queueTracks)
		m.appendLog(fmt.Sprintf("[library] queued %q (%d tracks)", msg.Label, len(msg.IDs)))
		return m, m.appendQueueCmd(msg.Tracks, msg.IDs, msg.Container)

	case views.PlayTracksMsg:
		if msg.PlaylistID == "" && len(msg.Tracks) == len(msg.IDs) && len(msg.Tracks) > 0 {
			switch {
			case msg.FromTop:
				msg.Tracks, msg.IDs = m.shuffleFirst(msg.Tracks, msg.IDs)
				first := msg.Tracks[0]
				msg.Track = &first
			case msg.StartIdx > 0 && msg.StartIdx < len(msg.Tracks):
				if m.playerState.ShuffleMode {
					msg.Tracks = moveToFront(msg.Tracks, msg.StartIdx)
					msg.IDs = moveToFront(msg.IDs, msg.StartIdx)
				} else {
					msg.Tracks = msg.Tracks[msg.StartIdx:]
					msg.IDs = msg.IDs[msg.StartIdx:]
				}
				first := msg.Tracks[0]
				msg.Track = &first
			}
		}
		if msg.Track != nil {
			m.playerState.Track = msg.Track
			m.applyTrackPalette(msg.Track)
		}
		m.playerState.Loading = true
		m.playerState.Playing = false
		m.playerState.Position = 0
		if len(msg.Tracks) > 0 {
			m.queueTracks = msg.Tracks
		} else if msg.Track != nil {
			m.queueTracks = []provider.Track{*msg.Track}
		}
		m.queueIDs = msg.IDs
		m.queue.SetTracks(m.queueTracks)
		if msg.PlaylistID != "" {
			cmds = append(cmds, m.playerCmd(func(p player.Player) error {
				return p.SetPlaylist(msg.PlaylistID, msg.StartIdx)
			}))
		} else {
			cmds = append(cmds, m.setQueueCmd(msg.Tracks, msg.IDs, msg.Container))
		}
		m.mode = modeNormal
		m.activePanel = -1

	case InitStatusMsg:
		m.initStatus = provider.Clean(string(msg))
		if m.introStep == introDone && m.initStatus != "" {
			m.errMsg = m.initStatus
			m.errExpiry = time.Now().Add(30 * time.Second)
		}

	case EngineReadyMsg:
		m.player = msg.Player
		m.provider = msg.Provider
		m.highFreqPos = false
		m.stateCh = msg.Player.Subscribe()
		m.library.m = views.NewLibrary(msg.Provider)
		// Re-apply the window size that was stored from the earlier WindowSizeMsg,
		// since the new inner LibraryModel starts with zero dimensions.
		m.search = views.NewSearch(msg.Provider)
		if m.width > 0 {
			contentW := m.activePanelInnerWidth()
			panelH := m.panelHeight()
			m.library.SetSize(contentW, panelH)
			m.search.SetSize(contentW, panelH)
		}
		if m.searchQuery != "" {
			cmds = append(cmds, m.scheduleSearch(m.searchQuery))
		}
		m.appendLog("[engine] backend: " + msg.Backend)
		var startup []tea.Cmd
		startup = append(startup, waitForState(m.stateCh))
		if !m.loggedOut {
			startup = append(startup, m.library.Init())
		}
		startup = append(startup, m.detectVibePlannerCmd())
		cmds = append(cmds, startup...)
		cmds = append(cmds, m.restoreAudioSettings()...)
		if m.memProfiling {
			cmds = append(cmds, memTick())
		}

	case vibePlannerDetectedMsg:
		if msg.planner != nil {
			m.vibePlanner = msg.planner
			m.vibe.SetBackend(msg.planner.Name())
			m.appendLog("[vibe] planner: " + msg.planner.Name())
		}

	case QueueSyncMsg:
		tracks := append([]provider.Track(nil), msg.Tracks...)
		ids := make([]string, len(tracks))
		for i, t := range tracks {
			ids[i] = views.PlaybackID(t)
		}
		m.queueTracks = tracks
		m.queueIDs = ids
		m.queue.SetTracks(m.queueTracks)
		if len(tracks) == 0 {
			m.queueMiniOffset = 0
			m.forgetSavedQueue()
		}

	case savedQueueMsg:
		cmds = append(cmds, m.restoreSavedQueue(msg))

	case memTickMsg:
		m.memStats = msg.stats
		if m.memProfiling {
			return m, memTick()
		}

	case InitErrMsg:
		m.appendLog("[init error] " + msg.Err.Error())
		m.errMsg = msg.Err.Error()
		m.errExpiry = time.Now().Add(30 * time.Second)
		m.introStep = introDone

	case saveVolumeMsg:
		m.cfg.SetVolume(msg.vol)
		m.volSaveDirty = true
		m.volSaveGen++
		gen := m.volSaveGen
		cmds = append(cmds, tea.Tick(volumeSaveDebounce, func(time.Time) tea.Msg {
			return flushVolumeSaveMsg{gen: gen}
		}))

	case flushVolumeSaveMsg:
		if msg.gen == m.volSaveGen {
			m.flushPendingVolumeSave()
		}

	case saveAudioQualityMsg:
		if err := m.cfg.SetAudioBitrate(msg.kbps); err != nil {
			m.appendLog(fmt.Sprintf("[quality] config error: %v", err))
			break
		}
		if err := m.cfg.Save(""); err != nil {
			m.appendLog(fmt.Sprintf("[quality] config save error: %v", err))
			break
		}
		if msg.savedOnly {
			m.errMsg = fmt.Sprintf("✓ Audio quality saved: %d kbps AAC (used next launch; current backend cannot switch live)", msg.kbps)
		} else {
			m.errMsg = fmt.Sprintf("✓ Audio quality saved: %d kbps AAC", msg.kbps)
		}
		m.errExpiry = time.Now().Add(3 * time.Second)

	case errMsg:
		m.appendLog("[error] " + msg.err.Error())
		m.errMsg = msg.err.Error()
		m.errExpiry = time.Now().Add(3 * time.Second)

	case playlistCreatedMsg:
		if m.loggedOut || msg.authGen != m.authGen {
			break
		}
		m.errMsg = "✓ Playlist \"" + msg.name + "\" saved"
		m.errExpiry = time.Now().Add(4 * time.Second)

	case playlistsForPickerMsg:
		if m.loggedOut || msg.authGen != m.authGen || msg.gen != m.playlistPickerGen {
			break // stale response; a newer fetch is in flight or logged out
		}
		m.playlistPickerLoading = false
		if msg.err != nil {
			m.mode = m.playlistPickerReturnMode
			m.errMsg = "could not load playlists"
			m.errExpiry = time.Now().Add(3 * time.Second)
			m.appendLog(fmt.Sprintf("[playlist] fetch error: %v", msg.err))
			break
		}
		m.playlistPickerItems = m.playlistPickerItems[:0]
		for _, pl := range msg.playlists {
			if !pl.ReadOnly {
				m.playlistPickerItems = append(m.playlistPickerItems, pl)
			}
		}
		if m.playlistPickerCursor >= len(m.playlistPickerItems) {
			m.playlistPickerCursor = 0
		}

	case trackAddedToPlaylistMsg:
		if m.loggedOut || msg.authGen != m.authGen {
			break
		}
		if msg.err != nil {
			m.errMsg = fmt.Sprintf("✗ add to playlist: %v", msg.err)
			m.appendLog(fmt.Sprintf("[playlist] add error: %v", msg.err))
		} else {
			m.errMsg = fmt.Sprintf("✓ Added to \"%s\"", msg.playlistName)
			m.appendLog(fmt.Sprintf("[playlist] added to %q", msg.playlistName))
		}
		m.errExpiry = time.Now().Add(3 * time.Second)

	case SessionExpiredMsg:
		if m.loggedOut {
			break
		}
		m.errMsg = "Session expired — opening browser to re-authenticate…"
		m.errExpiry = time.Now().Add(365 * 24 * time.Hour) // persists until restored

	case SessionRestoredMsg:
		m.loggedOut = false
		m.errMsg = "✓ Re-authenticated with Apple Music"
		m.errExpiry = time.Now().Add(5 * time.Second)
		if m.provider != nil {
			cmds = append(cmds, m.library.Init())
		}

	case RestartMsg:
		m.flushPendingVolumeSave()
		return m, tea.Quit

	case tea.PasteMsg:
		wasBlurred := m.blurred
		m.clearFocusClick()
		if wasBlurred {
			m.resumeFastGlow(&cmds)
		}
		cmd := m.handlePaste(msg.Content)
		cmds = append(cmds, cmd)

	case tea.BlurMsg:
		m.blurred = true
		m.focusedAt = time.Time{}
		m.suppressNextFocus = false

	case tea.FocusMsg:
		wasBlurred := m.blurred
		m.blurred = false
		if m.suppressNextFocus {
			m.suppressNextFocus = false
		} else {
			m.focusedAt = time.Now()
		}
		if wasBlurred {
			m.resumeFastGlow(&cmds)
		}

	case tea.MouseMsg:
		wasBlurred := m.blurred
		cmd := m.handleMouse(msg)
		if wasBlurred && !m.blurred {
			m.resumeFastGlow(&cmds)
		}
		cmds = append(cmds, cmd)

	case tea.KeyPressMsg:
		wasBlurred := m.blurred
		m.clearFocusClick()
		if wasBlurred {
			m.resumeFastGlow(&cmds)
		}
		cmd := m.handleKey(msg)
		cmds = append(cmds, cmd)

	default:
		// Forward library background loads.
		prevDrillErr := m.library.m.DrillErr()
		prevLoadErr := m.library.m.LoadErr()
		updated, libCmd := m.library.m.Update(msg)
		if err := updated.DrillErr(); err != nil && prevDrillErr == nil {
			m.appendLog("[library] playlist tracks error: " + err.Error())
			if !updated.InTracksPane() {
				m.errMsg = fmt.Sprintf("library: %s", provider.Clean(err.Error()))
				m.errExpiry = time.Now().Add(4 * time.Second)
			}
		}
		if err := updated.LoadErr(); err != nil && prevLoadErr == nil {
			m.appendLog("[library] load error: " + err.Error())
		}
		m.library.m = updated
		cmds = append(cmds, libCmd)
	}

	m.ensureErrTick(&cmds)
	m.syncPositionPollRate()
	return m, tea.Batch(cmds...)
}

func (m *Model) isLyricsPanelOpen() bool {
	return m.mode == modeNormal && !m.debugView &&
		m.activePanel >= 0 && m.activePanel < len(m.panels) &&
		m.panels[m.activePanel] == m.lyricsP
}

func (m *Model) syncPositionPollRate() {
	if m.player == nil {
		return
	}
	want := m.isLyricsPanelOpen()
	if want == m.highFreqPos {
		return
	}
	m.highFreqPos = want
	if ctrl, ok := m.player.(player.PositionPollController); ok {
		ctrl.SetHighFreqPosition(want)
	}
}

func (m *Model) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	k := msg.String()

	// ctrl+c always quits
	if k == "ctrl+c" {
		m.flushPendingVolumeSave()
		if m.player != nil {
			_ = m.player.Close()
		}
		return tea.Quit
	}

	switch m.mode {
	case modeSearch:
		return m.handleSearchKey(k, msg)
	case modeCommand:
		return m.handleCommandKeyMsg(k, msg)
	case modePlaylistPicker:
		return m.handlePlaylistPickerKey(k)
	default:
		return m.handleNormalKey(msg, k)
	}
}

func (m *Model) handlePaste(content string) tea.Cmd {
	switch {
	case m.mode == modeSearch:
		return m.insertSearchText(content, true)
	case m.mode == modeCommand:
		m.insertCommandText(content, true)
		return nil
	case m.vibe.IsFocused():
		return m.vibe.Update(tea.PasteMsg{Content: content})
	default:
		return nil
	}
}

func (m *Model) handleSearchKey(k string, msg tea.KeyPressMsg) tea.Cmd {
	switch k {
	case "esc":
		if m.search.InArtist() {
			m.search.CloseArtist()
			return nil
		}
		m.mode = modeNormal
		return nil
	case "enter":
		// Artist: open their albums in place of the results.
		if a := m.search.SelectedArtist(); a != nil {
			return m.openArtistCmd(*a)
		}
		// Track: play now — replaces queue and starts immediately.
		if t := m.search.SelectedTrack(); t != nil {
			tc := *t
			m.appendLog(fmt.Sprintf("[queue] play now: %s — %s", tc.Artist, tc.Title))
			m.queueTracks = []provider.Track{tc}
			m.queueIDs = []string{views.PlaybackID(tc)}
			m.playerState.Track = &tc
			m.playerState.Loading = true
			m.playerState.Playing = false
			m.playerState.Position = 0
			m.queue.SetTracks(m.queueTracks)
			m.mode = modeNormal
			return m.setQueueCmd(m.queueTracks, m.queueIDs, provider.Container{})
		}
		// Album: fetch all tracks then play.
		if a := m.search.SelectedAlbum(); a != nil {
			m.playerState.Loading = true
			return m.fetchSearchCollectionCmd(a, nil, true, false)
		}
		// Playlist: fetch all tracks then play.
		if p := m.search.SelectedPlaylist(); p != nil {
			m.playerState.Loading = true
			return m.fetchSearchCollectionCmd(nil, p, true, false)
		}
		return nil
	case "tab":
		// Track: add to queue — appends without interrupting playback.
		if t := m.search.SelectedTrack(); t != nil {
			tc := *t
			m.appendLog(fmt.Sprintf("[queue] append: %s — %s", tc.Artist, tc.Title))
			m.queueTracks = append(m.queueTracks, tc)
			m.queueIDs = append(m.queueIDs, views.PlaybackID(tc))
			m.queue.SetTracks(m.queueTracks)
			return m.appendQueueCmd([]provider.Track{tc}, []string{views.PlaybackID(tc)}, provider.Container{})
		}
		// Album: fetch all tracks then add to queue.
		if a := m.search.SelectedAlbum(); a != nil {
			return m.fetchSearchCollectionCmd(a, nil, false, false)
		}
		// Playlist: fetch all tracks then add to queue.
		if p := m.search.SelectedPlaylist(); p != nil {
			return m.fetchSearchCollectionCmd(nil, p, false, false)
		}
		return nil
	case "shift+tab":
		// Track: play next.
		if t := m.search.SelectedTrack(); t != nil {
			tc := *t
			return m.playNextCmd(tc.Artist+" — "+tc.Title, []provider.Track{tc}, []string{views.PlaybackID(tc)})
		}
		// Album: fetch all tracks then play next.
		if a := m.search.SelectedAlbum(); a != nil {
			return m.fetchSearchCollectionCmd(a, nil, false, true)
		}
		// Playlist: fetch all tracks then play next.
		if p := m.search.SelectedPlaylist(); p != nil {
			return m.fetchSearchCollectionCmd(nil, p, false, true)
		}
		return nil
	case "ctrl+r":
		// Start radio seeded by the selected search track. A bare "r" would
		// steal a letter from the live search query, so this mirrors ctrl+p
		// (playlist picker) below.
		if t := m.search.SelectedTrack(); t != nil {
			return m.startRadioFrom(t)
		}
		return nil
	case "up", "down", "pgup", "pgdown",
		"ctrl+up", "ctrl+down", "shift+up", "shift+down":
		_, cmd := m.search.Update(msg)
		return cmd
	case "left":
		runes := []rune(m.searchQuery)
		m.searchCursor = min(max(m.searchCursor, 0), len(runes))
		if m.searchCursor > 0 {
			m.searchCursor--
		}
		return nil
	case "right":
		runes := []rune(m.searchQuery)
		m.searchCursor = min(max(m.searchCursor, 0), len(runes))
		if m.searchCursor < len(runes) {
			m.searchCursor++
		}
		return nil
	case "home", "ctrl+a":
		m.searchCursor = 0
		return nil
	case "end", "ctrl+e":
		m.searchCursor = len([]rune(m.searchQuery))
		return nil
	case "backspace":
		runes := []rune(m.searchQuery)
		m.searchCursor = min(max(m.searchCursor, 0), len(runes))
		if m.searchCursor > 0 {
			runes = append(runes[:m.searchCursor-1], runes[m.searchCursor:]...)
			m.searchQuery = string(runes)
			m.searchCursor--
			return m.scheduleSearch(m.searchQuery)
		}
		return nil
	case "delete":
		runes := []rune(m.searchQuery)
		m.searchCursor = min(max(m.searchCursor, 0), len(runes))
		if m.searchCursor < len(runes) {
			runes = append(runes[:m.searchCursor], runes[m.searchCursor+1:]...)
			m.searchQuery = string(runes)
			return m.scheduleSearch(m.searchQuery)
		}
		return nil
	case "ctrl+w":
		// Delete word before cursor.
		runes := []rune(m.searchQuery)
		m.searchCursor = min(max(m.searchCursor, 0), len(runes))
		if m.searchCursor > 0 {
			i := m.searchCursor - 1
			for i > 0 && runes[i-1] != ' ' {
				i--
			}
			runes = append(runes[:i], runes[m.searchCursor:]...)
			m.searchQuery = string(runes)
			m.searchCursor = i
			return m.scheduleSearch(m.searchQuery)
		}
		return nil
	case "ctrl+u":
		// Delete everything before cursor.
		runes := []rune(m.searchQuery)
		m.searchCursor = min(max(m.searchCursor, 0), len(runes))
		m.searchQuery = string(runes[m.searchCursor:])
		m.searchCursor = 0
		return m.scheduleSearch(m.searchQuery)
	case "ctrl+p":
		// Open playlist picker for the currently selected search result.
		if t := m.search.SelectedTrack(); t != nil {
			return m.openPlaylistPicker(t)
		}
		return nil
	case "space":
		return m.insertSearchText(" ", false)
	default:
		if text := extractPrintableKeyText(k, msg); text != "" {
			return m.insertSearchText(text, false)
		}
	}
	return nil
}

const maxInputRunes = views.MaxInputRunes

func sanitizeSingleLineInput(s string, maxRunes int, collapseNewlines bool) []rune {
	return views.SanitizeSingleLineInput(s, maxRunes, collapseNewlines)
}

func extractPrintableKeyText(k string, msg tea.KeyPressMsg) string {
	if msg.Mod&tea.ModCtrl != 0 {
		return ""
	}
	if msg.Text != "" {
		return msg.Text
	}
	if msg.Mod == 0 && utf8.RuneCountInString(k) == 1 {
		return k
	}
	return ""
}

func (m *Model) insertSearchText(raw string, collapseNewlines bool) tea.Cmd {
	runes := []rune(m.searchQuery)
	m.searchCursor = min(max(m.searchCursor, 0), len(runes))
	remaining := maxInputRunes - len(runes)
	if remaining <= 0 {
		return nil
	}
	ins := sanitizeSingleLineInput(raw, remaining, collapseNewlines)
	if len(ins) == 0 {
		return nil
	}
	next := make([]rune, 0, len(runes)+len(ins))
	next = append(next, runes[:m.searchCursor]...)
	next = append(next, ins...)
	next = append(next, runes[m.searchCursor:]...)
	m.searchQuery = string(next)
	m.searchCursor += len(ins)
	return m.scheduleSearch(m.searchQuery)
}

func (m *Model) insertCommandText(raw string, collapseNewlines bool) {
	curLen := utf8.RuneCountInString(m.cmdBuf)
	remaining := maxInputRunes - curLen
	if remaining <= 0 {
		return
	}
	ins := sanitizeSingleLineInput(raw, remaining, collapseNewlines)
	if len(ins) == 0 {
		return
	}
	m.cmdBuf += string(ins)
	m.cmdSuggIdx = 0
}

// ── Command palette ───────────────────────────────────────────────────────

// cmdEntry describes a single command shown in the command palette.
type cmdEntry struct {
	trigger     string // prefix matched against cmdBuf
	usage       string // full usage shown to the user
	description string
}

// allCommands is the master list shown in the command palette.
var allCommands = []cmdEntry{
	{"save", "save <name>", "Save queue as a playlist in Apple Music"},
	{"seek", "seek <seconds>", "Jump to a position in the current song"},
	{"restore", "restore", "Bring back the queue from your last session, paused"},
	{"discover", "discover <n>|auto|drift|refresh", "Queue n songs, auto-discover, toggle adaptive drift, or refresh upcoming"},
	{"vibe", "vibe [backend] [model]", "Select or inspect the Vibe AI backend (auto, apple-fm, ollama, lmstudio, llamacpp, omp, claude, gemini, gemini-acp, codex, codex-acp, copilot, opencode, opencode-acp, llm, keyword)"},
	{"vol", "vol <0-100|+n|-n>", "Set, raise, or lower volume (e.g. vol 80, vol +10, vol -5)"},
	{"quality", "quality <high|standard|256|64>", "Set Apple Music AAC bitrate"},
	{"art", "art", "Toggle album-art view (cover + track info instead of the bar)"},
	{"art full", "art full", "Toggle a full-screen Now Playing view with a large cover"},
	{"mute", "mute", "Toggle mute"},
	{"login", "login", "Connect or re-authenticate your Apple Music account"},
	{"logout", "logout", "Log out and clear saved Apple Music user token"},
	{"about", "about", "Show information about vibez"},
	{"donate", "donate", "Support vibez development by donating"},
	{"debug-logs", "debug-logs", "Toggle debug log panel"},
	{"rescan", "rescan", "Rescan local music directory in hybrid playback mode"},
	{"q", "q", "Quit vibez"},
	{"quit", "quit", "Quit vibez"},
}

// commandSuggestions returns commands whose trigger starts with the current
// cmdBuf, or all commands when the buffer is empty.
func (m *Model) commandSuggestions() []cmdEntry {
	var out []cmdEntry
	for _, c := range allCommands {
		if m.cmdBuf == "" || strings.HasPrefix(c.trigger, m.cmdBuf) ||
			strings.HasPrefix(c.usage, m.cmdBuf) {
			out = append(out, c)
		}
	}
	return out
}

func (m *Model) handleCommandKey(k string) tea.Cmd {
	return m.handleCommandKeyMsg(k, tea.KeyPressMsg{})
}

func (m *Model) handleCommandKeyMsg(k string, msg tea.KeyPressMsg) tea.Cmd {
	switch k {
	case "esc":
		m.mode = modeNormal
		m.cmdBuf = ""
		m.cmdSuggIdx = 0
	case "enter":
		cmd := m.cmdBuf
		m.cmdBuf = ""
		m.cmdSuggIdx = 0
		m.mode = modeNormal
		return m.executeCommand(cmd)
	case "tab":
		suggs := m.commandSuggestions()
		if len(suggs) > 0 {
			if m.cmdSuggIdx >= len(suggs) {
				m.cmdSuggIdx = len(suggs) - 1
			}
			m.cmdBuf = suggs[m.cmdSuggIdx].usage
			if idx := strings.Index(m.cmdBuf, " <"); idx >= 0 {
				m.cmdBuf = m.cmdBuf[:idx+1]
			}
		}
	case "up", "ctrl+p":
		m.moveCmdSuggestion(-1)
	case "down", "ctrl+n":
		m.moveCmdSuggestion(1)
	case "ctrl+u":
		m.cmdBuf = ""
		m.cmdSuggIdx = 0
	case "ctrl+w":
		runes := []rune(m.cmdBuf)
		i := len(runes)
		for i > 0 && runes[i-1] == ' ' {
			i--
		}
		for i > 0 && runes[i-1] != ' ' {
			i--
		}
		m.cmdBuf = string(runes[:i])
		m.cmdSuggIdx = 0
	case "backspace":
		if len(m.cmdBuf) > 0 {
			_, size := utf8.DecodeLastRuneInString(m.cmdBuf)
			m.cmdBuf = m.cmdBuf[:len(m.cmdBuf)-size]
			m.cmdSuggIdx = 0
		}
	case "space":
		m.insertCommandText(" ", false)
	default:
		if text := extractPrintableKeyText(k, msg); text != "" {
			m.insertCommandText(text, false)
		}
	}
	return nil
}

func (m *Model) moveCmdSuggestion(delta int) {
	suggs := m.commandSuggestions()
	if len(suggs) == 0 {
		return
	}
	idx := min(len(suggs)-1, max(0, m.cmdSuggIdx))
	m.cmdSuggIdx = min(len(suggs)-1, max(0, idx+delta))
}

// checkArtColor reports whether the terminal can show covers, and tells the
// user when it can't.
func (m *Model) checkArtColor() bool {
	if m.supportsArtColor != nil && m.supportsArtColor() {
		return true
	}
	m.errMsg = "album art needs a terminal with at least 256 colours"
	m.errExpiry = time.Now().Add(3 * time.Second)
	return false
}

func (m *Model) executeCommand(cmd string) tea.Cmd {
	switch {
	case cmd == "q" || cmd == "quit":
		m.flushPendingVolumeSave()
		if m.player != nil {
			_ = m.player.Close()
		}
		return tea.Quit
	case cmd == "about":
		for i, p := range m.panels {
			if p == m.aboutP {
				m.activePanel = i
				break
			}
		}
		return nil
	case cmd == "donate":
		m.errMsg = "✓ Opening donation link..."
		m.errExpiry = time.Now().Add(5 * time.Second)
		return func() tea.Msg {
			_ = openURL("https://ko-fi.com/pelpsi")
			return nil
		}
	case cmd == "debug-logs":
		m.debugView = !m.debugView
		m.debugScroll = 0
		return nil
	case strings.HasPrefix(cmd, "discover"):
		arg := strings.TrimSpace(strings.TrimPrefix(cmd, "discover"))
		switch arg {
		case "", "auto":
			return m.startDiscovery(true, discovery.DefaultAutoRefillCap)
		case "drift":
			m.discovery.drift = !m.discovery.drift
			m.syncDiscoveryView()
			state := "off"
			if m.discovery.drift {
				state = "on"
			}
			m.appendLog("[discovery] adaptive drift " + state)
			return nil
		case "refresh":
			if !m.discovery.enabled {
				m.errMsg = "discovery mode is not active"
				m.errExpiry = time.Now().Add(3 * time.Second)
				return nil
			}
			return m.refreshDiscoveryQueue()
		}
		n, err := strconv.Atoi(arg)
		if err != nil || n <= 0 {
			m.errMsg = ":discover requires a positive number, 'auto', 'drift', or 'refresh'"
			m.errExpiry = time.Now().Add(3 * time.Second)
			return nil
		}
		return m.startDiscovery(false, n)
	case cmd == "art full":
		if m.fullArt {
			m.fullArt = false
			m.appendLog("[art] full-screen view off")
			return nil
		}
		if !m.checkArtColor() {
			return nil
		}
		m.fullArt = true
		m.appendLog("[art] full-screen view on")
		m.activePanel = -1
		m.debugView = false
		return m.fetchArtworkCmd(m.artwork.url, m.artworkGen)
	case cmd == "art":
		if !m.artMode && !m.checkArtColor() {
			return nil
		}
		m.fullArt = false
		m.artMode = !m.artMode
		m.cfg.SetAlbumArt(m.artMode)
		if err := m.cfg.Save(""); err != nil {
			m.appendLog(fmt.Sprintf("[art] config save error: %v", err))
		}
		if m.artMode {
			m.appendLog("[art] album-art view on")
			// Covers aren't downloaded while the art view is off, so fetch
			// the current track's cover now if we don't have it yet.
			return m.fetchArtworkCmd(m.artwork.url, m.artworkGen)
		}
		m.appendLog("[art] album-art view off")
		return nil

	case cmd == "mute":
		return m.toggleMute()

	case cmd == "restore":
		return m.loadSavedQueue()

	case cmd == "login" || cmd == "auth":
		if m.onReauth != nil {
			m.errMsg = "✓ Opening browser for Apple Music login…"
			m.errExpiry = time.Now().Add(30 * time.Second)
			m.appendLog("[auth] user requested :login")
			return m.onReauth()
		}
		m.errMsg = "login is only available in Apple Music mode"
		m.errExpiry = time.Now().Add(4 * time.Second)
		return nil

	case cmd == "logout":
		if m.cfg != nil {
			m.cfg.SetUserToken("")
			if err := m.cfg.Save(""); err != nil {
				m.errMsg = fmt.Sprintf("logout save error: %v", err)
				m.errExpiry = time.Now().Add(4 * time.Second)
				return nil
			}
		}
		m.removeSavedQueue()
		if m.onLogout != nil {
			m.onLogout()
		}
		m.loggedOut = true
		m.authGen++
		m.searchGen++
		m.playlistPickerGen++
		m.artworkGen++
		if inv, ok := m.provider.(interface{ InvalidateLibraryCache() }); ok {
			inv.InvalidateLibraryCache()
		}
		m.queueTracks = nil
		m.queueIDs = nil
		m.queueMiniOffset = 0
		m.queue.SetTracks(nil)
		m.playerState.Track = nil
		m.playerState.Playing = false
		m.playerState.Loading = false
		m.playerState.Position = 0
		m.cancelDiscoverySearch()
		m.discovery = discoveryMode{}
		m.syncDiscoveryView()
		m.stopRadio()
		m.radio.skipped = nil
		m.playlistPickerTrack = nil
		m.playlistPickerItems = nil
		m.playlistPickerCursor = 0
		m.playlistPickerLoading = false
		if m.mode == modePlaylistPicker {
			m.mode = modeNormal
		}
		if m.library != nil {
			m.library.m.Reset()
		}
		if m.feedP != nil {
			m.feedP.m.Reset()
		}
		if m.search != nil {
			m.search.Reset()
		}
		if m.lyricsP != nil {
			m.lyricsP.m.Reset()
		}
		if m.vibe != nil {
			m.vibe.Reset()
		}
		m.lastLyricsTrackID = ""
		m.artwork = artworkCache{rendered: map[art.Size][]string{}}
		clear(m.artworkLRU)
		m.artworkLRUOrder = nil
		styles.ClearArtworkPalette()
		clear(m.ratings)
		clear(m.checkedRatings)
		m.debugLog = nil
		m.debugScroll = 0
		m.appendLog("[auth] logged out of Apple Music")
		m.errMsg = "✓ Logged out of Apple Music (use :login to reconnect)"
		m.errExpiry = time.Now().Add(5 * time.Second)
		if m.player != nil {
			return m.playerCmd(func(p player.Player) error {
				return errors.Join(p.ClearQueue(), p.Stop())
			})
		}
		return nil

	case strings.HasPrefix(cmd, "quality"):
		name, arg, _ := strings.Cut(cmd, " ")
		arg = strings.TrimSpace(arg)
		if arg == "" {
			m.errMsg = ":" + name + " requires high, standard, 256, or 64"
			m.errExpiry = time.Now().Add(3 * time.Second)
			return nil
		}
		kbps, err := audioquality.Parse(arg)
		if err != nil {
			m.errMsg = err.Error()
			m.errExpiry = time.Now().Add(4 * time.Second)
			return nil
		}
		m.appendLog(fmt.Sprintf("[quality] → %d kbps AAC", kbps))
		p := m.player
		return func() tea.Msg {
			if p == nil {
				return errMsg{fmt.Errorf("no player")}
			}
			if err := p.SetAudioBitrate(kbps); err != nil {
				if errors.Is(err, player.ErrAudioBitrateSavedPreferenceOnly) {
					return saveAudioQualityMsg{kbps: kbps, savedOnly: true}
				}
				return errMsg{err}
			}
			return saveAudioQualityMsg{kbps: kbps}
		}

	case strings.HasPrefix(cmd, "vol"):
		arg := strings.TrimSpace(strings.TrimPrefix(cmd, "vol"))
		if arg == "" {
			m.errMsg = fmt.Sprintf("volume: %d%%", int(m.playerState.Volume*100))
			m.errExpiry = time.Now().Add(3 * time.Second)
			return nil
		}
		var newVol float64
		switch {
		case strings.HasPrefix(arg, "+"):
			delta, err := strconv.Atoi(arg[1:])
			if err != nil || delta < 0 {
				m.errMsg = ":vol +n requires a positive number"
				m.errExpiry = time.Now().Add(3 * time.Second)
				return nil
			}
			newVol = clamp(m.playerState.Volume+float64(delta)/100, 0, 1)
		case strings.HasPrefix(arg, "-"):
			delta, err := strconv.Atoi(arg[1:])
			if err != nil || delta < 0 {
				m.errMsg = ":vol -n requires a positive number"
				m.errExpiry = time.Now().Add(3 * time.Second)
				return nil
			}
			newVol = clamp(m.playerState.Volume-float64(delta)/100, 0, 1)
		default:
			n, err := strconv.Atoi(arg)
			if err != nil || n < 0 || n > 100 {
				m.errMsg = ":vol requires 0-100, +n, or -n"
				m.errExpiry = time.Now().Add(3 * time.Second)
				return nil
			}
			newVol = float64(n) / 100
		}
		m.preMuteVol = -1 // clear mute state on explicit vol change
		m.appendLog(fmt.Sprintf("[vol] → %.0f%%", newVol*100))
		vol := newVol
		p := m.player
		return func() tea.Msg {
			if p == nil {
				return errMsg{fmt.Errorf("no player")}
			}
			if err := p.SetVolume(vol); err != nil {
				return errMsg{err}
			}
			return saveVolumeMsg{vol}
		}

	case strings.HasPrefix(cmd, "seek"):
		arg := strings.TrimSpace(strings.TrimPrefix(cmd, "seek"))
		if arg == "" {
			if m.playerState.Track != nil {
				m.errMsg = fmt.Sprintf("position: %s / %s",
					views.FormatDuration(m.playerState.Position),
					views.FormatDuration(m.playerState.Track.Duration))
				m.errExpiry = time.Now().Add(3 * time.Second)
			}
			return nil
		}
		n, err := strconv.Atoi(arg)
		if err != nil || n < 0 {
			m.errMsg = ":seek requires a non-negative number of seconds"
			m.errExpiry = time.Now().Add(3 * time.Second)
			return nil
		}
		pos := time.Duration(n) * time.Second
		m.appendLog(fmt.Sprintf("[player] seek → %s", views.FormatDuration(pos)))
		return m.playerCmd(func(p player.Player) error { return p.Seek(pos) })

	case cmd == "vibe" || strings.HasPrefix(cmd, "vibe "):
		arg := strings.TrimSpace(strings.TrimPrefix(cmd, "vibe"))
		if arg == "" {
			active := "keyword"
			if m.vibePlanner != nil {
				active = m.vibePlanner.Name()
			}
			m.errMsg = fmt.Sprintf("vibe backend: %s (use :vibe <auto|apple-fm|ollama|lmstudio|llamacpp|omp|gemini|gemini-acp|copilot|opencode|opencode-acp|claude|codex|codex-acp|llm|keyword> [model])", active)
			m.errExpiry = time.Now().Add(5 * time.Second)
			return nil
		}
		fields := strings.Fields(arg)
		backend := strings.ToLower(fields[0])
		var modelArg string
		if len(fields) > 1 {
			validatedModel, err := vibe.ValidateCLIModelName(strings.Join(fields[1:], " "))
			if err != nil {
				m.errMsg = fmt.Sprintf(":vibe %v", err)
				m.errExpiry = time.Now().Add(4 * time.Second)
				return nil
			}
			modelArg = validatedModel
		}
		switch {
		case vibe.NormalizeAppleFMBackend(backend):
			backend = "apple-fm"
		case backend == "auto" || backend == "ollama" || backend == "lmstudio" || backend == "llamacpp" || backend == "llama.cpp" || backend == "llama-server" || backend == "openai" || backend == "keyword":
		case vibe.NormalizeACPBackend(backend) != "":
			acpAgent := vibe.NormalizeACPBackend(backend)
			if strings.HasSuffix(acpAgent, "-acp") {
				backend = acpAgent
			} else {
				backend = acpAgent + "-acp"
			}
			if m.cfg.IsVibeLocalOnly() {
				m.errMsg = fmt.Sprintf(":vibe %s blocked by vibe_privacy=local-only", backend)
				m.errExpiry = time.Now().Add(4 * time.Second)
				return nil
			}
		case vibe.NormalizeCLIAgent(backend) != "":
			backend = vibe.NormalizeCLIAgent(backend)
			if m.cfg.IsVibeLocalOnly() {
				m.errMsg = fmt.Sprintf(":vibe %s blocked by vibe_privacy=local-only", backend)
				m.errExpiry = time.Now().Add(4 * time.Second)
				return nil
			}
		default:
			m.errMsg = fmt.Sprintf(":vibe unknown backend %q (valid: auto, apple-fm, ollama, lmstudio, llamacpp, omp, gemini, gemini-acp, copilot, opencode, opencode-acp, claude, codex, codex-acp, llm, keyword)", backend)
			m.errExpiry = time.Now().Add(4 * time.Second)
			return nil
		}
		if m.cfg != nil {
			m.cfg.SetVibeConfig(backend, modelArg)
			if err := m.cfg.Save(""); err != nil {
				m.appendLog(fmt.Sprintf("[vibe] config save error: %v", err))
			}
		}
		m.appendLog(fmt.Sprintf("[vibe] backend set to %q (model=%q)", backend, modelArg))
		m.errMsg = fmt.Sprintf("✓ Vibe backend → %s", strings.TrimSpace(backend+" "+modelArg))
		m.errExpiry = time.Now().Add(4 * time.Second)
		return m.detectVibePlannerCmd()

	case cmd == "rescan":
		if m.onRescan == nil {
			m.errMsg = "rescan is only available in hybrid playback mode"
			m.errExpiry = time.Now().Add(4 * time.Second)
			return nil
		}
		started, msg := m.onRescan()
		if started {
			m.hybrid.enabled = true
			m.hybrid.scanning = true
			m.hybrid.err = ""
		} else if strings.Contains(msg, "music_dir is not set") {
			m.hybrid.enabled = true
			m.hybrid.scanning = false
			m.hybrid.err = "no dir"
			m.appendLog("[hybrid] " + msg)
		}
		if msg != "" {
			if started {
				m.errMsg = "✓ " + msg
			} else {
				m.errMsg = msg
			}
			m.errExpiry = time.Now().Add(4 * time.Second)
		}
		return nil

	case strings.HasPrefix(cmd, "save "), strings.HasPrefix(cmd, "save-playlist "):
		name := cmd
		for _, prefix := range []string{"save-playlist ", "save "} {
			name = strings.TrimPrefix(name, prefix)
		}
		name = strings.TrimSpace(name)
		if name == "" {
			m.errMsg = ":save requires a playlist name"
			m.errExpiry = time.Now().Add(3 * time.Second)
			return nil
		}
		ids := make([]string, len(m.queueTracks))
		for i, t := range m.queueTracks {
			ids[i] = views.PlaybackID(t)
		}
		return m.createPlaylistCmd(name, ids)
	}
	m.errMsg = fmt.Sprintf("unknown command: %s", cmd)
	m.errExpiry = time.Now().Add(3 * time.Second)
	return nil
}

func (m *Model) createPlaylistCmd(name string, ids []string) tea.Cmd {
	m.appendLog(fmt.Sprintf("[playlist] creating %q with %d tracks", name, len(ids)))
	prov := m.provider
	authGen := m.authGen
	idsSnap := slices.Clone(ids)
	return func() tea.Msg {
		if prov == nil {
			return errMsg{fmt.Errorf("no provider")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, err := prov.CreatePlaylist(ctx, name, idsSnap)
		if err != nil {
			return errMsg{fmt.Errorf("save-playlist: %w", err)}
		}
		return playlistCreatedMsg{name: name, authGen: authGen}
	}
}

func (m *Model) getCachedArtwork(url string) (image.Image, bool) {
	if url == "" || len(m.artworkLRU) == 0 {
		return nil, false
	}
	img, ok := m.artworkLRU[url]
	if !ok {
		return nil, false
	}
	n := len(m.artworkLRUOrder)
	if n > 0 && m.artworkLRUOrder[n-1] != url {
		for i, u := range m.artworkLRUOrder {
			if u == url {
				copy(m.artworkLRUOrder[i:], m.artworkLRUOrder[i+1:])
				m.artworkLRUOrder[n-1] = url
				break
			}
		}
	}
	return img, true
}

func (m *Model) putCachedArtwork(url string, img image.Image) {
	if url == "" || img == nil {
		return
	}
	if m.artworkLRU == nil {
		m.artworkLRU = make(map[string]image.Image, maxArtworkLRUCache)
	}
	if _, exists := m.artworkLRU[url]; exists {
		m.artworkLRU[url] = img
		_, _ = m.getCachedArtwork(url)
		return
	}
	for len(m.artworkLRUOrder) >= maxArtworkLRUCache {
		oldest := m.artworkLRUOrder[0]
		copy(m.artworkLRUOrder, m.artworkLRUOrder[1:])
		m.artworkLRUOrder = m.artworkLRUOrder[:len(m.artworkLRUOrder)-1]
		delete(m.artworkLRU, oldest)
	}
	m.artworkLRU[url] = img
	m.artworkLRUOrder = append(m.artworkLRUOrder, url)
}

func (m *Model) nextQueuedTrack(current *provider.Track) *provider.Track {
	if current == nil || len(m.queueTracks) < 2 {
		return nil
	}
	curID := views.PlaybackID(*current)
	for i, t := range m.queueTracks {
		if views.PlaybackID(t) == curID && i+1 < len(m.queueTracks) {
			next := m.queueTracks[i+1]
			return &next
		}
	}
	return nil
}

func (m *Model) prefetchNextArtworkCmd(current *provider.Track) tea.Cmd {
	if current == nil || m.supportsArtColor == nil || !m.supportsArtColor() {
		return nil
	}
	next := m.nextQueuedTrack(current)
	if next == nil || next.ArtworkURL == "" || next.ArtworkURL == current.ArtworkURL {
		return nil
	}
	if _, ok := m.getCachedArtwork(next.ArtworkURL); ok {
		return nil
	}
	url := next.ArtworkURL
	client := m.artHTTP
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		img, err := art.FetchAndDecode(ctx, client, url, 5<<20)
		if err != nil {
			return nil
		}
		return artworkPrefetchMsg{url: url, img: img}
	}
}

func (m *Model) fetchArtworkCmd(url string, gen int) tea.Cmd {
	if url == "" || m.supportsArtColor == nil || !m.supportsArtColor() {
		return nil
	}
	if m.artwork.url == url && gen == m.artworkGen && (m.artwork.img != nil || m.artwork.failed) {
		return nil
	}
	if cachedImg, ok := m.getCachedArtwork(url); ok {
		return func() tea.Msg {
			return artworkLoadedMsg{url: url, gen: gen, img: cachedImg}
		}
	}
	client := m.artHTTP
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		img, err := art.FetchAndDecode(ctx, client, url, 5<<20)
		return artworkLoadedMsg{url: url, gen: gen, img: img, err: err}
	}
}

// fetchLyricsCmd fetches lyrics for t from LRCLIB asynchronously.
func (m *Model) fetchLyricsCmd(t *provider.Track) tea.Cmd {
	trackID := views.PlaybackID(*t)
	artist, title, album, dur := t.Artist, t.Title, t.Album, t.Duration
	client := m.lyricsClient
	authGen := m.authGen
	return func() tea.Msg {
		if client == nil {
			return lyricsResultMsg{trackID: trackID, err: errors.New("no lyrics client"), authGen: authGen}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := client.Fetch(ctx, artist, title, album, dur)
		return lyricsResultMsg{trackID: trackID, result: res, err: err, authGen: authGen}
	}
}

// fetchFeedCmd fetches personalised recommendations from the provider asynchronously.
func (m *Model) fetchFeedCmd() tea.Cmd {
	prov := m.provider
	authGen := m.authGen
	return func() tea.Msg {
		if prov == nil {
			return feedResultMsg{err: errors.New("no provider"), authGen: authGen}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if wp, ok := prov.(interface {
			GetRecommendationsWithWarnings(context.Context) ([]provider.RecommendationGroup, []string, error)
		}); ok {
			groups, warnings, err := wp.GetRecommendationsWithWarnings(ctx)
			return feedResultMsg{groups: groups, warnings: warnings, err: err, authGen: authGen}
		}
		groups, err := prov.GetRecommendations(ctx)
		return feedResultMsg{groups: groups, err: err, authGen: authGen}
	}
}

// openArtistCmd shows the artist in the search view and fetches their albums.
func (m *Model) openArtistCmd(artist provider.Artist) tea.Cmd {
	m.search.OpenArtist(artist)
	m.appendLog(fmt.Sprintf("[search] loading artist %q (id=%s)…", artist.Name, artist.ID))
	prov := m.provider
	authGen := m.authGen
	return func() tea.Msg {
		if prov == nil {
			return artistAlbumsMsg{artist: artist, err: errors.New("no provider"), authGen: authGen}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		albums, err := prov.GetArtistAlbums(ctx, artist.ID)
		return artistAlbumsMsg{artist: artist, albums: albums, err: err, authGen: authGen}
	}
}

// fetchSearchCollectionCmd loads all tracks for a search result album or playlist,
// then either replaces the queue (play=true) or appends to it (play=false).
//
// Album routing: search results only contain catalog albums (library albums are
// excluded from Search to avoid returning a subset of the full release), so
// GetAlbumTracks is always used directly with the album's catalog ID.
//
// Playlist routing: IDs starting with "p." are library playlists; everything else
// uses the catalog endpoint.
func (m *Model) fetchSearchCollectionCmd(album *provider.Album, playlist *provider.Playlist, play bool, playNext bool) tea.Cmd {
	prov := m.provider
	authGen := m.authGen
	if album != nil {
		snap := *album
		m.appendLog(fmt.Sprintf("[search] loading album %q (id=%s)…", snap.Title, snap.ID))
		return func() tea.Msg {
			if prov == nil {
				return searchCollectionTracksMsg{label: snap.Title, err: errors.New("no provider"), authGen: authGen}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			tracks, err := prov.GetAlbumTracks(ctx, snap.ID)
			return searchCollectionTracksMsg{label: snap.Title, container: provider.Container{Kind: "album", ID: snap.ID}, tracks: tracks, play: play, playNext: playNext, err: err, authGen: authGen}
		}
	}
	if playlist != nil {
		snap := *playlist
		isLibrary := strings.HasPrefix(snap.ID, "p.")
		m.appendLog(fmt.Sprintf("[search] loading playlist %q…", snap.Name))
		return func() tea.Msg {
			if prov == nil {
				return searchCollectionTracksMsg{label: snap.Name, err: errors.New("no provider"), authGen: authGen}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			var tracks []provider.Track
			var err error
			if isLibrary {
				tracks, err = prov.GetPlaylistTracks(ctx, snap.ID)
			} else {
				tracks, err = prov.GetCatalogPlaylistTracks(ctx, snap.ID)
			}
			return searchCollectionTracksMsg{label: snap.Name, container: provider.Container{Kind: "playlist", ID: snap.ID}, tracks: tracks, play: play, playNext: playNext, err: err, authGen: authGen}
		}
	}
	return nil
}

// fetchFeedItemTracksCmd loads the tracks for a recommendation item then either
// plays them (play=true) or appends them to the queue.
func (m *Model) fetchFeedItemTracksCmd(item *provider.RecommendationItem, play bool, playNext bool) tea.Cmd {
	if item == nil {
		return nil
	}
	snap := *item
	prov := m.provider
	authGen := m.authGen
	m.appendLog(fmt.Sprintf("[feed] loading %q (%s)…", snap.Title, snap.Kind))
	return func() tea.Msg {
		if prov == nil {
			return feedTracksMsg{item: snap, err: errors.New("no provider"), authGen: authGen}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var tracks []provider.Track
		var err error
		switch snap.Kind {
		case "album":
			tracks, err = prov.GetAlbumTracks(ctx, snap.ID)
		case "playlist":
			tracks, err = prov.GetCatalogPlaylistTracks(ctx, snap.ID)
		case "station":
			tracks, err = prov.GetStationTracks(ctx, snap.ID)
		default:
			err = fmt.Errorf("unknown kind %q", snap.Kind)
		}
		return feedTracksMsg{item: snap, tracks: tracks, play: play, playNext: playNext, err: err, authGen: authGen}
	}
}

// enableRadio resets radio session state around seed while disabling mutually
// exclusive discovery mode.
func (m *Model) enableRadio(seed provider.Track, refilling bool, logMsg string) {
	m.stopDiscovery(false)
	m.radio.generation++
	m.radio.enabled = true
	m.radio.seed = &seed
	m.radio.skipped = nil
	m.radio.refilling = refilling
	m.radio.triggeredForID = ""
	m.radio.retries = 0
	m.appendLog(logMsg)
}

// Players that report Apple Music activity keep the source on each queue entry.
type containerQueuer interface {
	SetQueueFrom([]string, provider.Container) error
	AppendQueueFrom([]string, provider.Container) error
}

func setQueueFrom(p player.Player, ids []string, c provider.Container) error {
	if q, ok := p.(containerQueuer); ok {
		return q.SetQueueFrom(ids, c)
	}
	return p.SetQueue(ids)
}

func appendQueueFrom(p player.Player, ids []string, c provider.Container) error {
	if q, ok := p.(containerQueuer); ok {
		return q.AppendQueueFrom(ids, c)
	}
	return p.AppendQueue(ids)
}

// Players that would otherwise look tracks up by ID over the network can take
// the details we already have. Queueing then never holds up the UI loop, and a
// slow lookup can't land after, and undo, a later change to the queue.
type trackQueuer interface {
	SetQueueTracks([]provider.Track, provider.Container) error
	AppendQueueTracks([]provider.Track, provider.Container) error
}

func setQueueTracks(p player.Player, tracks []provider.Track, ids []string, c provider.Container) error {
	if q, ok := p.(trackQueuer); ok && len(tracks) == len(ids) {
		return q.SetQueueTracks(withPlaybackIDs(tracks, ids), c)
	}
	return setQueueFrom(p, ids, c)
}

func appendQueueTracks(p player.Player, tracks []provider.Track, ids []string, c provider.Container) error {
	if q, ok := p.(trackQueuer); ok && len(tracks) == len(ids) {
		return q.AppendQueueTracks(withPlaybackIDs(tracks, ids), c)
	}
	return appendQueueFrom(p, ids, c)
}

// setQueueCmd replaces the player's queue. The command runs in the background,
// so it takes copies: later keys change the queue slices in place.
func (m *Model) setQueueCmd(tracks []provider.Track, ids []string, c provider.Container) tea.Cmd {
	tracks, ids = slices.Clone(tracks), slices.Clone(ids)
	return m.playerCmd(func(p player.Player) error { return setQueueTracks(p, tracks, ids, c) })
}

// appendQueueCmd is setQueueCmd for adding to the end of the queue.
func (m *Model) appendQueueCmd(tracks []provider.Track, ids []string, c provider.Container) tea.Cmd {
	tracks, ids = slices.Clone(tracks), slices.Clone(ids)
	return m.playerCmd(func(p player.Player) error { return appendQueueTracks(p, tracks, ids, c) })
}

// withPlaybackIDs returns copies of tracks identified by the IDs they play by.
// Library songs go by ID alone: the player looks those up when they load, and
// only fetches their full catalog details if none are filled in yet.
func withPlaybackIDs(tracks []provider.Track, ids []string) []provider.Track {
	out := slices.Clone(tracks)
	for i := range out {
		if strings.HasPrefix(ids[i], "i.") {
			out[i] = provider.Track{}
		}
		out[i].ID, out[i].CatalogID = ids[i], ids[i]
	}
	return out
}

// radioContainer returns the station that radio refills come from, or a zero
// Container when the refill is not from an Apple Music station.
func (m *Model) radioContainer(radio bool) provider.Container {
	if !radio || m.radio.seed == nil || !isStationID(m.radio.seed.ID) {
		return provider.Container{}
	}
	return provider.Container{Kind: "station", ID: m.radio.seed.ID}
}

// isStationID reports whether id names an Apple Music station.
func isStationID(id string) bool {
	return strings.HasPrefix(id, "ra.") || strings.HasPrefix(id, "st.")
}

// startStationRadio enables continuous station refill using an explicit Apple Music station ID.
func (m *Model) startStationRadio(stationID, title string) {
	m.enableRadio(provider.Track{
		ID:        stationID,
		CatalogID: stationID,
		Title:     title,
	}, false, fmt.Sprintf("[radio] started station %q", title))
}

type queueIndexer interface {
	QueueIndex() int
}

// currentQueueIndex returns the active slot in m.queueTracks for cur. When the
// player exposes QueueIndex(), that exact slot is preferred so duplicate tracks
// (e.g. [A, B, A, C] with the second A playing) are distinguished accurately.
func (m *Model) currentQueueIndex(cur *provider.Track) int {
	if len(m.queueTracks) == 0 {
		return -1
	}
	if m.player != nil {
		if qi, ok := m.player.(queueIndexer); ok {
			idx := qi.QueueIndex()
			if idx >= 0 && idx < len(m.queueTracks) {
				if cur == nil || views.PlaybackID(m.queueTracks[idx]) == views.PlaybackID(*cur) {
					return idx
				}
			}
		}
	}
	if cur == nil {
		return -1
	}
	curID := views.PlaybackID(*cur)
	for i, t := range m.queueTracks {
		if views.PlaybackID(t) == curID {
			return i
		}
	}
	return -1
}

func (m *Model) cancelDiscoverySearch() {
	if m.discovery.cancel != nil {
		m.discovery.cancel()
		m.discovery.cancel = nil
	}
}

// stopDiscovery disables discovery mode, cancels any in-flight search, and
// bumps generation so stale refill results are discarded cleanly.
func (m *Model) stopDiscovery(logStop bool) {
	wasEnabled := m.discovery.enabled
	m.cancelDiscoverySearch()
	m.discovery.enabled = false
	m.discovery.seed = nil
	m.discovery.originSeed = nil
	m.discovery.prevSeed = nil
	m.discovery.pendingDrop = nil
	m.discovery.refilling = false
	m.discovery.triggeredForID = ""
	m.discovery.retries = 0
	m.discovery.retryAfter = time.Time{}
	m.discovery.generation++
	m.syncDiscoveryView()
	if logStop && wasEnabled {
		m.appendLog("[discovery] stopped")
	}
}

// snapshotPendingDropTail captures the multiset of track PlaybackIDs currently
// queued strictly after cur so they can be replaced once discovery results
// arrive without disturbing any tracks the user manually queues mid-search.
func (m *Model) snapshotPendingDropTail(cur *provider.Track) map[string]int {
	curIdx := m.currentQueueIndex(cur)
	if curIdx < 0 || curIdx >= len(m.queueTracks)-1 {
		return nil
	}
	tail := make(map[string]int, len(m.queueTracks)-1-curIdx)
	for i := curIdx + 1; i < len(m.queueTracks); i++ {
		if id := views.PlaybackID(m.queueTracks[i]); id != "" {
			tail[id]++
		}
	}
	return tail
}

// queueExcludingPendingDrop returns copies of m.queueTracks and m.queueIDs
// excluding the snapshotted old tail slots scheduled for replacement, while
// keeping the current slot, history, and any tracks manually queued mid-search.
func (m *Model) queueExcludingPendingDrop() ([]provider.Track, []string) {
	if len(m.discovery.pendingDrop) == 0 {
		return m.queueTracks, m.queueIDs
	}
	curIdx := m.currentQueueIndex(m.playerState.Track)
	if curIdx < 0 {
		return m.queueTracks, m.queueIDs
	}
	counts := maps.Clone(m.discovery.pendingDrop)
	tracks := make([]provider.Track, 0, len(m.queueTracks))
	ids := make([]string, 0, len(m.queueIDs))
	for i, t := range m.queueTracks {
		id := views.PlaybackID(t)
		if i > curIdx && counts[id] > 0 {
			counts[id]--
			continue
		}
		tracks = append(tracks, t)
		if i < len(m.queueIDs) {
			ids = append(ids, m.queueIDs[i])
		} else {
			ids = append(ids, id)
		}
	}
	return tracks, ids
}

// startDiscovery activates discovery mode with the configured similarity metric.
// autoMode=false is a one-shot: n songs are queued immediately, then discovery stops.
// Existing tracks queued after the seed are preserved until results arrive so a
// failed first search never wipes the user's queue.
func (m *Model) startDiscovery(autoMode bool, n int) tea.Cmd {
	if m.playerState.Track == nil {
		m.errMsg = "nothing is playing"
		m.errExpiry = time.Now().Add(3 * time.Second)
		return nil
	}
	sim := m.discovery.similarity
	if sim == 0 {
		sim = 0.7 // default if no metric was selected yet
	}
	m.stopRadio() // discovery and radio both refill on queue tail — mutually exclusive
	m.cancelDiscoverySearch()
	seedSnap := *m.playerState.Track
	originSnap := seedSnap
	m.discovery.generation++
	m.discovery.enabled = true
	m.discovery.autoMode = autoMode
	m.discovery.refillCap = n
	m.discovery.seed = &seedSnap
	m.discovery.originSeed = &originSnap
	m.discovery.prevSeed = nil
	if autoMode {
		m.discovery.pendingDrop = m.snapshotPendingDropTail(&seedSnap)
	} else {
		m.discovery.pendingDrop = nil
	}
	m.discovery.similarity = sim
	m.discovery.refilling = true // guard against double-trigger while search is in flight
	m.discovery.triggeredForID = ""
	m.discovery.retries = 0
	m.discovery.retryAfter = time.Time{}
	m.discovery.discoveredCount = 0
	m.discovery.lastSource = ""
	m.discovery.lovedSeeds = nil
	m.discovery.dislikedTracks = make(map[string]string)
	m.discovery.dislikedArtists = make(map[string]bool)
	m.discovery.recentArtists = make(map[string]int)
	m.discovery.played = make(map[string]bool)
	m.discovery.cache = discovery.NewSessionCache()
	m.recordDiscoveryPlayed(seedSnap)
	m.syncDiscoveryView()

	mode := fmt.Sprintf("auto (%d ahead)", n)
	if !autoMode {
		mode = fmt.Sprintf("%d songs", n)
	}
	m.appendLog(fmt.Sprintf("[discovery] started from %q (similarity %.0f%%, mode=%s)",
		m.playerState.Track.Title, sim*100, mode))
	return m.runDiscoverySearch()
}

// dropPendingDiscoveryTailNow removes only the snapshotted old tail tracks
// strictly after curIdx right before newly discovered tracks are appended,
// preserving any tracks the user queued manually while the search was running.
func (m *Model) dropPendingDiscoveryTailNow(cur *provider.Track) {
	pending := m.discovery.pendingDrop
	m.discovery.pendingDrop = nil
	if len(pending) == 0 {
		return
	}
	curIdx := m.currentQueueIndex(cur)
	if curIdx < 0 || curIdx >= len(m.queueTracks)-1 {
		return
	}
	var toRemove []int
	for i := curIdx + 1; i < len(m.queueTracks); i++ {
		id := views.PlaybackID(m.queueTracks[i])
		if pending[id] > 0 {
			pending[id]--
			toRemove = append(toRemove, i)
		}
	}
	if len(toRemove) == 0 {
		return
	}
	for j := len(toRemove) - 1; j >= 0; j-- {
		idx := toRemove[j]
		if m.player != nil {
			_ = m.player.RemoveFromQueue(idx)
		}
		m.queueTracks = slices.Delete(m.queueTracks, idx, idx+1)
		if idx < len(m.queueIDs) {
			m.queueIDs = slices.Delete(m.queueIDs, idx, idx+1)
		}
	}
	m.queue.SetTracks(m.queueTracks)
	m.appendLog(fmt.Sprintf("[discovery] cleared %d queued track(s) ahead of the seed", len(toRemove)))
}

// refreshDiscoveryQueue schedules a fresh refill at the current similarity/seed
// and replaces the snapshotted upcoming tracks once the new results arrive.
func (m *Model) refreshDiscoveryQueue() tea.Cmd {
	if !m.discovery.enabled {
		return nil
	}
	m.cancelDiscoverySearch()
	m.discovery.generation++
	m.discovery.refilling = true
	m.discovery.pendingDrop = m.snapshotPendingDropTail(m.playerState.Track)
	m.discovery.retries = 0
	m.discovery.retryAfter = time.Time{}
	m.discovery.triggeredForID = ""
	m.syncDiscoveryView()
	m.appendLog(fmt.Sprintf("[discovery] refreshing queue (similarity %.0f%%)", m.discovery.similarity*100))
	return m.runDiscoverySearch()
}

const maxDiscoveryPlayedKeys = 2000

// recordDiscoveryPlayed adds track identifiers to the session history so
// discovery never re-queues songs already played during the session.
func (m *Model) recordDiscoveryPlayed(t provider.Track) {
	if m.discovery.played == nil || len(m.discovery.played) >= maxDiscoveryPlayedKeys {
		m.discovery.played = make(map[string]bool)
	}
	if id := views.PlaybackID(t); id != "" {
		m.discovery.played[id] = true
	}
	if t.ID != "" {
		m.discovery.played[t.ID] = true
	}
	if t.CatalogID != "" {
		m.discovery.played[t.CatalogID] = true
	}
	if k := discovery.RawTrackKey(t.Artist, t.Title); k != "||" {
		m.discovery.played[k] = true
	}
	if nk := discovery.TrackKey(t.Artist, t.Title); nk != "||" {
		m.discovery.played[nk] = true
	}
}

func (m *Model) rebuildDislikedArtists() {
	rebuilt := make(map[string]bool, len(m.discovery.dislikedTracks)*2)
	for _, rawArtist := range m.discovery.dislikedTracks {
		for _, key := range discovery.SplitArtists(rawArtist) {
			rebuilt[key] = true
		}
	}
	m.discovery.dislikedArtists = rebuilt
}

func (m *Model) unbanDiscoveryTrack(t provider.Track) {
	if m.discovery.skipped != nil {
		if id := views.PlaybackID(t); id != "" {
			delete(m.discovery.skipped, id)
		}
		if t.ID != "" {
			delete(m.discovery.skipped, t.ID)
		}
		if t.CatalogID != "" {
			delete(m.discovery.skipped, t.CatalogID)
		}
		delete(m.discovery.skipped, discovery.RawTrackKey(t.Artist, t.Title))
		delete(m.discovery.skipped, discovery.TrackKey(t.Artist, t.Title))
	}
	if m.discovery.dislikedTracks != nil {
		if id := views.PlaybackID(t); id != "" {
			delete(m.discovery.dislikedTracks, id)
		}
		delete(m.discovery.dislikedTracks, discovery.RawTrackKey(t.Artist, t.Title))
		m.rebuildDislikedArtists()
	}
}

func (m *Model) revertDiscoverySeedAfterDislike(disliked provider.Track) {
	if m.discovery.seed == nil {
		return
	}
	dislikedID := views.PlaybackID(disliked)
	seedBad := views.PlaybackID(*m.discovery.seed) == dislikedID ||
		(m.discovery.similarity < discoverySameArtist &&
			discovery.IsDislikedArtist(m.discovery.seed.Artist, m.discovery.dislikedArtists))
	if !seedBad {
		return
	}
	isUsable := func(cand *provider.Track) bool {
		if cand == nil {
			return false
		}
		if views.PlaybackID(*cand) == dislikedID {
			return false
		}
		if m.discovery.similarity < discoverySameArtist &&
			discovery.IsDislikedArtist(cand.Artist, m.discovery.dislikedArtists) {
			return false
		}
		return true
	}

	// Prefer the most recent loved seed, then the previous seed before drift,
	// then the session's original seed.
	for i := len(m.discovery.lovedSeeds) - 1; i >= 0; i-- {
		cand := m.discovery.lovedSeeds[i]
		if isUsable(&cand) {
			m.discovery.seed = &cand
			m.syncDiscoveryView()
			m.appendLog(fmt.Sprintf("[discovery] reverted seed after dislike → %s — %s", cand.Artist, cand.Title))
			return
		}
	}
	for _, cand := range []*provider.Track{m.discovery.prevSeed, m.discovery.originSeed} {
		if isUsable(cand) {
			snap := *cand
			m.discovery.seed = &snap
			m.syncDiscoveryView()
			m.appendLog(fmt.Sprintf("[discovery] reverted seed after dislike → %s — %s", snap.Artist, snap.Title))
			return
		}
	}
}

// applyDiscoveryRatingFeedback updates active discovery session signals when
// the user marks a track as Loved (f), Suggest Less (x), or clears a rating.
// Undoing a dislike always clears skipped/disliked state even when discovery
// is currently stopped, since skipped persists across restarts.
func (m *Model) applyDiscoveryRatingFeedback(t provider.Track, rating, prev provider.Rating) (removeCmd, refillCmd tea.Cmd) {
	if t.Title == "" && t.Artist == "" {
		return nil, nil
	}
	switch rating {
	case provider.RatingNone:
		if prev == provider.RatingDisliked {
			m.unbanDiscoveryTrack(t)
			if m.discovery.enabled {
				m.appendLog(fmt.Sprintf("[discovery] cleared dislike ban for %s — %s", t.Artist, t.Title))
			}
		}
		return nil, nil

	case provider.RatingLoved:
		m.unbanDiscoveryTrack(t)
		if !m.discovery.enabled {
			return nil, nil
		}
		id := views.PlaybackID(t)
		exists := false
		for _, prevLoved := range m.discovery.lovedSeeds {
			if views.PlaybackID(prevLoved) == id {
				exists = true
				break
			}
		}
		if !exists {
			m.discovery.lovedSeeds = append(m.discovery.lovedSeeds, t)
			if len(m.discovery.lovedSeeds) > 5 {
				m.discovery.lovedSeeds = m.discovery.lovedSeeds[len(m.discovery.lovedSeeds)-5:]
			}
		}
		if m.discovery.drift {
			if m.discovery.seed != nil && views.PlaybackID(*m.discovery.seed) != id {
				prevSeed := *m.discovery.seed
				m.discovery.prevSeed = &prevSeed
			}
			seedSnap := t
			m.discovery.seed = &seedSnap
			m.syncDiscoveryView()
			m.appendLog(fmt.Sprintf("[discovery] loved track shifted seed → %s — %s", t.Artist, t.Title))
		}
		return nil, nil

	case provider.RatingDisliked:
		if !m.discovery.enabled {
			return nil, nil
		}
		trackID := views.PlaybackID(t)
		if trackID != "" {
			markSkippedKey(&m.discovery.skipped, trackID)
		}
		markSkippedKey(&m.discovery.skipped, discovery.RawTrackKey(t.Artist, t.Title))
		markSkippedKey(&m.discovery.skipped, discovery.TrackKey(t.Artist, t.Title))

		// Remove from lovedSeeds if previously loved.
		if len(m.discovery.lovedSeeds) > 0 {
			kept := m.discovery.lovedSeeds[:0]
			for _, lt := range m.discovery.lovedSeeds {
				if views.PlaybackID(lt) == trackID {
					continue
				}
				kept = append(kept, lt)
			}
			m.discovery.lovedSeeds = kept
		}

		if m.discovery.similarity >= discoverySameArtist {
			m.revertDiscoverySeedAfterDislike(t)
			return nil, nil
		}

		trackArtistKeys := discovery.SplitArtists(t.Artist)
		if len(trackArtistKeys) > 0 {
			if m.discovery.dislikedTracks == nil {
				m.discovery.dislikedTracks = make(map[string]string)
			}
			banKey := trackID
			if banKey == "" {
				banKey = discovery.RawTrackKey(t.Artist, t.Title)
			}
			m.discovery.dislikedTracks[banKey] = t.Artist
			m.rebuildDislikedArtists()
			m.appendLog(fmt.Sprintf("[discovery] excluded disliked artist %q for this session", t.Artist))

			// Also prune lovedSeeds by the newly banned artist.
			if len(m.discovery.lovedSeeds) > 0 {
				kept := m.discovery.lovedSeeds[:0]
				for _, lt := range m.discovery.lovedSeeds {
					if discovery.IsDislikedArtist(lt.Artist, m.discovery.dislikedArtists) {
						continue
					}
					kept = append(kept, lt)
				}
				m.discovery.lovedSeeds = kept
			}
		}

		// If drift had moved the seed onto this disliked track/artist, revert
		// BEFORE triggering any refill so the refill does not search from it.
		m.revertDiscoverySeedAfterDislike(t)

		// Purge upcoming queued tracks from the disliked artist(s) strictly
		// after the currently playing slot so p.Next() advances cleanly.
		// Placeholder credits ("Unknown Artist") have empty SplitArtists, so
		// only the specific track is skipped without purging unrelated files.
		curIdx := m.currentQueueIndex(m.playerState.Track)
		var removeIdxs []int
		if len(trackArtistKeys) > 0 {
			banSet := make(map[string]bool, len(trackArtistKeys))
			for _, k := range trackArtistKeys {
				banSet[k] = true
			}
			for i := len(m.queueTracks) - 1; i > curIdx; i-- {
				if discovery.IsDislikedArtist(m.queueTracks[i].Artist, banSet) {
					m.queueTracks = slices.Delete(m.queueTracks, i, i+1)
					if i < len(m.queueIDs) {
						m.queueIDs = slices.Delete(m.queueIDs, i, i+1)
					}
					removeIdxs = append(removeIdxs, i)
				}
			}
		}
		if len(removeIdxs) > 0 {
			m.queue.SetTracks(m.queueTracks)
			idxs := removeIdxs
			removeCmd = m.playerCmd(func(p player.Player) error {
				for _, idx := range idxs {
					if err := p.RemoveFromQueue(idx); err != nil {
						return err
					}
				}
				return nil
			})
		}
		remaining := len(m.queueTracks) - 1 - max(curIdx, 0)
		if m.discovery.autoMode && !m.discovery.refilling && remaining <= discovery.AutoRefillThreshold {
			m.discovery.refilling = true
			m.syncDiscoveryView()
			refillCmd = m.runDiscoverySearch()
		}
		return removeCmd, refillCmd
	}
	return nil, nil
}

// startRadioFrom activates radio mode seeded by the given track, replacing
// any radio session already in progress.
func (m *Model) startRadioFrom(seed *provider.Track) tea.Cmd {
	if seed == nil {
		return nil
	}
	// Guard against double-trigger while initial radio search is in flight.
	m.enableRadio(*seed, true, fmt.Sprintf("[radio] started from %q", seed.Title))
	return tea.Batch(m.dropQueueAfter(seed), m.runRadioSearch())
}

// dropQueueAfter removes any tracks queued after seed's position so a
// freshly started radio session plays next, rather than waiting for
// whatever was already lined up (e.g. the rest of an album) to finish —
// the last-track refill trigger otherwise never fires until that happens.
// Tracks up to and including seed are left alone. If seed isn't in the
// queue at all (e.g. seeded from a search result), it's inserted as the
// next track to play instead.
func (m *Model) dropQueueAfter(seed *provider.Track) tea.Cmd {
	seedID := views.PlaybackID(*seed)
	seedIdx := -1
	for i, t := range m.queueTracks {
		if views.PlaybackID(t) == seedID {
			seedIdx = i
			break
		}
	}
	if seedIdx < 0 {
		return m.playNextCmd(seed.Artist+" — "+seed.Title, []provider.Track{*seed}, []string{seedID})
	}
	origLen := len(m.queueTracks)
	if seedIdx == origLen-1 {
		return nil
	}
	// Blacklist the dropped tracks so the imminent radio refill can't hand
	// them right back — station results are often the very same tracks
	// (same album/playlist context as the seed), and the refill's dedup
	// only checks what's still in the queue. Make room once before the batch
	// so large queues are never cleared midway through the drop loop.
	dropped := m.queueTracks[seedIdx+1:]
	if m.radio.skipped == nil {
		m.radio.skipped = make(map[string]bool, len(dropped)*2)
	} else if len(m.radio.skipped)+len(dropped)*2 > maxSkippedKeys {
		clear(m.radio.skipped)
	}
	for _, t := range dropped {
		if id := views.PlaybackID(t); id != "" {
			m.radio.skipped[id] = true
		}
		m.radio.skipped[strings.ToLower(t.Artist+"||"+t.Title)] = true
	}
	m.queueTracks = m.queueTracks[:seedIdx+1]
	m.queueIDs = m.queueIDs[:seedIdx+1]
	m.queue.SetTracks(m.queueTracks)
	m.appendLog(fmt.Sprintf("[radio] dropped %d queued track(s) ahead of the seed", origLen-seedIdx-1))
	return m.playerCmd(func(p player.Player) error {
		for i := origLen - 1; i > seedIdx; i-- {
			if err := p.RemoveFromQueue(i); err != nil {
				return err
			}
		}
		return nil
	})
}

// stopRadio disables radio mode and clears its state.
func (m *Model) stopRadio() {
	if !m.radio.enabled {
		return
	}
	m.radio.enabled = false
	m.radio.seed = nil
	m.radio.skipped = nil
	m.radio.refilling = false
	m.radio.triggeredForID = ""
	m.radio.generation++
	m.appendLog("[radio] stopped")
}

// runRadioSearch fetches the next batch of tracks for the active radio
// station and returns a vibeResultMsg tagged as a radio refill, mirroring
// runDiscoverySearch's dedup/exclude handling.
func (m *Model) runRadioSearch() tea.Cmd {
	if !m.radio.enabled || m.radio.seed == nil {
		return nil
	}
	seed := m.radio.seed
	catalogID := seed.CatalogID
	if catalogID == "" {
		catalogID = seed.ID
	}
	prov := m.provider
	radioGen := m.radio.generation
	authGen := m.authGen

	exclude := make(map[string]bool, len(m.radio.skipped)+len(m.queueIDs))
	for k := range m.radio.skipped {
		exclude[k] = true
	}
	for _, id := range m.queueIDs {
		exclude[id] = true
	}
	for _, t := range m.queueTracks {
		exclude[strings.ToLower(t.Artist+"||"+t.Title)] = true
	}

	return func() tea.Msg {
		if prov == nil {
			return vibeResultMsg{radio: true, radioGen: radioGen, authGen: authGen, err: errors.New("no provider")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := prov.GetStationTracks(ctx, catalogID)
		if err != nil {
			return vibeResultMsg{radio: true, radioGen: radioGen, authGen: authGen, err: err}
		}
		var merged []provider.Track
		seen := map[string]bool{}
		for _, t := range res {
			id := views.PlaybackID(t)
			key := strings.ToLower(t.Artist + "||" + t.Title)
			if exclude[id] || exclude[key] || seen[key] {
				continue
			}
			seen[key] = true
			merged = append(merged, t)
		}
		if len(merged) == 0 {
			return vibeResultMsg{radio: true, radioGen: radioGen, authGen: authGen}
		}
		return vibeResultMsg{radio: true, radioGen: radioGen, authGen: authGen, tracks: merged}
	}
}

func (m *Model) forwardToActivePanel(msg tea.KeyPressMsg) tea.Cmd {
	if m.activePanel < 0 {
		return nil
	}
	k := msg.String()
	if m.panels[m.activePanel] == m.feedP {
		switch k {
		case "r":
			m.feedP.m.SetLoading()
			return m.fetchFeedCmd()
		case "enter":
			if item := m.feedP.m.SelectedItem(); item != nil {
				m.playerState.Loading = true
				return m.fetchFeedItemTracksCmd(item, true, false)
			}
		case "tab":
			if item := m.feedP.m.SelectedItem(); item != nil {
				return m.fetchFeedItemTracksCmd(item, false, false)
			}
		case "shift+tab":
			if item := m.feedP.m.SelectedItem(); item != nil {
				return m.fetchFeedItemTracksCmd(item, false, true)
			}
		default:
			return m.feedP.m.Update(msg)
		}
		return nil
	}
	return m.panels[m.activePanel].Update(msg)
}

func (m *Model) handleNormalKey(msg tea.KeyPressMsg, k string) tea.Cmd {
	// When debug log is open, j/k/G scroll it; esc back/closes it.
	if m.debugView {
		switch k {
		case "j", "down":
			if m.debugScroll > 0 {
				m.debugScroll--
			}
			return nil
		case "k", "up":
			m.debugScroll++
			return nil
		case "G":
			m.debugScroll = 0
			return nil
		case "esc":
			m.debugView = false
			return nil
		}
	}

	// When vibe panel has text-input focus or picker is open, route all keys to it.
	if m.vibe.IsFocused() || m.vibe.PickerActive() {
		return m.vibe.Update(msg)
	}

	if k == "esc" && m.fullArtActive() {
		m.fullArt = false
		m.appendLog("[art] full-screen view off")
		m.lastKey = ""
		return nil
	}

	if k == "L" {
		m.library.m.ResetTopLevel()
		for i, p := range m.panels {
			if p == m.library {
				m.activePanel = i
				m.lastKey = ""
				return nil
			}
		}
	}

	// Panel nav keys toggle their panel (always checked first).
	for i, p := range m.panels {
		if k == p.NavKey() {
			if m.activePanel == i {
				m.activePanel = -1 // toggle off
				m.lastKey = ""
				return nil
			}
			return m.activatePanel(i)
		}
	}

	// ':' opens command mode from anywhere — checked before any panel handler.
	if k == ":" {
		m.mode = modeCommand
		m.cmdBuf = ""
		return nil
	}

	// Queue panel keys take priority over global controls when queue is active.
	if m.activePanel >= 0 && m.panels[m.activePanel] == m.queue {
		if k == "esc" {
			m.activePanel = -1
			m.lastKey = ""
			return nil
		}
		switch k {
		case "enter":
			if idx, t := m.queue.SelectedTrack(); t != nil {
				return m.playQueueFrom(idx)
			}
		case "d":
			if idx, t := m.queue.SelectedTrack(); idx >= 0 && idx < len(m.queueTracks) && idx < len(m.queueIDs) {
				title := ""
				if t != nil {
					title = t.Artist + " — " + t.Title
				}
				m.queueTracks = slices.Delete(m.queueTracks, idx, idx+1)
				m.queueIDs = slices.Delete(m.queueIDs, idx, idx+1)
				m.queue.SetTracks(m.queueTracks)
				m.appendLog(fmt.Sprintf("[queue] removed #%d: %s", idx+1, title))
				i := idx
				return m.playerCmd(func(p player.Player) error { return p.RemoveFromQueue(i) })
			}
		case "K", "shift+up", "ctrl+up":
			if idx, _ := m.queue.SelectedTrack(); idx > 0 && idx < len(m.queueTracks) && idx < len(m.queueIDs) {
				m.queueTracks[idx-1], m.queueTracks[idx] = m.queueTracks[idx], m.queueTracks[idx-1]
				m.queueIDs[idx-1], m.queueIDs[idx] = m.queueIDs[idx], m.queueIDs[idx-1]
				m.queue.SetTracks(m.queueTracks)
				m.queue.Select(idx - 1)
				m.appendLog(fmt.Sprintf("[queue] moved #%d up", idx+1))
				from, to := idx, idx-1
				return m.playerCmd(func(p player.Player) error { return p.MoveInQueue(from, to) })
			}
		case "J", "shift+down", "ctrl+down":
			if idx, _ := m.queue.SelectedTrack(); idx >= 0 && idx < len(m.queueTracks)-1 && idx < len(m.queueIDs)-1 {
				m.queueTracks[idx], m.queueTracks[idx+1] = m.queueTracks[idx+1], m.queueTracks[idx]
				m.queueIDs[idx], m.queueIDs[idx+1] = m.queueIDs[idx+1], m.queueIDs[idx]
				m.queue.SetTracks(m.queueTracks)
				m.queue.Select(idx + 1)
				m.appendLog(fmt.Sprintf("[queue] moved #%d down", idx+1))
				from, to := idx, idx+1
				return m.playerCmd(func(p player.Player) error { return p.MoveInQueue(from, to) })
			}
		case "c":
			m.appendLog("[queue] cleared")
			m.forgetSavedQueue()
			m.queueTracks = nil
			m.queueIDs = nil
			m.queue.SetTracks(nil)
			return m.playerCmd(func(p player.Player) error { return p.ClearQueue() })
		case "s":
			m.mode = modeCommand
			m.cmdBuf = "save "
			return nil
		case "p":
			// Open the playlist picker for the highlighted queue track.
			if _, t := m.queue.SelectedTrack(); t != nil {
				return m.openPlaylistPicker(t)
			}
		case "R":
			if m.radio.enabled {
				m.stopRadio()
				return nil
			}
			// Start radio seeded by the highlighted queue track.
			if _, t := m.queue.SelectedTrack(); t != nil {
				return m.startRadioFrom(t)
			}
		default:
			return m.queue.Update(msg)
		}
		return nil
	}

	if m.activePanel >= 0 && m.panels[m.activePanel] == m.eqP {
		switch k {
		case "esc":
			m.activePanel = -1
			m.lastKey = ""
			return nil
		case "left", "h", "right", "l", "up", "k", "down", "j", "0", "r":
			return m.eqP.Update(msg)
		}
	}

	// Player control keys always work, even when other panels are active.
	switch k {
	case "space":
		return m.togglePlayPause()

	case "n":
		m.lastKey = ""
		m.appendLog("[player] next")
		m.playerState.Loading = true
		return m.playerCmd(func(p player.Player) error { return p.Next() })

	case "p":
		m.lastKey = ""
		m.appendLog("[player] previous")
		m.playerState.Loading = true
		return m.playerCmd(func(p player.Player) error { return p.Previous() })

	case "+", "=":
		m.lastKey = ""
		if m.discovery.enabled {
			// Adjust discovery similarity toward "more similar". Cancel any
			// in-flight search immediately and debounce re-search on rapid taps.
			m.discovery.similarity = math.Round(min(1.0, m.discovery.similarity+discoverySimilarityStep)*100) / 100
			m.cancelDiscoverySearch()
			m.discovery.generation++
			m.syncDiscoveryView()
			m.appendLog(fmt.Sprintf("[discovery] similarity → %.0f%%", m.discovery.similarity*100))
			if m.discovery.refilling {
				gen, authGen := m.discovery.generation, m.authGen
				return tea.Tick(discoveryDebounceDelay, func(time.Time) tea.Msg {
					return discoveryDebounceMsg{gen: gen, authGen: authGen}
				})
			}
			return nil
		}
		return m.adjustVolume(0.05)

	case "-":
		m.lastKey = ""
		if m.discovery.enabled {
			// Adjust discovery similarity toward "more different". Cancel any
			// in-flight search immediately and debounce re-search on rapid taps.
			m.discovery.similarity = math.Round(max(0.0, m.discovery.similarity-discoverySimilarityStep)*100) / 100
			m.cancelDiscoverySearch()
			m.discovery.generation++
			m.syncDiscoveryView()
			m.appendLog(fmt.Sprintf("[discovery] similarity → %.0f%%", m.discovery.similarity*100))
			if m.discovery.refilling {
				gen, authGen := m.discovery.generation, m.authGen
				return tea.Tick(discoveryDebounceDelay, func(time.Time) tea.Msg {
					return discoveryDebounceMsg{gen: gen, authGen: authGen}
				})
			}
			return nil
		}
		return m.adjustVolume(-0.05)

	case "r":
		m.lastKey = ""
		return m.cycleRepeatMode()

	case "s":
		m.lastKey = ""
		return m.toggleShuffleMode()

	case "f":
		m.lastKey = ""
		return m.toggleCurrentTrackRating(provider.RatingLoved)
	case "x":
		// "Suggest Less" — Apple Music's dislike rating.
		m.lastKey = ""
		return m.toggleCurrentTrackRating(provider.RatingDisliked)
	case "d":
		m.lastKey = ""
		if m.discovery.enabled {
			m.stopDiscovery(true)
		} else if m.playerState.Track != nil && !m.vibe.PickerActive() {
			// Open the metric picker; pre-select the closest option to the
			// current similarity (defaults to 0.7 on first use).
			sim := m.discovery.similarity
			if sim == 0 {
				sim = 0.7
			}
			m.vibe.ShowPicker(sim)
		}
		return nil

	case "D":
		m.lastKey = ""
		if m.discovery.enabled {
			m.discovery.drift = !m.discovery.drift
			m.syncDiscoveryView()
			state := "off"
			if m.discovery.drift {
				state = "on"
			}
			m.appendLog("[discovery] adaptive drift " + state)
		}
		return nil

	case "v":
		m.lastKey = ""
		m.vibe.Focus()
		return nil

	case "R":
		m.lastKey = ""
		if m.radio.enabled {
			m.stopRadio()
			return nil
		}
		return m.startRadioFrom(m.playerState.Track)

	case "left":
		m.lastKey = ""
		if m.activePanel >= 0 {
			return m.forwardToActivePanel(msg)
		}
		if m.playerState.Track != nil {
			newPos := max(0, m.playerState.Position-10*time.Second)
			m.appendLog(fmt.Sprintf("[player] seek ← %s", views.FormatDuration(newPos)))
			pos := newPos
			return m.playerCmd(func(p player.Player) error { return p.Seek(pos) })
		}

	case "right":
		m.lastKey = ""
		if m.activePanel >= 0 {
			return m.forwardToActivePanel(msg)
		}
		if m.playerState.Track != nil {
			newPos := m.playerState.Position + 10*time.Second
			if dur := m.playerState.Track.Duration; dur > 0 && newPos > dur {
				newPos = dur
			}
			m.appendLog(fmt.Sprintf("[player] seek → %s", views.FormatDuration(newPos)))
			pos := newPos
			return m.playerCmd(func(p player.Player) error { return p.Seek(pos) })
		}
	}

	// Forward remaining keys to other active panels (e.g. library).
	if m.activePanel >= 0 {
		if k == "esc" {
			if m.panels[m.activePanel].Back() {
				m.lastKey = ""
				return nil
			}
			m.activePanel = -1
			m.lastKey = ""
			return nil
		}
		return m.forwardToActivePanel(msg)
	}

	// Keys that only work when no panel is covering the content area.
	switch k {
	case "/":
		m.mode = modeSearch
		m.searchCursor = len([]rune(m.searchQuery))
	case "j", "down":
		m.lastKey = ""
		if len(m.queueTracks) > 0 && !m.fullArtActive() {
			m.queueMiniOffset++
		}

	case "k", "up":
		m.lastKey = ""
		if m.queueMiniOffset > 0 && !m.fullArtActive() {
			m.queueMiniOffset--
		}

	case "g":
		if m.lastKey == "g" {
			m.lastKey = ""
		} else {
			m.lastKey = "g"
		}

	case "G":
		m.lastKey = ""

	case "enter":
		m.lastKey = ""
		if t := m.search.SelectedTrack(); t != nil {
			tc := *t
			m.queueTracks = []provider.Track{tc}
			m.queueIDs = []string{views.PlaybackID(tc)}
			m.playerState.Track = &tc
			m.playerState.Loading = true
			m.playerState.Playing = false
			m.playerState.Position = 0
			m.queue.SetTracks(m.queueTracks)
			return m.setQueueCmd(m.queueTracks, m.queueIDs, provider.Container{})
		}

	case "a":
		m.lastKey = ""
		if t := m.search.SelectedTrack(); t != nil {
			tc := *t
			m.queueTracks = append(m.queueTracks, tc)
			m.queueIDs = append(m.queueIDs, views.PlaybackID(tc))
			m.queue.SetTracks(m.queueTracks)
			return m.appendQueueCmd([]provider.Track{tc}, []string{views.PlaybackID(tc)}, provider.Container{})
		}

	default:
		m.lastKey = ""
	}

	return nil
}

func (m *Model) scheduleSearch(query string) tea.Cmd {
	if query == "" {
		m.searchGen++
		m.search.SetResults(nil, false, nil)
		return nil
	}
	m.searchGen++
	gen := m.searchGen
	m.search.SetResults(nil, true, nil)
	return func() tea.Msg {
		time.Sleep(400 * time.Millisecond)
		return searchDebounceMsg{query: query, gen: gen}
	}
}

func (m *Model) vibeDetectOptions() (vibe.DetectOptions, time.Duration) {
	var opts vibe.DetectOptions
	planTimeout := vibe.DefaultPlanTimeout
	if m.cfg != nil {
		opts.Backend, opts.Model = m.cfg.VibeConfig()
		opts.Endpoint = m.cfg.GetVibeEndpoint()
		opts.UseACP = m.cfg.VibeACPEnabled()
		if custom := m.cfg.VibePlanTimeout(); custom > 0 {
			planTimeout = custom
		}
		opts.PlanTimeout = m.cfg.VibePlanTimeout()
		if m.cfg.IsVibeLocalOnly() {
			opts.AllowRemote = false
			opts.DisableCLI = true
		}
	}
	return opts, planTimeout
}

// detectVibePlannerCmd asynchronously probes configured on-device runtimes
// (Ollama / LM Studio / macOS FoundationModels / custom endpoint) and falls back to KeywordAgent.
func (m *Model) detectVibePlannerCmd() tea.Cmd {
	opts, _ := m.vibeDetectOptions()
	probeTimeout := 600 * time.Millisecond
	if vibe.NormalizeAppleFMBackend(opts.Backend) {
		probeTimeout = 20 * time.Second
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		return vibePlannerDetectedMsg{planner: vibe.DetectPlanner(ctx, opts)}
	}
}

// runVibeSearch plans and resolves the user's vibe description using the active
// Planner (on-device Ollama / LM Studio / explicit CLI agent, transparently
// falling back to KeywordAgent) and grounds the resulting VibePlan against the
// provider in parallel.
func (m *Model) runVibeSearch(query string) tea.Cmd {
	prov := m.provider
	planner := m.vibePlanner
	authGen := m.authGen
	detectOpts, planTimeout := m.vibeDetectOptions()
	detectOpts.PlanTimeout = planTimeout

	playerIdle := m.playerState.Track == nil && len(m.queueTracks) == 0 && !m.playerState.Playing && !m.playerState.Loading
	var nowPlaying string
	if t := m.playerState.Track; t != nil {
		nowPlaying = t.Artist + " — " + t.Title
	}
	queueSummary := make([]string, 0, min(10, len(m.queueTracks)))
	for i := 0; i < len(m.queueTracks) && i < 10; i++ {
		qt := m.queueTracks[i]
		queueSummary = append(queueSummary, qt.Artist+" — "+qt.Title)
	}
	req := vibe.PlanRequest{
		Prompt:       query,
		PlayerIdle:   playerIdle,
		NowPlaying:   nowPlaying,
		QueueSummary: queueSummary,
	}

	if planner != nil {
		m.appendLog(fmt.Sprintf("[vibe] planning %q via %s…", query, planner.Name()))
	} else {
		m.appendLog(fmt.Sprintf("[vibe] planning %q…", query))
	}

	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), planTimeout+15*time.Second)
		defer cancel()

		if prov != nil && strings.EqualFold(prov.Name(), "Local Files") {
			if localTracks, err := prov.GetLibraryTracks(ctx); err == nil {
				req.LocalIndex = vibe.BuildLocalLibraryIndex(localTracks)
			}
		}

		activePlanner := planner
		if activePlanner == nil {
			probeCtx, probeCancel := context.WithTimeout(ctx, 400*time.Millisecond)
			activePlanner = vibe.DetectPlanner(probeCtx, detectOpts)
			probeCancel()
		}

		plan, err := vibe.PlanWithFallback(ctx, activePlanner, req)
		if err != nil {
			return vibeResultMsg{query: query, err: err, authGen: authGen}
		}

		out, err := vibe.ResolvePlan(ctx, prov, plan, query, 15)
		if err != nil {
			return vibeResultMsg{
				query:          query,
				backend:        plan.Backend,
				fallbackReason: plan.FallbackReason,
				usage:          plan.Usage,
				err:            err,
				warnings:       out.Warnings,
				authGen:        authGen,
			}
		}
		return vibeResultMsg{
			query:          query,
			tracks:         out.Tracks,
			action:         plan.Action,
			explanation:    plan.Explanation,
			backend:        plan.Backend,
			fallbackReason: plan.FallbackReason,
			usage:          plan.Usage,
			warnings:       out.Warnings,
			authGen:        authGen,
		}
	}
}

// noResultsError builds the error shown when a search yields nothing. The
// reasons, when present, distinguish an empty catalog match from a backend
// that failed — the two are indistinguishable to a user otherwise.
func noResultsError(query string, reasons []string) error {
	reasons = dedupeStrings(reasons)
	if len(reasons) == 0 {
		return fmt.Errorf("no results for %q", query)
	}
	return fmt.Errorf("no results for %q (%s)", query, strings.Join(reasons, "; "))
}

// dedupeStrings returns s without duplicates, preserving order. Parallel
// searches against one provider report the same backend failure once per
// query, so the raw list is mostly repetition.
func dedupeStrings(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(s))
	out := make([]string, 0, len(s))
	for _, v := range s {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// trackRating returns the known rating of t, looking it up by both its
// library ID and its catalog ID.
func (m *Model) trackRating(t *provider.Track) provider.Rating {
	if t == nil {
		return provider.RatingNone
	}
	if t.ID != "" {
		if r := m.ratings[t.ID]; r != provider.RatingNone {
			return r
		}
	}
	if t.CatalogID != "" {
		if r := m.ratings[t.CatalogID]; r != provider.RatingNone {
			return r
		}
	}
	return provider.RatingNone
}

// isTrackFavorite reports whether t is marked as Loved.
func (m *Model) isTrackFavorite(t *provider.Track) bool {
	return m.trackRating(t) == provider.RatingLoved
}

// markSkippedKey records key in a session skip map while capping growth at
// maxSkippedKeys so long-running sessions cannot accumulate unbounded keys.
func markSkippedKey(skipped *map[string]bool, key string) {
	if key == "" {
		return
	}
	if *skipped == nil {
		*skipped = make(map[string]bool)
	} else if !(*skipped)[key] && len(*skipped) >= maxSkippedKeys {
		clear(*skipped)
	}
	(*skipped)[key] = true
}

// setRating records r under both the library and catalog IDs (empty IDs are
// skipped).
func (m *Model) setRating(trackID, catalogID string, r provider.Rating) {
	for _, id := range []string{trackID, catalogID} {
		if id == "" {
			continue
		}
		if r == provider.RatingNone {
			delete(m.ratings, id)
		} else {
			if m.ratings == nil {
				m.ratings = make(map[string]provider.Rating)
			} else if _, exists := m.ratings[id]; !exists && len(m.ratings) >= maxCachedRatings {
				clear(m.ratings)
				// Also reset checkedRatings so evicted tracks can be re-fetched on demand.
				clear(m.checkedRatings)
			}
			m.ratings[id] = r
		}
	}
}

func (m *Model) setTrackRating(t *provider.Track, r provider.Rating) {
	if t == nil {
		return
	}
	m.setRating(t.ID, t.CatalogID, r)
}

// toggleCurrentTrackRating toggles the current track between target and
// RatingNone. Love and "Suggest Less" share one rating on Apple Music, so
// applying one to a track carrying the other replaces it. The UI updates
// optimistically and the change is synced to the provider asynchronously.
func (m *Model) toggleCurrentTrackRating(target provider.Rating) tea.Cmd {
	t := m.playerState.Track
	if t == nil {
		return nil
	}
	if t.CatalogID == "" {
		if idx := playingQueueIdx(m.queueTracks, t); idx >= 0 && idx < len(m.queueTracks) {
			t.CatalogID = m.queueTracks[idx].CatalogID
		}
	}
	prev := m.trackRating(t)
	next := target
	if prev == target {
		next = provider.RatingNone
	}
	m.setTrackRating(t, next)
	m.errMsg = ratingStatusMessage(next, prev, t.Title)
	m.errExpiry = time.Now().Add(3 * time.Second)
	m.appendLog(fmt.Sprintf("[rating] %s %s → %s", t.Title, ratingIcon(prev), ratingIcon(next)))
	return m.rateSongCmd(t, next, prev)
}

func (m *Model) isPlayingRatedTrack(trackID, catalogID string) bool {
	cur := m.playerState.Track
	if cur == nil {
		return false
	}
	if trackID != "" && cur.ID == trackID {
		return true
	}
	if catalogID != "" && (cur.CatalogID == catalogID || cur.ID == catalogID) {
		return true
	}
	return trackID == "" && catalogID == ""
}

func vibeBackendTag(backend string, usage vibe.TokenUsage) string {
	u := usage.Format()
	switch {
	case backend != "" && u != "":
		return " (" + backend + " · " + u + ")"
	case backend != "":
		return " (" + backend + ")"
	case u != "":
		return " (" + u + ")"
	default:
		return ""
	}
}

func ratingStatusMessage(rating, prev provider.Rating, title string) string {
	var label string
	switch rating {
	case provider.RatingLoved:
		label = "✓ ♥ Favorited"
	case provider.RatingDisliked:
		label = "✓ ⊘ Suggest Less"
	default:
		if prev == provider.RatingDisliked {
			label = "✓ ♡ Cleared Suggest Less"
		} else {
			label = "✓ ♡ Removed favorite"
		}
	}
	if title == "" {
		return label
	}
	return label + " — " + title
}

// ratingIcon returns the now-playing indicator glyph for r.
func ratingIcon(r provider.Rating) string {
	switch r {
	case provider.RatingLoved:
		return "♥"
	case provider.RatingDisliked:
		return "⊘"
	default:
		return "♡"
	}
}

// rateSongCmd calls provider.SetSongRating asynchronously and returns a
// rateSongMsg. prev is carried along so a failure can restore it.
func (m *Model) rateSongCmd(t *provider.Track, rating, prev provider.Rating) tea.Cmd {
	if m.provider == nil || t == nil {
		return nil
	}
	catalogID := t.CatalogID
	if catalogID == "" {
		catalogID = t.ID
	}
	trackSnap := *t
	trackID := t.ID
	title := t.Title
	prov := m.provider
	authGen := m.authGen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := prov.SetSongRating(ctx, catalogID, rating)
		return rateSongMsg{trackID: trackID, catalogID: catalogID, title: title, track: trackSnap, rating: rating, prev: prev, err: err, authGen: authGen}
	}
}

func (m *Model) flushPendingVolumeSave() {
	if !m.volSaveDirty || m.cfg == nil {
		return
	}
	m.volSaveDirty = false
	if err := m.cfg.Save(""); err != nil {
		m.appendLog(fmt.Sprintf("[vol] config save error: %v", err))
	}
}

func (m *Model) isRatingChecked(trackID, catalogID string) bool {
	if len(m.checkedRatings) == 0 {
		return false
	}
	return (trackID != "" && m.checkedRatings[trackID]) || (catalogID != "" && m.checkedRatings[catalogID])
}

func (m *Model) markRatingChecked(trackID, catalogID string) {
	if trackID == "" && catalogID == "" {
		return
	}
	if m.checkedRatings == nil {
		m.checkedRatings = make(map[string]bool)
	} else if len(m.checkedRatings) >= maxCheckedRatings {
		clear(m.checkedRatings)
	}
	if trackID != "" {
		m.checkedRatings[trackID] = true
	}
	if catalogID != "" {
		m.checkedRatings[catalogID] = true
	}
}

// checkSongRatingCmd fetches the track's rating (loved / disliked / none)
// from Apple Music and returns a songRatingMsg so the model can update
// m.ratings accordingly. Returns nil when the rating is already known for this
// track in the current session.
func (m *Model) checkSongRatingCmd(t *provider.Track) tea.Cmd {
	if m.provider == nil || t == nil {
		return nil
	}
	catalogID := t.CatalogID
	if catalogID == "" {
		catalogID = t.ID
	}
	trackID := t.ID
	if m.trackRating(t) != provider.RatingNone || m.isRatingChecked(trackID, catalogID) {
		return nil
	}
	prov := m.provider
	authGen := m.authGen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		rating, err := prov.GetSongRating(ctx, catalogID)
		return songRatingMsg{trackID: trackID, catalogID: catalogID, rating: rating, err: err, authGen: authGen}
	}
}

// syncDiscoveryView pushes the current discovery state into the vibe view.
func (m *Model) syncDiscoveryView() {
	info := views.DiscoveryInfo{}
	if m.discovery.enabled && m.discovery.seed != nil {
		info.Active = true
		info.SeedArtist = m.discovery.seed.Artist
		info.SeedTitle = m.discovery.seed.Title
		info.Similarity = m.discovery.similarity
		info.Refilling = m.discovery.refilling
		info.AutoMode = m.discovery.autoMode
		info.Count = m.discovery.refillCap
		info.Source = m.discovery.lastSource
		info.Discovered = m.discovery.discoveredCount
		info.Drift = m.discovery.drift
	}
	m.vibe.SetDiscovery(info)
}

// purgeSkippedFromQueue removes every queued track whose PlaybackID appears in
// the discovery skip blacklist. It also tells the JS player to remove those
// slots so both sides stay in sync. Iterates from the end so index removal
// doesn't shift the positions of entries not yet processed.
func (m *Model) purgeSkippedFromQueue() {
	if len(m.discovery.skipped) == 0 && len(m.radio.skipped) == 0 {
		return
	}
	changed := false
	for i := len(m.queueIDs) - 1; i >= 0; i-- {
		if !m.discovery.skipped[m.queueIDs[i]] && !m.radio.skipped[m.queueIDs[i]] {
			continue
		}
		if i < len(m.queueTracks) {
			m.appendLog(fmt.Sprintf("[skip] removing from queue: %s — %s",
				m.queueTracks[i].Artist, m.queueTracks[i].Title))
			m.queueTracks = slices.Delete(m.queueTracks, i, i+1)
		}
		if m.player != nil {
			idx := i // capture for closure
			_ = m.player.RemoveFromQueue(idx)
		}
		m.queueIDs = slices.Delete(m.queueIDs, i, i+1)
		changed = true
	}
	if changed {
		m.queue.SetTracks(m.queueTracks)
	}
}

// discoveryLastfmClient returns the read-only Last.fm similarity client when a
// Last.fm API key is available and discovery_lastfm is enabled in config.
func (m *Model) discoveryLastfmClient() discovery.LastfmClient {
	if m.cfg != nil && !m.cfg.DiscoveryLastfmEnabled() {
		return nil
	}
	if m.lastfmClient != nil {
		return m.lastfmClient
	}
	if m.cfg == nil {
		return nil
	}
	key := strings.TrimSpace(m.cfg.GetLastfmAPIKey())
	if key == "" {
		return nil
	}
	m.lastfmClient = lastfm.NewClient(key, "", "")
	return m.lastfmClient
}

// runDiscoverySearch runs the multi-source Discovery v2 recommendation engine
// in a background goroutine and returns a vibeResultMsg tagged as a discovery
// refill.
func (m *Model) runDiscoverySearch() tea.Cmd {
	if !m.discovery.enabled || m.discovery.seed == nil {
		return nil
	}
	m.cancelDiscoverySearch()
	searchCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second) //nolint:gosec // cancel stored in m.discovery.cancel and deferred in goroutine
	m.discovery.cancel = cancel

	seedSnap := *m.discovery.seed
	similarity := m.discovery.similarity
	prov := m.provider
	authGen := m.authGen
	discGen := m.discovery.generation
	refillCap := m.discovery.refillCap
	if refillCap <= 0 {
		refillCap = discovery.DefaultAutoRefillCap
	}
	if m.discovery.cache == nil {
		m.discovery.cache = discovery.NewSessionCache()
	}
	cache := m.discovery.cache
	lfm := m.discoveryLastfmClient()
	planner := m.vibePlanner

	// When pendingDrop holds a snapshotted old tail, exclude only the tracks
	// that will remain (up to curIdx plus any tracks manually queued mid-search).
	exclTracks, exclIDs := m.queueExcludingPendingDrop()

	// Snapshot exclusion sets, loved seeds, disliked artists, and recency map
	// so the background goroutine never races with the Bubble Tea loop.
	excludeIDs := make(map[string]bool, len(m.discovery.skipped)+len(m.discovery.played)+len(exclIDs)+2)
	excludeKeys := make(map[string]bool, len(m.discovery.skipped)+len(m.discovery.played)+len(exclTracks)*2+2)
	for k := range m.discovery.skipped {
		excludeIDs[k] = true
		excludeKeys[k] = true
	}
	for k := range m.discovery.played {
		excludeIDs[k] = true
		excludeKeys[k] = true
	}
	for _, id := range exclIDs {
		excludeIDs[id] = true
	}
	for _, t := range exclTracks {
		if id := views.PlaybackID(t); id != "" {
			excludeIDs[id] = true
		}
		excludeKeys[discovery.RawTrackKey(t.Artist, t.Title)] = true
		excludeKeys[discovery.TrackKey(t.Artist, t.Title)] = true
	}
	if id := views.PlaybackID(seedSnap); id != "" {
		excludeIDs[id] = true
	}
	excludeKeys[discovery.RawTrackKey(seedSnap.Artist, seedSnap.Title)] = true
	excludeKeys[discovery.TrackKey(seedSnap.Artist, seedSnap.Title)] = true

	disliked := maps.Clone(m.discovery.dislikedArtists)
	recent := maps.Clone(m.discovery.recentArtists)
	loved := slices.Clone(m.discovery.lovedSeeds)

	m.appendLog(fmt.Sprintf("[discovery] searching from %s — %s (sim=%.0f%%, limit=%d)",
		seedSnap.Artist, seedSnap.Title, similarity*100, refillCap))

	return func() tea.Msg {
		defer cancel()

		res, err := discovery.Recommend(searchCtx, discovery.Request{
			Seed:            seedSnap,
			LovedSeeds:      loved,
			Similarity:      similarity,
			Limit:           refillCap,
			ExcludeIDs:      excludeIDs,
			ExcludeKeys:     excludeKeys,
			DislikedArtists: disliked,
			RecentArtists:   recent,
			Provider:        prov,
			Lastfm:          lfm,
			AIPlanner:       planner,
			Cache:           cache,
		})
		if err != nil {
			return vibeResultMsg{
				discovery:    true,
				discoveryGen: discGen,
				authGen:      authGen,
				err:          err,
				warnings:     res.Warnings,
			}
		}
		return vibeResultMsg{
			discovery:       true,
			discoveryGen:    discGen,
			discoverySource: res.Summary,
			authGen:         authGen,
			tracks:          res.Tracks,
			warnings:        res.Warnings,
		}
	}
}

// sameArtist reports whether a result's artist credit matches the seed's.
func sameArtist(seed, artist string) bool {
	return discovery.SameArtist(seed, artist)
}

// discoveryQueries delegates to discovery.FallbackQueries for tests and
// callers inspecting the fallback query generator.
func discoveryQueries(seed *provider.Track, similarity float64) []string {
	return discovery.FallbackQueries(seed, similarity)
}

func (m *Model) togglePlayPause() tea.Cmd {
	p := m.player
	playing := m.playerState.Playing
	return func() tea.Msg {
		if p == nil {
			return errMsg{fmt.Errorf("no player")}
		}
		var err error
		if playing {
			err = p.Pause()
		} else {
			err = p.Play()
		}
		if err != nil {
			return errMsg{err}
		}
		return nil
	}
}

func (m *Model) playerCmd(fn func(player.Player) error) tea.Cmd {
	p := m.player
	return func() tea.Msg {
		if p == nil {
			return errMsg{fmt.Errorf("no player")}
		}
		// A request dropped for a later one isn't a failure worth showing.
		if err := fn(p); err != nil && !errors.Is(err, player.ErrQueueChanged) {
			return errMsg{err}
		}
		return nil
	}
}

// shuffleFirst returns a collection about to play with a random track moved to
// the front when shuffle is on, so it doesn't always open on its first track.
// The player shuffles the rest. The inputs are not modified.
func (m *Model) shuffleFirst(tracks []provider.Track, ids []string) ([]provider.Track, []string) {
	if !m.playerState.ShuffleMode || len(ids) < 2 || len(tracks) != len(ids) {
		return tracks, ids
	}
	i := rand.Intn(len(ids)) //nolint:gosec // G404: weak random is sufficient for music shuffle
	return moveToFront(tracks, i), moveToFront(ids, i)
}

// moveToFront returns a copy of s with s[i] first and the rest in order.
func moveToFront[T any](s []T, i int) []T {
	out := make([]T, 0, len(s))
	out = append(out, s[i])
	out = append(out, s[:i]...)
	return append(out, s[i+1:]...)
}

func (m *Model) playNextCmd(label string, tracks []provider.Track, ids []string) tea.Cmd {
	return m.playNextFromCmd(label, tracks, ids, provider.Container{})
}

func (m *Model) playNextFromCmd(label string, tracks []provider.Track, ids []string, c provider.Container) tea.Cmd {
	insertIdx := 0
	if m.playerState.Track != nil {
		for i, t := range m.queueTracks {
			if views.PlaybackID(t) == views.PlaybackID(*m.playerState.Track) {
				insertIdx = i + 1
				break
			}
		}
	}

	origLen := len(m.queueTracks)
	if origLen == 0 {
		m.queueTracks = tracks
		m.queueIDs = ids
		m.playerState.Track = &tracks[0]
		m.playerState.Loading = true
		m.playerState.Playing = false
		m.playerState.Position = 0
		m.queue.SetTracks(m.queueTracks)
		m.appendLog(fmt.Sprintf("[queue] play now: %s", label))
		return m.setQueueCmd(tracks, ids, c)
	}

	// The slices below can share memory with the queue, which later keys change.
	added, addedIDs := slices.Clone(tracks), slices.Clone(ids)
	// Insert locally
	m.queueTracks = append(m.queueTracks[:insertIdx], append(tracks, m.queueTracks[insertIdx:]...)...)
	m.queueIDs = append(m.queueIDs[:insertIdx], append(ids, m.queueIDs[insertIdx:]...)...)
	m.queue.SetTracks(m.queueTracks)

	m.appendLog(fmt.Sprintf("[queue] play next: %s (%d track(s))", label, len(tracks)))

	return m.playerCmd(func(p player.Player) error {
		if nq, ok := p.(player.NextQueuer); ok {
			return nq.PlayNext(addedIDs)
		}
		if err := appendQueueTracks(p, added, addedIDs, c); err != nil {
			return err
		}
		for i := range len(addedIDs) {
			from := origLen + i
			to := insertIdx + i
			if err := p.MoveInQueue(from, to); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m *Model) adjustVolume(delta float64) tea.Cmd {
	plyr := m.player
	if plyr == nil {
		return func() tea.Msg { return errMsg{fmt.Errorf("no player")} }
	}
	newVol := clamp(m.playerState.Volume+delta, 0, 1)
	m.playerState.Volume = newVol
	return func() tea.Msg {
		if err := plyr.SetVolume(newVol); err != nil {
			return errMsg{err}
		}
		return saveVolumeMsg{newVol}
	}
}

// ── View ──────────────────────────────────────────────────────────────────

func (m *Model) View() tea.View {
	if m.width == 0 {
		v := tea.NewView("")
		v.AltScreen = true
		v.MouseMode = tea.MouseModeCellMotion
		v.ReportFocus = true
		return v
	}
	var content string
	switch {
	case m.mode == modePlaylistPicker:
		content = lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, m.renderPlaylistPickerModal())
	case m.introStep != introDone:
		content = m.renderIntro()
	default:
		content = m.renderModernLayout()
	}
	v := tea.NewView(content)
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.ReportFocus = true
	return v
}

func (m *Model) renderIntro() string {
	if m.introStep < 0 || m.introStep >= len(introFrames) {
		return ""
	}

	frame := introFrames[m.introStep]
	glowIdx := m.glowStep % len(styles.GlowPalette)

	var logo strings.Builder
	for _, r := range frame {
		logo.WriteString(lipgloss.NewStyle().
			Foreground(styles.GlowPalette[glowIdx]).
			Render(string(r)))
	}

	var subtitle string
	if m.introStep >= len("♪ vibez") {
		statusText := m.initStatus
		if statusText == "" {
			statusText = "connecting…"
		}
		mutedSt := lipgloss.NewStyle().Foreground(styles.ColorMuted)
		if idx := strings.Index(statusText, "http://"); idx > 0 {
			prefix := strings.TrimSpace(statusText[:idx])
			urlPart := strings.TrimSpace(statusText[idx:])
			subtitle = "\n" +
				centerStr(mutedSt.Render(prefix), m.width) + "\n" +
				centerStr(styles.KeyName.Render(urlPart), m.width)
		} else {
			subtitle = "\n" + centerStr(
				mutedSt.Render(statusText),
				m.width,
			)
		}
	}

	topPad := max(0, (m.height-3)/2)
	return strings.Repeat("\n", topPad) +
		centerStr(logo.String(), m.width) +
		subtitle
}

// renderIntro continues below; card header, hero, and panel layout live in layout.go.

// enrichTrackFromQueue merges catalog metadata (content rating, digital master,
// release date, artwork palette, genres, audio variants) from the queued provider.Track into
// the player-reported Track, since the JS player bridge only reports playback
// fields (id, title, artist, album, artworkURL, duration).
func (m *Model) enrichTrackFromQueue(t *provider.Track) {
	if t == nil {
		return
	}
	idx := enrichQueueIdx(m.queueTracks, t)
	if idx < 0 || idx >= len(m.queueTracks) {
		return
	}
	qt := m.queueTracks[idx]
	if t.CatalogID == "" {
		t.CatalogID = qt.CatalogID
	}
	if len(t.Genres) == 0 && len(qt.Genres) > 0 {
		t.Genres = qt.Genres
	}
	if t.DiscNumber == 0 {
		t.DiscNumber = qt.DiscNumber
	}
	if t.TrackNumber == 0 {
		t.TrackNumber = qt.TrackNumber
	}
	if t.ContentRating == "" {
		t.ContentRating = qt.ContentRating
	}
	if !t.IsAppleDigitalMaster && qt.IsAppleDigitalMaster {
		t.IsAppleDigitalMaster = true
	}
	if t.ReleaseDate == "" {
		t.ReleaseDate = qt.ReleaseDate
	}
	if !t.ArtworkPalette.HasColors() && qt.ArtworkPalette.HasColors() {
		t.ArtworkPalette = qt.ArtworkPalette
	}
	if len(t.AudioVariants) == 0 {
		t.AudioVariants = qt.AudioVariants
	}
	if t.ISRC == "" {
		t.ISRC = qt.ISRC
	}
	if t.LocalPath == "" {
		t.LocalPath = qt.LocalPath
	}
	if t.LocalFormat == "" {
		t.LocalFormat = qt.LocalFormat
	}
}

// enrichQueueIdx locates the queued track matching playing for metadata
// enrichment. Unlike playingQueueIdx (which falls back to Title alone),
// enrichment requires either an exact PlaybackID/ID/CatalogID match or a full
// Title+Artist+Album match so a different track with the same title cannot
// lend its badges or artwork palette to the one that is playing.
func enrichQueueIdx(tracks []provider.Track, playing *provider.Track) int {
	if playing == nil {
		return -1
	}
	playingID := views.PlaybackID(*playing)
	for i, t := range tracks {
		if views.PlaybackID(t) == playingID ||
			(playing.ID != "" && (t.ID == playing.ID || t.CatalogID == playing.ID)) ||
			(playing.CatalogID != "" && (t.ID == playing.CatalogID || t.CatalogID == playing.CatalogID)) {
			return i
		}
	}
	for i, t := range tracks {
		if t.Title == playing.Title &&
			(playing.Artist == "" || strings.EqualFold(t.Artist, playing.Artist)) &&
			(playing.Album == "" || strings.EqualFold(t.Album, playing.Album)) {
			return i
		}
	}
	return -1
}

func (m *Model) applyTrackPalette(t *provider.Track) {
	if t == nil || !t.ArtworkPalette.HasColors() {
		styles.ClearArtworkPalette()
		return
	}
	p := t.ArtworkPalette
	styles.ApplyArtworkPalette(p.BgColor, p.TextColor1, p.TextColor2, p.TextColor3, p.TextColor4)
}

// formatBadge describes the playing track's audio for the Now Playing panel.
// output is what vibez is playing: the AAC bitrate for streaming, the file's
// format for a local file. catalog names what Apple Music holds beyond lossy
// stereo ("Hi-Res", "Lossless", "Atmos"). The two are kept apart because
// streaming is AAC whatever the catalog holds, and "Lossless" on its own would
// read as what is coming out of the speakers. Streaming tracks whose catalog
// entry offers nothing more return no badge: the header already shows the
// bitrate.
func formatBadge(t *provider.Track, bitrateKbps int) (output, catalog string) {
	if t == nil {
		return "", ""
	}
	localPath := t.LocalPath
	if localPath == "" {
		if path, ok := strings.CutPrefix(t.ID, "local:"); ok {
			localPath = path
		}
	}
	if localPath != "" {
		if t.LocalFormat != "" {
			return t.LocalFormat, ""
		}
		return local.LosslessFormatLabel(localPath), ""
	}
	var parts []string
	switch {
	case slices.Contains(t.AudioVariants, "hi-res-lossless"):
		parts = append(parts, "Hi-Res")
	case slices.Contains(t.AudioVariants, "lossless"):
		parts = append(parts, "Lossless")
	}
	if slices.Contains(t.AudioVariants, "dolby-atmos") {
		parts = append(parts, "Atmos")
	}
	if len(parts) == 0 {
		return "", ""
	}
	if bitrateKbps > 0 {
		output = fmt.Sprintf("AAC %d", bitrateKbps)
	}
	return output, strings.Join(parts, ", ")
}

// artRenderer picks the album-art renderer: dithered sextants where the
// terminal can draw them, the plain half-block renderer otherwise.
func artRenderer() func(image.Image, art.Size) []string {
	if art.SupportsSextants() {
		return art.RenderDithered
	}
	return art.RenderHalfBlocks
}

// statusLine renders the centred error/status line, or "" when there is no
// message. Messages prefixed with '✓' are rendered as success (green); all
// others are treated as warnings/errors (red with ⚠ prefix).
func (m *Model) statusLine(contentW int) string {
	if m.errMsg == "" {
		return ""
	}
	cleaned := provider.Clean(m.errMsg)
	if strings.HasPrefix(cleaned, "✓") {
		text := truncateStr(cleaned, max(10, contentW))
		return centerStr(styles.ControlActive.Render(text), contentW)
	}
	const prefix = "⚠  "
	errText := truncateStr(cleaned, max(10, contentW-len([]rune(prefix))))
	return centerStr(styles.ErrorStyle.Render(prefix+errText), contentW)
}

// playingQueueIdx returns the queue position of the track the player reports as
// playing, or -1 if it isn't in the queue. Identity comes first, the way
// dropQueueAfter matches: a queue can hold the same song twice, or two
// different songs sharing a title, and matching on title alone marks every one
// of them. Title is kept only as a last resort, because the library fallback
// can swap a catalog entry for its library copy mid-playback, which leaves the
// two IDs legitimately different.
func playingQueueIdx(tracks []provider.Track, playing *provider.Track) int {
	if playing == nil {
		return -1
	}
	playingID := views.PlaybackID(*playing)
	for i, t := range tracks {
		if views.PlaybackID(t) == playingID {
			return i
		}
	}
	for i, t := range tracks {
		if t.Title == playing.Title {
			return i
		}
	}
	return -1
}

// searchLines renders the search popup inline (full-width in the split area).
func (m *Model) searchLines(contentW, h int) []string {
	accent := lipgloss.NewStyle().Foreground(styles.ColorAccent)
	muted := lipgloss.NewStyle().Foreground(styles.ColorMuted)
	textStyle := lipgloss.NewStyle().Foreground(styles.ColorFg)
	cursor := accent.Render("█")

	runes := []rune(m.searchQuery)
	cur := min(max(m.searchCursor, 0), len(runes))
	before := textStyle.Render(string(runes[:cur]))
	after := textStyle.Render(string(runes[cur:]))

	inputLine := accent.Render("/") + "  " + before + cursor + after
	sep := muted.Render(strings.Repeat("─", max(1, contentW)))

	// Reserve input(1) + sep(1) = 2 lines; search actions live in statusLines.
	listH := max(1, h-2)
	m.search.SetSize(contentW, listH)
	listView := m.search.View()
	if listView == "" && !m.search.Loading() && m.searchQuery != "" {
		listView = "  " + muted.Render("no results")
	}

	listLines := toLines(listView, listH)
	result := append([]string{inputLine, sep}, listLines...)
	return result[:h]
}

// searchFooterContext describes the currently highlighted search item kind and
// available actions for the bottom status bar and its cache key.
func (m *Model) searchFooterContext() (sig, kind, esc string, multiSection, isArtist bool) {
	kind = "track"
	switch {
	case m.search.SelectedArtist() != nil:
		isArtist = true
	case m.search.SelectedAlbum() != nil:
		kind = "album"
	case m.search.SelectedPlaylist() != nil:
		kind = "playlist"
	}
	esc = " close"
	if m.search.InArtist() {
		esc = " back"
	}
	multiSection = m.search.SectionCount() > 1
	sig = fmt.Sprintf("%s|%s|%t|%t", kind, esc, multiSection, isArtist)
	return sig, kind, esc, multiSection, isArtist
}

// statusLines renders a single unified footer line (wrapping only when narrow)
// with context-sensitive shortcuts and no legacy mode badges.
func (m *Model) statusLines(w int) []string {
	raw, _ := m.statusLinesCached(w)
	return raw
}

func (m *Model) statusLinesPadded(w int) []string {
	_, padded := m.statusLinesCached(w)
	return padded
}

func (m *Model) statusLinesCached(w int) (raw, padded []string) {
	vibeFocused := m.vibe != nil && m.vibe.IsFocused()
	vibePicker := m.vibe != nil && m.vibe.PickerActive()
	var searchCtx, searchKind, searchEsc string
	var searchMulti, searchArtist bool
	if m.mode == modeSearch {
		searchCtx, searchKind, searchEsc, searchMulti, searchArtist = m.searchFooterContext()
	}

	libraryCanPlayAll := m.activePanel >= 0 && m.panels[m.activePanel] == m.library && m.library.m.CanPlayAll()

	key := statusCacheKey{
		valid:             true,
		w:                 w,
		mode:              m.mode,
		searchCtx:         searchCtx,
		cmdBuf:            m.cmdBuf,
		debugView:         m.debugView,
		vibeFocused:       vibeFocused,
		activePanel:       m.activePanel,
		fullArt:           m.fullArt,
		libraryCanPlayAll: libraryCanPlayAll,
		discoveryEnabled:  m.discovery.enabled,
		vibePicker:        vibePicker,
		radioEnabled:      m.radio.enabled,
		themeGen:          styles.ThemeGen(),
	}
	if m.statusBarKey == key {
		return m.statusBarCached[:len(m.statusBarCached):len(m.statusBarCached)],
			m.statusBarPadded[:len(m.statusBarPadded):len(m.statusBarPadded)]
	}

	muted := styles.QueueItemMuted
	accent := styles.KeyName
	dot := muted.Render(" · ")

	var res []string
	switch m.mode {
	case modeSearch:
		var parts []string
		if searchArtist {
			parts = append(parts, accent.Render("Enter")+muted.Render(" open artist"))
		} else {
			parts = append(parts,
				accent.Render("Enter")+muted.Render(" play "+searchKind),
				accent.Render("Tab")+muted.Render(" queue"),
				accent.Render("Shift+Tab")+muted.Render(" next"),
				accent.Render("ctrl+p")+muted.Render(" playlist"),
			)
		}
		if searchMulti {
			parts = append(parts, accent.Render("ctrl+↑/↓")+muted.Render(" section"))
		}
		parts = append(parts,
			accent.Render("Ctrl+U")+muted.Render(" clear"),
			accent.Render("Esc")+muted.Render(searchEsc),
		)
		res = wrapFit(parts, dot, w)
	case modeCommand:
		res = wrapFit([]string{
			muted.Render(":") + m.cmdBuf + accent.Render("_"),
			accent.Render("Tab") + muted.Render(" complete"),
			accent.Render("↑/↓") + muted.Render(" navigate"),
			accent.Render("Esc") + muted.Render(" cancel"),
		}, dot, w)
	default:
		var parts []string
		switch {
		case m.debugView:
			parts = []string{
				accent.Render("j/k") + muted.Render(" scroll"),
				accent.Render("esc") + muted.Render(" close"),
			}
		case vibeFocused:
			parts = []string{
				accent.Render("Enter") + muted.Render(" search"),
				accent.Render("esc") + muted.Render(" cancel"),
			}
		case m.activePanel >= 0 && m.panels[m.activePanel] == m.queue:
			parts = []string{
				accent.Render("Enter") + muted.Render(" play"),
				accent.Render("d") + muted.Render(" remove"),
				accent.Render("Shift+↑/↓ / K/J") + muted.Render(" move"),
				accent.Render("p") + muted.Render(" playlist"),
				accent.Render("c") + muted.Render(" clear"),
				accent.Render("s") + muted.Render(" :save"),
				accent.Render("esc") + muted.Render(" close"),
			}
		case m.activePanel >= 0 && m.panels[m.activePanel] == m.library:
			parts = []string{
				accent.Render("Enter") + muted.Render(" browse/play"),
			}
			if libraryCanPlayAll {
				parts = append(parts, accent.Render("P")+muted.Render(" play all"))
			}
			parts = append(parts,
				accent.Render("Tab")+muted.Render(" queue"),
				accent.Render("Shift+Tab")+muted.Render(" next"),
				accent.Render("esc")+muted.Render(" back/close"),
			)
		case m.activePanel >= 0 && m.panels[m.activePanel] == m.lyricsP:
			parts = []string{
				accent.Render("Enter") + muted.Render(" seek"),
				accent.Render("j/k") + muted.Render(" scroll"),
				accent.Render("g/G") + muted.Render(" top/bottom"),
				accent.Render("esc") + muted.Render(" close"),
			}
		case m.activePanel >= 0 && m.panels[m.activePanel] == m.feedP:
			parts = []string{
				accent.Render("Enter") + muted.Render(" play"),
				accent.Render("Tab") + muted.Render(" queue"),
				accent.Render("Shift+Tab") + muted.Render(" next"),
				accent.Render("j/k") + muted.Render(" navigate"),
				accent.Render("r") + muted.Render(" refresh"),
				accent.Render("esc") + muted.Render(" close"),
			}
		case m.activePanel >= 0 && m.panels[m.activePanel] == m.eqP:
			parts = []string{
				accent.Render("←/→") + muted.Render(" band"),
				accent.Render("↑/↓") + muted.Render(" gain"),
				accent.Render("0") + muted.Render(" reset band"),
				accent.Render("r") + muted.Render(" reset all"),
				accent.Render("e") + muted.Render(" close"),
			}
		case m.activePanel >= 0 && m.panels[m.activePanel] == m.aboutP:
			parts = []string{
				accent.Render("Enter/d") + muted.Render(" donate"),
				accent.Render("esc/?") + muted.Render(" close"),
			}
		default:
			discoverHint := accent.Render("d") + muted.Render(" metric")
			if m.discovery.enabled {
				discoverHint = accent.Render("d") + styles.Playing.Render(" ● discovery")
			} else if vibePicker {
				discoverHint = accent.Render("d") + styles.Playing.Render(" picking…")
			}
			radioHint := accent.Render("R") + muted.Render(" radio")
			if m.radio.enabled {
				radioHint = accent.Render("R") + styles.Playing.Render(" 📻 radio")
			}
			parts = []string{
				accent.Render(":") + muted.Render(" command"),
				accent.Render("v") + muted.Render(" vibe"),
				accent.Render("spc") + muted.Render(" play"),
				accent.Render("n/p") + muted.Render(" skip"),
				accent.Render("←/→") + muted.Render(" ±10s"),
				accent.Render("f") + muted.Render(" fav"),
				accent.Render("x") + muted.Render(" less"),
				accent.Render("s") + muted.Render(" shuffle"),
				accent.Render("r") + muted.Render(" repeat"),
				discoverHint,
				radioHint,
				accent.Render(":q") + muted.Render(" quit"),
			}
			if m.fullArtActive() {
				parts = append([]string{accent.Render("esc") + muted.Render(" exit full screen")}, parts...)
			}
		}
		res = wrapFit(parts, dot, w)
	}

	padded = make([]string, len(res))
	for i, line := range res {
		padded[i] = padRight(line, w)
	}
	m.statusBarKey = key
	m.statusBarCached = res[:len(res):len(res)]
	m.statusBarPadded = padded[:len(padded):len(padded)]
	return m.statusBarCached, m.statusBarPadded
}

// commandLines renders the command palette in the panel area when CMD mode is active.
func (m *Model) commandLines(_ int, h int) []string {
	muted := styles.QueueItemMuted

	suggs := m.commandSuggestions()
	var rows []string
	for i, c := range suggs {
		cursor := "  "
		nameStyle := styles.QueueItem
		descStyle := muted
		if i == m.cmdSuggIdx {
			cursor = styles.Playing.Render("▶ ")
			nameStyle = styles.Playing
			descStyle = styles.QueueItem
		}
		usage := nameStyle.Render(fmt.Sprintf("%-20s", c.usage))
		desc := descStyle.Render(c.description)
		rows = append(rows, cursor+usage+" "+desc)
	}
	if len(rows) == 0 {
		rows = []string{"  " + muted.Render("no matching commands")}
	}

	result := append([]string{""}, rows...)
	for len(result) < h {
		result = append(result, "")
	}
	return result[:h]
}

// ── Helpers ───────────────────────────────────────────────────────────────

const spaceChunk = "                                                                "

func writeSpaces(sb *strings.Builder, n int) {
	for n >= len(spaceChunk) {
		sb.WriteString(spaceChunk)
		n -= len(spaceChunk)
	}
	if n > 0 {
		sb.WriteString(spaceChunk[:n])
	}
}

func writePadded(sb *strings.Builder, s string, w int) {
	if w <= 0 {
		return
	}
	sw := lipgloss.Width(s)
	switch {
	case sw > w:
		sb.WriteString(ansi.Truncate(s, w, "…"))
	case sw == w:
		sb.WriteString(s)
	default:
		sb.WriteString(s)
		writeSpaces(sb, w-sw)
	}
}

// padRight pads s on the right with spaces to reach visual width w, and clips
// it when it is wider. Clipping is the backstop that keeps an over-long line
// from pushing past the right border and breaking the vertical rule; it is
// ANSI-aware so styled content is never cut mid-escape-sequence.
func padRight(s string, w int) string {
	if w <= 0 {
		return ""
	}
	sw := lipgloss.Width(s)
	switch {
	case sw > w:
		return ansi.Truncate(s, w, "…")
	case sw == w:
		return s
	default:
		var sb strings.Builder
		sb.Grow(len(s) + (w - sw))
		sb.WriteString(s)
		writeSpaces(&sb, w-sw)
		return sb.String()
	}
}

// wrapFit packs parts into as many lines as needed, each at most visual width
// w, joining the parts on a line with sep. Nothing is ever hidden: a narrow
// terminal costs extra rows rather than dropped hints. Parts are never split,
// so styled segments stay intact — a lone part wider than w gets its own line
// and is clipped by padRight. Always returns at least one line.
func wrapFit(parts []string, sep string, w int) []string {
	if len(parts) == 0 || w <= 0 {
		return []string{""}
	}

	sepW := lipgloss.Width(sep)
	var lines []string
	cur, curW := "", 0

	for _, p := range parts {
		pw := lipgloss.Width(p)
		switch {
		case cur == "":
			cur, curW = p, pw
		case curW+sepW+pw <= w:
			cur += sep + p
			curW += sepW + pw
		default:
			lines = append(lines, cur)
			cur, curW = p, pw
		}
	}
	return append(lines, cur)
}

// toLines splits s into exactly h lines, padding/truncating as needed.
func toLines(s string, h int) []string {
	lines := strings.Split(s, "\n")
	for len(lines) < h {
		lines = append(lines, "")
	}
	return lines[:h]
}

// safeIdx returns lines[i] or "" if i is out of range.
func safeIdx(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return ""
}

// truncateStr truncates s to at most maxW runes, adding "…" if cut.
func truncateStr(s string, maxW int) string {
	if maxW <= 1 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxW {
		return s
	}
	return string(runes[:maxW-1]) + "…"
}

// appendLog adds a timestamped entry to the debug log, capped at 500 lines.
func (m *Model) appendLog(line string) {
	const maxLines = 500
	entry := time.Now().Format("15:04:05") + "  " + provider.Clean(line)
	if len(m.debugLog) < maxLines {
		m.debugLog = append(m.debugLog, entry)
		return
	}
	drop := len(m.debugLog) - maxLines + 1
	n := copy(m.debugLog, m.debugLog[drop:])
	clear(m.debugLog[n+1:])
	m.debugLog = m.debugLog[:maxLines]
	m.debugLog[maxLines-1] = entry
}

// debugLogLines renders the debug log as exactly h lines for the split area.
func (m *Model) debugLogLines(w, h int) []string {
	accent := styles.Header
	muted := styles.QueueItemMuted

	header := accent.Render("Debug Log") + "  " + muted.Render("esc / :debug-logs to close · k/j scroll")
	sep := muted.Render(strings.Repeat("─", 9))
	contentH := max(0, h-2)

	total := len(m.debugLog)
	scroll := min(m.debugScroll, max(0, total-contentH))
	start := max(0, total-contentH-scroll)
	end := min(total, start+contentH)

	// Maximum text width: panel width minus the 2-char indent and 1-char safety margin.
	maxW := max(1, w-3)

	truncate := func(s string) string {
		r := []rune(s)
		if len(r) > maxW {
			return string(r[:maxW-1]) + "…"
		}
		return s
	}

	lines := []string{header, sep}
	if total == 0 {
		lines = append(lines, "  "+muted.Render("no log entries yet"))
	} else {
		for _, entry := range m.debugLog[start:end] {
			clipped := truncate(entry)
			var rendered string
			switch {
			case strings.Contains(entry, "[error]"):
				rendered = styles.ErrorStyle.Render(clipped)
			case strings.Contains(entry, "[playing]"):
				rendered = styles.Playing.Render(clipped)
			case strings.Contains(entry, "[js:"):
				rendered = styles.Header.Render(clipped)
			default:
				rendered = muted.Render(clipped)
			}
			lines = append(lines, "  "+rendered)
		}
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	return lines[:h]
}

func centerStr(s string, width int) string {
	w := lipgloss.Width(s)
	pad := max(0, (width-w)/2)
	return strings.Repeat(" ", pad) + s
}

// qualityLabel converts a streaming bitrate (kbps) to a human-readable label.
// Apple Music tiers: AAC ≤ 320 kbps, Lossless ~1411 kbps, Hi-Res > 2000 kbps.
// Returns "" when bitrate is 0 (unknown / nothing playing).
func qualityLabel(kbps int) string {
	switch {
	case kbps <= 0:
		return ""
	case kbps > 2000:
		return "Hi-Res"
	case kbps > 320:
		return "Lossless"
	default:
		return fmt.Sprintf("%d kbps", kbps)
	}
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ── Playlist picker ───────────────────────────────────────────────────────

const pickerMaxVisible = 8

// openPlaylistPicker enters modePlaylistPicker for the given track, saving the
// current mode so it can be restored on close.
func (m *Model) openPlaylistPicker(t *provider.Track) tea.Cmd {
	m.playlistPickerTrack = t
	m.playlistPickerLoading = true
	m.playlistPickerCursor = 0
	m.playlistPickerItems = nil
	m.playlistPickerReturnMode = m.mode
	m.mode = modePlaylistPicker
	return m.fetchPlaylistsForPickerCmd()
}

// fetchPlaylistsForPickerCmd fires a background fetch of library playlists.
// The generation counter prevents stale responses from landing after the picker
// has been closed and reopened.
func (m *Model) fetchPlaylistsForPickerCmd() tea.Cmd {
	m.playlistPickerGen++
	gen := m.playlistPickerGen
	authGen := m.authGen
	prov := m.provider
	return func() tea.Msg {
		if prov == nil {
			return playlistsForPickerMsg{err: errors.New("no provider"), gen: gen, authGen: authGen}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		playlists, err := prov.GetLibraryPlaylists(ctx)
		return playlistsForPickerMsg{playlists: playlists, err: err, gen: gen, authGen: authGen}
	}
}

// handlePlaylistPickerKey handles key presses while the playlist picker is open.
func (m *Model) handlePlaylistPickerKey(k string) tea.Cmd {
	switch k {
	case "esc":
		m.mode = m.playlistPickerReturnMode
		return nil
	case "up", "k":
		if m.playlistPickerCursor > 0 {
			m.playlistPickerCursor--
		}
	case "down", "j":
		if m.playlistPickerCursor < len(m.playlistPickerItems)-1 {
			m.playlistPickerCursor++
		}
	case "enter":
		if m.playlistPickerLoading || len(m.playlistPickerItems) == 0 || m.playlistPickerTrack == nil {
			return nil
		}
		if m.playlistPickerCursor >= len(m.playlistPickerItems) {
			m.playlistPickerCursor = len(m.playlistPickerItems) - 1
		}
		pl := m.playlistPickerItems[m.playlistPickerCursor]
		tSnap := *m.playlistPickerTrack
		m.mode = m.playlistPickerReturnMode
		prov := m.provider
		authGen := m.authGen
		return func() tea.Msg {
			if prov == nil {
				return trackAddedToPlaylistMsg{playlistName: pl.Name, err: errors.New("no provider"), authGen: authGen}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			// Prefer catalog ID for playback-sourced tracks; fall back to library ID.
			trackID := tSnap.ID
			if !strings.HasPrefix(tSnap.ID, "i.") && tSnap.CatalogID != "" {
				trackID = tSnap.CatalogID
			}
			err := prov.AddToPlaylist(ctx, pl.ID, trackID)
			return trackAddedToPlaylistMsg{playlistName: pl.Name, err: err, authGen: authGen}
		}
	}
	return nil
}

// pickerWindow returns the start and end indices of the visible playlist items
// window, keeping the cursor roughly centred.
func (m *Model) pickerWindow() (start, end int) {
	n := len(m.playlistPickerItems)
	visible := min(pickerMaxVisible, n)
	start = max(0, m.playlistPickerCursor-visible/2)
	end = start + visible
	if end > n {
		end = n
		start = max(0, end-visible)
	}
	return
}

// renderPlaylistPickerModal renders the centered "Add to playlist" modal.
func (m *Model) renderPlaylistPickerModal() string {
	innerW := max(1, min(46, m.width-8))
	labelMaxW := max(1, innerW-3)
	sep := styles.QueueItemMuted.Render(strings.Repeat("─", innerW))

	var lines []string

	// Title line
	title := "Add to playlist"
	if m.playlistPickerTrack != nil {
		title = "+ " + truncateStr(m.playlistPickerTrack.Title, labelMaxW)
	}
	lines = append(lines, styles.NowPlayingTitlePlaying.Render(title))
	lines = append(lines, sep)

	switch {
	case m.playlistPickerLoading:
		lines = append(lines, styles.QueueItemMuted.Render("  Loading playlists…"))
	case len(m.playlistPickerItems) == 0:
		lines = append(lines, styles.QueueItemMuted.Render("  No playlists found"))
	default:
		start, end := m.pickerWindow()
		if start > 0 {
			lines = append(lines, styles.QueueItemMuted.Render(fmt.Sprintf("  ↑ %d more", start)))
		}
		for i := start; i < end; i++ {
			name := truncateStr(m.playlistPickerItems[i].Name, labelMaxW)
			if i == m.playlistPickerCursor {
				lines = append(lines, styles.Playing.Render("▶ "+name))
			} else {
				lines = append(lines, styles.QueueItem.Render("  "+name))
			}
		}
		remaining := len(m.playlistPickerItems) - end
		if remaining > 0 {
			lines = append(lines, styles.QueueItemMuted.Render(fmt.Sprintf("  ↓ %d more", remaining)))
		}
	}

	lines = append(lines, sep)
	lines = append(lines, styles.QueueItemMuted.Render("  ↑↓/jk navigate · ⏎ add · esc cancel"))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(styles.ColorPrimary).
		Padding(0, 1).
		Width(innerW).
		Render(strings.Join(lines, "\n"))
}

func configEQBandsToPlayer(bands []config.EQBand) []player.EQBand {
	if len(bands) == 0 {
		return nil
	}
	out := make([]player.EQBand, len(bands))
	for i, b := range bands {
		out[i] = player.EQBand{Frequency: b.Frequency, Q: b.Q, Gain: b.Gain}
	}
	return out
}

func playerEQBandsToConfig(bands []player.EQBand) []config.EQBand {
	out := make([]config.EQBand, len(bands))
	for i, b := range bands {
		out[i] = config.EQBand{Frequency: b.Frequency, Q: b.Q, Gain: b.Gain}
	}
	return out
}
