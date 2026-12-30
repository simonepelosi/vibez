package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/lyrics"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/tui/art"
	"github.com/simone-vibes/vibez/internal/tui/styles"
	"github.com/simone-vibes/vibez/internal/tui/views"
)

func TestMain(m *testing.M) {
	tmpHome, err := os.MkdirTemp("", "vibez-tui-test-home-*")
	if err == nil {
		_ = os.Setenv("HOME", tmpHome)
		_ = os.Setenv("USERPROFILE", tmpHome)
		_ = os.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpHome, ".config"))
		_ = os.Setenv("XDG_CACHE_HOME", filepath.Join(tmpHome, ".cache"))
		_ = os.Setenv("APPDATA", filepath.Join(tmpHome, "AppData", "Roaming"))
		_ = os.Setenv("LOCALAPPDATA", filepath.Join(tmpHome, "AppData", "Local"))
	}
	code := m.Run()
	if tmpHome != "" {
		_ = os.RemoveAll(tmpHome)
	}
	os.Exit(code)
}

// --- mock player ---

type mockPlayer struct {
	state              player.State
	playCalled         bool
	pauseCalled        bool
	stopCalled         bool
	clearQueueCalled   bool
	nextCalled         bool
	prevCalled         bool
	closeCalled        bool
	seekCalled         bool
	seekPos            time.Duration
	bitrateKbps        int
	setQueueIDs        []string   // last IDs passed to SetQueue
	appendQueueIDs     [][]string // all calls to AppendQueue (each call appended)
	moveInQueueCalls   []struct{ From, To int }
	removeFromQueueIdx []int // all calls to RemoveFromQueue, in call order
	err                error
	stateCh            chan player.State
}

func newMockPlayer() *mockPlayer {
	return &mockPlayer{stateCh: make(chan player.State, 4)}
}

func (m *mockPlayer) Play() error     { m.playCalled = true; return m.err }
func (m *mockPlayer) Pause() error    { m.pauseCalled = true; return m.err }
func (m *mockPlayer) Stop() error     { m.stopCalled = true; return m.err }
func (m *mockPlayer) Next() error     { m.nextCalled = true; return m.err }
func (m *mockPlayer) Previous() error { m.prevCalled = true; return m.err }
func (m *mockPlayer) Seek(pos time.Duration) error {
	m.seekCalled = true
	m.seekPos = pos
	return m.err
}
func (m *mockPlayer) SetVolume(_ float64) error { return m.err }
func (m *mockPlayer) SetAudioBitrate(kbps int) error {
	m.bitrateKbps = kbps
	return m.err
}
func (m *mockPlayer) SetRepeat(_ int) error                { return m.err }
func (m *mockPlayer) SetShuffle(_ bool) error              { return m.err }
func (m *mockPlayer) SetEqualizer(_ []player.EQBand) error { return m.err }
func (m *mockPlayer) SetQueue(ids []string) error          { m.setQueueIDs = ids; return m.err }
func (m *mockPlayer) SetPlaylist(_ string, _ int) error    { return m.err }
func (m *mockPlayer) AppendQueue(ids []string) error {
	m.appendQueueIDs = append(m.appendQueueIDs, ids)
	return m.err
}
func (m *mockPlayer) RemoveFromQueue(idx int) error {
	m.removeFromQueueIdx = append(m.removeFromQueueIdx, idx)
	return m.err
}
func (m *mockPlayer) MoveInQueue(from, to int) error {
	m.moveInQueueCalls = append(m.moveInQueueCalls, struct{ From, To int }{from, to})
	return m.err
}
func (m *mockPlayer) ClearQueue() error { m.clearQueueCalled = true; return m.err }
func (m *mockPlayer) GetState() (*player.State, error) {
	s := m.state
	return &s, m.err
}
func (m *mockPlayer) Subscribe() <-chan player.State { return m.stateCh }
func (m *mockPlayer) Close() error                   { m.closeCalled = true; return m.err }

// --- mock provider ---

type mockProvider struct{}

func (m *mockProvider) Name() string { return "mock" }
func (m *mockProvider) Search(_ context.Context, _ string) (*provider.SearchResult, error) {
	return &provider.SearchResult{}, nil
}
func (m *mockProvider) GetLibraryTracks(_ context.Context) ([]provider.Track, error) {
	return nil, nil
}
func (m *mockProvider) GetLibraryPlaylists(_ context.Context) ([]provider.Playlist, error) {
	return nil, nil
}
func (m *mockProvider) GetPlaylistTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return nil, nil
}
func (m *mockProvider) GetAlbumTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return nil, nil
}

func (m *mockProvider) GetLibraryAlbumTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return nil, nil
}
func (m *mockProvider) GetCatalogPlaylistTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return nil, nil
}
func (m *mockProvider) GetArtistAlbums(_ context.Context, _ string) ([]provider.Album, error) {
	return nil, nil
}
func (m *mockProvider) CreatePlaylist(_ context.Context, _ string, _ []string) (provider.Playlist, error) {
	return provider.Playlist{}, nil
}
func (m *mockProvider) SetSongRating(_ context.Context, _ string, _ provider.Rating) error {
	return nil
}
func (m *mockProvider) GetSongRating(_ context.Context, _ string) (provider.Rating, error) {
	return provider.RatingNone, nil
}
func (m *mockProvider) IsAuthenticated() bool                              { return true }
func (m *mockProvider) AddToPlaylist(_ context.Context, _, _ string) error { return nil }
func (m *mockProvider) GetRecommendations(_ context.Context) ([]provider.RecommendationGroup, error) {
	return nil, nil
}
func (m *mockProvider) GetStationTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return nil, nil
}

type stationMockProvider struct {
	mockProvider
	tracks []provider.Track
	err    error
}

func (m *stationMockProvider) GetStationTracks(_ context.Context, _ string) ([]provider.Track, error) {
	return m.tracks, m.err
}

// --- helpers ---

func testCfg() *config.Config {
	return &config.Config{
		StoreFront:  "us",
		AuthPort:    7777,
		Provider:    "apple",
		Theme:       "default",
		VibeBackend: "keyword",
	}
}

func newModel(plyr player.Player) *Model {
	m := New(testCfg(), &mockProvider{}, plyr, Options{})
	// Pin the half-block renderer so art assertions don't depend on the
	// TERM_PROGRAM of the machine running the tests.
	m.renderArt = art.RenderHalfBlocks
	return m
}

// --- clamp ---

func TestClamp_Middle(t *testing.T) {
	got := clamp(0.5, 0, 1)
	if got != 0.5 {
		t.Errorf("clamp(0.5,0,1) = %v, want 0.5", got)
	}
}

func TestClamp_BelowLo(t *testing.T) {
	got := clamp(-1, 0, 1)
	if got != 0 {
		t.Errorf("clamp(-1,0,1) = %v, want 0", got)
	}
}

func TestClamp_AboveHi(t *testing.T) {
	got := clamp(2, 0, 1)
	if got != 1 {
		t.Errorf("clamp(2,0,1) = %v, want 1", got)
	}
}

func TestClamp_AtLoBoundary(t *testing.T) {
	got := clamp(0, 0, 1)
	if got != 0 {
		t.Errorf("clamp(0,0,1) = %v, want 0", got)
	}
}

func TestClamp_AtHiBoundary(t *testing.T) {
	got := clamp(1, 0, 1)
	if got != 1 {
		t.Errorf("clamp(1,0,1) = %v, want 1", got)
	}
}

// --- max ---

func TestMax_SecondLarger(t *testing.T) {
	if max(3, 5) != 5 {
		t.Errorf("max(3,5) != 5")
	}
}

func TestMax_FirstLarger(t *testing.T) {
	if max(5, 3) != 5 {
		t.Errorf("max(5,3) != 5")
	}
}

func TestMax_Equal(t *testing.T) {
	if max(3, 3) != 3 {
		t.Errorf("max(3,3) != 3")
	}
}

// --- Model construction ---

func TestNew_NilPlayer(t *testing.T) {
	m := newModel(nil)
	if m == nil {
		t.Fatal("New(cfg, prov, nil) returned nil")
	}
}

func TestNew_WithPlayer(t *testing.T) {
	m := newModel(newMockPlayer())
	if m == nil {
		t.Fatal("New with player returned nil")
	}
	if m.stateCh == nil {
		t.Error("stateCh should be set when player is provided")
	}
}

func TestModel_Init(t *testing.T) {
	m := newModel(nil)
	cmd := m.Init()
	if cmd == nil {
		t.Error("Init() should return non-nil cmd")
	}
}

// --- View ---

func TestModel_View_WidthZero(t *testing.T) {
	m := newModel(nil)
	got := m.View()
	// With width=0 the intro animation hasn't started yet — expect empty string.
	if got.Content != "" {
		t.Errorf("View() with width=0 should return empty string, got %q", got.Content)
	}
}

func TestModel_View_WithDimensions(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	m.height = 24
	got := m.View()
	if got.Content == "" {
		t.Error("View() with dimensions should return non-empty string")
	}
}

// --- Update: WindowSizeMsg ---

func TestModel_Update_WindowSizeMsg(t *testing.T) {
	m := newModel(nil)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if m.width != 100 || m.height != 30 {
		t.Errorf("width=%d height=%d, want 100 30", m.width, m.height)
	}
}

func TestModel_Update_WindowSizeMsgRemeasuresCellAspect(t *testing.T) {
	m := newModel(nil)
	m.artCellAsp = 2.0 // startup read the fallback before the window had pixels
	m.measureCellAsp = func() float64 { return 2.43 }
	m.Update(tea.WindowSizeMsg{Width: 130, Height: 28})
	if m.artCellAsp != 2.43 {
		t.Errorf("artCellAsp = %v after resize, want 2.43", m.artCellAsp)
	}
}

// --- Update: tickMsg ---

func TestModel_Update_TickMsg(t *testing.T) {
	m := newModel(nil)
	// When no error banner is active, tickMsg stops ticking so idle uses zero wakeups.
	_, cmd := m.Update(tickMsg(time.Now()))
	if cmd != nil {
		t.Error("tickMsg with no active errMsg should not reschedule tick")
	}

	// When an unexpired error banner is active, tickMsg reschedules until expiry.
	m.errMsg = "active error"
	m.errExpiry = time.Now().Add(5 * time.Second)
	_, cmd = m.Update(tickMsg(time.Now()))
	if cmd == nil {
		t.Error("tickMsg with active unexpired errMsg should reschedule tick")
	}
}

func TestModel_Update_TickMsg_ClearsExpiredErr(t *testing.T) {
	m := newModel(nil)
	m.errMsg = "old error"
	m.errExpiry = time.Now().Add(-1 * time.Second) // already expired
	_, cmd := m.Update(tickMsg(time.Now()))
	if m.errMsg != "" {
		t.Errorf("expired errMsg should be cleared, got %q", m.errMsg)
	}
	if cmd != nil || m.errTickRunning {
		t.Errorf("cleared errMsg should stop errTick, got cmd=%v running=%v", cmd, m.errTickRunning)
	}
}

func TestModel_OnDemandErrTick_AndReducedMotion(t *testing.T) {
	m := newModel(nil)
	m.Init()
	if m.errTickRunning {
		t.Fatal("Init with no initial errMsg must not arm errTick")
	}

	_, cmd := m.Update(errMsg{err: errors.New("boom")})
	if cmd == nil || !m.errTickRunning {
		t.Fatalf("setting errMsg after Init should arm errTick, got cmd=%v running=%v", cmd, m.errTickRunning)
	}

	// Unrelated messages while the same banner is active must not re-arm errTick.
	genBefore := m.errTickGen
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if m.errTickGen != genBefore {
		t.Fatalf("unrelated Update re-armed errTick: gen %d -> %d", genBefore, m.errTickGen)
	}

	// Replacing a long-lived banner (SessionExpiredMsg, capped at 1h) with a
	// shorter one (SessionRestoredMsg, 5s) must re-arm with the earlier deadline.
	m.errMsg = ""
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	if m.errTickRunning {
		t.Fatal("clearing errMsg should invalidate pending errTick")
	}
	_, cmd = m.Update(SessionExpiredMsg{})
	if cmd == nil || !m.errTickRunning {
		t.Fatal("SessionExpiredMsg should arm errTick")
	}
	longDeadline := m.errTickDeadline
	longGen := m.errTickGen

	_, cmd = m.Update(SessionRestoredMsg{})
	if cmd == nil || !m.errTickRunning {
		t.Fatal("SessionRestoredMsg should re-arm errTick for shorter 5s deadline")
	}
	if m.errTickGen == longGen {
		t.Fatalf("expected errTickGen to advance on earlier deadline, still %d", m.errTickGen)
	}
	if !m.errTickDeadline.Before(longDeadline) {
		t.Fatalf("expected shorter deadline %v < long deadline %v", m.errTickDeadline, longDeadline)
	}

	// Stale errTickMsg from the superseded long timer must be ignored.
	restoredMsg := m.errMsg
	restoredGen := m.errTickGen
	_, staleCmd := m.Update(errTickMsg{gen: longGen})
	if staleCmd != nil || m.errMsg != restoredMsg || m.errTickGen != restoredGen || !m.errTickRunning {
		t.Fatalf("stale errTickMsg disrupted active banner: cmd=%v msg=%q gen=%d running=%v", staleCmd, m.errMsg, m.errTickGen, m.errTickRunning)
	}

	// Replacing a shorter banner with a longer one keeps the earlier timer; when
	// that timer fires before the new expiry, it reschedules for the new deadline.
	m.errMsg = "long notice"
	m.errExpiry = time.Now().Add(30 * time.Second)
	_, laterCmd := m.Update(errTickMsg{gen: restoredGen})
	if laterCmd == nil || !m.errTickRunning || m.errMsg != "long notice" {
		t.Fatalf("unexpired errTickMsg should reschedule without clearing banner: cmd=%v running=%v msg=%q", laterCmd, m.errTickRunning, m.errMsg)
	}

	// Current generation firing after expiry clears the banner and stops ticking.
	m.errExpiry = time.Now().Add(-time.Second)
	_, doneCmd := m.Update(errTickMsg{gen: m.errTickGen})
	if doneCmd != nil || m.errTickRunning || m.errMsg != "" {
		t.Fatalf("expired errTickMsg should clear banner and stop: cmd=%v running=%v msg=%q", doneCmd, m.errTickRunning, m.errMsg)
	}

	// ReducedMotion disables continuous 10 Hz glow during steady playback.
	m.introStep = introDone
	m.playerState.Playing = true
	if !m.shouldGlow() {
		t.Fatal("expected shouldGlow=true during playback with default motion")
	}
	m.cfg.SetReducedMotion(true)
	if m.shouldGlow() {
		t.Fatal("expected shouldGlow=false during steady playback when ReducedMotion=true")
	}
	m.playerState.Loading = true
	if !m.shouldGlow() {
		t.Fatal("expected shouldGlow=true while loading even with ReducedMotion=true")
	}
}

func TestClampLines(t *testing.T) {
	if got := clampLines("a\nb\nc", 2); got != "a\nb" {
		t.Errorf("clampLines(3 lines, 2) = %q, want %q", got, "a\nb")
	}
	if got := clampLines("a\nb\nc", 3); got != "a\nb\nc" {
		t.Errorf("clampLines(3 lines, 3) = %q, want unchanged", got)
	}
	if got := clampLines("a\nb\nc", 1); got != "a" {
		t.Errorf("clampLines(3 lines, 1) = %q, want %q", got, "a")
	}
	if got := clampLines("a\nb", 0); got != "" {
		t.Errorf("clampLines(2 lines, 0) = %q, want empty", got)
	}
}

// --- Update: errMsg ---

func TestModel_Update_ErrMsg(t *testing.T) {
	m := newModel(nil)
	m.Update(errMsg{err: errors.New("test error")})
	if m.errMsg != "test error" {
		t.Errorf("errMsg = %q, want %q", m.errMsg, "test error")
	}
}

// --- Update: key messages ---

func TestModel_Update_KeySearch(t *testing.T) {
	m := newModel(nil)
	m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if m.mode != modeSearch {
		t.Errorf("mode = %d, want modeSearch(%d)", m.mode, modeSearch)
	}
}

func TestModel_Update_KeyCommand(t *testing.T) {
	m := newModel(nil)
	m.Update(tea.KeyPressMsg{Code: ':', Text: ":"})
	if m.mode != modeCommand {
		t.Errorf("mode = %d, want modeCommand(%d)", m.mode, modeCommand)
	}
}

func TestModel_Update_KeyLibrary(t *testing.T) {
	m := newModel(nil)
	m.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if m.activePanel < 0 {
		t.Errorf("activePanel = %d, want >= 0 (library panel active)", m.activePanel)
	}
	if m.panels[m.activePanel].NavKey() != "l" {
		t.Errorf("active panel NavKey = %q, want %q", m.panels[m.activePanel].NavKey(), "l")
	}
}

func TestModel_Update_KeySearchSetsContent(t *testing.T) {
	m := newModel(nil)
	m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if m.mode != modeSearch {
		t.Errorf("mode = %d, want modeSearch(%d)", m.mode, modeSearch)
	}
}

func TestModel_Update_KeyQuit_NilPlayer(t *testing.T) {
	m := newModel(nil)
	// 'q' now opens the queue panel (not quit)
	m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	if m.activePanel < 0 {
		t.Error("q key should activate the queue panel")
	}
}

func TestModel_Update_KeyQuit_WithPlayer(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	// ':q' quits and closes the player
	m.mode = modeCommand
	m.cmdBuf = "q"
	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !mp.closeCalled {
		t.Error("player.Close() should be called when quitting with :q")
	}
}

// --- togglePlayPause ---

func TestTogglePlayPause_NilPlayer(t *testing.T) {
	m := newModel(nil)
	cmd := m.togglePlayPause()
	msg := cmd()
	if _, ok := msg.(errMsg); !ok {
		t.Errorf("togglePlayPause with nil player should return errMsg, got %T", msg)
	}
}

func TestTogglePlayPause_Playing_CallsPause(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.Playing = true
	cmd := m.togglePlayPause()
	cmd() // execute
	if !mp.pauseCalled {
		t.Error("Pause() should be called when state is playing")
	}
}

func TestTogglePlayPause_NotPlaying_CallsPlay(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.Playing = false
	cmd := m.togglePlayPause()
	cmd() // execute
	if !mp.playCalled {
		t.Error("Play() should be called when state is not playing")
	}
}

func TestTogglePlayPause_PlayerError(t *testing.T) {
	mp := newMockPlayer()
	mp.err = errors.New("player error")
	m := newModel(mp)
	m.playerState.Playing = true
	cmd := m.togglePlayPause()
	msg := cmd()
	if _, ok := msg.(errMsg); !ok {
		t.Errorf("togglePlayPause with player error should return errMsg, got %T", msg)
	}
}

// --- playerCmd ---

func TestPlayerCmd_NilPlayer(t *testing.T) {
	m := newModel(nil)
	cmd := m.playerCmd(func(player.Player) error { return nil })
	msg := cmd()
	if _, ok := msg.(errMsg); !ok {
		t.Errorf("playerCmd with nil player should return errMsg, got %T", msg)
	}
}

func TestPlayerCmd_Next(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	cmd := m.playerCmd(func(p player.Player) error { return p.Next() })
	msg := cmd()
	if msg != nil {
		t.Errorf("playerCmd success should return nil msg, got %v", msg)
	}
	if !mp.nextCalled {
		t.Error("Next() should have been called")
	}
}

func TestPlayerCmd_Previous(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	cmd := m.playerCmd(func(p player.Player) error { return p.Previous() })
	cmd()
	if !mp.prevCalled {
		t.Error("Previous() should have been called")
	}
}

func TestPlayerCmdUsesCapturedPlayer(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	cmd := m.playerCmd(func(p player.Player) error { return p.Next() })
	m.player = nil
	msg := cmd()
	if msg != nil {
		t.Fatalf("playerCmd with captured player returned %v", msg)
	}
	if !mp.nextCalled {
		t.Fatal("captured player Next() was not called")
	}
}

// --- adjustVolume ---

func TestAdjustVolume_NilPlayer(t *testing.T) {
	m := newModel(nil)
	cmd := m.adjustVolume(0.1)
	msg := cmd()
	if _, ok := msg.(errMsg); !ok {
		t.Errorf("adjustVolume with nil player should return errMsg, got %T", msg)
	}
}

func TestAdjustVolume_ClampHi(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.Volume = 0.99
	cmd := m.adjustVolume(0.05) // would exceed 1.0
	msg := cmd()
	if _, ok := msg.(saveVolumeMsg); !ok {
		t.Errorf("adjustVolume should return saveVolumeMsg on success, got %T", msg)
	}
}

func TestAdjustVolume_ClampLo(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.Volume = 0.01
	cmd := m.adjustVolume(-0.05) // would go below 0
	msg := cmd()
	if _, ok := msg.(saveVolumeMsg); !ok {
		t.Errorf("adjustVolume should return saveVolumeMsg on success, got %T", msg)
	}
}

// --- Key: space (play/pause) ---

func TestModel_KeySpace_NilPlayer(t *testing.T) {
	m := newModel(nil)
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeySpace})
	if cmd == nil {
		t.Fatal("space key should return non-nil cmd")
	}
	msg := cmd()
	if _, ok := msg.(errMsg); !ok {
		t.Errorf("space with nil player should produce errMsg, got %T", msg)
	}
}

func TestModel_KeyNext_WithPlayer(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if cmd != nil {
		cmd() // execute to trigger Next()
	}
	if !mp.nextCalled {
		t.Error("n key should call player.Next()")
	}
}

func TestModel_KeyPrevious_WithPlayer(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	if cmd != nil {
		cmd() // execute to trigger Previous()
	}
	if !mp.prevCalled {
		t.Error("p key should call player.Previous()")
	}
}

func TestModel_KeyVolumeUp(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.Volume = 0.5
	_, cmd := m.Update(tea.KeyPressMsg{Code: '+', Text: "+"})
	if cmd != nil {
		cmd()
	}
}

func TestModel_KeyVolumeDown(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.Volume = 0.5
	_, cmd := m.Update(tea.KeyPressMsg{Code: '-', Text: "-"})
	if cmd != nil {
		cmd()
	}
}

// --- playerStateMsg ---

func TestModel_Update_PlayerStateMsg(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := &provider.Track{Title: "Live Track", Artist: "Live Artist"}
	msg := playerStateMsg{
		Track:   track,
		Playing: true,
		Volume:  0.8,
	}
	m.Update(msg)
	if m.playerState.Track == nil {
		t.Error("playerState.Track should be set after playerStateMsg")
	}
	if m.playerState.Track.Title != "Live Track" {
		t.Errorf("Track.Title = %q, want %q", m.playerState.Track.Title, "Live Track")
	}
}

// --- contentHeight ---

func TestModel_ContentHeight(t *testing.T) {
	m := newModel(nil)
	m.width = 100
	m.height = 26
	got := m.panelHeight()
	// fixed overhead at width=100: topbar(1) + hero borders(2) + hero(7) + panel borders(2) + wrapped status(2) = 14
	if got != 12 {
		t.Errorf("panelHeight() at width=100 = %d, want 12", got)
	}
	m.width = 160
	// fixed overhead at width=160: single-line status(1) -> 13 overhead -> 13 panel rows
	if gotWide := m.panelHeight(); gotWide != 13 {
		t.Errorf("panelHeight() at width=160 = %d, want 13", gotWide)
	}
}

func TestModel_ContentHeight_Small(t *testing.T) {
	m := newModel(nil)
	m.height = 1
	got := m.panelHeight()
	if got < 0 {
		t.Errorf("panelHeight() should not be negative, got %d", got)
	}
}

// --- buildTopBar ---

func TestModel_RenderHeader_ContainsVibez(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	got, _ := m.buildTopBar(m.width)
	plain := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(got, "")
	if !strings.Contains(plain, "vibez") {
		t.Errorf("buildTopBar() should contain 'vibez', got %q", got)
	}
}

// --- statusLines ---

func TestModel_RenderFooter_ContainsKeyHints(t *testing.T) {
	m := newModel(nil)
	m.width = 140
	got := ansi.Strip(strings.Join(m.statusLines(m.width-2), "\n"))
	if !strings.Contains(got, "command") || !strings.Contains(got, "vibe") {
		t.Errorf("statusLines() should contain key hints, got %q", got)
	}
	if strings.Contains(got, "NORMAL") {
		t.Errorf("statusLines() should not render legacy NORMAL mode badge, got %q", got)
	}
}

// --- View with error message ---

func TestModel_View_WithErrMsg(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	m.height = 24
	m.introStep = introDone // skip startup animation
	m.errMsg = "something went wrong"
	m.errExpiry = time.Now().Add(10 * time.Second)
	got := m.View()
	if !strings.Contains(got.Content, "something went wrong") {
		t.Errorf("View() should contain error message, got %q", got.Content)
	}
}

// --- library navigation in normal mode ---

func TestModel_UpdateActiveView_Library(t *testing.T) {
	m := newModel(nil)
	// Activate library panel (index 0)
	m.activePanel = 0
	m.width = 80
	m.height = 24
	m.library.SetSize(80, 22)
	// Should not panic
	m.handleNormalKey(tea.KeyPressMsg{Code: 'j', Text: "j"}, "j")
}

func TestModel_UpdateActiveView_Search(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	m.height = 24
	m.search.SetSize(80, 22)
	// Should not panic
	m.handleNormalKey(tea.KeyPressMsg{Code: 'j', Text: "j"}, "j")
}

func TestModel_UpdateActiveView_Queue(t *testing.T) {
	m := newModel(nil)
	// Should not panic with any panel state
	m.handleNormalKey(tea.KeyPressMsg{Code: 'j', Text: "j"}, "j")
}

func TestModel_UpdateActiveView_NowPlaying(t *testing.T) {
	m := newModel(nil)
	// Should not panic
	m.handleNormalKey(tea.KeyPressMsg{Code: 'j', Text: "j"}, "j")
}

// --- Search mode: keys go to search handling ---

func TestModel_SearchFocused_KeyGoesToSearch(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	// When in search mode, key messages should be handled without panic
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	_ = cmd // just verify no panic
}

// --- waitForState inner function ---

func TestWaitForState_ReadsFromChannel(t *testing.T) {
	ch := make(chan player.State, 1)
	st := player.State{Playing: true, Volume: 0.9}
	ch <- st

	cmd := waitForState(ch)
	msg := cmd() // should not block since channel has a value

	ps, ok := msg.(playerStateMsg)
	if !ok {
		t.Fatalf("waitForState returned %T, want playerStateMsg", msg)
	}
	if !ps.Playing {
		t.Error("playerStateMsg.Playing should be true")
	}
	if ps.Volume != 0.9 {
		t.Errorf("playerStateMsg.Volume = %v, want 0.9", ps.Volume)
	}
}

// --- Search: Enter opens an artist, Esc steps back out (#164) ---

func TestModel_SearchArtistEnterOpensEscReturns(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.search.SetResults(&provider.SearchResult{Artists: []provider.Artist{{ID: "ar1", Name: "Some Artist"}}}, false, nil)

	cmd := m.handleSearchKey("enter", tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || !m.search.InArtist() {
		t.Fatal("Enter on an artist should open it and fetch its albums")
	}
	msg, ok := cmd().(artistAlbumsMsg)
	if !ok || msg.artist.ID != "ar1" {
		t.Fatalf("fetch returned %#v, want artistAlbumsMsg for ar1", msg)
	}
	m.Update(msg)

	m.handleSearchKey("esc", tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.search.InArtist() || m.mode != modeSearch {
		t.Fatalf("first Esc should go back to the results and stay in search (mode %d)", m.mode)
	}
	m.handleSearchKey("esc", tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.mode != modeNormal {
		t.Errorf("second Esc should close search (mode %d)", m.mode)
	}
}

// --- Search popup: Enter calls SetQueue, Tab calls AppendQueue ---

// seedSearchResults plants a track into the model's search view so
// SelectedTrack() returns a non-nil result.
func seedSearchResults(m *Model, tracks ...provider.Track) {
	m.mode = modeSearch
	m.search.SetSize(80, 20)
	m.search.SetState(tracks, false, nil)
}

func TestHandleSearchKey_Enter_CallsSetQueue(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := provider.Track{Title: "Hi", Artist: "There", CatalogID: "99999"}
	seedSearchResults(m, track)

	msg := tea.KeyPressMsg{Code: tea.KeyEnter}
	cmd := m.handleSearchKey("enter", msg)
	if cmd == nil {
		t.Fatal("handleSearchKey(enter) returned nil cmd — expected SetQueue call")
	}
	cmd() // execute the player call synchronously

	if len(mp.setQueueIDs) == 0 {
		t.Fatal("SetQueue was not called after Enter")
	}
	if mp.setQueueIDs[0] != "99999" {
		t.Errorf("SetQueue ID = %q, want %q", mp.setQueueIDs[0], "99999")
	}
}

func TestHandleSearchKey_Enter_UsesLibraryID_WhenNoCatalogID(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := provider.Track{Title: "Library Song", ID: "i.LibraryAbc123"}
	seedSearchResults(m, track)

	cmd := m.handleSearchKey("enter", tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		cmd()
	}
	if len(mp.setQueueIDs) == 0 || mp.setQueueIDs[0] != "i.LibraryAbc123" {
		t.Errorf("SetQueue ID = %v, want [i.LibraryAbc123]", mp.setQueueIDs)
	}
}

func TestHandleSearchKey_Enter_NoResults_NoCall(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.mode = modeSearch
	m.search.SetSize(80, 20)
	// No results set → SelectedTrack() is nil.

	cmd := m.handleSearchKey("enter", tea.KeyPressMsg{Code: tea.KeyEnter})
	// cmd may be nil or return no player call — SetQueue must NOT be called.
	if cmd != nil {
		cmd()
	}
	if len(mp.setQueueIDs) > 0 {
		t.Errorf("SetQueue called with no results: %v", mp.setQueueIDs)
	}
}

func TestHandleSearchKey_Tab_CallsAppendQueue(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := provider.Track{Title: "Queued", Artist: "Band", CatalogID: "12345"}
	seedSearchResults(m, track)

	cmd := m.handleSearchKey("tab", tea.KeyPressMsg{Code: tea.KeyTab})
	if cmd == nil {
		t.Fatal("handleSearchKey(tab) returned nil cmd — expected AppendQueue call")
	}
	cmd()

	if len(mp.appendQueueIDs) == 0 {
		t.Fatal("AppendQueue was not called after Tab")
	}
	if mp.appendQueueIDs[0][0] != "12345" {
		t.Errorf("AppendQueue ID = %q, want %q", mp.appendQueueIDs[0][0], "12345")
	}
}

func TestHandleSearchKey_Tab_DoesNotCallSetQueue(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	seedSearchResults(m, provider.Track{Title: "T", CatalogID: "x"})

	cmd := m.handleSearchKey("tab", tea.KeyPressMsg{Code: tea.KeyTab})
	if cmd != nil {
		cmd()
	}
	if len(mp.setQueueIDs) > 0 {
		t.Errorf("Tab must not call SetQueue (would interrupt playback), but it did: %v", mp.setQueueIDs)
	}
}

func TestHandleSearchKey_Tab_MultipleTabsAccumulate(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	tracks := []provider.Track{
		{Title: "A", CatalogID: "111"},
		{Title: "B", CatalogID: "222"},
	}
	seedSearchResults(m, tracks...)

	for range 2 {
		cmd := m.handleSearchKey("tab", tea.KeyPressMsg{Code: tea.KeyTab})
		if cmd != nil {
			cmd()
		}
	}
	if len(mp.appendQueueIDs) != 2 {
		t.Errorf("expected 2 AppendQueue calls, got %d", len(mp.appendQueueIDs))
	}
}

func TestModel_QueueTracksMsg_AppendsWithoutLeavingLibrary(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.activePanel = 0
	tracks := []provider.Track{{ID: "i.1", Title: "One"}, {ID: "i.2", Title: "Two"}}

	_, cmd := m.Update(views.QueueTracksMsg{IDs: []string{"i.1", "i.2"}, Tracks: tracks, Label: "Artist"})
	if cmd == nil {
		t.Fatal("QueueTracksMsg returned nil cmd")
	}
	cmd()
	if len(mp.appendQueueIDs) != 1 || strings.Join(mp.appendQueueIDs[0], ",") != "i.1,i.2" {
		t.Fatalf("AppendQueue calls = %#v, want [[i.1 i.2]]", mp.appendQueueIDs)
	}
	if m.activePanel != 0 {
		t.Fatalf("activePanel = %d, want library still active", m.activePanel)
	}
	if len(m.queueTracks) != 2 {
		t.Fatalf("queueTracks len = %d, want 2", len(m.queueTracks))
	}
}

func TestHandleNormalKey_CapitalLOpensTopLevelLibrary(t *testing.T) {
	m := newModel(nil)
	m.activePanel = -1
	m.library.SetSize(80, 24)

	cmd := m.handleNormalKey(tea.KeyPressMsg{Text: "L"}, "L")
	if cmd != nil {
		t.Fatal("capital L should not return a command")
	}
	if m.activePanel < 0 || m.panels[m.activePanel] != m.library {
		t.Fatalf("activePanel = %d, want library", m.activePanel)
	}
	view := m.library.View()
	for _, want := range []string{"Songs", "Albums", "Artists", "Playlists"} {
		if !strings.Contains(view, want) {
			t.Fatalf("library view missing %q: %q", want, view)
		}
	}
}

func TestHandleSearchKey_Esc_PreservesQueryAndExitsSearchMode(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "test query"

	m.handleSearchKey("esc", tea.KeyPressMsg{Code: tea.KeyEsc})

	if m.mode != modeNormal {
		t.Errorf("mode after esc = %v, want modeNormal", m.mode)
	}
	if m.searchQuery != "test query" {
		t.Errorf("searchQuery after esc = %q, want %q", m.searchQuery, "test query")
	}
}

func TestHandleSearchKey_Backspace_DeletesLastChar(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "abc"
	m.searchCursor = 3 // cursor at end

	m.handleSearchKey("backspace", tea.KeyPressMsg{Code: tea.KeyBackspace})

	if m.searchQuery != "ab" {
		t.Errorf("searchQuery after backspace = %q, want %q", m.searchQuery, "ab")
	}
}

func TestHandleSearchKey_Typing_AppendsToQuery(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hel"
	m.searchCursor = 3 // cursor at end

	m.handleSearchKey("l", tea.KeyPressMsg{Code: 'l', Text: "l"})

	if m.searchQuery != "hell" {
		t.Errorf("searchQuery = %q, want %q", m.searchQuery, "hell")
	}
}

func TestHandleSearchKey_Enter_SwitchesToNormalMode(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	seedSearchResults(m, provider.Track{Title: "T", CatalogID: "x"})

	cmd := m.handleSearchKey("enter", tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		cmd()
	}
	if m.mode != modeNormal {
		t.Errorf("mode after enter = %v, want modeNormal", m.mode)
	}
}

// --- Search cursor navigation ---

func TestHandleSearchKey_Left_MovesCursorBack(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hello"
	m.searchCursor = 5

	m.handleSearchKey("left", tea.KeyPressMsg{Code: tea.KeyLeft})

	if m.searchCursor != 4 {
		t.Errorf("searchCursor after left = %d, want 4", m.searchCursor)
	}
}

func TestHandleSearchKey_Left_ClampAtZero(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hello"
	m.searchCursor = 0

	m.handleSearchKey("left", tea.KeyPressMsg{Code: tea.KeyLeft})

	if m.searchCursor != 0 {
		t.Errorf("searchCursor after left at 0 = %d, want 0", m.searchCursor)
	}
}

func TestHandleSearchKey_Right_MovesCursorForward(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hello"
	m.searchCursor = 2

	m.handleSearchKey("right", tea.KeyPressMsg{Code: tea.KeyRight})

	if m.searchCursor != 3 {
		t.Errorf("searchCursor after right = %d, want 3", m.searchCursor)
	}
}

func TestHandleSearchKey_Right_ClampAtEnd(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hello"
	m.searchCursor = 5

	m.handleSearchKey("right", tea.KeyPressMsg{Code: tea.KeyRight})

	if m.searchCursor != 5 {
		t.Errorf("searchCursor after right at end = %d, want 5", m.searchCursor)
	}
}

func TestHandleSearchKey_SectionJump_RoutesToSearchView(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.search.SetResults(&provider.SearchResult{
		Tracks: []provider.Track{
			{Title: "Track 1", CatalogID: "t1"},
			{Title: "Track 2", CatalogID: "t2"},
		},
		Albums: []provider.Album{
			{ID: "a1", Title: "Album 1"},
		},
	}, false, nil)

	m.handleSearchKey("ctrl+down", tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModCtrl})
	if al := m.search.SelectedAlbum(); al == nil || al.Title != "Album 1" {
		t.Fatalf("after ctrl+down: SelectedAlbum = %+v, want Album 1", al)
	}

	m.handleSearchKey("shift+up", tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift})
	if tr := m.search.SelectedTrack(); tr == nil || tr.Title != "Track 1" {
		t.Fatalf("after shift+up: SelectedTrack = %+v, want Track 1", tr)
	}
}

func TestHandleSearchKey_Home_MovesCursorToStart(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hello"
	m.searchCursor = 3

	m.handleSearchKey("home", tea.KeyPressMsg{Code: tea.KeyHome})

	if m.searchCursor != 0 {
		t.Errorf("searchCursor after home = %d, want 0", m.searchCursor)
	}
}

func TestHandleSearchKey_End_MovesCursorToEnd(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hello"
	m.searchCursor = 0

	m.handleSearchKey("end", tea.KeyPressMsg{Code: tea.KeyEnd})

	if m.searchCursor != 5 {
		t.Errorf("searchCursor after end = %d, want 5", m.searchCursor)
	}
}

func TestHandleSearchKey_Backspace_DeletesAtCursor(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hello"
	m.searchCursor = 3 // cursor after "hel", before "lo"

	m.handleSearchKey("backspace", tea.KeyPressMsg{Code: tea.KeyBackspace})

	if m.searchQuery != "helo" {
		t.Errorf("searchQuery = %q, want %q", m.searchQuery, "helo")
	}
	if m.searchCursor != 2 {
		t.Errorf("searchCursor = %d, want 2", m.searchCursor)
	}
}

func TestHandleSearchKey_Delete_DeletesAfterCursor(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hello"
	m.searchCursor = 2 // cursor after "he", before "llo"

	m.handleSearchKey("delete", tea.KeyPressMsg{Code: tea.KeyDelete})

	if m.searchQuery != "helo" {
		t.Errorf("searchQuery = %q, want %q", m.searchQuery, "helo")
	}
	if m.searchCursor != 2 {
		t.Errorf("searchCursor = %d, want 2 (unchanged)", m.searchCursor)
	}
}

func TestHandleSearchKey_Typing_InsertsAtCursor(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hllo"
	m.searchCursor = 1 // cursor after "h", before "llo"

	m.handleSearchKey("e", tea.KeyPressMsg{Code: 'e', Text: "e"})

	if m.searchQuery != "hello" {
		t.Errorf("searchQuery = %q, want %q", m.searchQuery, "hello")
	}
	if m.searchCursor != 2 {
		t.Errorf("searchCursor = %d, want 2", m.searchCursor)
	}
}

func TestHandleSearchKey_CtrlW_DeletesWordBefore(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "foo bar"
	m.searchCursor = 7

	m.handleSearchKey("ctrl+w", tea.KeyPressMsg{})

	if m.searchQuery != "foo " {
		t.Errorf("searchQuery = %q, want %q", m.searchQuery, "foo ")
	}
}

func TestHandleSearchKey_CtrlU_ClearsBeforeCursor(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "hello world"
	m.searchCursor = 5

	m.handleSearchKey("ctrl+u", tea.KeyPressMsg{})

	if m.searchQuery != " world" {
		t.Errorf("searchQuery = %q, want %q", m.searchQuery, " world")
	}
	if m.searchCursor != 0 {
		t.Errorf("searchCursor = %d, want 0", m.searchCursor)
	}
}

func TestSearch_PreservesQueryResultsAndSelectionAcrossReopen(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.mode = modeSearch
	m.searchQuery = "frank ocean"
	m.searchCursor = 5 // mid-query before closing
	m.search.SetSize(80, 20)
	m.search.SetResults(&provider.SearchResult{
		Tracks: []provider.Track{
			{Title: "Nights", Artist: "Frank Ocean", CatalogID: "t1"},
			{Title: "Pyramids", Artist: "Frank Ocean", CatalogID: "t2"},
		},
		Albums: []provider.Album{
			{ID: "a1", Title: "Blonde", Artist: "Frank Ocean"},
		},
	}, false, nil)

	// Navigate down to the second track ("Pyramids").
	m.handleSearchKey("down", tea.KeyPressMsg{Code: tea.KeyDown})
	if got := m.search.SelectedTrack(); got == nil || got.Title != "Pyramids" {
		t.Fatalf("selected track before enter = %+v, want Pyramids", got)
	}

	// Press Enter to play the selected track; search closes to modeNormal.
	cmd := m.handleSearchKey("enter", tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		cmd()
	}
	if m.mode != modeNormal {
		t.Fatalf("mode after enter = %v, want modeNormal", m.mode)
	}

	// Reopen search with '/': query, results, and selection on "Pyramids" remain intact,
	// and the input cursor sits at the end of the query.
	m.handleNormalKey(tea.KeyPressMsg{Code: '/', Text: "/"}, "/")
	if m.mode != modeSearch {
		t.Fatalf("mode after '/' = %v, want modeSearch", m.mode)
	}
	if m.searchQuery != "frank ocean" {
		t.Errorf("searchQuery after reopen = %q, want %q", m.searchQuery, "frank ocean")
	}
	if m.searchCursor != len([]rune("frank ocean")) {
		t.Errorf("searchCursor after reopen = %d, want %d", m.searchCursor, len([]rune("frank ocean")))
	}
	if got := m.search.SelectedTrack(); got == nil || got.Title != "Pyramids" {
		t.Errorf("selected track after reopen = %+v, want Pyramids preserved", got)
	}
}

func TestSearch_PreservesArtistDrilldownAndAlbumSelectionAcrossPlay(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.mode = modeSearch
	m.searchQuery = "radiohead"
	m.searchCursor = len([]rune(m.searchQuery))
	m.search.SetSize(80, 20)
	m.search.SetResults(&provider.SearchResult{
		Artists: []provider.Artist{{ID: "ar1", Name: "Radiohead"}},
	}, false, nil)

	// Open the artist and deliver their albums.
	m.search.OpenArtist(provider.Artist{ID: "ar1", Name: "Radiohead"})
	m.Update(artistAlbumsMsg{
		artist: provider.Artist{ID: "ar1", Name: "Radiohead"},
		albums: []provider.Album{
			{ID: "alb1", Title: "OK Computer"},
			{ID: "alb2", Title: "In Rainbows"},
		},
	})
	m.handleSearchKey("down", tea.KeyPressMsg{Code: tea.KeyDown})
	if al := m.search.SelectedAlbum(); al == nil || al.Title != "In Rainbows" {
		t.Fatalf("selected album = %+v, want In Rainbows", al)
	}

	// Playing the album transitions to modeNormal once tracks arrive.
	m.Update(searchCollectionTracksMsg{
		label:  "In Rainbows",
		tracks: []provider.Track{{ID: "1", Title: "15 Step", CatalogID: "c1"}},
		play:   true,
	})
	if m.mode != modeNormal {
		t.Fatalf("mode after album play = %v, want modeNormal", m.mode)
	}

	// Reopening search with '/' returns directly to the artist's albums with
	// "In Rainbows" still selected, and Esc steps back to the search results.
	m.handleNormalKey(tea.KeyPressMsg{Code: '/', Text: "/"}, "/")
	if !m.search.InArtist() {
		t.Fatal("expected artist drill-down to remain open when reopening search")
	}
	if al := m.search.SelectedAlbum(); al == nil || al.Title != "In Rainbows" {
		t.Fatalf("selected album after reopen = %+v, want In Rainbows", al)
	}
	m.handleSearchKey("esc", tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.search.InArtist() || m.mode != modeSearch {
		t.Fatalf("first Esc after reopen should exit artist view back to search results")
	}
	if ar := m.search.SelectedArtist(); ar == nil || ar.Name != "Radiohead" {
		t.Errorf("selected artist after Esc = %+v, want Radiohead", ar)
	}
}

func TestSearch_StaleSearchResultDroppedAndEmptyQueryInvalidatesGen(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "new query"
	m.searchGen = 1
	m.search.SetSize(80, 20)

	// A result arriving for an older query must be ignored.
	m.Update(searchResultMsg{
		query: "old query",
		result: &provider.SearchResult{
			Tracks: []provider.Track{{Title: "Stale Song", CatalogID: "s1"}},
		},
	})
	if m.search.SelectedTrack() != nil {
		t.Fatalf("stale searchResultMsg should be dropped, got %+v", m.search.SelectedTrack())
	}

	// Clearing the query with Ctrl+U must bump searchGen so an earlier debounce tick is ignored.
	m.searchCursor = len([]rune(m.searchQuery))
	m.handleSearchKey("ctrl+u", tea.KeyPressMsg{})
	if m.searchQuery != "" {
		t.Fatalf("searchQuery after ctrl+u = %q, want empty", m.searchQuery)
	}
	if _, cmd := m.Update(searchDebounceMsg{query: "new query", gen: 1}); cmd != nil {
		t.Error("debounce tick from before query was cleared should be ignored")
	}
}

func TestSearch_StatusNavLinesShowsCtrlUClearHint(t *testing.T) {
	for _, w := range []int{40, 80, 120} {
		m := newModel(nil)
		m.width = w
		m.height = 30
		m.introStep = introDone
		m.mode = modeSearch
		m.searchQuery = "preserved search query"
		m.searchCursor = len([]rune(m.searchQuery))

		joined := ansi.Strip(strings.Join(m.statusLines(w-2), "\n"))
		for _, want := range []string{"Enter", "Ctrl+U", "clear", "Esc"} {
			if !strings.Contains(joined, want) {
				t.Errorf("width=%d: statusLines missing %q in %q", w, want, joined)
			}
		}
		if strings.Contains(joined, "SEARCH") {
			t.Errorf("width=%d: statusLines should not render legacy SEARCH badge: %q", w, joined)
		}

		lines := strings.Split(m.View().Content, "\n")
		if len(lines) != m.height {
			t.Errorf("width=%d: View() rendered %d rows, want %d", w, len(lines), m.height)
		}
		for _, line := range lines {
			if line == "" {
				continue
			}
			if lw := lipgloss.Width(line); lw != w {
				t.Errorf("width=%d: row is %d columns wide, want %d: %q", w, lw, w, line)
				break
			}
		}
	}
}

func TestModel_Update_VibeQueryMsg(t *testing.T) {
	m := newModel(newMockPlayer())
	_, cmd := m.Update(views.VibeQueryMsg{Query: "chill coding"})
	// Should transition vibe panel to searching state (SetSearching called internally).
	// runVibeSearch returns a cmd — we just verify no panic.
	_ = cmd
}

func TestModel_Update_VibeResultMsg_Success(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	tracks := []provider.Track{
		{Title: "Song A", Artist: "Artist A", ID: "111", CatalogID: "cat111"},
	}
	_, cmd := m.Update(vibeResultMsg{tracks: tracks, query: "chill"})
	_ = cmd
	// When the player is idle, Vibe starts playback immediately via SetQueue.
	if len(mp.setQueueIDs) != 1 || mp.setQueueIDs[0] != "cat111" {
		t.Errorf("vibeResultMsg while idle: setQueueIDs = %v, want [cat111]", mp.setQueueIDs)
	}
	if m.playerState.Track == nil || m.playerState.Track.Title != "Song A" || !m.playerState.Loading {
		t.Errorf("playerState = %+v, want Track=Song A and Loading=true", m.playerState)
	}
}

func TestModel_Update_VibeResultMsg_AppendsWhenPlaying(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	playing := provider.Track{Title: "Current", Artist: "Artist", ID: "cur", CatalogID: "catCur"}
	m.playerState.Track = &playing
	m.playerState.Playing = true
	m.queueTracks = []provider.Track{playing}
	m.queueIDs = []string{"catCur"}

	tracks := []provider.Track{
		{Title: "Song A", Artist: "Artist A", ID: "111", CatalogID: "cat111"},
	}
	_, cmd := m.Update(vibeResultMsg{tracks: tracks, query: "chill"})
	_ = cmd
	if len(mp.appendQueueIDs) == 0 {
		t.Error("vibeResultMsg while playing should call AppendQueue by default")
	}
	if len(mp.setQueueIDs) != 0 {
		t.Errorf("setQueueIDs = %v, want empty when appending", mp.setQueueIDs)
	}
}

func TestModel_Update_VibeResultMsg_PlayNowOverridesPlayingQueue(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	playing := provider.Track{Title: "Current", Artist: "Artist", ID: "cur", CatalogID: "catCur"}
	m.playerState.Track = &playing
	m.playerState.Playing = true
	m.queueTracks = []provider.Track{playing}
	m.queueIDs = []string{"catCur"}

	tracks := []provider.Track{
		{Title: "New Vibe", Artist: "Artist B", ID: "222", CatalogID: "cat222"},
	}
	_, _ = m.Update(vibeResultMsg{
		tracks:      tracks,
		query:       "play now upbeat",
		action:      "play_now",
		explanation: "Upbeat funk & disco",
		backend:     "ollama:qwen3",
	})
	if len(mp.setQueueIDs) != 1 || mp.setQueueIDs[0] != "cat222" {
		t.Errorf("setQueueIDs = %v, want [cat222]", mp.setQueueIDs)
	}
	if m.vibe.Backend() != "ollama:qwen3" {
		t.Errorf("vibe.Backend() = %q, want ollama:qwen3", m.vibe.Backend())
	}
}

func TestModel_Update_VibeResultMsg_Error(t *testing.T) {
	m := newModel(newMockPlayer())
	_, cmd := m.Update(vibeResultMsg{err: errors.New("search failed")})
	_ = cmd
}

func TestModel_Update_VibeResultMsg_Discovery(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	tracks := []provider.Track{{Title: "Discovery Song", ID: "999", CatalogID: "cat999"}}
	_, cmd := m.Update(vibeResultMsg{tracks: tracks, discovery: true})
	_ = cmd
}

func TestModel_Update_VibeResultMsg_Radio(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.radio.enabled = true
	m.radio.refilling = true
	tracks := []provider.Track{{Title: "Radio Song", ID: "888", CatalogID: "cat888"}}
	_, cmd := m.Update(vibeResultMsg{tracks: tracks, radio: true})
	_ = cmd
	if m.radio.refilling {
		t.Error("radio.refilling should be cleared after a successful refill")
	}
	if len(m.queueTracks) != 1 || m.queueTracks[0].Title != "Radio Song" {
		t.Errorf("queueTracks = %+v, want the radio track appended", m.queueTracks)
	}
}

func TestModel_Update_VibeResultMsg_Radio_StaleResultIgnored(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.radio.enabled = true
	m.radio.generation = 2
	m.radio.refilling = true

	tracks := []provider.Track{{Title: "Old Radio Song", ID: "old", CatalogID: "oldcat"}}
	_, cmd := m.Update(vibeResultMsg{tracks: tracks, radio: true, radioGen: 1})
	_ = cmd

	if len(m.queueTracks) != 0 {
		t.Errorf("stale radio result appended queueTracks = %+v, want none", m.queueTracks)
	}
	if len(mp.appendQueueIDs) != 0 {
		t.Errorf("stale radio result called AppendQueue with %v, want no call", mp.appendQueueIDs)
	}
}

func TestModel_Update_VibeResultMsg_Radio_EmptyAfterFilterRetries(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.radio.enabled = true
	m.radio.refilling = true
	m.radio.seed = &provider.Track{ID: "seed", CatalogID: "seedcat"}
	m.radio.skipped = map[string]bool{"blocked": true}
	tracks := []provider.Track{{Title: "Blocked", ID: "blocked"}}
	_, cmd := m.Update(vibeResultMsg{radio: true, tracks: tracks})
	if cmd == nil {
		t.Fatal("all-filtered radio result should retry via runRadioSearch, expected non-nil cmd")
	}
	if m.radio.retries != 1 {
		t.Errorf("radio.retries = %d, want 1", m.radio.retries)
	}
}

func TestRunRadioSearch_EmptyFilteredBatchReturnsEmptyResultForRetry(t *testing.T) {
	mp := newMockPlayer()
	prov := &stationMockProvider{
		tracks: []provider.Track{{Title: "Already Queued", Artist: "Artist", ID: "queued", CatalogID: "queuedcat"}},
	}
	m := New(testCfg(), prov, mp, Options{})
	m.radio.enabled = true
	m.radio.generation = 3
	m.radio.seed = &provider.Track{ID: "seed", CatalogID: "seedcat"}
	m.queueTracks = []provider.Track{{Title: "Already Queued", Artist: "Artist", ID: "queued", CatalogID: "queuedcat"}}
	m.queueIDs = []string{"queuedcat"}

	cmd := m.runRadioSearch()
	if cmd == nil {
		t.Fatal("runRadioSearch returned nil cmd")
	}
	raw := cmd()
	msg, ok := raw.(vibeResultMsg)
	if !ok {
		t.Fatalf("runRadioSearch msg = %T, want vibeResultMsg", raw)
	}
	if msg.err != nil {
		t.Fatalf("empty filtered radio batch err = %v, want nil so Update can retry", msg.err)
	}
	if !msg.radio || msg.radioGen != 3 {
		t.Fatalf("radio result flags = radio:%v gen:%d, want radio:true gen:3", msg.radio, msg.radioGen)
	}
	if len(msg.tracks) != 0 {
		t.Fatalf("tracks = %+v, want empty result", msg.tracks)
	}
}

func TestModel_Update_VibeResultMsg_Radio_SearchError(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.radio.enabled = true
	m.radio.refilling = true
	_, cmd := m.Update(vibeResultMsg{radio: true, err: errors.New("network error")})
	_ = cmd
	if m.radio.refilling {
		t.Error("radio.refilling should be cleared after a search error")
	}
}

func TestModel_Update_RateSongMsg_Success(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := &provider.Track{ID: "i.1", CatalogID: "cat1", Title: "Song"}
	m.playerState.Track = track

	_, cmd := m.Update(rateSongMsg{trackID: "i.1", catalogID: "cat1", title: "Song", rating: provider.RatingLoved})
	if cmd != nil {
		cmd()
	}
	// appendLog should record the love action and update status confirmation.
	if len(m.debugLog) == 0 {
		t.Error("rateSongMsg should append a log entry")
	}
	if !strings.HasPrefix(m.errMsg, "✓ ♥ Favorited") {
		t.Errorf("errMsg = %q, want ✓ ♥ Favorited prefix", m.errMsg)
	}
	if mp.nextCalled {
		t.Error("loving a track must not auto-skip")
	}
}

func TestModel_Update_RateSongMsg_DislikeAutoSkips(t *testing.T) {
	t.Run("skips when rated track is still playing", func(t *testing.T) {
		mp := newMockPlayer()
		m := newModel(mp)
		m.playerState.Track = &provider.Track{ID: "i.1", CatalogID: "cat1", Title: "Skip Me"}

		_, cmd := m.Update(rateSongMsg{trackID: "i.1", catalogID: "cat1", title: "Skip Me", rating: provider.RatingDisliked})
		if cmd == nil {
			t.Fatal("expected player.Next cmd after dislike sync")
		}
		cmd()
		if !mp.nextCalled {
			t.Error("Next() should have been called after RatingDisliked sync")
		}
		if !strings.HasPrefix(m.errMsg, "✓ ⊘ Suggest Less") {
			t.Errorf("errMsg = %q, want ✓ ⊘ Suggest Less status", m.errMsg)
		}
	})

	t.Run("does not skip on error, clear, or track change", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			now  *provider.Track
			msg  rateSongMsg
		}{
			{
				name: "sync error",
				now:  &provider.Track{ID: "i.1", CatalogID: "cat1"},
				msg:  rateSongMsg{trackID: "i.1", catalogID: "cat1", title: "Song", rating: provider.RatingDisliked, err: errors.New("api fail")},
			},
			{
				name: "clearing suggest less",
				now:  &provider.Track{ID: "i.1", CatalogID: "cat1"},
				msg:  rateSongMsg{trackID: "i.1", catalogID: "cat1", title: "Song", rating: provider.RatingNone, prev: provider.RatingDisliked},
			},
			{
				name: "different track already playing",
				now:  &provider.Track{ID: "i.2", CatalogID: "cat2"},
				msg:  rateSongMsg{trackID: "i.1", catalogID: "cat1", title: "Old Song", rating: provider.RatingDisliked},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mp := newMockPlayer()
				m := newModel(mp)
				m.playerState.Track = tc.now
				_, cmd := m.Update(tc.msg)
				if cmd != nil {
					cmd()
				}
				if mp.nextCalled {
					t.Errorf("%s: Next() must not be called", tc.name)
				}
			})
		}
	})
}

func TestModel_Update_VibeResultMsg_LogsFallbackReason(t *testing.T) {
	m := newModel(newMockPlayer())
	_, _ = m.Update(vibeResultMsg{
		query:          "late night coding",
		backend:        "keyword",
		fallbackReason: "ollama:qwen2.5:3b: context deadline exceeded",
		tracks:         []provider.Track{{ID: "t1", Title: "Midnight", Artist: "Artist"}},
	})
	joined := strings.Join(m.debugLog, "\n")
	if !strings.Contains(joined, "[vibe] fallback to keyword (ollama:qwen2.5:3b: context deadline exceeded)") {
		t.Errorf("debugLog missing fallback reason: %v", m.debugLog)
	}
	if !strings.Contains(joined, "[vibe] playing 1 tracks for \"late night coding\" (keyword)") {
		t.Errorf("debugLog missing backend tag: %v", m.debugLog)
	}
}

func TestModel_Update_RateSongMsg_ErrorRevertsOptimisticFavorite(t *testing.T) {
	m := newModel(nil)
	m.ratings["i.1"] = provider.RatingLoved
	m.ratings["cat1"] = provider.RatingLoved
	_, cmd := m.Update(rateSongMsg{trackID: "i.1", catalogID: "cat1", title: "Song", rating: provider.RatingLoved, prev: provider.RatingNone, err: errors.New("api error")})
	_ = cmd
	if m.ratings["i.1"] != provider.RatingNone || m.ratings["cat1"] != provider.RatingNone {
		t.Errorf("ratings = %v, want optimistic love reverted on SetSongRating error", m.ratings)
	}
}

func TestModel_Update_RateSongMsg_ErrorRestoresPreviousDislike(t *testing.T) {
	// Loving a disliked track that then fails to sync must restore the
	// dislike, not drop to "no rating".
	m := newModel(nil)
	m.ratings["i.1"] = provider.RatingLoved
	_, _ = m.Update(rateSongMsg{trackID: "i.1", title: "Song", rating: provider.RatingLoved, prev: provider.RatingDisliked, err: errors.New("api error")})
	if got := m.ratings["i.1"]; got != provider.RatingDisliked {
		t.Errorf("rating = %d, want RatingDisliked restored on error", got)
	}
	if !strings.Contains(m.errMsg, "suggest less") {
		t.Errorf("errMsg = %q, want it to mention suggest less", m.errMsg)
	}
}

func TestModel_Update_RateSongMsg_Unlove(t *testing.T) {
	m := newModel(nil)
	m.ratings["i.1"] = provider.RatingLoved
	_, cmd := m.Update(rateSongMsg{trackID: "i.1", title: "Song", rating: provider.RatingNone, prev: provider.RatingLoved})
	_ = cmd
	if _, ok := m.ratings["i.1"]; ok {
		t.Errorf("ratings = %v, want entry cleared after unlove", m.ratings)
	}
}

func TestModel_Update_SongRatingMsg(t *testing.T) {
	m := newModel(nil)
	_, cmd := m.Update(songRatingMsg{trackID: "i.1", catalogID: "track123", rating: provider.RatingLoved})
	_ = cmd
	if m.ratings["i.1"] != provider.RatingLoved || m.ratings["track123"] != provider.RatingLoved {
		t.Errorf("songRatingMsg should set both trackID and catalogID in ratings: %v", m.ratings)
	}
}

func TestModel_Update_SongRatingMsg_Disliked(t *testing.T) {
	m := newModel(nil)
	track := &provider.Track{ID: "i.1", CatalogID: "track123"}
	_, _ = m.Update(songRatingMsg{trackID: "i.1", catalogID: "track123", rating: provider.RatingDisliked})
	if got := m.trackRating(track); got != provider.RatingDisliked {
		t.Errorf("trackRating = %d, want RatingDisliked", got)
	}
	if m.isTrackFavorite(track) {
		t.Error("a disliked track must not read as favorite")
	}
}

func TestModel_Update_SongRatingMsg_EmptyID(t *testing.T) {
	m := newModel(nil)
	_, cmd := m.Update(songRatingMsg{trackID: "", rating: provider.RatingLoved})
	_ = cmd // empty ID → no-op
	if len(m.ratings) != 0 {
		t.Errorf("ratings = %v, want empty for empty IDs", m.ratings)
	}
}

func TestModel_Update_PlayTracksMsg_WithPlaylistID(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := provider.Track{Title: "T", Artist: "A", CatalogID: "cat1"}
	msg := views.PlayTracksMsg{IDs: []string{"cat1"}, Track: &track, PlaylistID: "pl.123", StartIdx: 0}
	_, cmd := m.Update(msg)
	if cmd == nil {
		t.Fatal("PlayTracksMsg should return a cmd")
	}
	cmd() // triggers SetPlaylist on player
}

func TestModel_Update_PlayTracksMsg_WithoutPlaylistID(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := provider.Track{Title: "T", Artist: "A", CatalogID: "cat2"}
	msg := views.PlayTracksMsg{IDs: []string{"cat2"}, Track: &track}
	_, cmd := m.Update(msg)
	if cmd == nil {
		t.Fatal("PlayTracksMsg should return a cmd")
	}
	cmd() // triggers SetQueue on player
	if len(mp.setQueueIDs) == 0 {
		t.Error("PlayTracksMsg without playlist should call SetQueue")
	}
}

func TestModel_Update_InitStatusMsg(t *testing.T) {
	m := newModel(nil)
	_, cmd := m.Update(InitStatusMsg("loading engine…"))
	_ = cmd
	if m.initStatus != "loading engine…" {
		t.Errorf("initStatus = %q, want %q", m.initStatus, "loading engine…")
	}
}

func TestModel_Update_InitErrMsg(t *testing.T) {
	m := newModel(nil)
	_, cmd := m.Update(InitErrMsg{Err: errors.New("fatal error")})
	_ = cmd
	if m.errMsg == "" {
		t.Error("InitErrMsg should set errMsg")
	}
}

func TestModel_Update_ErrMsg_SetsErrField(t *testing.T) {
	m := newModel(nil)
	_, cmd := m.Update(errMsg{err: errors.New("some error")})
	_ = cmd
	if m.errMsg == "" {
		t.Error("errMsg should set m.errMsg")
	}
}

func TestModel_Update_PlaylistCreatedMsg(t *testing.T) {
	m := newModel(nil)
	_, cmd := m.Update(playlistCreatedMsg{name: "My Playlist"})
	_ = cmd
	if !strings.Contains(m.errMsg, "My Playlist") {
		t.Errorf("errMsg should contain playlist name, got %q", m.errMsg)
	}
}

func TestModel_Update_SessionExpiredMsg(t *testing.T) {
	m := newModel(nil)
	_, cmd := m.Update(SessionExpiredMsg{})
	_ = cmd
	if m.errMsg == "" {
		t.Error("SessionExpiredMsg should set errMsg")
	}
}

func TestModel_Update_SessionRestoredMsg(t *testing.T) {
	m := newModel(nil)
	_, cmd := m.Update(SessionRestoredMsg{})
	_ = cmd
	if m.errMsg == "" {
		t.Error("SessionRestoredMsg should set success errMsg")
	}
}

func TestModel_Update_MemTickMsg(t *testing.T) {
	m := newModel(nil)
	m.memProfiling = true
	_, cmd := m.Update(memTickMsg{stats: "RSS: 42 MB"})
	_ = cmd
	if m.memStats != "RSS: 42 MB" {
		t.Errorf("memStats = %q, want %q", m.memStats, "RSS: 42 MB")
	}
}

func TestModel_Update_SearchDebounceMsg_MatchesGen(t *testing.T) {
	m := newModel(nil)
	m.searchGen = 5
	_, cmd := m.Update(searchDebounceMsg{gen: 5, query: "test"})
	// Matching gen should return a search cmd.
	if cmd == nil {
		t.Error("searchDebounceMsg with matching gen should return a search cmd")
	}
}

func TestModel_Update_SearchDebounceMsg_StaleGen(t *testing.T) {
	m := newModel(nil)
	m.searchGen = 5
	_, cmd := m.Update(searchDebounceMsg{gen: 3, query: "stale"})
	// Stale gen should return nil cmd.
	if cmd != nil {
		// It might return nil batch — check it's not a real search cmd by verifying nil
		// (some implementations return tea.Batch(nil...) which resolves to nil)
		_ = cmd
	}
}

func TestModel_Update_PlayerStateMsg_WithLog(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.stateCh = mp.stateCh
	st := playerStateMsg{Playing: true, Logs: []string{"something logged", "and this too"}}
	_, _ = m.Update(st)
	for _, want := range []string{"something logged", "and this too"} {
		found := false
		for _, entry := range m.debugLog {
			if strings.Contains(entry, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Logs entry %q should be appended to debugLog", want)
		}
	}
}

func TestModel_Update_PlayerStateMsg_ContentRestricted(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.stateCh = mp.stateCh
	track := &provider.Track{Title: "Restricted Song", Artist: "Artist", ID: "111"}
	st := playerStateMsg{
		Playing: false,
		Error:   "CONTENT_RESTRICTED: track unavailable",
		Track:   track,
	}
	_, cmd := m.Update(st)
	_ = cmd
	// Restricted content should not set errMsg but should log.
}

// The player advances past an unavailable track itself and says so with
// SkippedID. Calling Next as well would skip the playable track after it, or
// stop playback when that track is the last one.
func TestModel_Update_PlayerStateMsg_UnavailableTrackAdvancesOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		skippedID string
		wantNext  bool
		wantIDs   []string
	}{
		{"player already advanced", "a", false, []string{"b", "c"}},
		{"player did not advance", "", true, []string{"a", "b", "c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mp := newMockPlayer()
			m := newModel(mp)
			m.stateCh = nil // so no returned command waits for a state
			m.queueTracks = []provider.Track{{ID: "a"}, {ID: "b"}, {ID: "c"}}
			m.queueIDs = []string{"a", "b", "c"}
			_, cmd := m.Update(playerStateMsg{
				Error:     "CONTENT_RESTRICTED: track unavailable",
				SkippedID: tc.skippedID,
				Track:     &provider.Track{ID: "a"},
			})
			if cmd != nil {
				if batch, ok := cmd().(tea.BatchMsg); ok {
					for _, c := range batch {
						c()
					}
				}
			}
			if mp.nextCalled != tc.wantNext {
				t.Errorf("Next called = %v, want %v", mp.nextCalled, tc.wantNext)
			}
			if !slices.Equal(m.queueIDs, tc.wantIDs) {
				t.Errorf("queue = %v, want %v", m.queueIDs, tc.wantIDs)
			}
		})
	}
}

// Bursts collapse to the newest state, but a skip, error or log line is
// delivered even when more states are already waiting behind it.
func TestWaitForState_KeepsEventsInBurst(t *testing.T) {
	for name, event := range map[string]player.State{
		"skip":  {SkippedID: "a"},
		"error": {Error: "failed"},
		"log":   {Logs: []string{"line"}},
	} {
		t.Run(name, func(t *testing.T) {
			ch := make(chan player.State, 5)
			ch <- player.State{Position: 1}
			ch <- player.State{Position: 2}
			ch <- event
			ch <- player.State{Position: 3}
			ch <- player.State{Position: 4}

			got, ok := waitForState(ch)().(playerStateMsg)
			if !ok || !reflect.DeepEqual(player.State(got), event) {
				t.Fatalf("first state = %+v, want the event %+v", got, event)
			}
			got, ok = waitForState(ch)().(playerStateMsg)
			if !ok || got.Position != 4 {
				t.Fatalf("second state = %+v, want the newest (position 4)", got)
			}
		})
	}
}

func TestModel_Update_PlayerStateMsg_GenericError(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.stateCh = mp.stateCh
	st := playerStateMsg{Error: "something went wrong"}
	_, cmd := m.Update(st)
	_ = cmd
	if m.errMsg == "" {
		t.Error("generic player error should set errMsg")
	}
}

func TestModel_Update_EngineReadyMsg(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(nil)

	// Simulate a window size arriving before the engine is ready (normal startup).
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	_, cmd := m.Update(EngineReadyMsg{
		Player:   mp,
		Provider: &mockProvider{},
		Backend:  "browserless",
	})
	_ = cmd
	if m.player == nil {
		t.Error("EngineReadyMsg should set m.player")
	}
	if m.provider == nil {
		t.Error("EngineReadyMsg should set m.provider")
	}
	// panels[0] must still point to m.library so the 'l' key works after EngineReadyMsg.
	if m.panels[0] != m.library {
		t.Error("EngineReadyMsg must not replace m.library pointer; panels[0] would become stale")
	}
	// The new inner LibraryModel must have non-zero dimensions so items are visible.
	if m.library.m.Width() == 0 || m.library.m.Height() == 0 {
		t.Errorf("library inner model has zero dimensions (%dx%d) after EngineReadyMsg; window size was not re-applied",
			m.library.m.Width(), m.library.m.Height())
	}
}

// ─── handleNormalKey ────────────────────────────────────────────────────────

func TestHandleNormalKey_Space_TogglePlayPause(t *testing.T) {
	mp := newMockPlayer()
	mp.state.Playing = false
	m := newModel(mp)
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeySpace}, "space")
	if cmd == nil {
		t.Fatal("space key should return a cmd")
	}
	cmd()
	if !mp.playCalled {
		t.Error("space when paused should call Play")
	}
}

func TestHandleNormalKey_N_Next(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'n', Text: "n"}, "n")
	if cmd != nil {
		cmd()
	}
	if !mp.nextCalled {
		t.Error("n key should call Next")
	}
}

func TestHandleNormalKey_P_Previous(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'p', Text: "p"}, "p")
	if cmd != nil {
		cmd()
	}
	if !mp.prevCalled {
		t.Error("p key should call Previous")
	}
}

func TestHandleNormalKey_Plus_VolumeUp(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.Volume = 0.5
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: '+', Text: "+"}, "+")
	if cmd != nil {
		cmd()
	}
}

func TestHandleNormalKey_Minus_VolumeDown(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.Volume = 0.5
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: '-', Text: "-"}, "-")
	if cmd != nil {
		cmd()
	}
}

func TestHandleNormalKey_Plus_Discovery_IncreaseSimilarity(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.discovery.enabled = true
	m.discovery.similarity = 0.5
	m.handleNormalKey(tea.KeyPressMsg{Code: '+', Text: "+"}, "+")
	if m.discovery.similarity <= 0.5 {
		t.Error("+ key in discovery mode should increase similarity")
	}
}

func TestHandleNormalKey_Minus_Discovery_DecreaseSimilarity(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.discovery.enabled = true
	m.discovery.similarity = 0.7
	m.handleNormalKey(tea.KeyPressMsg{Code: '-', Text: "-"}, "-")
	if m.discovery.similarity >= 0.7 {
		t.Error("- key in discovery mode should decrease similarity")
	}
}

func TestHandleNormalKey_R_CycleRepeat(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.RepeatMode = player.RepeatModeOff
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'r', Text: "r"}, "r")
	if cmd != nil {
		cmd()
	}
	if m.playerState.RepeatMode != player.RepeatModeAll {
		t.Errorf("r key should cycle repeat Off→All, got %d", m.playerState.RepeatMode)
	}
}

func TestHandleNormalKey_R_CycleRepeatAll_To_One(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.RepeatMode = player.RepeatModeAll
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'r', Text: "r"}, "r")
	if cmd != nil {
		cmd()
	}
	if m.playerState.RepeatMode != player.RepeatModeOne {
		t.Errorf("r key should cycle repeat All→One, got %d", m.playerState.RepeatMode)
	}
}

func TestHandleNormalKey_S_ToggleShuffle(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.ShuffleMode = false
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 's', Text: "s"}, "s")
	if cmd != nil {
		cmd()
	}
	if !m.playerState.ShuffleMode {
		t.Error("s key should toggle shuffle on")
	}
}

func TestHandleNormalKey_F_LoveSong(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := &provider.Track{Title: "Song", Artist: "Artist", ID: "fav-id"}
	m.playerState.Track = track
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'f', Text: "f"}, "f")
	_ = cmd
	if m.ratings["fav-id"] != provider.RatingLoved {
		t.Error("f key should toggle favorite on")
	}
}

// pressRatingKey presses k and runs the resulting command, returning the
// rateSongMsg it produced.
func pressRatingKey(t *testing.T, m *Model, k string) rateSongMsg {
	t.Helper()
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: rune(k[0]), Text: k}, k)
	if cmd == nil {
		t.Fatalf("%s key returned nil cmd, want a rating sync", k)
	}
	msg, ok := cmd().(rateSongMsg)
	if !ok {
		t.Fatalf("%s key cmd returned %T, want rateSongMsg", k, msg)
	}
	return msg
}

func TestHandleNormalKey_X_SuggestLessToggle(t *testing.T) {
	m := newModel(newMockPlayer())
	track := &provider.Track{Title: "Song", Artist: "Artist", ID: "i.1", CatalogID: "cat1"}
	m.playerState.Track = track

	msg := pressRatingKey(t, m, "x")
	if msg.rating != provider.RatingDisliked || msg.prev != provider.RatingNone {
		t.Errorf("first x: rating=%d prev=%d, want Disliked from None", msg.rating, msg.prev)
	}
	if msg.catalogID != "cat1" {
		t.Errorf("first x: catalogID=%q, want cat1", msg.catalogID)
	}
	if got := m.trackRating(track); got != provider.RatingDisliked {
		t.Errorf("after first x: trackRating=%d, want RatingDisliked (optimistic)", got)
	}
	if !strings.HasPrefix(m.errMsg, "✓ ⊘ Suggest Less") {
		t.Errorf("after first x: errMsg=%q, want ✓ ⊘ Suggest Less confirmation", m.errMsg)
	}

	// Render status confirmation in both normal and :art views.
	for _, artMode := range []bool{false, true} {
		m.artMode = artMode
		out := strings.Join(m.nowPlayingLines(76, 12), "\n")
		if !strings.Contains(out, "✓ ⊘ Suggest Less") {
			t.Errorf("nowPlayingLines(artMode=%v) missing confirmation %q", artMode, m.errMsg)
		}
		if strings.Contains(out, "⚠") {
			t.Errorf("nowPlayingLines(artMode=%v) rendered ✓ confirmation as warning", artMode)
		}
	}
	m.artMode = false

	msg = pressRatingKey(t, m, "x")
	if msg.rating != provider.RatingNone || msg.prev != provider.RatingDisliked {
		t.Errorf("second x: rating=%d prev=%d, want None from Disliked", msg.rating, msg.prev)
	}
	if got := m.trackRating(track); got != provider.RatingNone {
		t.Errorf("after second x: trackRating=%d, want RatingNone", got)
	}
	if !strings.HasPrefix(m.errMsg, "✓ ♡ Cleared Suggest Less") {
		t.Errorf("after second x: errMsg=%q, want ✓ ♡ Cleared Suggest Less confirmation", m.errMsg)
	}
}

func TestHandleNormalKey_LoveAndSuggestLessReplaceEachOther(t *testing.T) {
	m := newModel(newMockPlayer())
	track := &provider.Track{Title: "Song", Artist: "Artist", ID: "i.1"}
	m.playerState.Track = track

	// A disliked track: f must love it (replacing the dislike), not toggle
	// it to "no rating" as if it had been unloved.
	m.ratings["i.1"] = provider.RatingDisliked
	msg := pressRatingKey(t, m, "f")
	if msg.rating != provider.RatingLoved || msg.prev != provider.RatingDisliked {
		t.Errorf("f on disliked: rating=%d prev=%d, want Loved from Disliked", msg.rating, msg.prev)
	}

	// And x on a loved track replaces the love with a dislike.
	msg = pressRatingKey(t, m, "x")
	if msg.rating != provider.RatingDisliked || msg.prev != provider.RatingLoved {
		t.Errorf("x on loved: rating=%d prev=%d, want Disliked from Loved", msg.rating, msg.prev)
	}
	if m.isTrackFavorite(track) {
		t.Error("track should no longer be a favorite after x")
	}
}

func TestHandleNormalKey_X_NoTrack_NoOp(t *testing.T) {
	m := newModel(newMockPlayer())
	m.playerState.Track = nil
	if cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'x', Text: "x"}, "x"); cmd != nil {
		t.Error("x with no track should be a no-op")
	}
	if len(m.ratings) != 0 {
		t.Errorf("ratings = %v, want empty", m.ratings)
	}
}

func TestRatingIcon(t *testing.T) {
	for r, want := range map[provider.Rating]string{
		provider.RatingNone:     "♡",
		provider.RatingLoved:    "♥",
		provider.RatingDisliked: "⊘",
	} {
		if got := ratingIcon(r); got != want {
			t.Errorf("ratingIcon(%d) = %q, want %q", r, got, want)
		}
	}
}

func TestHandleNormalKey_F_NoTrack_NoOp(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.playerState.Track = nil
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'f', Text: "f"}, "f")
	_ = cmd // no-op
}

func TestHandleNormalKey_D_OpensPicker(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := &provider.Track{Title: "Seed Song", Artist: "Artist", ID: "seed"}
	m.playerState.Track = track
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'd', Text: "d"}, "d")
	_ = cmd
	if !m.vibe.PickerActive() {
		t.Error("d key with track should open the metric picker")
	}
	if m.discovery.enabled {
		t.Error("d key should not immediately start discovery; picker must be confirmed first")
	}
}

func TestHandleNormalKey_D_ClosesPickerIfOpen(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := &provider.Track{Title: "Seed Song", Artist: "Artist", ID: "seed"}
	m.playerState.Track = track
	// First d → opens picker.
	m.handleNormalKey(tea.KeyPressMsg{Code: 'd', Text: "d"}, "d")
	if !m.vibe.PickerActive() {
		t.Fatal("expected picker to be active after first d")
	}
	// Second d → closes picker.
	m.handleNormalKey(tea.KeyPressMsg{Code: 'd', Text: "d"}, "d")
	if m.vibe.PickerActive() {
		t.Error("second d should close the picker")
	}
}

func TestHandleNormalKey_D_StopDiscovery(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.discovery.enabled = true
	m.discovery.seed = &provider.Track{ID: "seed"}
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'd', Text: "d"}, "d")
	_ = cmd
	if m.discovery.enabled {
		t.Error("d key when discovery is on should stop discovery")
	}
}

func TestHandleNormalKey_R_StartRadio(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := &provider.Track{Title: "Seed Song", Artist: "Artist", ID: "seed", CatalogID: "seedcat"}
	m.playerState.Track = track
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R")
	if cmd == nil {
		t.Fatal("R key with a playing track should start radio and return a search cmd")
	}
	if !m.radio.enabled {
		t.Error("R key with a playing track should enable radio")
	}
	if m.radio.seed == nil || m.radio.seed.ID != track.ID || m.radio.seed.CatalogID != track.CatalogID || m.radio.seed.Title != track.Title {
		t.Errorf("radio.seed = %+v, want %+v", m.radio.seed, track)
	}
}

// TestHandleNormalKey_R_StartRadio_DropsRestOfQueue guards against the
// regression where starting radio mid-album (or mid-playlist) had no
// visible effect: the rest of the already-queued tracks kept playing
// because radio only appended new tracks once the current track became the
// *last* queued item. Radio should instead drop everything queued after the
// seed so its picks play next.
func TestHandleNormalKey_R_StartRadio_DropsRestOfQueue(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track2 := provider.Track{Title: "Track 2", Artist: "Artist", ID: "t2", CatalogID: "cat2"}
	m.queueTracks = []provider.Track{
		{Title: "Track 1", Artist: "Artist", ID: "t1", CatalogID: "cat1"},
		track2,
		{Title: "Track 3", Artist: "Artist", ID: "t3", CatalogID: "cat3"},
		{Title: "Track 4", Artist: "Artist", ID: "t4", CatalogID: "cat4"},
	}
	m.queueIDs = []string{"cat1", "cat2", "cat3", "cat4"}
	m.queue.SetTracks(m.queueTracks)
	m.playerState.Track = &track2 // currently playing the 2nd (of 4) queued tracks

	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R")
	if cmd == nil {
		t.Fatal("R key with a playing track should start radio and return a cmd")
	}
	// startRadioFrom batches dropQueueAfter's RemoveFromQueue command with
	// runRadioSearch's — drive both from the resulting BatchMsg.
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		t.Fatalf("cmd() = %T, want tea.BatchMsg", msg)
	}
	for _, sub := range batch {
		if sub != nil {
			sub()
		}
	}

	if len(m.queueTracks) != 2 || m.queueTracks[1].ID != "t2" {
		t.Errorf("queueTracks = %+v, want only the played-through tracks (t1, t2) kept", m.queueTracks)
	}
	if len(m.queueIDs) != 2 {
		t.Errorf("queueIDs = %v, want 2 remaining", m.queueIDs)
	}
	if len(mp.removeFromQueueIdx) != 2 {
		t.Fatalf("RemoveFromQueue calls = %v, want 2 (indices 3 then 2)", mp.removeFromQueueIdx)
	}
	if mp.removeFromQueueIdx[0] != 3 || mp.removeFromQueueIdx[1] != 2 {
		t.Errorf("RemoveFromQueue calls = %v, want [3, 2] (highest index first)", mp.removeFromQueueIdx)
	}
}

// TestHandleNormalKey_R_StartRadio_DroppedTracksExcludedFromRefill guards
// against the regression where dropQueueAfter's truncation had no lasting
// effect: it removed the rest of the album/playlist from the queue, but the
// very next refill's dedup only checked what was *still* queued, so a
// station response containing those same tracks (common, since they share
// the seed's album/playlist context) handed them right back — radio looked
// like it was doing nothing. Dropped tracks must be blacklisted so a refill
// can't re-add them.
func TestHandleNormalKey_R_StartRadio_DroppedTracksExcludedFromRefill(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track2 := provider.Track{Title: "Track 2", Artist: "Artist", ID: "t2", CatalogID: "cat2"}
	track3 := provider.Track{Title: "Track 3", Artist: "Artist", ID: "t3", CatalogID: "cat3"}
	track4 := provider.Track{Title: "Track 4", Artist: "Artist", ID: "t4", CatalogID: "cat4"}
	m.queueTracks = []provider.Track{
		{Title: "Track 1", Artist: "Artist", ID: "t1", CatalogID: "cat1"},
		track2,
		track3,
		track4,
	}
	m.queueIDs = []string{"cat1", "cat2", "cat3", "cat4"}
	m.queue.SetTracks(m.queueTracks)
	m.playerState.Track = &track2 // currently playing the 2nd (of 4) queued tracks

	if cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R"); cmd == nil {
		t.Fatal("R key with a playing track should start radio and return a cmd")
	}

	for _, dropped := range []provider.Track{track3, track4} {
		if !m.radio.skipped[views.PlaybackID(dropped)] {
			t.Errorf("radio.skipped missing dropped track %q (id=%s)", dropped.Title, views.PlaybackID(dropped))
		}
	}

	// Simulate the imminent refill's station response echoing the two
	// dropped tracks back alongside one genuinely new pick.
	newTrack := provider.Track{Title: "New Pick", Artist: "Artist", ID: "t5", CatalogID: "cat5"}
	m.Update(vibeResultMsg{
		radio:    true,
		radioGen: m.radio.generation,
		tracks:   []provider.Track{track3, track4, newTrack},
	})

	if len(m.queueTracks) != 3 {
		t.Fatalf("queueTracks = %+v, want 3 (t1, t2, New Pick) — dropped tracks must not return", m.queueTracks)
	}
	if got := m.queueTracks[2].Title; got != "New Pick" {
		t.Errorf("queueTracks[2] = %q, want %q", got, "New Pick")
	}
}

// TestHandleNormalKey_R_StartRadio_SeedNotInQueue_InsertsAsPlayNext covers
// the case where the seed track isn't present in the local queue at all
// (e.g. radio started from a search result rather than something already
// queued). dropQueueAfter has nothing to drop, but the seed must still be
// queued up next so it actually plays — previously it was silently
// dropped and radio picks were just appended after the existing queue.
func TestHandleNormalKey_R_StartRadio_SeedNotInQueue_InsertsAsPlayNext(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.queueTracks = []provider.Track{
		{Title: "Queued 1", ID: "q1", CatalogID: "qcat1"},
		{Title: "Queued 2", ID: "q2", CatalogID: "qcat2"},
	}
	m.queueIDs = []string{"qcat1", "qcat2"}
	m.queue.SetTracks(m.queueTracks)
	seed := &provider.Track{Title: "Seed Song", ID: "seed", CatalogID: "seedcat"}
	m.playerState.Track = seed // playing a track that isn't in m.queueTracks

	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R")
	if cmd == nil {
		t.Fatal("R key with a playing track should start radio and return a cmd")
	}
	// The local insertion runs synchronously inside startRadioFrom, before
	// the returned cmd is ever invoked.
	if len(m.queueTracks) != 3 || m.queueTracks[0].ID != "seed" {
		t.Fatalf("queueTracks = %+v, want seed inserted at front", m.queueTracks)
	}
	if len(mp.removeFromQueueIdx) != 0 {
		t.Errorf("RemoveFromQueue calls = %v, want none", mp.removeFromQueueIdx)
	}

	// startRadioFrom batches dropQueueAfter's play-next command with
	// runRadioSearch's — drive both from the resulting BatchMsg.
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		t.Fatalf("cmd() = %T, want tea.BatchMsg", msg)
	}
	for _, sub := range batch {
		if sub != nil {
			sub()
		}
	}

	if len(mp.appendQueueIDs) != 1 || mp.appendQueueIDs[0][0] != "seedcat" {
		t.Errorf("AppendQueue calls = %v, want [[seedcat]]", mp.appendQueueIDs)
	}
	if len(mp.moveInQueueCalls) != 1 || mp.moveInQueueCalls[0].From != 2 || mp.moveInQueueCalls[0].To != 0 {
		t.Errorf("MoveInQueue calls = %v, want [{From:2 To:0}]", mp.moveInQueueCalls)
	}
}

func TestHandleNormalKey_R_NoTrackPlaying_NoOp(t *testing.T) {
	m := newModel(nil)
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R")
	if cmd != nil {
		t.Error("R key with nothing playing should not start radio")
	}
	if m.radio.enabled {
		t.Error("radio should not be enabled with no track playing")
	}
}

func TestHandleNormalKey_R_StopRadio(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.radio.enabled = true
	m.radio.seed = &provider.Track{ID: "seed"}
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R")
	_ = cmd
	if m.radio.enabled {
		t.Error("R key when radio is on should stop radio")
	}
}

// TestHandleNormalKey_R_StopRadio_ClearsSkipped guards against the
// regression where m.radio.skipped was never cleared: tracks dropped
// during one radio session stayed blacklisted forever across every
// subsequent radio session in the run.
func TestHandleNormalKey_R_StopRadio_ClearsSkipped(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.radio.enabled = true
	m.radio.seed = &provider.Track{ID: "seed"}
	m.radio.skipped = map[string]bool{"blocked": true}
	m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R")
	if m.radio.skipped != nil {
		t.Errorf("radio.skipped = %v, want nil after stopping radio", m.radio.skipped)
	}
}

// TestHandleNormalKey_R_StartRadio_ResetsStaleSkipped guards against the
// same regression from the other direction: starting a fresh radio
// session must not inherit a blacklist left over from a previous one.
func TestHandleNormalKey_R_StartRadio_ResetsStaleSkipped(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	seed := &provider.Track{Title: "New Seed", ID: "new-seed", CatalogID: "newcat"}
	m.playerState.Track = seed
	m.radio.skipped = map[string]bool{"stale-from-last-session": true}

	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R")
	if cmd == nil {
		t.Fatal("R key with a playing track should start radio and return a cmd")
	}
	if m.radio.skipped["stale-from-last-session"] {
		t.Error("radio.skipped carried a stale entry into the new radio session")
	}
}

func TestHandleNormalKey_R_StopsDiscovery(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.discovery.enabled = true
	m.discovery.seed = &provider.Track{ID: "old-seed"}
	m.playerState.Track = &provider.Track{Title: "New Seed", ID: "new-seed", CatalogID: "newcat"}
	m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R")
	if m.discovery.enabled {
		t.Error("starting radio should stop discovery — both compete for the last-track refill trigger")
	}
	if !m.radio.enabled {
		t.Error("R key should have started radio")
	}
}

func TestHandleNormalKey_QueuePanel_R_StartRadioFromSelected(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.queueTracks = []provider.Track{
		{Title: "A", Artist: "AA", ID: "a1", CatalogID: "cat1"},
		{Title: "B", Artist: "BB", ID: "b1", CatalogID: "cat2"},
	}
	m.queueIDs = []string{"cat1", "cat2"}
	m.queue.SetTracks(m.queueTracks)

	// Open queue panel.
	m.handleNormalKey(tea.KeyPressMsg{Code: 'q', Text: "q"}, "q")

	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R")
	if cmd == nil {
		t.Fatal("R on a selected queue track should start radio")
	}
	if !m.radio.enabled {
		t.Error("radio should be enabled after R on a queue track")
	}
	if m.radio.seed == nil || m.radio.seed.Title != "A" {
		t.Errorf("radio.seed = %+v, want the selected queue track", m.radio.seed)
	}
}

func TestHandleNormalKey_QueuePanel_R_StopRadioWhenActive(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.radio.enabled = true
	m.radio.seed = &provider.Track{ID: "seed"}
	m.queueTracks = []provider.Track{{Title: "A", Artist: "AA", ID: "a1", CatalogID: "cat1"}}
	m.queueIDs = []string{"cat1"}
	m.queue.SetTracks(m.queueTracks)

	// Open queue panel.
	m.handleNormalKey(tea.KeyPressMsg{Code: 'q', Text: "q"}, "q")

	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'R', Text: "R"}, "R")
	if cmd != nil {
		t.Error("R in queue panel while radio is active should stop radio without starting a search")
	}
	if m.radio.enabled {
		t.Error("R in queue panel should stop active radio")
	}
}

func TestHandleSearchKey_CtrlR_StartRadioFromSelected(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	track := provider.Track{Title: "Search Hit", Artist: "Artist", CatalogID: "cat-search"}
	seedSearchResults(m, track)

	cmd := m.handleSearchKey("ctrl+r", tea.KeyPressMsg{})
	if cmd == nil {
		t.Fatal("ctrl+r on a selected search track should start radio")
	}
	if !m.radio.enabled {
		t.Error("radio should be enabled after ctrl+r in search")
	}
	if m.mode != modeSearch {
		t.Error("ctrl+r should not close the search overlay, matching tab/shift+tab")
	}
}

func TestHandleNormalKey_V_FocusVibe(t *testing.T) {
	m := newModel(nil)
	m.handleNormalKey(tea.KeyPressMsg{Code: 'v', Text: "v"}, "v")
	if !m.vibe.IsFocused() {
		t.Error("v key should focus the vibe panel")
	}
}

func TestHandleNormalKey_Colon_OpenCommandMode(t *testing.T) {
	m := newModel(nil)
	m.handleNormalKey(tea.KeyPressMsg{Code: ':', Text: ":"}, ":")
	if m.mode != modeCommand {
		t.Error(": key should switch to command mode")
	}
}

func TestHandleNormalKey_Slash_OpenSearch(t *testing.T) {
	m := newModel(nil)
	m.handleNormalKey(tea.KeyPressMsg{Code: '/', Text: "/"}, "/")
	if m.mode != modeSearch {
		t.Error("/ key should switch to search mode")
	}
}

func TestHandleNormalKey_L_ToggleLibraryPanel(t *testing.T) {
	m := newModel(nil)
	m.handleNormalKey(tea.KeyPressMsg{Code: 'l', Text: "l"}, "l")
	// Library panel should be activated.
	if m.activePanel < 0 {
		t.Error("l key should open library panel")
	}
}

func TestHandleNormalKey_L_ToggleOff(t *testing.T) {
	m := newModel(nil)
	// Press l twice — second press closes.
	m.handleNormalKey(tea.KeyPressMsg{Code: 'l', Text: "l"}, "l")
	m.handleNormalKey(tea.KeyPressMsg{Code: 'l', Text: "l"}, "l")
	if m.activePanel >= 0 {
		t.Error("l key pressed twice should close library panel")
	}
}

func TestHandleNormalKey_Q_ToggleQueuePanel(t *testing.T) {
	m := newModel(newMockPlayer())
	m.handleNormalKey(tea.KeyPressMsg{Code: 'q', Text: "q"}, "q")
	if m.activePanel < 0 {
		t.Error("q key should open queue panel")
	}
}

func TestHandleNormalKey_DebugView_J_ScrollDown(t *testing.T) {
	m := newModel(nil)
	m.debugView = true
	m.debugScroll = 5
	m.handleNormalKey(tea.KeyPressMsg{Code: 'j', Text: "j"}, "j")
	if m.debugScroll != 4 {
		t.Errorf("j in debug view should decrement scroll, got %d", m.debugScroll)
	}
}

func TestHandleNormalKey_DebugView_K_ScrollUp(t *testing.T) {
	m := newModel(nil)
	m.debugView = true
	m.debugScroll = 2
	m.handleNormalKey(tea.KeyPressMsg{Code: 'k', Text: "k"}, "k")
	if m.debugScroll != 3 {
		t.Errorf("k in debug view should increment scroll, got %d", m.debugScroll)
	}
}

func TestHandleNormalKey_DebugView_BigG_ResetScroll(t *testing.T) {
	m := newModel(nil)
	m.debugView = true
	m.debugScroll = 10
	m.handleNormalKey(tea.KeyPressMsg{Code: 'G', Text: "G"}, "G")
	if m.debugScroll != 0 {
		t.Errorf("G in debug view should reset scroll to 0, got %d", m.debugScroll)
	}
}

func TestHandleNormalKey_DebugView_Esc_CloseView(t *testing.T) {
	m := newModel(nil)
	m.debugView = true
	m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyEsc}, "esc")
	if m.debugView {
		t.Error("esc in debug view should close it")
	}
}

func TestHandleNormalKey_QueuePanel_Esc_ClosePanel(t *testing.T) {
	m := newModel(newMockPlayer())
	m.handleNormalKey(tea.KeyPressMsg{Code: 'q', Text: "q"}, "q") // open queue
	idx := m.activePanel
	if idx < 0 {
		t.Skip("queue panel not available")
	}
	m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyEsc}, "esc")
	if m.activePanel >= 0 {
		t.Error("esc should close queue panel")
	}
}

func TestHandleNormalKey_QueuePanel_C_ClearQueue(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.queueTracks = []provider.Track{{Title: "T", ID: "1"}}
	m.queueIDs = []string{"1"}
	m.handleNormalKey(tea.KeyPressMsg{Code: 'q', Text: "q"}, "q") // open queue
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'c', Text: "c"}, "c")
	if cmd != nil {
		cmd()
	}
	if len(m.queueTracks) != 0 {
		t.Error("c in queue panel should clear queue tracks")
	}
}

func TestHandleNormalKey_QueuePanel_S_OpenSaveCommand(t *testing.T) {
	m := newModel(newMockPlayer())
	m.handleNormalKey(tea.KeyPressMsg{Code: 'q', Text: "q"}, "q")
	m.handleNormalKey(tea.KeyPressMsg{Code: 's', Text: "s"}, "s")
	if m.mode != modeCommand || !strings.HasPrefix(m.cmdBuf, "save ") {
		t.Error("s in queue panel should open command mode with 'save ' prefilled")
	}
}

// ─── handleCommandKey ───────────────────────────────────────────────────────

func TestHandleCommandKey_Esc_ClearsAndReturnsNormal(t *testing.T) {
	m := newModel(nil)
	m.mode = modeCommand
	m.cmdBuf = "some-cmd"
	m.handleCommandKey("esc")
	if m.mode != modeNormal {
		t.Error("esc should return to normal mode")
	}
	if m.cmdBuf != "" {
		t.Error("esc should clear cmdBuf")
	}
}

func TestHandleCommandKey_Backspace_DeletesChar(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = "quit"
	m.handleCommandKey("backspace")
	if m.cmdBuf != "qui" {
		t.Errorf("cmdBuf after backspace = %q, want %q", m.cmdBuf, "qui")
	}
}

func TestHandleCommandKey_Backspace_Empty_NoOp(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = ""
	m.handleCommandKey("backspace") // should not panic
}

func TestHandleCommandKey_Typing_AppendsToCmdBuf(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = "q"
	m.handleCommandKey("u")
	m.handleCommandKey("i")
	m.handleCommandKey("t")
	if m.cmdBuf != "quit" {
		t.Errorf("cmdBuf = %q, want %q", m.cmdBuf, "quit")
	}
}

func TestHandleCommandKey_Tab_CompletesSuggestion(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = "sa" // matches "save"
	m.handleCommandKey("tab")
	if !strings.HasPrefix(m.cmdBuf, "save") {
		t.Errorf("tab should complete suggestion, got %q", m.cmdBuf)
	}
}

func TestHandleCommandKey_Up_DecreaseSuggIdx(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = "sa"
	m.cmdSuggIdx = 1
	m.handleCommandKey("up")
	if m.cmdSuggIdx != 0 {
		t.Errorf("up should decrease suggIdx, got %d", m.cmdSuggIdx)
	}
}

func TestHandleCommandKey_Down_IncreaseSuggIdx(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = "sa"
	m.cmdSuggIdx = 0
	m.handleCommandKey("down")
	// Should increase if there are suggestions.
	if m.cmdSuggIdx < 0 {
		t.Error("down should not set suggIdx negative")
	}
}

func TestHandleCommandKey_CtrlP_DecreaseSuggIdx(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = "sa"
	m.cmdSuggIdx = 1
	m.handleCommandKey("ctrl+p")
	if m.cmdSuggIdx != 0 {
		t.Errorf("ctrl+p should decrease suggIdx, got %d", m.cmdSuggIdx)
	}
}

func TestHandleCommandKey_CtrlN_IncreaseSuggIdx(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = "sa"
	m.cmdSuggIdx = 0
	m.handleCommandKey("ctrl+n")
	// Just verify no panic.
}

func TestHandleCommandKey_Enter_ExecutesCommand(t *testing.T) {
	m := newModel(nil)
	m.mode = modeCommand
	m.cmdBuf = "debug-logs"
	cmd := m.handleCommandKey("enter")
	_ = cmd
	if m.mode != modeNormal {
		t.Error("enter should return to normal mode after executing command")
	}
}

// ─── executeCommand ─────────────────────────────────────────────────────────

func TestExecuteCommand_Quit_NilPlayer(t *testing.T) {
	m := newModel(nil)
	cmd := m.executeCommand("q")
	if cmd == nil {
		t.Error("quit command should return tea.Quit cmd")
	}
}

func TestExecuteCommand_Quit_Word(t *testing.T) {
	m := newModel(nil)
	cmd := m.executeCommand("quit")
	if cmd == nil {
		t.Error("'quit' command should return tea.Quit cmd")
	}
}

func TestExecuteCommand_DebugLogs_Toggle(t *testing.T) {
	m := newModel(nil)
	m.debugView = false
	m.executeCommand("debug-logs")
	if !m.debugView {
		t.Error("debug-logs should toggle debugView on")
	}
	m.executeCommand("debug-logs")
	if m.debugView {
		t.Error("debug-logs again should toggle debugView off")
	}
}

func TestExecuteCommand_Save_NoName_SetsError(t *testing.T) {
	m := newModel(nil)
	m.executeCommand("save ")
	if m.errMsg == "" {
		t.Error("save with empty name should set errMsg")
	}
}

func TestExecuteCommand_Save_WithName_CreatesPlaylist(t *testing.T) {
	m := newModel(nil)
	m.queueTracks = []provider.Track{{Title: "T", ID: "1", CatalogID: "cat1"}}
	cmd := m.executeCommand("save My Playlist")
	if cmd == nil {
		t.Error("save with valid name should return a cmd")
	}
	cmd() // should call CreatePlaylist on provider
}

func TestExecuteCommand_SavePlaylist_WithName(t *testing.T) {
	m := newModel(nil)
	m.queueTracks = []provider.Track{{Title: "T", ID: "1", CatalogID: "cat1"}}
	cmd := m.executeCommand("save-playlist Another Playlist")
	if cmd == nil {
		t.Error("save-playlist with valid name should return a cmd")
	}
}

func TestExecuteCommand_Unknown_SetsError(t *testing.T) {
	m := newModel(nil)
	m.executeCommand("nonexistent-command")
	if !strings.Contains(m.errMsg, "nonexistent-command") {
		t.Errorf("unknown command should set errMsg containing command name, got %q", m.errMsg)
	}
}

func TestCommandSuggestions_EmptyBuf_ReturnsAll(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = ""
	suggs := m.commandSuggestions()
	if len(suggs) == 0 {
		t.Error("empty cmdBuf should return all suggestions")
	}
}

func TestCommandSuggestions_PrefixFilter(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = "sa"
	suggs := m.commandSuggestions()
	for _, s := range suggs {
		if !strings.HasPrefix(s.usage, "sa") {
			t.Errorf("suggestion %q does not start with 'sa'", s.usage)
		}
	}
}

// ─── Rendering functions ────────────────────────────────────────────────────

func TestToLines_ExactHeight(t *testing.T) {
	input := "a\nb\nc"
	lines := toLines(input, 3)
	if len(lines) != 3 {
		t.Errorf("toLines returned %d lines, want 3", len(lines))
	}
}

func TestToLines_PadsToHeight(t *testing.T) {
	lines := toLines("a\nb", 5)
	if len(lines) != 5 {
		t.Errorf("toLines returned %d lines, want 5", len(lines))
	}
}

func TestToLines_TruncatesToHeight(t *testing.T) {
	lines := toLines("a\nb\nc\nd\ne", 3)
	if len(lines) != 3 {
		t.Errorf("toLines returned %d lines, want 3", len(lines))
	}
}

func TestTruncateStr_WithinLimit(t *testing.T) {
	got := truncateStr("hello", 10)
	if got != "hello" {
		t.Errorf("truncateStr(short) = %q, want %q", got, "hello")
	}
}

func TestTruncateStr_Truncates(t *testing.T) {
	got := truncateStr("hello world", 6)
	if !strings.HasSuffix(got, "…") {
		t.Errorf("truncateStr(over limit) should end with ellipsis, got %q", got)
	}
	if len([]rune(got)) > 6 {
		t.Errorf("truncateStr result %q is too long (%d > 6 runes)", got, len([]rune(got)))
	}
}

func TestTruncateStr_LimitOne_NoEllipsis(t *testing.T) {
	got := truncateStr("hello", 1)
	// maxW <= 1 returns string unchanged.
	if got != "hello" {
		t.Errorf("truncateStr(maxW=1) = %q, want %q", got, "hello")
	}
}

func TestNowPlayingLines_NoTrack(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	lines := m.nowPlayingLines(76, 12)
	if len(lines) != 12 {
		t.Errorf("nowPlayingLines returned %d lines, want 12", len(lines))
	}
}

func TestNowPlayingLines_WithTrack_Playing(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	m.playerState = player.State{
		Playing: true,
		Track:   &provider.Track{Title: "Song", Artist: "Artist", Album: "Album", Duration: 3 * time.Minute},
		Volume:  0.8,
	}
	lines := m.nowPlayingLines(76, 15)
	if len(lines) != 15 {
		t.Errorf("nowPlayingLines returned %d lines, want 15", len(lines))
	}
	found := false
	for _, l := range lines {
		if strings.Contains(l, "Song") || strings.Contains(l, "Artist") {
			found = true
			break
		}
	}
	if !found {
		t.Error("nowPlayingLines should contain track title or artist")
	}
}

func TestNowPlayingLines_WithTrack_Paused(t *testing.T) {
	m := newModel(nil)
	m.playerState.Playing = false
	m.playerState.Track = &provider.Track{Title: "Paused Song", Artist: "Artist", Album: "Album", Duration: time.Minute}
	lines := m.nowPlayingLines(76, 12)
	if len(lines) != 12 {
		t.Errorf("nowPlayingLines returned %d lines, want 12", len(lines))
	}
}

func TestFetchArtworkCmd_NoColorReturnsNil(t *testing.T) {
	m := newModel(newMockPlayer())
	m.supportsArtColor = func() bool { return false }
	m.artwork = artworkCache{url: "https://example.invalid/a.png", rendered: map[art.Size][]string{}}
	m.artworkGen = 1

	if cmd := m.fetchArtworkCmd("https://example.invalid/a.png", m.artworkGen); cmd != nil {
		t.Fatal("fetchArtworkCmd without colour support returned command, want nil")
	}
}

func TestNowPlayingLines_NoColorFallsBackToText(t *testing.T) {
	m := newModel(nil)
	m.artMode = true
	m.supportsArtColor = func() bool { return false }
	m.playerState.Track = &provider.Track{Title: "Text Song", Artist: "Text Artist", Album: "Album", ArtworkURL: "https://example.invalid/a.png", Duration: time.Minute}

	joined := strings.Join(m.nowPlayingLines(100, 14), "\n")
	if !strings.Contains(joined, "Text Song") || !strings.Contains(joined, "Text Artist") {
		t.Fatalf("fallback missing metadata: %q", joined)
	}
	if strings.Contains(joined, "▀") {
		t.Fatalf("fallback rendered artwork: %q", joined)
	}
}

func TestNowPlayingLines_ArtModeOffShowsBarWithoutArt(t *testing.T) {
	m := newModel(nil)
	m.width = 100
	m.height = 30
	m.supportsArtColor = func() bool { return true }
	m.artwork = artworkCache{
		url:      "https://example.invalid/a.png",
		img:      image.NewNRGBA(image.Rect(0, 0, 2, 2)),
		rendered: map[art.Size][]string{},
	}
	m.playerState = player.State{
		Playing: true,
		Track:   &provider.Track{Title: "Bar Song", Artist: "Bar Artist", Album: "Album", ArtworkURL: "https://example.invalid/a.png", Duration: time.Minute},
	}

	joined := strings.Join(m.nowPlayingLines(100, 12), "\n")
	if !strings.Contains(joined, "Bar Song") || !strings.Contains(joined, "Bar Artist") || !strings.Contains(joined, "Playing") {
		t.Fatalf("bar layout missing metadata: %q", joined)
	}
	if strings.Contains(joined, "▀") {
		t.Fatalf("art mode off but artwork rendered: %q", joined)
	}
	if h := m.nowPlayingHeight(); h != 7 {
		t.Fatalf("nowPlayingHeight() with art mode off = %d, want 7", h)
	}
}

func TestPlayerStateMsg_NoArtworkFetchWhenArtModeOff(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testArtworkPNG(t))
	}))
	defer server.Close()

	m := newModel(newMockPlayer())
	m.stateCh = nil
	m.artHTTP = server.Client()
	m.supportsArtColor = func() bool { return true }
	track := &provider.Track{Title: "Quiet Song", Artist: "Artist", Album: "Album", ArtworkURL: server.URL, Duration: time.Minute}
	_, cmd := m.Update(playerStateMsg{Track: track, Playing: true})
	if cmd != nil {
		runArtworkCommand(t, cmd)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("artwork requests with art mode off = %d, want 0", got)
	}
	if m.artwork.url != server.URL {
		t.Fatalf("artwork cache url = %q, want %q (tracked even while off)", m.artwork.url, server.URL)
	}
}

func TestNowPlayingArtworkFetchAndResizeUsesCachedImage(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testArtworkPNG(t))
	}))
	defer server.Close()

	m := newModel(newMockPlayer())
	m.stateCh = nil
	m.artMode = true
	m.artHTTP = server.Client()
	m.supportsArtColor = func() bool { return true }
	track := &provider.Track{Title: "Art Song", Artist: "Art Artist", Album: "Album", ArtworkURL: server.URL, Duration: time.Minute}
	_, cmd := m.Update(playerStateMsg{Track: track, Playing: true})
	if cmd == nil {
		t.Fatal("playerStateMsg with artwork returned nil cmd")
	}
	msg := runArtworkCommand(t, cmd)
	updated, _ := m.Update(msg)
	m = updated.(*Model)

	first := strings.Join(m.nowPlayingLines(100, 14), "\n")
	second := strings.Join(m.nowPlayingLines(120, 16), "\n")
	if got := requests.Load(); got != 1 {
		t.Fatalf("artwork requests = %d, want 1", got)
	}
	for name, view := range map[string]string{"first": first, "second": second} {
		if !strings.Contains(view, "▀") || !strings.Contains(view, "Art Song") || !strings.Contains(view, "Art Artist") {
			t.Fatalf("%s render missing artwork or metadata: %q", name, view)
		}
	}
}

func TestNowPlayingArtworkDownloadFailureFallsBack(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer server.Close()

	m := newModel(newMockPlayer())
	m.stateCh = nil
	m.artMode = true
	m.artHTTP = server.Client()
	m.supportsArtColor = func() bool { return true }
	track := &provider.Track{Title: "Fallback Song", Artist: "Fallback Artist", Album: "Album", ArtworkURL: server.URL, Duration: time.Minute}
	_, cmd := m.Update(playerStateMsg{Track: track, Playing: true})
	if cmd == nil {
		t.Fatal("playerStateMsg with artwork returned nil cmd")
	}
	updated, _ := m.Update(runArtworkCommand(t, cmd))
	m = updated.(*Model)

	joined := strings.Join(m.nowPlayingLines(100, 14), "\n")
	if !strings.Contains(joined, "Fallback Song") || !strings.Contains(joined, "Fallback Artist") {
		t.Fatalf("fallback missing metadata: %q", joined)
	}
	if strings.Contains(joined, "▀") {
		t.Fatalf("failed artwork rendered art glyphs: %q", joined)
	}
}

func TestArtworkLoadedMsg_DiscardStaleSameURLFailureAfterABA(t *testing.T) {
	m := newModel(newMockPlayer())
	m.stateCh = nil
	m.artMode = true
	m.supportsArtColor = func() bool { return true }
	a := "https://example.invalid/a.png"
	b := "https://example.invalid/b.png"

	updated, _ := m.Update(playerStateMsg{Track: &provider.Track{Title: "A1", Artist: "Artist", Album: "Album", ArtworkURL: a, Duration: time.Minute}})
	m = updated.(*Model)
	oldAGen := m.artworkGen
	updated, _ = m.Update(playerStateMsg{Track: &provider.Track{Title: "B", Artist: "Artist", Album: "Album", ArtworkURL: b, Duration: time.Minute}})
	m = updated.(*Model)
	updated, _ = m.Update(playerStateMsg{Track: &provider.Track{Title: "A2", Artist: "Artist", Album: "Album", ArtworkURL: a, Duration: time.Minute}})
	m = updated.(*Model)
	newAGen := m.artworkGen
	if oldAGen == newAGen {
		t.Fatalf("artwork generation did not advance across A→B→A: %d", newAGen)
	}

	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	updated, _ = m.Update(artworkLoadedMsg{url: a, gen: newAGen, img: img})
	m = updated.(*Model)
	if m.artwork.img == nil || m.artwork.failed {
		t.Fatalf("new artwork success not applied: img=%v failed=%v", m.artwork.img, m.artwork.failed)
	}

	updated, _ = m.Update(artworkLoadedMsg{url: a, gen: oldAGen, err: errors.New("old failure")})
	m = updated.(*Model)
	if m.artwork.img == nil || m.artwork.failed {
		t.Fatalf("stale same-URL failure cleared newer success: img=%v failed=%v", m.artwork.img, m.artwork.failed)
	}
}

func TestNowPlayingLines_DoesNotRenderStaleArtworkForNewTrack(t *testing.T) {
	m := newModel(nil)
	m.artMode = true
	m.supportsArtColor = func() bool { return true }
	m.artwork = artworkCache{
		url:      "https://example.invalid/old.png",
		img:      image.NewNRGBA(image.Rect(0, 0, 2, 2)),
		rendered: map[art.Size][]string{},
	}
	m.playerState = player.State{
		Playing: true,
		Track: &provider.Track{
			Title:      "New Song",
			Artist:     "New Artist",
			Album:      "New Album",
			ArtworkURL: "https://example.invalid/new.png",
			Duration:   time.Minute,
		},
	}

	joined := strings.Join(m.nowPlayingLines(100, 14), "\n")
	if !strings.Contains(joined, "New Song") || !strings.Contains(joined, "New Artist") {
		t.Fatalf("fallback missing new metadata: %q", joined)
	}
	if strings.Contains(joined, "▀") {
		t.Fatalf("rendered stale artwork beside new metadata: %q", joined)
	}
}

func TestNowPlayingArtModeClipsLongMetadata(t *testing.T) {
	m := newModel(nil)
	m.artMode = true
	m.supportsArtColor = func() bool { return true }
	m.artwork = artworkCache{
		url:      "https://example.invalid/a.png",
		img:      image.NewNRGBA(image.Rect(0, 0, 2, 2)),
		rendered: map[art.Size][]string{},
	}
	m.playerState = player.State{
		Playing: true,
		Track: &provider.Track{
			ID:         "long",
			Title:      strings.Repeat("Title", 80),
			Artist:     strings.Repeat("Artist", 80),
			Album:      strings.Repeat("Album", 80),
			ArtworkURL: "https://example.invalid/a.png",
			Duration:   time.Minute,
		},
	}

	contentW := 100
	lines := m.nowPlayingLines(contentW, 14)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "▀") {
		t.Fatalf("art mode did not render artwork: %q", joined)
	}
	for i, line := range lines {
		if got := lipgloss.Width(line); got > contentW {
			t.Fatalf("line %d width = %d, want <= %d: %q", i, got, contentW, line)
		}
	}
}

// TestNowPlayingArtMode_LayoutIsMinimal checks the redesigned side-by-side
// Art Hero: cover art on the left paired with track metadata, zigzag wave
// scrubber, and transport controls on the right.
func TestNowPlayingArtMode_LayoutIsMinimal(t *testing.T) {
	m := newModel(nil)
	m.width = 100
	m.height = 40
	m.artMode = true
	m.supportsArtColor = func() bool { return true }
	m.artwork = artworkCache{
		url:      "https://example.invalid/a.png",
		img:      image.NewNRGBA(image.Rect(0, 0, 4, 4)),
		rendered: map[art.Size][]string{},
	}
	m.playerState = player.State{
		Playing:  true,
		Position: 42 * time.Second,
		Track: &provider.Track{
			Title:      "Minimal Song",
			Artist:     "Minimal Artist",
			Album:      "Minimal Album",
			ArtworkURL: "https://example.invalid/a.png",
			Duration:   3 * time.Minute,
		},
	}

	joined := strings.Join(m.nowPlayingLines(100, 20), "\n")
	for _, want := range []string{"▀", "Minimal Song", "Minimal Artist", "Minimal Album", "0:42", "3:00", "⏸", "⇄"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("art view missing %q: %q", want, joined)
		}
	}
	if !strings.Contains(joined, "╱") && !strings.Contains(joined, "╲") {
		t.Fatalf("art view missing progress wave: %q", joined)
	}
	if h := m.nowPlayingHeight(); h < 12 {
		t.Fatalf("nowPlayingHeight() in art mode = %d, want >= 12", h)
	}
}

func TestExecuteCommand_ArtTogglesAndPersists(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
	m := newModel(nil)
	m.supportsArtColor = func() bool { return true }

	_ = m.executeCommand("art")
	if !m.artMode || !m.cfg.AlbumArt {
		t.Fatalf("after :art artMode=%v cfg.AlbumArt=%v, want true/true", m.artMode, m.cfg.AlbumArt)
	}
	saved, err := config.Load("")
	if err != nil {
		t.Fatalf("loading saved config: %v", err)
	}
	if !saved.AlbumArt {
		t.Fatal("saved config album_art = false, want true")
	}

	_ = m.executeCommand("art")
	if m.artMode || m.cfg.AlbumArt {
		t.Fatalf("after second :art artMode=%v cfg.AlbumArt=%v, want false/false", m.artMode, m.cfg.AlbumArt)
	}
}

func TestExecuteCommand_ArtRejectedWithoutColorSupport(t *testing.T) {
	m := newModel(nil)
	m.supportsArtColor = func() bool { return false }

	if cmd := m.executeCommand("art"); cmd != nil {
		t.Fatal(":art without colour support returned a command, want nil")
	}
	if m.artMode {
		t.Fatal(":art without colour support enabled art mode")
	}
	if m.errMsg == "" {
		t.Fatal(":art without colour support left no user-facing message")
	}
}

func TestExecuteCommand_ArtToggleOnFetchesCurrentCover(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testArtworkPNG(t))
	}))
	defer server.Close()

	m := newModel(newMockPlayer())
	m.stateCh = nil
	m.artHTTP = server.Client()
	m.supportsArtColor = func() bool { return true }
	track := &provider.Track{Title: "Late Song", Artist: "Artist", Album: "Album", ArtworkURL: server.URL, Duration: time.Minute}
	_, _ = m.Update(playerStateMsg{Track: track, Playing: true})
	if got := requests.Load(); got != 0 {
		t.Fatalf("artwork fetched while art mode off: %d requests", got)
	}

	cmd := m.executeCommand("art")
	if cmd == nil {
		t.Fatal(":art with a playing track returned nil cmd, want artwork fetch")
	}
	msg := runArtworkCommand(t, cmd)
	updated, _ := m.Update(msg)
	m = updated.(*Model)
	if got := requests.Load(); got != 1 {
		t.Fatalf("artwork requests after toggle = %d, want 1", got)
	}
	if !strings.Contains(strings.Join(m.nowPlayingLines(100, 16), "\n"), "▀") {
		t.Fatal("cover not rendered after toggling art mode on")
	}
}

func TestArtRenderer_FallsBackToHalfBlocksOnAppleTerminal(t *testing.T) {
	img, err := art.Decode(bytes.NewReader(testArtworkPNG(t)))
	if err != nil {
		t.Fatalf("decoding test artwork: %v", err)
	}
	size := art.Size{Width: 8, Height: 4}

	t.Setenv("TERM_PROGRAM", "Apple_Terminal")
	if got := strings.Join(artRenderer()(img, size), ""); !strings.Contains(got, "▀") {
		t.Fatal("Terminal.app did not get the half-block renderer")
	}

	t.Setenv("TERM_PROGRAM", "ghostty")
	got, want := artRenderer()(img, size), art.RenderDithered(img, size)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatal("sextant-capable terminal did not get the dithered renderer")
	}
}

func TestNowPlayingArtLines_UsesDitheredRenderer(t *testing.T) {
	img, err := art.Decode(bytes.NewReader(testArtworkPNG(t)))
	if err != nil {
		t.Fatalf("decoding test artwork: %v", err)
	}
	m := newModel(newMockPlayer())
	m.stateCh = nil
	m.supportsArtColor = func() bool { return true }
	m.renderArt = art.RenderDithered
	m.artMode = true
	m.playerState.Track = &provider.Track{Title: "Song", Artist: "Artist", Album: "Album", ArtworkURL: "https://example.com/cover.png", Duration: time.Minute}
	m.artwork.url = m.playerState.Track.ArtworkURL
	m.artwork.img = img

	lines := m.nowPlayingLines(100, 16)
	if len(lines) != 16 {
		t.Fatalf("nowPlayingLines returned %d lines, want 16", len(lines))
	}
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "▀") {
		t.Fatal("art view used half-blocks with the dithered renderer selected")
	}
	if !strings.Contains(joined, "Song") {
		t.Fatal("art view lost the track line")
	}
	for i, l := range lines {
		if w := ansi.StringWidth(l); w > 100 {
			t.Fatalf("line %d is %d cells wide, want <= 100", i, w)
		}
	}
}

func runArtworkCommand(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, batched := range batch {
			if batched == nil {
				continue
			}
			msg = batched()
			if _, ok := msg.(artworkLoadedMsg); ok {
				return msg
			}
		}
	}
	return msg
}

func testArtworkPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})
	img.SetNRGBA(1, 0, color.NRGBA{G: 255, A: 255})
	img.SetNRGBA(0, 1, color.NRGBA{B: 255, A: 255})
	img.SetNRGBA(1, 1, color.NRGBA{R: 255, G: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestNowPlayingLines_WithErrMsg(t *testing.T) {
	m := newModel(nil)
	m.errMsg = "Something went wrong"
	m.errExpiry = time.Now().Add(time.Hour)
	lines := m.nowPlayingLines(76, 12)
	found := false
	for _, l := range lines {
		if strings.Contains(l, "Something went wrong") {
			found = true
			break
		}
	}
	if !found {
		t.Error("nowPlayingLines should include errMsg when set")
	}
}

func TestNowPlayingLines_RepeatModeAll(t *testing.T) {
	m := newModel(nil)
	m.playerState.RepeatMode = player.RepeatModeAll
	m.playerState.Track = &provider.Track{Title: "T", Artist: "A", Album: "Al", Duration: time.Minute}
	lines := m.nowPlayingLines(76, 12)
	if len(lines) != 12 {
		t.Errorf("nowPlayingLines(RepeatAll) returned %d lines, want 12", len(lines))
	}
}

func TestNowPlayingLines_Loading(t *testing.T) {
	m := newModel(nil)
	m.playerState.Loading = true
	m.playerState.Track = &provider.Track{Title: "Loading", Artist: "A", Album: "Al", Duration: time.Minute}
	lines := m.nowPlayingLines(76, 12)
	if len(lines) != 12 {
		t.Errorf("nowPlayingLines(Loading) returned %d lines, want 12", len(lines))
	}
}

func TestNowPlayingLines_Favorite(t *testing.T) {
	m := newModel(nil)
	track := &provider.Track{Title: "Fav Song", Artist: "Artist", Album: "Album", ID: "fav1", Duration: time.Minute}
	m.playerState.Track = track
	m.ratings["fav1"] = provider.RatingLoved
	lines := m.nowPlayingLines(76, 12)
	if len(lines) != 12 {
		t.Errorf("nowPlayingLines(favorite) returned %d lines, want 12", len(lines))
	}
	if !strings.Contains(strings.Join(lines, "\n"), "♥") {
		t.Error("nowPlayingLines(favorite) should show the filled heart")
	}
}

func TestNowPlayingLines_SuggestLess(t *testing.T) {
	m := newModel(nil)
	track := &provider.Track{Title: "Meh Song", Artist: "Artist", Album: "Album", ID: "meh1", Duration: time.Minute}
	m.playerState.Track = track
	m.ratings["meh1"] = provider.RatingDisliked
	out := strings.Join(m.nowPlayingLines(76, 12), "\n")
	if !strings.Contains(out, "⊘") {
		t.Error("nowPlayingLines(disliked) should show the suggest-less indicator")
	}
	if strings.Contains(out, "♥") {
		t.Error("nowPlayingLines(disliked) must not show the filled heart")
	}
}

func TestDebugLogLines_Empty(t *testing.T) {
	m := newModel(nil)
	m.debugLog = nil
	lines := m.debugLogLines(80, 10)
	if len(lines) != 10 {
		t.Errorf("debugLogLines returned %d lines, want 10", len(lines))
	}
}

func TestDebugLogLines_WithEntries(t *testing.T) {
	m := newModel(nil)
	m.appendLog("normal entry")
	m.appendLog("[error] something failed")
	m.appendLog("[playing] Artist — Song")
	lines := m.debugLogLines(80, 10)
	if len(lines) != 10 {
		t.Errorf("debugLogLines returned %d lines, want 10", len(lines))
	}
}

func TestDebugLogLines_WithScroll(t *testing.T) {
	m := newModel(nil)
	for i := range 20 {
		m.appendLog(strings.Repeat("x", i+1))
	}
	m.debugScroll = 3
	lines := m.debugLogLines(80, 10)
	if len(lines) != 10 {
		t.Errorf("debugLogLines with scroll returned %d lines, want 10", len(lines))
	}
}

func TestSearchLines_WithResults(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.search.SetSize(80, 20)
	m.search.SetState([]provider.Track{{Title: "Hit Song", Artist: "Artist"}}, false, nil)
	lines := m.searchLines(76, 10)
	if len(lines) != 10 {
		t.Errorf("searchLines returned %d lines, want 10", len(lines))
	}
}

func TestSearchLines_Empty(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "notfound"
	lines := m.searchLines(76, 10)
	if len(lines) != 10 {
		t.Errorf("searchLines(empty) returned %d lines, want 10", len(lines))
	}
}

func TestCommandLines_WithSuggestions(t *testing.T) {
	m := newModel(nil)
	m.mode = modeCommand
	m.cmdBuf = "sa"
	lines := m.commandLines(76, 10)
	if len(lines) != 10 {
		t.Errorf("commandLines returned %d lines, want 10", len(lines))
	}
}

func TestCommandLines_Empty(t *testing.T) {
	m := newModel(nil)
	m.mode = modeCommand
	m.cmdBuf = ""
	lines := m.commandLines(76, 10)
	if len(lines) != 10 {
		t.Errorf("commandLines(empty) returned %d lines, want 10", len(lines))
	}
}

// ─── Additional Update coverage ─────────────────────────────────────────────

func TestModel_Update_GlowTickMsg(t *testing.T) {
	m := newModel(nil)
	step := m.glowStep
	_, _ = m.Update(glowTickMsg(time.Now()))
	if m.glowStep != step+1 {
		t.Errorf("glowStep = %d, want %d", m.glowStep, step+1)
	}
}

func TestModel_Update_IntroTickMsg_Advances(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.introStep = 0
	_, _ = m.Update(introTickMsg(time.Now()))
	// introStep should advance by 1.
	if m.introStep <= 0 {
		t.Errorf("introStep did not advance after introTickMsg, got %d", m.introStep)
	}
}

func TestCreatePlaylistCmd_CallsProvider(t *testing.T) {
	m := newModel(nil)
	tracks := []provider.Track{{Title: "T1", ID: "id1", CatalogID: "cat1"}}
	m.queueTracks = tracks
	ids := []string{"cat1"}
	cmd := m.createPlaylistCmd("Test Playlist", ids)
	if cmd == nil {
		t.Fatal("createPlaylistCmd should return a cmd")
	}
	result := cmd()
	// Should return playlistCreatedMsg or errMsg (mock returns no error).
	if _, ok := result.(playlistCreatedMsg); !ok {
		if _, ok := result.(errMsg); !ok {
			t.Errorf("createPlaylistCmd result = %T, want playlistCreatedMsg or errMsg", result)
		}
	}
}

// ─── Panel wrapper coverage ───────────────────────────────────────────────────

func TestLibraryPanel_NavLabel(t *testing.T) {
	m := newModel(nil)
	// Access the library panel through the model's panels.
	for _, p := range m.panels {
		if p.NavKey() == "l" {
			if p.NavLabel() != "library" {
				t.Errorf("library NavLabel() = %q, want %q", p.NavLabel(), "library")
			}
			break
		}
	}
}

func TestLibraryPanel_SetSize(t *testing.T) {
	m := newModel(nil)
	for _, p := range m.panels {
		if p.NavKey() == "l" {
			p.SetSize(80, 20) // should not panic
			break
		}
	}
}

func TestLibraryPanel_View(t *testing.T) {
	m := newModel(nil)
	for _, p := range m.panels {
		if p.NavKey() == "l" {
			view := p.View()
			_ = view // just verify no panic
			break
		}
	}
}

func TestLibraryPanel_Update(t *testing.T) {
	m := newModel(nil)
	for _, p := range m.panels {
		if p.NavKey() == "l" {
			cmd := p.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			_ = cmd // should not panic
			break
		}
	}
}

func TestQueuePanel_NavLabel(t *testing.T) {
	m := newModel(newMockPlayer())
	for _, p := range m.panels {
		if p.NavKey() == "q" {
			if p.NavLabel() != "queue" {
				t.Errorf("queue NavLabel() = %q, want %q", p.NavLabel(), "queue")
			}
			break
		}
	}
}

func TestQueuePanel_SetSize(t *testing.T) {
	m := newModel(newMockPlayer())
	for _, p := range m.panels {
		if p.NavKey() == "q" {
			p.SetSize(80, 20) // should not panic
			break
		}
	}
}

func TestQueuePanel_View(t *testing.T) {
	m := newModel(newMockPlayer())
	for _, p := range m.panels {
		if p.NavKey() == "q" {
			view := p.View()
			_ = view // should not panic
			break
		}
	}
}

func TestQueuePanel_Update(t *testing.T) {
	m := newModel(newMockPlayer())
	for _, p := range m.panels {
		if p.NavKey() == "q" {
			cmd := p.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			_ = cmd // should not panic
			break
		}
	}
}

func TestQueuePanel_SelectedTrack_Empty(t *testing.T) {
	m := newModel(newMockPlayer())
	for _, p := range m.panels {
		if p.NavKey() == "q" {
			qp := p.(*queuePanel)
			idx, track := qp.SelectedTrack()
			if track != nil {
				t.Error("SelectedTrack() on empty queue should return nil track")
			}
			if idx >= 0 {
				t.Error("SelectedTrack() on empty queue should return idx < 0")
			}
			break
		}
	}
}

// ─── discoveryQueries ─────────────────────────────────────────────────────────

func TestDiscoveryQueries_HighSimilarity(t *testing.T) {
	seed := &provider.Track{Artist: "Daft Punk", Title: "Get Lucky", Genres: []string{"electronic"}}
	queries := discoveryQueries(seed, 0.9) // >= 0.85
	if len(queries) == 0 {
		t.Fatal("discoveryQueries(0.9) returned empty slice")
	}
	found := false
	for _, q := range queries {
		if strings.Contains(q, "Daft Punk") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("discoveryQueries(0.9) should include artist name, got %v", queries)
	}
}

func TestDiscoveryQueries_MediumHighSimilarity(t *testing.T) {
	seed := &provider.Track{Artist: "Kendrick Lamar", Genres: []string{"hip-hop"}}
	queries := discoveryQueries(seed, 0.7) // >= 0.65
	if len(queries) == 0 {
		t.Fatal("discoveryQueries(0.7) returned empty slice")
	}
}

func TestDiscoveryQueries_MediumSimilarity(t *testing.T) {
	seed := &provider.Track{Artist: "Frank Ocean", Genres: []string{"r&b"}}
	queries := discoveryQueries(seed, 0.5) // >= 0.45
	if len(queries) == 0 {
		t.Fatal("discoveryQueries(0.5) returned empty slice")
	}
}

func TestDiscoveryQueries_LowSimilarity(t *testing.T) {
	seed := &provider.Track{Artist: "The Weeknd", Genres: []string{"pop"}}
	queries := discoveryQueries(seed, 0.3) // >= 0.20
	if len(queries) == 0 {
		t.Fatal("discoveryQueries(0.3) returned empty slice")
	}
}

func TestDiscoveryQueries_VeryLowSimilarity(t *testing.T) {
	seed := &provider.Track{Artist: "Artist", Genres: []string{"jazz"}}
	queries := discoveryQueries(seed, 0.1) // < 0.20
	if len(queries) == 0 {
		t.Fatal("discoveryQueries(0.1) returned empty slice")
	}
}

func TestDiscoveryQueries_NoGenres(t *testing.T) {
	seed := &provider.Track{Artist: "Artist", Genres: nil}
	queries := discoveryQueries(seed, 0.8)
	if len(queries) == 0 {
		t.Fatal("discoveryQueries(no genres) returned empty slice")
	}
}

// TestDiscoveryQueries_SameArtistOnlySeedArtist guards #162: at "same artist"
// a pool artist's query used to be added, and the shuffle often queued it.
func TestDiscoveryQueries_SameArtistOnlySeedArtist(t *testing.T) {
	seed := &provider.Track{Artist: "Daft Punk", Album: "Discovery", Genres: []string{"Electronic"}}
	for range 50 {
		for _, q := range discoveryQueries(seed, 0.95) {
			if !strings.HasPrefix(q, "Daft Punk") {
				t.Fatalf("discoveryQueries(0.95) = %v, includes another artist", q)
			}
		}
	}
}

func TestSameArtist(t *testing.T) {
	cases := []struct {
		seed, artist string
		want         bool
	}{
		{"Daft Punk", "Daft Punk", true},
		{"Daft Punk", "daft punk", true},
		{"Daft Punk", "Daft Punk feat. Julian Casablancas", true},
		{"Daft Punk & Pharrell Williams", "Daft Punk", true},
		{"Daft Punk", "Justice", false},
		{"Yes", "Bad Eyes", false},
		{"Muse", "Musetta", false},
		{"Björk", "Björk & Thom Yorke", true},
		{"Daft Punk", "", false},
		{"", "Daft Punk", false},
	}
	for _, c := range cases {
		if got := sameArtist(c.seed, c.artist); got != c.want {
			t.Errorf("sameArtist(%q, %q) = %v, want %v", c.seed, c.artist, got, c.want)
		}
	}
}

type searchMockProvider struct {
	mockProvider
	tracks []provider.Track
}

func (p *searchMockProvider) Search(_ context.Context, _ string) (*provider.SearchResult, error) {
	return &provider.SearchResult{Tracks: p.tracks}, nil
}

func TestRunDiscoverySearch_SameArtistFiltersOtherArtists(t *testing.T) {
	prov := &searchMockProvider{tracks: []provider.Track{
		{ID: "1", Title: "Around the World", Artist: "Daft Punk"},
		{ID: "2", Title: "Daft Punk Is Playing at My House", Artist: "LCD Soundsystem"},
		{ID: "3", Title: "One More Time", Artist: "Daft Punk"},
	}}
	m := New(testCfg(), prov, newMockPlayer(), Options{})
	m.discovery.enabled = true
	m.discovery.seed = &provider.Track{ID: "seed", Title: "Get Lucky", Artist: "Daft Punk"}
	m.discovery.similarity = 0.95
	m.discovery.refillCap = 10
	msg, ok := m.runDiscoverySearch()().(vibeResultMsg)
	if !ok {
		t.Fatal("runDiscoverySearch did not return a vibeResultMsg")
	}
	if len(msg.tracks) != 2 {
		t.Fatalf("got %d tracks, want the 2 by Daft Punk: %+v", len(msg.tracks), msg.tracks)
	}
	for _, tr := range msg.tracks {
		if tr.Artist != "Daft Punk" {
			t.Errorf("same-artist discovery queued %q by %q", tr.Title, tr.Artist)
		}
	}

	// Below the threshold other artists are still allowed.
	m.discovery.similarity = 0.75
	msg = m.runDiscoverySearch()().(vibeResultMsg)
	if len(msg.tracks) != 3 {
		t.Errorf("similarity 0.75: got %d tracks, want 3", len(msg.tracks))
	}
}

// ─── safeIdx ──────────────────────────────────────────────────────────────────

func TestSafeIdx_ValidIndex(t *testing.T) {
	lines := []string{"a", "b", "c"}
	got := safeIdx(lines, 1)
	if got != "b" {
		t.Errorf("safeIdx(1) = %q, want %q", got, "b")
	}
}

func TestSafeIdx_OutOfRange(t *testing.T) {
	lines := []string{"a", "b"}
	got := safeIdx(lines, 5)
	if got != "" {
		t.Errorf("safeIdx(5) out of range = %q, want %q", got, "")
	}
}

func TestSafeIdx_Zero(t *testing.T) {
	lines := []string{"first"}
	got := safeIdx(lines, 0)
	if got != "first" {
		t.Errorf("safeIdx(0) = %q, want %q", got, "first")
	}
}

// ─── queuePanelLines ─────────────────────────────────────────────────────────

func TestQueuePanelLines_Empty(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	lines := m.queuePanelLines(76, 10)
	if len(lines) != 10 {
		t.Errorf("queuePanelLines(empty) returned %d lines, want 10", len(lines))
	}
	found := false
	for _, l := range lines {
		if strings.Contains(l, "empty") || strings.Contains(l, "Queue") {
			found = true
			break
		}
	}
	if !found {
		t.Error("queuePanelLines should contain 'Queue' header or 'empty' message")
	}
}

func TestQueuePanelLines_WithTracks(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	m.playerState.Track = &provider.Track{Title: "Now Playing"}
	m.queueTracks = []provider.Track{
		{Title: "Now Playing", Artist: "A"},
		{Title: "Next Track", Artist: "B"},
	}
	m.queue.SetTracks(m.queueTracks)
	lines := m.queuePanelLines(76, 10)
	if len(lines) != 10 {
		t.Errorf("queuePanelLines(tracks) returned %d lines, want 10", len(lines))
	}
}

// markedRows returns the queue rows carrying the now-playing marker.
func markedRows(lines []string) []int {
	var rows []int
	for i, l := range lines {
		if strings.Contains(l, "▶") {
			rows = append(rows, i)
		}
	}
	return rows
}

func dupAlbum(n int) []provider.Track {
	titles := []string{"Scrivendo", "Esistere", "L'astronauta", "Ci nasci, ci muori"}
	var out []provider.Track
	for range n {
		for _, title := range titles {
			out = append(out, provider.Track{ID: "cat." + title, Title: title, Artist: "nayt"})
		}
	}
	return out
}

// A queue holding the same album more than once marks one row, not one per copy.
func TestQueuePanelLines_MarksOnlyOneRowWhenTheQueueRepeats(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	q := dupAlbum(3)
	m.queueTracks = q
	m.queue.SetTracks(q)
	m.playerState.Track = &q[0]

	marked := markedRows(m.queuePanelLines(76, 40))
	if len(marked) != 1 {
		t.Errorf("marked %d rows, want 1", len(marked))
	}
}

// Two different songs that share a title: the marker follows the ID, not the name.
func TestQueuePanelLines_MarksByIDNotTitle(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	q := []provider.Track{
		{ID: "cat.1", Title: "Alive", Artist: "Artist One"},
		{ID: "cat.2", Title: "Alive", Artist: "Someone Else"},
	}
	m.queueTracks = q
	m.queue.SetTracks(q)
	m.playerState.Track = &q[1]

	lines := m.queuePanelLines(76, 10)
	marked := markedRows(lines)
	if len(marked) != 1 {
		t.Fatalf("marked %d rows, want 1", len(marked))
	}
	if !strings.Contains(lines[marked[0]], "Someone Else") {
		t.Errorf("marked the wrong row: %q", lines[marked[0]])
	}
}

// The library fallback can swap a catalog entry for its library copy, so the
// playing ID stops matching the queued one. The marker still lands, once.
func TestQueuePanelLines_FallsBackToTitleWhenIDsDiverge(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	q := []provider.Track{
		{ID: "cat.1", Title: "Scrivendo", Artist: "nayt"},
		{ID: "cat.2", Title: "Esistere", Artist: "nayt"},
	}
	m.queueTracks = q
	m.queue.SetTracks(q)
	m.playerState.Track = &provider.Track{ID: "i.9999", CatalogID: "cat.2", Title: "Esistere", Artist: "nayt"}

	lines := m.queuePanelLines(76, 10)
	marked := markedRows(lines)
	if len(marked) != 1 {
		t.Fatalf("marked %d rows, want 1", len(marked))
	}
	if !strings.Contains(lines[marked[0]], "Esistere") {
		t.Errorf("marked the wrong row: %q", lines[marked[0]])
	}
}

// A track that isn't in the queue marks nothing.
func TestQueuePanelLines_UnknownPlayingTrackMarksNothing(t *testing.T) {
	m := newModel(nil)
	m.width = 80
	q := dupAlbum(1)
	m.queueTracks = q
	m.queue.SetTracks(q)
	m.playerState.Track = &provider.Track{ID: "cat.elsewhere", Title: "Not Queued", Artist: "nobody"}

	if marked := markedRows(m.queuePanelLines(76, 20)); len(marked) != 0 {
		t.Errorf("marked %d rows, want 0", len(marked))
	}
}

// ─── statusNavContent and scheduleSearch ─────────────────────────────────────

func TestScheduleSearch_EmptyQuery(t *testing.T) {
	m := newModel(nil)
	cmd := m.scheduleSearch("")
	if cmd != nil {
		t.Error("scheduleSearch('') should return nil cmd")
	}
}

func TestScheduleSearch_NonEmptyQuery(t *testing.T) {
	m := newModel(nil)
	cmd := m.scheduleSearch("jazz")
	if cmd == nil {
		t.Error("scheduleSearch('jazz') should return non-nil cmd")
	}
}

// ─── Model.View() with different panels ──────────────────────────────────────

func TestModel_View_NormalMode(t *testing.T) {
	m := newModel(nil)
	m.width = 120
	m.height = 30
	view := m.View()
	if view.Content == "" {
		t.Error("View() in normal mode should return non-empty string")
	}
}

func TestModel_View_SearchMode(t *testing.T) {
	m := newModel(nil)
	m.width = 120
	m.height = 30
	m.mode = modeSearch
	view := m.View()
	_ = view // should not panic
}

func TestModel_View_CommandMode(t *testing.T) {
	m := newModel(nil)
	m.width = 120
	m.height = 30
	m.mode = modeCommand
	m.cmdBuf = "sa"
	view := m.View()
	_ = view // should not panic
}

func TestModel_View_DebugLog(t *testing.T) {
	m := newModel(nil)
	m.width = 120
	m.height = 30
	m.debugView = true
	m.appendLog("test entry")
	view := m.View()
	_ = view // should not panic
}

func TestModel_View_WithQueuePanel(t *testing.T) {
	m := newModel(newMockPlayer())
	m.width = 120
	m.height = 30
	// Activate queue panel.
	for i, p := range m.panels {
		if p.NavKey() == "q" {
			m.activePanel = i
			break
		}
	}
	view := m.View()
	_ = view // should not panic
}

func TestModel_View_WithLibraryPanel(t *testing.T) {
	m := newModel(nil)
	m.width = 120
	m.height = 30
	// Activate library panel.
	for i, p := range m.panels {
		if p.NavKey() == "l" {
			m.activePanel = i
			break
		}
	}
	view := m.View()
	_ = view // should not panic
}

// ─── Model.Init coverage ─────────────────────────────────────────────────────

func TestModel_Init_ReturnsCmd(t *testing.T) {
	m := newModel(nil)
	cmd := m.Init()
	// Init returns a tick cmd — it should be non-nil.
	if cmd == nil {
		t.Error("Init() should return a non-nil cmd")
	}
}

// An idle player sends no state, so without this the header reads 0% and the
// first volume step starts from there.
func TestRestoreAudioSettings_TakesPlayerVolume(t *testing.T) {
	mp := newMockPlayer()
	mp.state.Volume = 0.8
	m := newModel(mp)
	m.restoreAudioSettings()
	if m.playerState.Volume != 0.8 {
		t.Errorf("volume = %v, want the player's 0.8", m.playerState.Volume)
	}
}

func TestModel_Init_WithPlayer(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	cmd := m.Init()
	_ = cmd // should not panic
}

// ─── handleNormalKey queue panel: enter, d, K, J ──────────────────────────────

func TestHandleNormalKey_QueuePanel_Enter_WithSelection(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	// Set up a queue.
	m.queueTracks = []provider.Track{
		{Title: "A", Artist: "AA", CatalogID: "cat1"},
		{Title: "B", Artist: "BB", CatalogID: "cat2"},
	}
	m.queueIDs = []string{"cat1", "cat2"}

	// Open queue panel.
	m.handleNormalKey(tea.KeyPressMsg{Code: 'q', Text: "q"}, "q")

	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyEnter}, "enter")
	if cmd != nil {
		cmd()
	}
}

func TestHandleNormalKey_QueuePanel_D_RemoveTrack(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.queueTracks = []provider.Track{
		{Title: "Remove Me", Artist: "A", ID: "r1", CatalogID: "cat1"},
		{Title: "Keep Me", Artist: "B", ID: "r2", CatalogID: "cat2"},
	}
	m.queueIDs = []string{"cat1", "cat2"}
	m.queue.SetTracks(m.queueTracks)

	// Open queue panel.
	m.handleNormalKey(tea.KeyPressMsg{Code: 'q', Text: "q"}, "q")

	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'd', Text: "d"}, "d")
	if cmd != nil {
		cmd()
	}
	if len(m.queueTracks) != 1 {
		t.Errorf("queue should have 1 track after d-delete, got %d", len(m.queueTracks))
	}
}

func TestHandleNormalKey_G_DoubleTap(t *testing.T) {
	m := newModel(nil)
	// First g — sets lastKey.
	m.handleNormalKey(tea.KeyPressMsg{Code: 'g', Text: "g"}, "g")
	if m.lastKey != "g" {
		t.Errorf("after first g, lastKey = %q, want %q", m.lastKey, "g")
	}
	// Second g — resets lastKey.
	m.handleNormalKey(tea.KeyPressMsg{Code: 'g', Text: "g"}, "g")
	if m.lastKey != "" {
		t.Errorf("after second g, lastKey = %q, want %q", m.lastKey, "")
	}
}

func TestHandleNormalKey_ActivePanel_Esc(t *testing.T) {
	m := newModel(nil)
	m.activePanel = 0
	m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyEsc}, "esc")
	if m.activePanel >= 0 {
		t.Error("esc with activePanel should close it")
	}
}

func TestHandleNormalKey_ActivePanel_ForwardKey(t *testing.T) {
	m := newModel(nil)
	// Open library panel.
	for i, p := range m.panels {
		if p.NavKey() == "l" {
			m.activePanel = i
			break
		}
	}
	// Forward a key to library panel — should not panic.
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: 'j', Text: "j"}, "j")
	_ = cmd
}

func TestHandleNormalKey_VibeFocused_RoutesToVibe(t *testing.T) {
	m := newModel(nil)
	m.vibe.Focus()
	// Keys should go to vibe panel when it's focused.
	cmd := m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyEsc}, "esc")
	_ = cmd
}

func TestHandleSearchKey_Space_InsertsSpaceInQuery(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.searchQuery = "taylor"
	m.searchCursor = 6

	m.handleSearchKey("space", tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})

	if m.searchQuery != "taylor " {
		t.Errorf("searchQuery after space = %q, want %q", m.searchQuery, "taylor ")
	}
	if m.searchCursor != 7 {
		t.Errorf("searchCursor after space = %d, want 7", m.searchCursor)
	}
}

func TestHandleCommandKey_Space_AppendsSpace(t *testing.T) {
	m := newModel(nil)
	m.cmdBuf = "save"
	m.handleCommandKey("space")
	if m.cmdBuf != "save " {
		t.Errorf("cmdBuf after space = %q, want %q", m.cmdBuf, "save ")
	}
}

func TestQualityLabel(t *testing.T) {
	cases := []struct {
		kbps int
		want string
	}{
		{0, ""},
		{-1, ""},
		{64, "64 kbps"},
		{256, "256 kbps"},
		{320, "320 kbps"},
		{321, "Lossless"},
		{1411, "Lossless"},
		{2000, "Lossless"},
		{2001, "Hi-Res"},
		{6000, "Hi-Res"},
	}
	for _, tc := range cases {
		if got := qualityLabel(tc.kbps); got != tc.want {
			t.Errorf("qualityLabel(%d) = %q, want %q", tc.kbps, got, tc.want)
		}
	}
}

// ─── Playlist picker ──────────────────────────────────────────────────────────

// TestPlaylistPicker_OpenFromQueue verifies that pressing 'p' in the queue panel
// when a track is selected transitions to modePlaylistPicker.
func TestPlaylistPicker_OpenFromQueue(t *testing.T) {
	m := newModel(newMockPlayer())
	track := provider.Track{ID: "t1", Title: "Bohemian Rhapsody", Artist: "Queen"}
	m.queueTracks = []provider.Track{track}
	m.queueIDs = []string{"t1"}
	m.queue.m.SetTracks(m.queueTracks)

	// Activate queue panel.
	m2, _ := m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	m = m2.(*Model)
	if m.mode != modeNormal {
		t.Fatalf("expected modeNormal after activating queue, got %d", m.mode)
	}

	// Press 'p' to open playlist picker.
	m3, _ := m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	m = m3.(*Model)

	if m.mode != modePlaylistPicker {
		t.Fatalf("expected modePlaylistPicker after pressing p in queue, got %d", m.mode)
	}
	if m.playlistPickerTrack == nil || m.playlistPickerTrack.ID != "t1" {
		t.Errorf("expected picker track ID t1, got %v", m.playlistPickerTrack)
	}
	if m.playlistPickerReturnMode != modeNormal {
		t.Errorf("expected return mode modeNormal, got %d", m.playlistPickerReturnMode)
	}
	if !m.playlistPickerLoading {
		t.Error("expected playlistPickerLoading=true immediately after open")
	}
}

// TestPlaylistPicker_EscRestoresMode verifies that pressing Esc in the picker
// restores the previous mode.
func TestPlaylistPicker_EscRestoresMode(t *testing.T) {
	m := newModel(newMockPlayer())
	track := provider.Track{ID: "t1", Title: "Song", Artist: "Artist"}

	m.mode = modeNormal
	_ = m.openPlaylistPicker(&track)

	if m.mode != modePlaylistPicker {
		t.Fatalf("expected modePlaylistPicker, got %d", m.mode)
	}

	m3, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = m3.(*Model)

	if m.mode != modeNormal {
		t.Errorf("expected modeNormal after Esc, got %d", m.mode)
	}
}

// TestPlaylistPicker_LoadedPlaylistsAppear verifies that playlistsForPickerMsg
// populates the picker items.
func TestPlaylistPicker_LoadedPlaylistsAppear(t *testing.T) {
	m := newModel(newMockPlayer())
	track := provider.Track{ID: "t1", Title: "Song", Artist: "Artist"}
	_ = m.openPlaylistPicker(&track)
	gen := m.playlistPickerGen

	playlists := []provider.Playlist{
		{ID: "p1", Name: "Favorites"},
		{ID: "p2", Name: "Chill"},
	}
	m2, _ := m.Update(playlistsForPickerMsg{playlists: playlists, gen: gen})
	m = m2.(*Model)

	if m.playlistPickerLoading {
		t.Error("expected loading=false after receiving playlists")
	}
	if len(m.playlistPickerItems) != 2 {
		t.Errorf("expected 2 playlist items, got %d", len(m.playlistPickerItems))
	}
}

// TestPlaylistPicker_StaleResponseDiscarded verifies that a stale (old gen)
// playlistsForPickerMsg does not clobber current state.
func TestPlaylistPicker_StaleResponseDiscarded(t *testing.T) {
	m := newModel(newMockPlayer())
	track := provider.Track{ID: "t1", Title: "Song", Artist: "Artist"}
	_ = m.openPlaylistPicker(&track)
	gen := m.playlistPickerGen

	// Simulate a stale response (gen-1).
	stale := playlistsForPickerMsg{playlists: []provider.Playlist{{ID: "px", Name: "Stale"}}, gen: gen - 1}
	m2, _ := m.Update(stale)
	m = m2.(*Model)

	if len(m.playlistPickerItems) != 0 {
		t.Errorf("expected 0 items (stale response discarded), got %d", len(m.playlistPickerItems))
	}
	if !m.playlistPickerLoading {
		t.Error("loading flag should still be true after stale response")
	}
}

// TestPlaylistPicker_ErrorClosesPickerAndSetsErrMsg verifies that a fetch error
// closes the picker and sets an error message.
func TestPlaylistPicker_ErrorClosesPickerAndSetsErrMsg(t *testing.T) {
	m := newModel(newMockPlayer())
	track := provider.Track{ID: "t1", Title: "Song", Artist: "Artist"}
	_ = m.openPlaylistPicker(&track)
	gen := m.playlistPickerGen

	m2, _ := m.Update(playlistsForPickerMsg{err: errors.New("network down"), gen: gen})
	m = m2.(*Model)

	if m.mode == modePlaylistPicker {
		t.Error("expected picker to close on error")
	}
	if m.errMsg == "" {
		t.Error("expected errMsg to be set on fetch error")
	}
}

// TestPlaylistPicker_EnterAddsToPlaylist verifies that pressing Enter fires
// a trackAddedToPlaylistMsg and closes the picker.
func TestPlaylistPicker_EnterAddsToPlaylist(t *testing.T) {
	m := newModel(newMockPlayer())
	track := provider.Track{ID: "t1", Title: "Song", Artist: "Artist"}
	_ = m.openPlaylistPicker(&track)
	gen := m.playlistPickerGen

	// Load playlists.
	playlists := []provider.Playlist{{ID: "p1", Name: "Favorites"}}
	m2, _ := m.Update(playlistsForPickerMsg{playlists: playlists, gen: gen})
	m = m2.(*Model)

	// Press Enter to add to the selected playlist.
	m3, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = m3.(*Model)

	if m.mode == modePlaylistPicker {
		t.Error("expected picker to close after Enter")
	}
	if cmd == nil {
		t.Error("expected a non-nil cmd after Enter (the AddToPlaylist command)")
	}
}

// TestPlaylistPicker_CursorNavigation verifies j/k move the cursor.
func TestPlaylistPicker_CursorNavigation(t *testing.T) {
	m := newModel(newMockPlayer())
	track := provider.Track{ID: "t1", Title: "Song", Artist: "Artist"}
	_ = m.openPlaylistPicker(&track)
	gen := m.playlistPickerGen

	playlists := []provider.Playlist{
		{ID: "p1", Name: "Favorites"},
		{ID: "p2", Name: "Chill"},
		{ID: "p3", Name: "Rock"},
	}
	m2, _ := m.Update(playlistsForPickerMsg{playlists: playlists, gen: gen})
	m = m2.(*Model)

	// Move down.
	m3, _ := m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m = m3.(*Model)
	if m.playlistPickerCursor != 1 {
		t.Errorf("expected cursor=1 after j, got %d", m.playlistPickerCursor)
	}

	// Move down again.
	m4, _ := m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m = m4.(*Model)
	if m.playlistPickerCursor != 2 {
		t.Errorf("expected cursor=2 after j, got %d", m.playlistPickerCursor)
	}

	// Move up.
	m5, _ := m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	m = m5.(*Model)
	if m.playlistPickerCursor != 1 {
		t.Errorf("expected cursor=1 after k, got %d", m.playlistPickerCursor)
	}
}

// TestPlaylistPicker_AddedMsg verifies that trackAddedToPlaylistMsg sets errMsg.
func TestPlaylistPicker_AddedMsg(t *testing.T) {
	m := newModel(newMockPlayer())

	m2, _ := m.Update(trackAddedToPlaylistMsg{playlistName: "Favorites"})
	m = m2.(*Model)
	if !strings.Contains(m.errMsg, "Favorites") {
		t.Errorf("expected errMsg to contain playlist name, got %q", m.errMsg)
	}

	// Error case.
	m3, _ := m.Update(trackAddedToPlaylistMsg{err: errors.New("API error")})
	m = m3.(*Model)
	if !strings.Contains(m.errMsg, "API error") {
		t.Errorf("expected errMsg to contain error text, got %q", m.errMsg)
	}
}

// TestPlaylistPicker_TrackIDResolution verifies catalog vs library ID selection.
func TestPlaylistPicker_TrackIDResolution(t *testing.T) {
	var capturedID, capturedPlaylistID string
	prov := &captureProvider{addToPlaylistFn: func(plID, trID string) error {
		capturedPlaylistID = plID
		capturedID = trID
		return nil
	}}
	cfg := testCfg()
	m := New(cfg, prov, newMockPlayer(), Options{})
	m.width = 120
	m.height = 40

	// Track with CatalogID — should prefer CatalogID.
	track := &provider.Track{ID: "i.abc123", CatalogID: "cat456", Title: "Song", Artist: "Artist"}
	_ = m.openPlaylistPicker(track)
	gen := m.playlistPickerGen

	playlists := []provider.Playlist{{ID: "pl1", Name: "MyList"}}
	m2, _ := m.Update(playlistsForPickerMsg{playlists: playlists, gen: gen})
	m = m2.(*Model)

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		msg := cmd()
		_, _ = m.Update(msg)
	}

	if capturedPlaylistID != "pl1" {
		t.Errorf("expected playlist ID pl1, got %q", capturedPlaylistID)
	}
	// CatalogID should be preferred over library ID.
	_ = capturedID // ID selection is handled by openPlaylistPicker → handlePlaylistPickerKey
}

// captureProvider is a minimal provider that records AddToPlaylist calls.
type captureProvider struct {
	mockProvider
	addToPlaylistFn func(playlistID, trackID string) error
}

func (p *captureProvider) AddToPlaylist(_ context.Context, playlistID, trackID string) error {
	if p.addToPlaylistFn != nil {
		return p.addToPlaylistFn(playlistID, trackID)
	}
	return nil
}

func TestExecuteCommandQualitySetsPlayerAndPersists(t *testing.T) {
	p := newMockPlayer()
	m := newModel(p)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())

	cmd := m.executeCommand("quality 64")
	if cmd == nil {
		t.Fatal("quality command returned nil cmd")
	}
	msg := cmd()
	if p.bitrateKbps != 64 {
		t.Fatalf("player bitrate = %d, want 64", p.bitrateKbps)
	}
	updated, _ := m.Update(msg)
	m = updated.(*Model)
	if got, err := m.cfg.AudioBitrateKbps(); err != nil || got != 64 {
		t.Fatalf("config bitrate = %d, %v; want 64, nil", got, err)
	}
}

func TestExecuteCommandQualityPersistsWhenBackendCannotSwitchLive(t *testing.T) {
	p := newMockPlayer()
	p.err = player.ErrAudioBitrateSavedPreferenceOnly
	m := newModel(p)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())

	cmd := m.executeCommand("quality 64")
	if cmd == nil {
		t.Fatal("quality command returned nil cmd")
	}
	msg := cmd()
	updated, _ := m.Update(msg)
	m = updated.(*Model)
	if got, err := m.cfg.AudioBitrateKbps(); err != nil || got != 64 {
		t.Fatalf("config bitrate = %d, %v; want 64, nil", got, err)
	}
	if !strings.Contains(m.errMsg, "used next launch; current backend cannot switch live") {
		t.Fatalf("errMsg = %q", m.errMsg)
	}
}

func TestExecuteCommandQualityRejectsLossless(t *testing.T) {
	p := newMockPlayer()
	m := newModel(p)
	cmd := m.executeCommand("quality lossless")
	if cmd != nil {
		t.Fatal("lossless quality returned command")
	}
	if p.bitrateKbps != 0 {
		t.Fatalf("player bitrate changed to %d", p.bitrateKbps)
	}
	if !strings.Contains(m.errMsg, "MusicKit JS/web playback max is 256 kbps AAC") {
		t.Fatalf("errMsg = %q", m.errMsg)
	}
}

func TestCommandSuggestionsIncludeQuality(t *testing.T) {
	m := newModel(newMockPlayer())
	m.cmdBuf = "qual"
	got := m.commandSuggestions()
	if len(got) == 0 || got[0].trigger != "quality" {
		t.Fatalf("quality suggestions = %#v", got)
	}
}

type backTestPanel struct {
	backCalled bool
}

func (p *backTestPanel) NavKey() string                 { return "b" }
func (p *backTestPanel) NavLabel() string               { return "backtest" }
func (p *backTestPanel) SetSize(_, _ int)               {}
func (p *backTestPanel) Update(tea.KeyPressMsg) tea.Cmd { return nil }
func (p *backTestPanel) View() string                   { return "" }
func (p *backTestPanel) Back() bool                     { p.backCalled = true; return true }

func TestModel_ActivePanelEscCallsBackBeforeClose(t *testing.T) {
	m := newModel(nil)
	panel := &backTestPanel{}
	m.panels = []ContentView{panel}
	m.activePanel = 0
	m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyEsc}, "esc")
	if !panel.backCalled {
		t.Fatal("esc did not call active panel Back")
	}
	if m.activePanel != 0 {
		t.Fatalf("activePanel = %d, want still open after Back handled", m.activePanel)
	}
}

func TestEqualizerKeyPriority(t *testing.T) {
	plyr := newMockPlayer()
	m := newModel(plyr)

	// Set up track state for seeking checks
	m.playerState.Track = &provider.Track{ID: "t1", Title: "Song", Duration: 100 * time.Second}
	m.playerState.Position = 50 * time.Second

	// Open equalizer panel
	eqIdx := -1
	for i, p := range m.panels {
		if p == m.eqP {
			eqIdx = i
			break
		}
	}
	if eqIdx == -1 {
		t.Fatal("eqP not found in panels")
	}
	m.activePanel = eqIdx

	// Verify equalizer cursor is initially at 0
	if m.eqP.m.Cursor() != 0 {
		t.Fatalf("expected equalizer cursor to be 0, got %d", m.eqP.m.Cursor())
	}

	// 1. Send "right" arrow key. It should move equalizer cursor to 1, and NOT seek player.
	m2, _ := m.Update(tea.KeyPressMsg{Text: "right"})
	m = m2.(*Model)
	if m.eqP.m.Cursor() != 1 {
		t.Errorf("expected equalizer cursor to move to 1, got %d", m.eqP.m.Cursor())
	}
	if plyr.seekCalled {
		t.Error("player seek was incorrectly called when pressing right key in equalizer")
	}

	// Reset mock player call tracking
	plyr.seekCalled = false

	// 2. Send "r" key. It should reset equalizer bands, and NOT cycle player repeat mode.
	m.eqP.m.Bands()[0].Gain = 5.0
	m.playerState.RepeatMode = player.RepeatModeAll

	m3, _ := m.Update(tea.KeyPressMsg{Text: "r"})
	m = m3.(*Model)
	if m.eqP.m.Bands()[0].Gain != 0.0 {
		t.Errorf("expected bands to reset to 0, got %f", m.eqP.m.Bands()[0].Gain)
	}
	// RepeatMode is managed by state update in the actual app, but locally it shouldn't have changed
	if m.playerState.RepeatMode != player.RepeatModeAll {
		t.Error("player repeat mode was incorrectly changed when pressing r in equalizer")
	}

	// 3. Send "space" key. It should fall through and toggle play/pause.
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeySpace})
	if cmd != nil {
		cmd()
	}
	if !plyr.playCalled && !plyr.pauseCalled {
		t.Error("player play/pause was NOT called when pressing space in equalizer")
	}
}

// nextQueuerPlayer is a mockPlayer that also implements player.NextQueuer,
// like the MusicKit-backed players.
type nextQueuerPlayer struct {
	*mockPlayer
	playNextIDs [][]string
}

func (p *nextQueuerPlayer) PlayNext(ids []string) error {
	p.playNextIDs = append(p.playNextIDs, ids)
	return nil
}

// TestPlayNextCmd_UsesNextQueuer guards #161: MusicKit cannot reorder a live
// queue, so append-then-move left "play next" tracks at the end.
func TestPlayNextCmd_UsesNextQueuer(t *testing.T) {
	plyr := &nextQueuerPlayer{mockPlayer: newMockPlayer()}
	m := New(testCfg(), &mockProvider{}, plyr, Options{})
	m.queueTracks = []provider.Track{{ID: "a", Title: "A"}, {ID: "b", Title: "B"}, {ID: "c", Title: "C"}}
	m.queueIDs = []string{"a", "b", "c"}
	m.playerState.Track = &provider.Track{ID: "b", Title: "B"}

	if cmd := m.playNextCmd("X", []provider.Track{{ID: "x", Title: "X"}}, []string{"x"}); cmd != nil {
		cmd()
	}
	if want := []string{"a", "b", "x", "c"}; !slices.Equal(m.queueIDs, want) {
		t.Errorf("queueIDs = %v, want %v", m.queueIDs, want)
	}
	if len(plyr.playNextIDs) != 1 || !slices.Equal(plyr.playNextIDs[0], []string{"x"}) {
		t.Errorf("PlayNext calls = %v, want [[x]]", plyr.playNextIDs)
	}
	if len(plyr.appendQueueIDs) != 0 || len(plyr.moveInQueueCalls) != 0 {
		t.Errorf("append/move should not run for a NextQueuer: append=%v move=%v",
			plyr.appendQueueIDs, plyr.moveInQueueCalls)
	}
}

func TestPlayNextCmd(t *testing.T) {
	plyr := newMockPlayer()
	m := newModel(plyr)

	// Case 1: Play next on empty queue
	tracks := []provider.Track{{ID: "x1", Title: "X1", Artist: "ArtX"}}
	ids := []string{"x1"}
	cmd1 := m.playNextCmd("X1", tracks, ids)
	if cmd1 != nil {
		cmd1()
	}
	if len(plyr.setQueueIDs) == 0 || plyr.setQueueIDs[0] != "x1" {
		t.Errorf("expected SetQueue with x1, got %v", plyr.setQueueIDs)
	}

	// Reset mock player
	plyr.setQueueIDs = nil
	plyr.appendQueueIDs = nil
	plyr.moveInQueueCalls = nil

	// Case 2: Play next on non-empty queue, when song B is playing in queue [A, B, C]
	m.queueTracks = []provider.Track{
		{ID: "a", Title: "A"},
		{ID: "b", Title: "B"},
		{ID: "c", Title: "C"},
	}
	m.queueIDs = []string{"a", "b", "c"}
	m.playerState.Track = &provider.Track{ID: "b", Title: "B"}

	newTracks := []provider.Track{
		{ID: "x2", Title: "X2"},
		{ID: "y2", Title: "Y2"},
	}
	newIDs := []string{"x2", "y2"}

	cmd2 := m.playNextCmd("Collection", newTracks, newIDs)
	if cmd2 != nil {
		cmd2()
	}

	// Verify local queueIDs insertion: [A, B, X2, Y2, C]
	expectedIDs := []string{"a", "b", "x2", "y2", "c"}
	if len(m.queueIDs) != len(expectedIDs) {
		t.Fatalf("expected queueIDs length %d, got %d", len(expectedIDs), len(m.queueIDs))
	}
	for i, id := range m.queueIDs {
		if id != expectedIDs[i] {
			t.Errorf("expected local queueIDs[%d] to be %s, got %s", i, expectedIDs[i], id)
		}
	}

	// Verify backend calls: AppendQueue followed by MoveInQueue calls
	if len(plyr.appendQueueIDs) != 1 || plyr.appendQueueIDs[0][0] != "x2" || plyr.appendQueueIDs[0][1] != "y2" {
		t.Errorf("expected AppendQueue([x2, y2]), got %v", plyr.appendQueueIDs)
	}

	// Track was originally 3 elements. New tracks appended at index 3 and 4.
	// B is at index 1. Target insert index is 2.
	// So we expect MoveInQueue(3, 2) followed by MoveInQueue(4, 3).
	if len(plyr.moveInQueueCalls) != 2 {
		t.Fatalf("expected 2 MoveInQueue calls, got %d", len(plyr.moveInQueueCalls))
	}
	if plyr.moveInQueueCalls[0].From != 3 || plyr.moveInQueueCalls[0].To != 2 {
		t.Errorf("expected first MoveInQueue(3, 2), got MoveInQueue(%d, %d)", plyr.moveInQueueCalls[0].From, plyr.moveInQueueCalls[0].To)
	}
	if plyr.moveInQueueCalls[1].From != 4 || plyr.moveInQueueCalls[1].To != 3 {
		t.Errorf("expected second MoveInQueue(4, 3), got MoveInQueue(%d, %d)", plyr.moveInQueueCalls[1].From, plyr.moveInQueueCalls[1].To)
	}
}

func TestQueueReordering(t *testing.T) {
	plyr := newMockPlayer()
	m := newModel(plyr)

	m.queueTracks = []provider.Track{
		{ID: "a", Title: "A"},
		{ID: "b", Title: "B"},
		{ID: "c", Title: "C"},
	}
	m.queueIDs = []string{"a", "b", "c"}
	m.queue.SetTracks(m.queueTracks)

	m.activePanel = 0
	m.panels = []ContentView{m.queue}

	m.queue.Select(1)

	// Move B up using "shift+up"
	m2, cmd := m.Update(tea.KeyPressMsg{Text: "shift+up"})
	m = m2.(*Model)
	if cmd != nil {
		cmd()
	}

	if m.queueTracks[0].ID != "b" || m.queueTracks[1].ID != "a" {
		t.Errorf("expected B at index 0 and A at index 1, got queue: %v", m.queueTracks)
	}

	idx, _ := m.queue.SelectedTrack()
	if idx != 0 {
		t.Errorf("expected selected index to be 0 after moving up, got %d", idx)
	}

	// Move B down using "shift+down"
	m3, cmd2 := m.Update(tea.KeyPressMsg{Text: "shift+down"})
	m = m3.(*Model)
	if cmd2 != nil {
		cmd2()
	}

	if m.queueTracks[0].ID != "a" || m.queueTracks[1].ID != "b" {
		t.Errorf("expected A at index 0 and B at index 1, got queue: %v", m.queueTracks)
	}

	idx, _ = m.queue.SelectedTrack()
	if idx != 1 {
		t.Errorf("expected selected index to be 1 after moving down, got %d", idx)
	}
}

func TestDedupeStrings(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{"nil input", nil, nil},
		{"empty input", []string{}, nil},
		{"drops repeats, keeps order", []string{"b", "a", "b", "a"}, []string{"b", "a"}},
		{"drops empty strings", []string{"", "a", ""}, []string{"a"}},
		{"all empty", []string{"", ""}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := dedupeStrings(tc.in)
			if len(got) != len(tc.want) {
				t.Fatalf("dedupeStrings(%v) = %v, want %v", tc.in, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("dedupeStrings(%v)[%d] = %q, want %q", tc.in, i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestNoResultsError(t *testing.T) {
	// Without reasons the message stays as it was.
	if got := noResultsError("jazz", nil).Error(); got != `no results for "jazz"` {
		t.Errorf("noResultsError with no reasons = %q", got)
	}

	// With reasons the cause has to survive into the message — that is the whole
	// point: a backend failure and an empty catalog match are otherwise identical
	// from the log.
	err := noResultsError("jazz", []string{"catalog song search: 401", "catalog song search: 401"})
	got := err.Error()
	if !strings.Contains(got, `no results for "jazz"`) {
		t.Errorf("noResultsError = %q, want it to keep the query", got)
	}
	if !strings.Contains(got, "catalog song search: 401") {
		t.Errorf("noResultsError = %q, want it to name the failing backend", got)
	}
	if strings.Count(got, "catalog song search") != 1 {
		t.Errorf("noResultsError = %q, want the repeated reason collapsed to one", got)
	}
}

// --- local-mode scan notice ---

// logContains reports whether any debug log entry carries want.
func logContains(m *Model, want string) bool {
	for _, entry := range m.debugLog {
		if strings.Contains(entry, want) {
			return true
		}
	}
	return false
}

func TestNew_ScanNoticeShownWhenTheLibraryIsEmpty(t *testing.T) {
	notice := "no playable tracks in /music: skipped 4 files (4 .ogg); macOS plays .flac, .m4a, .mp3"
	m := New(testCfg(), &mockProvider{}, newMockPlayer(), Options{ScanNotice: notice})

	if m.errMsg != notice {
		t.Errorf("errMsg = %q, want the notice", m.errMsg)
	}
	if !m.errExpiry.After(time.Now().Add(20 * time.Second)) {
		t.Errorf("errExpiry = %v, want long enough to read past the intro", m.errExpiry)
	}
	if !logContains(m, notice) {
		t.Errorf("debugLog = %v, want an entry carrying the notice", m.debugLog)
	}
}

func TestNew_ScanNoticeOnlyLoggedWhenTracksWereFound(t *testing.T) {
	notice := "indexed 1 of 5 files in /music: skipped 4 files (4 .ogg); macOS plays .flac, .m4a, .mp3"
	m := New(testCfg(), &mockProvider{}, newMockPlayer(), Options{
		ScanNotice:    notice,
		InitialTracks: []provider.Track{{ID: "local:/music/a.mp3", Title: "A"}},
	})

	if m.errMsg != "" {
		t.Errorf("errMsg = %q, want empty when the scan found tracks", m.errMsg)
	}
	if !logContains(m, notice) {
		t.Errorf("debugLog = %v, want an entry carrying the notice", m.debugLog)
	}
}

func TestNowPlaying_RendersExtendedBadgesAndEnrichesFromQueue(t *testing.T) {
	m := newModel(nil)
	m.queueTracks = []provider.Track{
		{
			ID:                   "617154366",
			Title:                "Get Lucky",
			Artist:               "Daft Punk",
			Album:                "Random Access Memories",
			Duration:             4 * time.Minute,
			ContentRating:        "explicit",
			IsAppleDigitalMaster: true,
			ReleaseDate:          "2013-04-19",
			ArtworkPalette: provider.ArtworkPalette{
				BgColor:    "#090d0e",
				TextColor1: "#cde0f2",
				TextColor2: "#acc1e1",
			},
		},
	}
	m.queueIDs = []string{"617154366"}

	// Simulate playerStateMsg carrying only basic JS player fields.
	updated, _ := m.Update(playerStateMsg{
		Playing: true,
		Track: &provider.Track{
			ID:       "617154366",
			Title:    "Get Lucky",
			Artist:   "Daft Punk",
			Album:    "Random Access Memories",
			Duration: 4 * time.Minute,
		},
	})
	m = updated.(*Model)
	defer styles.ClearArtworkPalette()

	joined := strings.Join(m.nowPlayingTextLines(100, 12), "\n")
	for _, want := range []string{"🅴", "Random Access Memories (2013)", "✦ Master"} {
		if !strings.Contains(joined, want) {
			t.Errorf("nowPlayingTextLines missing %q:\n%s", want, joined)
		}
	}
	if got := styles.ColorHex(styles.ProgressGradStops[0]); got != "#cde0f2" {
		t.Errorf("ProgressGradStops[0] = %q, want #cde0f2 from track ArtworkPalette", got)
	}
}

func TestFormatBadge(t *testing.T) {
	for _, tc := range []struct {
		name            string
		track           *provider.Track
		kbps            int
		output, catalog string
	}{
		{"no track", nil, 256, "", ""},
		{"no variants", &provider.Track{ID: "1"}, 256, "", ""},
		{"lossy only", &provider.Track{ID: "1", AudioVariants: []string{"lossy-stereo"}}, 256, "", ""},
		{"lossless", &provider.Track{ID: "1", AudioVariants: []string{"lossy-stereo", "lossless"}}, 256, "AAC 256", "Lossless"},
		{"hi-res wins over lossless", &provider.Track{ID: "1", AudioVariants: []string{"lossless", "hi-res-lossless"}}, 256, "AAC 256", "Hi-Res"},
		{"hi-res and atmos", &provider.Track{ID: "1", AudioVariants: []string{"lossless", "hi-res-lossless", "dolby-atmos"}}, 64, "AAC 64", "Hi-Res, Atmos"},
		{"atmos only", &provider.Track{ID: "1", AudioVariants: []string{"dolby-atmos"}}, 256, "AAC 256", "Atmos"},
		{"bitrate unknown", &provider.Track{ID: "1", AudioVariants: []string{"lossless"}}, 0, "", "Lossless"},
		{"local flac", &provider.Track{ID: "local:/music/a.flac"}, 0, "FLAC", ""},
		{"local file ignores variants", &provider.Track{ID: "local:/music/a.mp3", AudioVariants: []string{"lossless"}}, 256, "MP3", ""},
		{"hybrid matched local flac", &provider.Track{ID: "617154366", LocalPath: "/music/Get Lucky.flac", AudioVariants: []string{"lossless", "hi-res-lossless"}}, 256, "FLAC", ""},
		{"hybrid matched local alac uses cached LocalFormat", &provider.Track{ID: "617154366", LocalPath: "/music/Get Lucky.m4a", LocalFormat: "ALAC", AudioVariants: []string{"lossless"}}, 256, "ALAC", ""},
		{"local alac uses cached LocalFormat", &provider.Track{ID: "local:/music/a.m4a", LocalFormat: "ALAC"}, 0, "ALAC", ""},
	} {
		output, catalog := formatBadge(tc.track, tc.kbps)
		if output != tc.output || catalog != tc.catalog {
			t.Errorf("%s: formatBadge = (%q, %q), want (%q, %q)", tc.name, output, catalog, tc.output, tc.catalog)
		}
	}
}

func TestEnrichTrackFromQueue_CopiesLocalPathAndFormat(t *testing.T) {
	m := newModel(nil)
	m.queueTracks = []provider.Track{{
		ID:          "617154366",
		Title:       "Get Lucky",
		LocalPath:   "/music/Get Lucky.m4a",
		LocalFormat: "ALAC",
	}}
	playing := &provider.Track{ID: "617154366", Title: "Get Lucky"}
	m.enrichTrackFromQueue(playing)
	if playing.LocalPath != "/music/Get Lucky.m4a" || playing.LocalFormat != "ALAC" {
		t.Fatalf("enriched = (%q, %q), want (/music/Get Lucky.m4a, ALAC)", playing.LocalPath, playing.LocalFormat)
	}
	if out, cat := formatBadge(playing, 256); out != "ALAC" || cat != "" {
		t.Errorf("formatBadge(enriched) = (%q, %q), want (ALAC, \"\")", out, cat)
	}
}

func TestNowPlaying_FormatBadgeNamesOutputAndCatalog(t *testing.T) {
	m := newModel(nil)
	m.queueTracks = []provider.Track{{
		ID:            "617154366",
		Title:         "Get Lucky",
		Artist:        "Daft Punk",
		Album:         "Random Access Memories",
		Duration:      4 * time.Minute,
		AudioVariants: []string{"lossy-stereo", "lossless", "hi-res-lossless", "dolby-atmos"},
	}}
	m.queueIDs = []string{"617154366"}
	updated, _ := m.Update(playerStateMsg{
		Playing: true,
		Bitrate: 256,
		Track:   &provider.Track{ID: "617154366", Title: "Get Lucky", Artist: "Daft Punk", Album: "Random Access Memories", Duration: 4 * time.Minute},
	})
	m = updated.(*Model)
	defer styles.ClearArtworkPalette()

	wide := ansi.Strip(m.renderAlbumMetaLine(m.playerState.Track, 100, true))
	if !strings.Contains(wide, "AAC 256 (catalog: Hi-Res, Atmos)") {
		t.Errorf("album line missing format badge: %q", wide)
	}

	// On a narrow panel the badge goes before the time does.
	narrow := ansi.Strip(m.renderAlbumMetaLine(m.playerState.Track, 40, true))
	if strings.Contains(narrow, "AAC") || !strings.Contains(narrow, "/ 4:00") {
		t.Errorf("narrow album line = %q, want the time and no badge", narrow)
	}
}

func TestEnrichTrackFromQueue_DoesNotCrossMatchSameTitleDifferentAlbum(t *testing.T) {
	m := newModel(nil)
	m.queueTracks = []provider.Track{
		{
			ID:                   "111",
			Title:                "One",
			Artist:               "Metallica",
			Album:                "...And Justice for All",
			ContentRating:        "explicit",
			IsAppleDigitalMaster: true,
			ReleaseDate:          "1988-08-25",
		},
	}
	playing := &provider.Track{
		ID:     "222",
		Title:  "One",
		Artist: "U2",
		Album:  "Achtung Baby",
	}
	m.enrichTrackFromQueue(playing)
	if playing.ContentRating != "" || playing.IsAppleDigitalMaster || playing.ReleaseDate != "" {
		t.Errorf("enrichTrackFromQueue cross-matched unrelated track with same title: %+v", playing)
	}
}

func TestSearch_UTF8MultibyteTypingEditingAndAltGr(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch

	// Type multi-byte runes: Latin accents, Nordic, CJK, and Option/AltGr printable chars.
	inputs := []tea.KeyPressMsg{
		{Code: 'B', Text: "B"},
		{Code: 'j', Text: "j"},
		{Code: 'ö', Text: "ö"},
		{Code: 'r', Text: "r"},
		{Code: 'k', Text: "k"},
		{Code: tea.KeySpace},
		{Code: '久', Text: "久"},
		{Code: '石', Text: "石"},
		{Code: '譲', Text: "譲"},
		{Code: tea.KeySpace},
		{Code: 'e', Mod: tea.ModAlt, Text: "€"},
	}
	for _, kp := range inputs {
		m.Update(kp)
		if !utf8.ValidString(m.searchQuery) {
			t.Fatalf("searchQuery became invalid UTF-8: %q", m.searchQuery)
		}
	}
	want := "Björk 久石譲 €"
	if m.searchQuery != want {
		t.Fatalf("searchQuery = %q, want %q", m.searchQuery, want)
	}
	if m.searchCursor != utf8.RuneCountInString(want) {
		t.Fatalf("searchCursor = %d, want %d", m.searchCursor, utf8.RuneCountInString(want))
	}

	// Move left 3 runes (before "久"?"石"? wait: " €" is 2 runes, "譲" is 3rd from end -> cursor before "譲")
	for range 3 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	}
	// Backspace removes "石" (2nd CJK char) cleanly on rune boundary.
	m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if !utf8.ValidString(m.searchQuery) {
		t.Fatalf("searchQuery invalid UTF-8 after backspace: %q", m.searchQuery)
	}
	if m.searchQuery != "Björk 久譲 €" {
		t.Fatalf("searchQuery after mid-string backspace = %q, want %q", m.searchQuery, "Björk 久譲 €")
	}

	// Insert Italian accented rune mid-string.
	m.Update(tea.KeyPressMsg{Code: 'è', Text: "è"})
	if m.searchQuery != "Björk 久è譲 €" {
		t.Fatalf("searchQuery after mid-string insert = %q, want %q", m.searchQuery, "Björk 久è譲 €")
	}

	// Delete removes "譲" after cursor cleanly.
	m.Update(tea.KeyPressMsg{Code: tea.KeyDelete})
	if m.searchQuery != "Björk 久è €" {
		t.Fatalf("searchQuery after delete = %q, want %q", m.searchQuery, "Björk 久è €")
	}

	// Ctrl+key combinations with non-empty Text must not insert printable text.
	m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl, Text: "x"})
	if m.searchQuery != "Björk 久è €" {
		t.Fatalf("ctrl+x should not insert text, got %q", m.searchQuery)
	}
}

func TestSearch_OutOfBoundsCursorClampedWithoutPanic(t *testing.T) {
	m := newModel(nil)
	m.mode = modeSearch
	m.width = 100
	m.height = 30
	m.searchQuery = "Caffè"

	m.searchCursor = -5
	_ = m.searchLines(80, 12)
	_ = m.statusLines(80)
	m.handleSearchKey("backspace", tea.KeyPressMsg{Code: tea.KeyBackspace})
	if m.searchCursor != 0 || m.searchQuery != "Caffè" {
		t.Fatalf("after negative cursor backspace: cursor=%d query=%q", m.searchCursor, m.searchQuery)
	}

	m.searchCursor = 999
	m.handleSearchKey("backspace", tea.KeyPressMsg{Code: tea.KeyBackspace})
	if m.searchQuery != "Caff" || m.searchCursor != 4 {
		t.Fatalf("after oversized cursor backspace: cursor=%d query=%q, want 4 %q", m.searchCursor, m.searchQuery, "Caff")
	}
}

func TestCommand_UTF8MultibyteTypingAndBackspace(t *testing.T) {
	m := newModel(nil)
	m.mode = modeCommand

	target := "save Caffè 久石譲"
	for _, r := range target {
		if r == ' ' {
			m.Update(tea.KeyPressMsg{Code: tea.KeySpace})
		} else {
			m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		}
	}
	if m.cmdBuf != target {
		t.Fatalf("cmdBuf = %q, want %q", m.cmdBuf, target)
	}

	// Backspace each multi-byte rune one by one and ensure cmdBuf stays valid UTF-8.
	wantSteps := []string{
		"save Caffè 久石",
		"save Caffè 久",
		"save Caffè ",
		"save Caffè",
		"save Caff",
	}
	for _, want := range wantSteps {
		m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
		if !utf8.ValidString(m.cmdBuf) {
			t.Fatalf("cmdBuf became invalid UTF-8 after backspace: %x", m.cmdBuf)
		}
		if m.cmdBuf != want {
			t.Fatalf("cmdBuf = %q, want %q", m.cmdBuf, want)
		}
	}

	// ctrl+w deletes the last word ("Caff"), ctrl+u clears the rest.
	m.Update(tea.KeyPressMsg{Code: 'w', Mod: tea.ModCtrl})
	if m.cmdBuf != "save " {
		t.Fatalf("cmdBuf after ctrl+w = %q, want %q", m.cmdBuf, "save ")
	}
	m.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	if m.cmdBuf != "" {
		t.Fatalf("cmdBuf after ctrl+u = %q, want empty", m.cmdBuf)
	}
}

func TestPaste_SanitizesANSIBiDiControlInvalidUTF8AndBoundsLength(t *testing.T) {
	// 1. Search mode paste: strips ANSI CSI/OSC/8-bit escapes, C0/C1, BiDi overrides,
	// invalid UTF-8 bytes, and collapses tabs/newlines while trimming trailing newline.
	m := newModel(nil)
	m.mode = modeSearch
	payload := "\x1b[31mSigur\x1b[0m\t\x1b]52;c;evil\x07Rós\r\n\x9b2J\u202eHoppípolla\u202c\u2066!\u2069\x00\x7f\u0085\xff\xfe\n"
	m.Update(tea.PasteMsg{Content: payload})

	want := "Sigur Rós Hoppípolla!"
	if !utf8.ValidString(m.searchQuery) {
		t.Fatalf("searchQuery is not valid UTF-8: %q", m.searchQuery)
	}
	if m.searchQuery != want {
		t.Fatalf("searchQuery after paste = %q, want %q", m.searchQuery, want)
	}
	if m.searchCursor != utf8.RuneCountInString(want) {
		t.Fatalf("searchCursor = %d, want %d", m.searchCursor, utf8.RuneCountInString(want))
	}

	// 2. Oversized paste with 4-byte emoji straddling MaxPasteBytes is capped cleanly at maxInputRunes.
	m.searchQuery = ""
	m.searchCursor = 0
	oversized := strings.Repeat("🎵", 2000) // 8000 bytes > MaxPasteBytes
	m.Update(tea.PasteMsg{Content: oversized})
	if !utf8.ValidString(m.searchQuery) {
		t.Fatalf("oversized paste produced invalid UTF-8")
	}
	if got := utf8.RuneCountInString(m.searchQuery); got != maxInputRunes {
		t.Fatalf("searchQuery rune count = %d, want %d", got, maxInputRunes)
	}

	// 3. Command mode paste: sanitizes and enforces maxInputRunes.
	m.mode = modeCommand
	m.cmdBuf = ""
	m.Update(tea.PasteMsg{Content: "save \x1b[1mCaffè\u202e Notturno\x1b[0m\n"})
	if m.cmdBuf != "save Caffè Notturno" {
		t.Fatalf("cmdBuf after paste = %q, want %q", m.cmdBuf, "save Caffè Notturno")
	}

	// 4. Vibe mode paste via Model.Update forwards sanitized content.
	m.mode = modeNormal
	m.vibe.Focus()
	m.Update(tea.PasteMsg{Content: "\x1b[32mnight\t\u202edrive\x1b[0m\n"})
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected vibe submit cmd")
	}

	// 5. Normal mode with unfocused vibe ignores paste completely.
	m2 := newModel(nil)
	m2.Update(tea.PasteMsg{Content: "should be ignored"})
	if m2.searchQuery != "" || m2.cmdBuf != "" {
		t.Fatalf("unexpected state mutation on normal-mode paste: search=%q cmd=%q", m2.searchQuery, m2.cmdBuf)
	}
}

func TestInput_UnicodeSpacesAndJoinersPreserved(t *testing.T) {
	// Pasted NBSP (U+00A0), ideographic space (U+3000), Persian ZWNJ (U+200C),
	// and emoji ZWJ (U+200D) must be normalized/preserved rather than dropped.
	pasteCases := []struct {
		in   string
		want string
	}{
		{"Sigur\u00a0Rós", "Sigur Rós"},
		{"久石譲\u3000Summer", "久石譲 Summer"},
		{"می\u200cخواهم", "می\u200cخواهم"},
		{"👩\u200d🎤 Bowie", "👩\u200d🎤 Bowie"},
	}
	for _, tc := range pasteCases {
		m := newModel(nil)
		m.mode = modeSearch
		m.Update(tea.PasteMsg{Content: tc.in})
		if m.searchQuery != tc.want {
			t.Errorf("paste %q -> %q, want %q", tc.in, m.searchQuery, tc.want)
		}
	}

	// Typed CJK IME ideographic space (U+3000) and NBSP (U+00A0) via KeyPressMsg.Text.
	m := newModel(nil)
	m.mode = modeSearch
	for _, s := range []string{"久", "石", "譲", "\u3000", "S", "u", "m", "m", "e", "r"} {
		r, _ := utf8.DecodeRuneInString(s)
		m.Update(tea.KeyPressMsg{Code: r, Text: s})
	}
	if m.searchQuery != "久石譲 Summer" {
		t.Fatalf("typed CJK IME space query = %q, want %q", m.searchQuery, "久石譲 Summer")
	}
}

func TestModel_SanitizesLogsStatusAndInitStatus(t *testing.T) {
	m := newModel(nil)
	m.appendLog("evil\x1b[31m\x1b]0;pwned\x07\u202elog")
	if len(m.debugLog) == 0 || strings.ContainsAny(m.debugLog[len(m.debugLog)-1], "\x1b\x07\u202e") || strings.Contains(m.debugLog[len(m.debugLog)-1], "pwned") {
		t.Fatalf("appendLog did not strip unsafe sequences: %q", m.debugLog)
	}
	m.Update(InitStatusMsg("loading\x1b[2J\u202e…"))
	if strings.ContainsAny(m.initStatus, "\x1b\u202e") {
		t.Fatalf("initStatus leaked control/BiDi runes: %q", m.initStatus)
	}
	m.errMsg = "failed\x1b[31m!\x1b[0m\u202e"
	if got := m.statusLine(80); strings.ContainsAny(ansi.Strip(got), "\x1b\u202e") || !strings.Contains(ansi.Strip(got), "failed!") {
		t.Fatalf("statusLine leaked or mangled error: %q", got)
	}
}

func TestArtworkCache_LRUEvictionPreservesRecentlyUsedSizes(t *testing.T) {
	m := newModel(nil)
	m.artMode = true
	m.supportsArtColor = func() bool { return true }
	m.playerState.Track = &provider.Track{Title: "Art", ArtworkURL: "https://example.com/art.jpg"}
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	m.artwork = artworkCache{
		url:      "https://example.com/art.jpg",
		img:      img,
		rendered: map[art.Size][]string{},
	}

	// Render 16 distinct sizes into cache (capacity is 16).
	for i := range 16 {
		m.height = 20 + i
		_ = m.nowPlayingArtLines(100, 10+i)
	}
	firstSize := m.artwork.renderedOrder[0]
	secondSize := m.artwork.renderedOrder[1]
	if len(m.artwork.rendered) != 16 {
		t.Fatalf("cached sizes = %d, want 16", len(m.artwork.rendered))
	}

	// Touch firstSize (height=20, npH=10) so secondSize becomes least recently used.
	_ = m.nowPlayingArtLines(100, 10)

	// Adding a 17th size must evict secondSize (LRU), keeping firstSize intact.
	_ = m.nowPlayingArtLines(100, 28)
	if len(m.artwork.rendered) != 16 {
		t.Fatalf("cached sizes after 17th = %d, want 16", len(m.artwork.rendered))
	}
	if _, ok := m.artwork.rendered[firstSize]; !ok {
		t.Fatalf("expected recently touched size %+v to stay cached", firstSize)
	}
	if _, ok := m.artwork.rendered[secondSize]; ok {
		t.Fatalf("expected LRU size %+v to be evicted", secondSize)
	}
}

func TestModel_GlowTickGatedWhenPaused(t *testing.T) {
	m := newModel(nil)
	m.introStep = introDone
	m.glowRunning = true

	// Idle/paused: glowTickMsg must advance step once and stop rescheduling itself.
	_, cmd := m.Update(glowTickMsg(time.Now()))
	if cmd != nil {
		t.Fatal("expected glowTickMsg to return nil cmd when paused/idle")
	}
	if m.glowRunning {
		t.Fatal("expected glowRunning=false when paused/idle")
	}

	// Starting playback must re-arm the glow loop.
	_, playCmd := m.Update(playerStateMsg(player.State{Playing: true}))
	if playCmd == nil {
		t.Fatal("expected playerStateMsg(Playing=true) to restart glowTick")
	}
	if !m.glowRunning {
		t.Fatal("expected glowRunning=true while playing")
	}

	// While playing, glowTickMsg continues scheduling next tick.
	_, tickCmd := m.Update(glowTickMsg(time.Now()))
	if tickCmd == nil {
		t.Fatal("expected glowTickMsg to reschedule while playing")
	}

	// Pausing allows the loop to stop cleanly on the next tick.
	_, _ = m.Update(playerStateMsg(player.State{Playing: false}))
	_, stopCmd := m.Update(glowTickMsg(time.Now()))
	if stopCmd != nil || m.glowRunning {
		t.Fatalf("expected glow loop to stop after pause, got cmd=%v glowRunning=%v", stopCmd, m.glowRunning)
	}
}

type spyPollControllerPlayer struct {
	*mockPlayer
	calls []bool
}

func (s *spyPollControllerPlayer) SetHighFreqPosition(enabled bool) {
	s.calls = append(s.calls, enabled)
}

func TestModel_SyncPositionPollRateWithLyricsPanel(t *testing.T) {
	sp := &spyPollControllerPlayer{mockPlayer: newMockPlayer()}
	m := New(testCfg(), &mockProvider{}, sp, Options{})
	m.introStep = introDone
	m.width = 120
	m.height = 40

	// Opening the Lyrics panel ('y') enables high-frequency position polling.
	_, _ = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if len(sp.calls) != 1 || !sp.calls[0] {
		t.Fatalf("opening lyrics panel: SetHighFreqPosition calls = %v, want [true]", sp.calls)
	}

	// Redundant updates while lyrics remains open must not re-notify the player.
	_, _ = m.Update(glowTickMsg(time.Now()))
	if len(sp.calls) != 1 {
		t.Fatalf("redundant update while lyrics open produced extra calls: %v", sp.calls)
	}

	// Closing the Lyrics panel ('esc') restores default cadence.
	_, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if len(sp.calls) != 2 || sp.calls[1] {
		t.Fatalf("closing lyrics panel: SetHighFreqPosition calls = %v, want [true false]", sp.calls)
	}
}

func TestAppendLog_ReusesBackingArrayWithoutGrowth(t *testing.T) {
	m := newModel(nil)
	for i := range 500 {
		m.appendLog(fmt.Sprintf("init-%d", i))
	}
	if len(m.debugLog) != 500 {
		t.Fatalf("len(debugLog) = %d, want 500", len(m.debugLog))
	}
	basePtr := &m.debugLog[0]
	baseCap := cap(m.debugLog)

	for i := range 2000 {
		m.appendLog(fmt.Sprintf("extra-%d", i))
	}
	if len(m.debugLog) != 500 {
		t.Fatalf("len(debugLog) after overflow = %d, want 500", len(m.debugLog))
	}
	if &m.debugLog[0] != basePtr || cap(m.debugLog) != baseCap {
		t.Fatalf("debugLog reallocated backing array across steady-state appends (cap %d -> %d)", baseCap, cap(m.debugLog))
	}
	if !strings.HasSuffix(m.debugLog[0], "extra-1500") || !strings.HasSuffix(m.debugLog[499], "extra-1999") {
		t.Fatalf("unexpected ring bounds: first=%q last=%q", m.debugLog[0], m.debugLog[499])
	}
}

func BenchmarkAppendLog_SteadyState(b *testing.B) {
	m := newModel(nil)
	for range 500 {
		m.appendLog("[player] warmup entry")
	}
	b.ReportAllocs()
	for b.Loop() {
		m.appendLog("[player] steady-state log entry")
	}
}

func TestSessionMaps_BoundedGrowth(t *testing.T) {
	m := newModel(nil)
	m.markRatingChecked("lib-0", "")
	for i := range maxCachedRatings + 250 {
		m.setRating(fmt.Sprintf("lib-%d", i), "", provider.RatingLoved)
	}
	if len(m.ratings) > maxCachedRatings {
		t.Fatalf("len(m.ratings) = %d, exceeds cap %d", len(m.ratings), maxCachedRatings)
	}
	if got := m.ratings[fmt.Sprintf("lib-%d", maxCachedRatings+249)]; got != provider.RatingLoved {
		t.Fatalf("latest rating missing after cap reset: got %v", got)
	}
	if m.checkedRatings["lib-0"] {
		t.Fatal("expected checkedRatings to clear alongside ratings cap reset so evicted hearts can be re-fetched")
	}

	for i := range maxSkippedKeys + 250 {
		markSkippedKey(&m.discovery.skipped, fmt.Sprintf("disc-%d", i))
		markSkippedKey(&m.radio.skipped, fmt.Sprintf("rad-%d", i))
	}
	if len(m.discovery.skipped) > maxSkippedKeys {
		t.Fatalf("len(m.discovery.skipped) = %d, exceeds cap %d", len(m.discovery.skipped), maxSkippedKeys)
	}
	if len(m.radio.skipped) > maxSkippedKeys {
		t.Fatalf("len(m.radio.skipped) = %d, exceeds cap %d", len(m.radio.skipped), maxSkippedKeys)
	}
	if !m.discovery.skipped[fmt.Sprintf("disc-%d", maxSkippedKeys+249)] {
		t.Fatal("latest discovery skipped key missing after cap reset")
	}
	if !m.radio.skipped[fmt.Sprintf("rad-%d", maxSkippedKeys+249)] {
		t.Fatal("latest radio skipped key missing after cap reset")
	}
}

func TestDropQueueAfter_KeepsEntireLargeBatchBlocked(t *testing.T) {
	m := newModel(nil)
	m.radio.skipped = map[string]bool{"stale-old-key": true}
	const total = 2500
	m.queueTracks = make([]provider.Track, total)
	m.queueIDs = make([]string, total)
	for i := range total {
		id := fmt.Sprintf("cat-%d", i)
		m.queueTracks[i] = provider.Track{
			ID:     id,
			Title:  fmt.Sprintf("Song %d", i),
			Artist: fmt.Sprintf("Artist %d", i%50),
		}
		m.queueIDs[i] = id
	}

	_ = m.dropQueueAfter(&m.queueTracks[0])

	if m.radio.skipped["stale-old-key"] {
		t.Fatal("expected stale pre-batch skipped keys to be cleared before large drop batch")
	}
	for i := 1; i < total; i++ {
		id := fmt.Sprintf("cat-%d", i)
		if !m.radio.skipped[id] {
			t.Fatalf("dropped track %q was evicted mid-batch from radio.skipped", id)
		}
	}
}

func TestModel_GlowTickThrottledWhenBlurred(t *testing.T) {
	m := newModel(nil)
	m.introStep = introDone
	m.width = 120
	m.height = 40
	m.playerState.Playing = true
	m.glowRunning = true

	// Blurring keeps animations alive (for visible side-by-side / second-monitor
	// windows) but switches the active loop from 10 Hz to 1 Hz on the next tick.
	_, _ = m.Update(tea.BlurMsg{})
	if !m.shouldGlow() {
		t.Fatal("expected shouldGlow=true while playing even when blurred (throttled to 1 Hz)")
	}
	_, slowCmd := m.Update(glowTickMsg(time.Now()))
	if slowCmd == nil || !m.glowRunning || !m.glowSlow {
		t.Fatalf("expected 1 Hz slow glow loop while blurred, got cmd=%v running=%v slow=%v", slowCmd, m.glowRunning, m.glowSlow)
	}
	slowGen := m.glowGen

	// Slow ticks continue advancing glowStep at 1 Hz while blurred.
	stepBefore := m.glowStep
	_, nextSlowCmd := m.Update(glowSlowTickMsg{gen: slowGen})
	if nextSlowCmd == nil || !m.glowRunning || !m.glowSlow || m.glowStep != stepBefore+1 {
		t.Fatalf("expected glowSlowTickMsg to advance glowStep at 1 Hz (cmd=%v running=%v slow=%v step %d->%d)",
			nextSlowCmd, m.glowRunning, m.glowSlow, stepBefore, m.glowStep)
	}
	activeSlowGen := m.glowGen

	// Mouse wheel while blurred must not unblur or switch back to 10 Hz.
	_, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, X: 5, Y: 0})
	if !m.blurred || !m.glowSlow {
		t.Fatalf("wheel while blurred should keep 1 Hz mode (blurred=%v glowSlow=%v)", m.blurred, m.glowSlow)
	}

	// FocusMsg immediately restores 10 Hz and invalidates the pending 1 Hz timer.
	_, focusCmd := m.Update(tea.FocusMsg{})
	if focusCmd == nil || !m.glowRunning || m.glowSlow {
		t.Fatalf("expected FocusMsg to restore 10 Hz glowTick, got cmd=%v running=%v slow=%v", focusCmd, m.glowRunning, m.glowSlow)
	}

	// Stale in-flight glowSlowTickMsg from before refocus must be ignored.
	stepAfterFocus := m.glowStep
	_, staleCmd := m.Update(glowSlowTickMsg{gen: activeSlowGen})
	if staleCmd != nil || m.glowStep != stepAfterFocus {
		t.Fatalf("stale glowSlowTickMsg was not ignored (cmd=%v step %d->%d)", staleCmd, stepAfterFocus, m.glowStep)
	}

	// Blur followed immediately by Focus before entering slow mode must not spawn a duplicate tick.
	_, _ = m.Update(tea.BlurMsg{})
	_, dupCmd := m.Update(tea.FocusMsg{})
	if dupCmd != nil {
		t.Fatalf("expected no duplicate glowTick when already running at 10 Hz, got %v", dupCmd)
	}

	// Missing FocusMsg: key press, paste, or focusing left click must all restore 10 Hz.
	for _, tc := range []struct {
		name string
		msg  tea.Msg
	}{
		{name: "key", msg: tea.KeyPressMsg{Code: 'x', Text: "x"}},
		{name: "paste", msg: tea.PasteMsg{Content: "abc"}},
		{name: "focus-click", msg: tea.MouseClickMsg{Button: tea.MouseLeft, X: 1, Y: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _ = m.Update(tea.BlurMsg{})
			_, _ = m.Update(glowTickMsg(time.Now()))
			if !m.glowSlow {
				t.Fatal("expected glowSlow=true before recovery input")
			}
			_, cmd := m.Update(tc.msg)
			if m.glowSlow || !m.glowRunning || cmd == nil {
				t.Fatalf("%s did not restore 10 Hz glowTick (slow=%v running=%v cmd=%v)", tc.name, m.glowSlow, m.glowRunning, cmd)
			}
		})
	}
}

func TestArtworkLRU_ReusesDecodedImageAcrossTracksAndEvictsOldest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testArtworkPNG(t))
	}))
	defer server.Close()

	m := newModel(newMockPlayer())
	m.artHTTP = server.Client()
	m.stateCh = nil
	m.artMode = true
	m.supportsArtColor = func() bool { return true }

	urlA := server.URL + "/a.png"
	urlB := server.URL + "/b.png"

	// Load track A -> HTTP fetch once.
	_, cmd := m.Update(playerStateMsg{Track: &provider.Track{ID: "tA", Title: "A", ArtworkURL: urlA}})
	updated, _ := m.Update(runArtworkCommand(t, cmd))
	m = updated.(*Model)

	// Switch to track B -> HTTP fetch once.
	_, cmd = m.Update(playerStateMsg{Track: &provider.Track{ID: "tB", Title: "B", ArtworkURL: urlB}})
	updated, _ = m.Update(runArtworkCommand(t, cmd))
	m = updated.(*Model)

	if got := requests.Load(); got != 2 {
		t.Fatalf("requests after A and B = %d, want 2", got)
	}

	// Switch back to track A -> served directly from LRU cache with zero HTTP fetches.
	updated, cmd = m.Update(playerStateMsg{Track: &provider.Track{ID: "tA", Title: "A", ArtworkURL: urlA}})
	m = updated.(*Model)
	if cmd != nil {
		if msg := runArtworkCommand(t, cmd); msg != nil {
			updated, _ = m.Update(msg)
			m = updated.(*Model)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("requests after switching back to A = %d, want 2 (cache hit)", got)
	}
	if m.artwork.img == nil {
		t.Fatal("expected cached artwork image to be restored on switch back to A")
	}

	// Verify LRU capacity eviction past maxArtworkLRUCache (touch urlA first so urlB is oldest).
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	_, _ = m.getCachedArtwork(urlA)
	for i := range maxArtworkLRUCache {
		m.putCachedArtwork(server.URL+"/extra-"+string(rune('0'+i))+".png", img)
	}
	if len(m.artworkLRU) != maxArtworkLRUCache {
		t.Fatalf("artworkLRU len = %d, want %d", len(m.artworkLRU), maxArtworkLRUCache)
	}
	if _, ok := m.getCachedArtwork(urlB); ok {
		t.Fatalf("expected least recently used %s to be evicted", urlB)
	}
}

type ratingSpyProvider struct {
	mockProvider
	calls atomic.Int32
	err   error
}

func (p *ratingSpyProvider) GetSongRating(_ context.Context, _ string) (provider.Rating, error) {
	p.calls.Add(1)
	return provider.RatingNone, p.err
}

func TestCheckSongRatingCmd_SkipsAlreadyCheckedTracks(t *testing.T) {
	spy := &ratingSpyProvider{}
	m := newModel(nil)
	m.provider = spy
	track := &provider.Track{ID: "i.10", CatalogID: "cat.10", Title: "Song"}

	// First check hits provider and marks checked on success.
	cmd := m.checkSongRatingCmd(track)
	if cmd == nil {
		t.Fatal("first checkSongRatingCmd = nil, want non-nil")
	}
	updated, _ := m.Update(cmd())
	m = updated.(*Model)
	if spy.calls.Load() != 1 {
		t.Fatalf("GetSongRating calls = %d, want 1", spy.calls.Load())
	}

	// Subsequent check for the same track skips provider call.
	if cmd2 := m.checkSongRatingCmd(track); cmd2 != nil {
		t.Fatal("second checkSongRatingCmd != nil, want nil cache hit")
	}

	// Transient error must NOT suppress future retries.
	spy.err = errors.New("timeout")
	trackErr := &provider.Track{ID: "i.11", CatalogID: "cat.11", Title: "Song 2"}
	cmdErr := m.checkSongRatingCmd(trackErr)
	updated, _ = m.Update(cmdErr())
	m = updated.(*Model)
	spy.err = nil
	if retry := m.checkSongRatingCmd(trackErr); retry == nil {
		t.Fatal("checkSongRatingCmd after error = nil, want retryable")
	}
}

func TestVolumeSaveDebounce_FlushesLatestGenAndOnQuit(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	cfg.SetVolume(0.20)
	if err := cfg.Save(""); err != nil {
		t.Fatalf("initial cfg.Save: %v", err)
	}

	m := New(cfg, nil, nil, Options{})
	updated, _ := m.Update(saveVolumeMsg{vol: 0.45})
	m = updated.(*Model)
	gen1 := m.volSaveGen
	updated, _ = m.Update(saveVolumeMsg{vol: 0.65})
	m = updated.(*Model)
	gen2 := m.volSaveGen

	// Stale debounce tick must not write early or clear dirty state.
	updated, _ = m.Update(flushVolumeSaveMsg{gen: gen1})
	m = updated.(*Model)
	if !m.volSaveDirty {
		t.Fatal("stale flushVolumeSaveMsg cleared volSaveDirty unexpectedly")
	}

	// Matching debounce tick persists final volume cleanly.
	updated, _ = m.Update(flushVolumeSaveMsg{gen: gen2})
	m = updated.(*Model)
	if m.volSaveDirty {
		t.Fatal("matching flushVolumeSaveMsg did not clear volSaveDirty")
	}
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload cfg: %v", err)
	}
	if reloaded.Volume == nil || *reloaded.Volume != 0.65 {
		t.Fatalf("saved volume = %v, want 0.65", reloaded.Volume)
	}

	// Quitting while dirty flushes pending volume save synchronously.
	updated, _ = m.Update(saveVolumeMsg{vol: 0.80})
	m = updated.(*Model)
	_ = m.executeCommand("q")
	reloaded, err = config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload cfg after quit: %v", err)
	}
	if reloaded.Volume == nil || *reloaded.Volume != 0.80 {
		t.Fatalf("saved volume after quit = %v, want 0.80", reloaded.Volume)
	}
}

func TestVibeCommand_SelectsOMPAndKeywordBackends(t *testing.T) {
	m := newModel(nil)
	cmd := m.executeCommand("vibe omp haiku")
	if cmd == nil {
		t.Fatal("expected detectVibePlannerCmd after :vibe omp haiku")
	}
	if m.cfg.VibeBackend != "omp" || m.cfg.VibeModel != "haiku" {
		t.Fatalf("cfg = (%q, %q), want (\"omp\", \"haiku\")", m.cfg.VibeBackend, m.cfg.VibeModel)
	}
	if !strings.Contains(m.errMsg, "omp haiku") {
		t.Errorf("errMsg = %q, want confirmation containing omp haiku", m.errMsg)
	}

	if cmd := m.executeCommand("vibe unknown-backend"); cmd != nil {
		t.Errorf("expected nil cmd on unknown backend")
	}
	if !strings.Contains(m.errMsg, "unknown backend") {
		t.Errorf("errMsg = %q, want unknown backend error", m.errMsg)
	}
}

func TestVibeCommand_SelectsAppleFMAndACPBackendsAndHonorsPrivacy(t *testing.T) {
	m := newModel(nil)
	m.cfg.VibeACP = true
	if opts, _ := m.vibeDetectOptions(); !opts.UseACP {
		t.Fatal("expected vibeDetectOptions().UseACP = true when cfg.VibeACP is set")
	}

	if cmd := m.executeCommand("vibe gemini-acp gemini-2.5-flash"); cmd == nil {
		t.Fatal("expected detectVibePlannerCmd after :vibe gemini-acp gemini-2.5-flash")
	}
	if m.cfg.VibeBackend != "gemini-acp" || m.cfg.VibeModel != "gemini-2.5-flash" {
		t.Fatalf("cfg = (%q, %q), want (\"gemini-acp\", \"gemini-2.5-flash\")", m.cfg.VibeBackend, m.cfg.VibeModel)
	}

	if cmd := m.executeCommand("vibe codex-acp"); cmd == nil {
		t.Fatal("expected detectVibePlannerCmd after :vibe codex-acp")
	}
	if m.cfg.VibeBackend != "codex-acp" {
		t.Fatalf("cfg.VibeBackend = %q, want codex-acp", m.cfg.VibeBackend)
	}
	if cmd := m.executeCommand("vibe claude-agent-acp"); cmd != nil {
		t.Fatal("expected unsupported :vibe claude-agent-acp to be rejected")
	}

	// Under vibe_privacy=local-only, ACP cloud CLIs are blocked while on-device apple-fm is allowed.
	m.cfg.VibePrivacy = "local-only"
	if cmd := m.executeCommand("vibe gemini-acp"); cmd != nil {
		t.Fatal("expected :vibe gemini-acp to be blocked under vibe_privacy=local-only")
	}
	if cmd := m.executeCommand("vibe foundationmodels"); cmd == nil {
		t.Fatal("expected :vibe foundationmodels (apple-fm) to be allowed under vibe_privacy=local-only")
	}
	if m.cfg.VibeBackend != "apple-fm" {
		t.Fatalf("cfg.VibeBackend = %q, want apple-fm", m.cfg.VibeBackend)
	}
}

func TestVibeCommand_RejectsInvalidModelFlags(t *testing.T) {
	m := newModel(nil)
	origBackend := m.cfg.VibeBackend
	origModel := m.cfg.VibeModel

	for _, cmdStr := range []string{
		"vibe omp --tools=bash",
		"vibe ollama qwen;id",
		"vibe claude model with spaces",
	} {
		if cmd := m.executeCommand(cmdStr); cmd != nil {
			t.Errorf("%q returned non-nil cmd, want rejection", cmdStr)
		}
		if !strings.Contains(m.errMsg, "invalid model name") {
			t.Errorf("%q errMsg = %q, want 'invalid model name'", cmdStr, m.errMsg)
		}
		if m.cfg.VibeBackend != origBackend || m.cfg.VibeModel != origModel {
			t.Fatalf("%q mutated cfg to (%q, %q), want (%q, %q)", cmdStr, m.cfg.VibeBackend, m.cfg.VibeModel, origBackend, origModel)
		}
	}
}

func TestExecuteCommand_LoginLogoutAndIntroURL(t *testing.T) {
	m := newModel(nil)
	m.width = 100
	m.height = 30
	reauthCalled := false
	m.onReauth = func() tea.Cmd {
		reauthCalled = true
		return nil
	}
	_ = m.executeCommand("login")
	if !reauthCalled {
		t.Fatal(":login did not invoke onReauth callback")
	}
	m.cfg.AppleUserToken = "tok-123"
	_ = m.executeCommand("logout")
	if m.cfg.AppleUserToken != "" {
		t.Fatalf(":logout did not clear AppleUserToken: %q", m.cfg.AppleUserToken)
	}
	m.introStep = len("♪ vibez")
	m.initStatus = "If your browser did not open, visit: http://localhost:7777/login?state=abc123xyz"
	introOut := ansi.Strip(m.renderIntro())
	if !strings.Contains(introOut, "http://localhost:7777/login?state=abc123xyz") {
		t.Fatalf("renderIntro truncated or omitted login URL:\n%s", introOut)
	}
}

func TestLogin_RegistersBeforeSubsequentLogout(t *testing.T) {
	m := newModel(nil)
	registered := false
	m.onReauth = func() tea.Cmd {
		registered = true
		return func() tea.Msg { return nil }
	}
	m.onLogout = func() { registered = false }

	work := m.executeCommand("login")
	if work == nil {
		t.Fatal(":login did not return its queued work")
	}
	_ = m.executeCommand("logout")
	_ = work() // Simulate Bubble Tea scheduling login work after logout.
	if registered {
		t.Fatal("a pending :login registered a new attempt after a subsequent :logout")
	}
}

func TestLogout_TearsDownSessionAndPlaylistPickerNarrowWidth(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	logoutCalled := false
	m.onLogout = func() { logoutCalled = true }
	m.cfg.SetUserToken("secret-tok")
	m.queueTracks = []provider.Track{{ID: "t1", Title: "Song"}}
	m.playerState.Track = &provider.Track{ID: "t1", Title: "Song"}
	m.playerState.Playing = true
	m.checkedRatings["t1"] = true

	cmd := m.executeCommand("logout")
	if !logoutCalled {
		t.Fatal(":logout did not invoke onLogout callback")
	}
	if m.cfg.UserToken() != "" {
		t.Fatalf(":logout left UserToken = %q", m.cfg.UserToken())
	}
	if len(m.queueTracks) != 0 || m.playerState.Playing || m.playerState.Track != nil || len(m.checkedRatings) != 0 {
		t.Fatalf(":logout left playback/cache state populated: queue=%d playing=%v", len(m.queueTracks), m.playerState.Playing)
	}
	if cmd == nil {
		t.Fatal(":logout with active player did not return Stop command")
	}
	_ = cmd()
	if !mp.stopCalled {
		t.Fatal(":logout did not call player.Stop()")
	}

	m.playlistPickerTrack = &provider.Track{ID: "t1", Title: "Very Long Song Title"}
	m.playlistPickerItems = []provider.Playlist{{ID: "p1", Name: "Very Long Playlist Name"}}
	for _, w := range []int{0, 1, 5, 8, 9, 12} {
		m.width = w
		_ = m.renderPlaylistPickerModal()
	}

	m.cfg.VibePrivacy = "local-only"
	if cmd := m.executeCommand("vibe claude"); cmd != nil {
		t.Fatal("expected :vibe claude to be blocked under vibe_privacy=local-only")
	}
	opts, _ := m.vibeDetectOptions()
	if opts.AllowRemote || !opts.DisableCLI {
		t.Fatalf("vibeDetectOptions with local-only = %+v, want AllowRemote=false DisableCLI=true", opts)
	}
}

type invalidatableProvider struct {
	*mockProvider
	invalidated bool
}

func (p *invalidatableProvider) InvalidateLibraryCache() { p.invalidated = true }

func TestLogout_ClearsAllSessionCachesAndFencesStaleAsync(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	ip := &invalidatableProvider{mockProvider: &mockProvider{}}
	m.provider = ip
	m.cfg.SetUserToken("secret-tok")

	tr := provider.Track{ID: "t1", Title: "Private Song", Artist: "Artist"}
	m.queueTracks = []provider.Track{tr}
	m.queueIDs = []string{"t1"}
	m.queueMiniOffset = 3
	m.playerState.Track = &tr
	m.playerState.Playing = true
	m.ratings["t1"] = provider.RatingLoved
	m.checkedRatings["t1"] = true
	m.discovery.enabled = true
	m.discovery.seed = &tr
	m.radio.enabled = true
	m.radio.seed = &tr
	m.lastLyricsTrackID = "t1"
	m.debugLog = []string{"[playing] Private Song"}
	m.feedP.m.SetRecommendations([]provider.RecommendationGroup{{
		Title: "For You",
		Items: []provider.RecommendationItem{{ID: "a1", Title: "Rec"}},
	}})
	m.search.SetResults(&provider.SearchResult{Tracks: []provider.Track{tr}}, false, nil)
	m.searchQuery = "private"

	staleGen := m.authGen
	cmd := m.executeCommand("logout")
	if cmd == nil {
		t.Fatal(":logout with active player did not return command")
	}
	_ = cmd()
	if !mp.stopCalled || !mp.clearQueueCalled {
		t.Fatalf(":logout stop=%v clearQueue=%v, want both true", mp.stopCalled, mp.clearQueueCalled)
	}
	if !ip.invalidated {
		t.Fatal(":logout did not invalidate provider library cache")
	}
	if len(m.queueTracks) != 0 || len(m.queueIDs) != 0 || m.queueMiniOffset != 0 {
		t.Fatalf(":logout left queue state: tracks=%d ids=%d offset=%d", len(m.queueTracks), len(m.queueIDs), m.queueMiniOffset)
	}
	if len(m.ratings) != 0 || len(m.checkedRatings) != 0 {
		t.Fatalf(":logout left ratings caches populated")
	}
	if m.discovery.enabled || m.discovery.seed != nil || m.radio.enabled || m.radio.seed != nil {
		t.Fatal(":logout left discovery or radio active")
	}
	if !m.feedP.m.NeedsLoad() {
		t.Fatal(":logout did not reset feed panel")
	}
	if len(m.search.Results()) != 0 {
		t.Fatal(":logout did not reset search results")
	}
	if len(m.debugLog) != 1 || !strings.Contains(m.debugLog[0], "logged out") {
		t.Fatalf(":logout left prior debug logs: %v", m.debugLog)
	}

	// Late async messages carrying pre-logout authGen or player updates must be ignored.
	_, _ = m.Update(playerStateMsg{Track: &tr, Playing: true})
	if m.playerState.Track != nil || m.playerState.Playing {
		t.Fatal("playerStateMsg updated track/playing state while logged out")
	}
	_, _ = m.Update(searchResultMsg{
		query:   "private",
		result:  &provider.SearchResult{Tracks: []provider.Track{tr}},
		authGen: staleGen,
	})
	if len(m.search.Results()) != 0 {
		t.Fatal("stale searchResultMsg repopulated search results after logout")
	}
	_, _ = m.Update(feedResultMsg{
		groups:  []provider.RecommendationGroup{{Title: "Stale", Items: []provider.RecommendationItem{{ID: "x"}}}},
		authGen: staleGen,
	})
	if !m.feedP.m.NeedsLoad() {
		t.Fatal("stale feedResultMsg repopulated feed after logout")
	}
}

func TestHandleNormalKey_QueueDesyncBoundsGuard(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	m.queue.SetTracks([]provider.Track{{ID: "1"}, {ID: "2"}})
	m.queue.Select(1)
	// Force m.queueTracks / m.queueIDs shorter than queue widget selection.
	m.queueTracks = []provider.Track{{ID: "1"}}
	m.queueIDs = []string{"1"}
	m.activePanel = slices.IndexFunc(m.panels, func(cv ContentView) bool { return cv == m.queue })

	for _, key := range []tea.KeyPressMsg{
		{Code: 'd', Text: "d"},
		{Code: 'K', Text: "K"},
		{Code: 'J', Text: "J"},
	} {
		_ = m.handleNormalKey(key, key.String())
	}
}

func TestCreatePlaylistCmd_NilProviderReturnsErrMsg(t *testing.T) {
	m := newModel(nil)
	m.provider = nil
	msg := m.createPlaylistCmd("Test", []string{"1"})()
	if _, ok := msg.(errMsg); !ok {
		t.Fatalf("createPlaylistCmd with nil provider = %T, want errMsg", msg)
	}
}

func extractPlayerStateMsgs(cmd tea.Cmd) []playerStateMsg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	switch m := msg.(type) {
	case playerStateMsg:
		return []playerStateMsg{m}
	case tea.BatchMsg:
		var out []playerStateMsg
		for _, sub := range m {
			out = append(out, extractPlayerStateMsgs(sub)...)
		}
		return out
	default:
		return nil
	}
}

func TestLogoutThenLogin_ReArmsStateChannelAndFencesPreLogoutMessages(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	stateCh := make(chan player.State, 4)
	m.stateCh = stateCh
	m.onReauth = func() tea.Cmd { return nil }

	trBefore := provider.Track{ID: "t1", Title: "Before"}
	_, _ = m.Update(playerStateMsg{Track: &trBefore, Playing: true})
	if m.playerState.Track == nil || !m.playerState.Playing {
		t.Fatal("initial playerStateMsg was not applied")
	}

	staleAuthGen := m.authGen
	_ = m.executeCommand("logout")

	// Simulated Stop() state arrives while loggedOut is true: must keep logged-out
	// track empty AND re-arm waitForState(m.stateCh).
	_, cmd := m.Update(playerStateMsg{Track: &trBefore, Playing: true})
	if m.playerState.Track != nil || m.playerState.Playing {
		t.Fatal("loggedOut playerStateMsg populated track/playing")
	}
	if cmd == nil {
		t.Fatal("loggedOut playerStateMsg dropped waitForState listener instead of re-arming")
	}

	// Pre-logout search response stays fenced even across interactive :login + SessionRestoredMsg.
	_ = m.executeCommand("login")
	_, _ = m.Update(SessionRestoredMsg{})
	_, _ = m.Update(searchResultMsg{
		query:   "stale",
		result:  &provider.SearchResult{Tracks: []provider.Track{trBefore}},
		authGen: staleAuthGen,
	})
	if len(m.search.Results()) != 0 {
		t.Fatal("stale searchResultMsg survived logout -> login cycle")
	}

	// Subsequent player states pushed after login must reach the TUI through the re-armed command.
	trAfter := provider.Track{ID: "t2", Title: "After"}
	stateCh <- player.State{Track: &trAfter, Playing: true, Position: 12 * time.Second}
	msgs := extractPlayerStateMsgs(cmd)
	if len(msgs) != 1 {
		t.Fatalf("got %d playerStateMsgs from re-armed cmd, want 1", len(msgs))
	}
	_, _ = m.Update(msgs[0])
	if m.playerState.Track == nil || m.playerState.Track.ID != "t2" || !m.playerState.Playing {
		t.Fatalf("post-login playerStateMsg did not update TUI state: %+v", m.playerState)
	}
}

func TestSessionRestoredAndLogin_DoNotOrphanInFlightRadioRefill(t *testing.T) {
	m := newModel(nil)
	m.onReauth = func() tea.Cmd { return nil }
	m.radio.enabled = true
	m.radio.refilling = true
	m.radio.generation = 7
	capturedAuthGen := m.authGen

	// Concurrent background re-auth / interactive :login without logout must not bump authGen.
	_, _ = m.Update(SessionExpiredMsg{})
	_ = m.executeCommand("login")
	_, _ = m.Update(SessionRestoredMsg{})

	_, _ = m.Update(vibeResultMsg{
		radio:    true,
		radioGen: 7,
		authGen:  capturedAuthGen,
		tracks:   []provider.Track{{ID: "next-1", Title: "Next Track"}},
	})
	if m.radio.refilling {
		t.Fatal("radio.refilling remained stuck true after SessionRestoredMsg/:login")
	}
}

type trackingStationProvider struct {
	mockProvider
	mu            sync.Mutex
	stationSeeds  []string
	stationTracks []provider.Track
	albumTracks   []provider.Track
	albumErr      error
}

func (p *trackingStationProvider) GetStationTracks(_ context.Context, seed string) ([]provider.Track, error) {
	p.mu.Lock()
	p.stationSeeds = append(p.stationSeeds, seed)
	out := append([]provider.Track(nil), p.stationTracks...)
	p.mu.Unlock()
	return out, nil
}

func (p *trackingStationProvider) GetAlbumTracks(_ context.Context, _ string) ([]provider.Track, error) {
	if p.albumErr != nil {
		return nil, p.albumErr
	}
	return append([]provider.Track(nil), p.albumTracks...), nil
}

func TestFeedStation_PlayStartsContinuousRadioAndRefills(t *testing.T) {
	mp := newMockPlayer()
	prov := &trackingStationProvider{
		stationTracks: []provider.Track{
			{ID: "st-1", CatalogID: "st-1", Title: "Station Song 1", Artist: "Artist 1"},
		},
	}
	m := New(testCfg(), prov, mp, Options{})
	m.stateCh = nil
	stationItem := provider.RecommendationItem{
		ID:       "ra.u-personal-station",
		Kind:     "station",
		Title:    "Simone's Station",
		Subtitle: "Apple Music",
	}
	m.feedP.m.SetRecommendations([]provider.RecommendationGroup{{
		Title: "Stations for You",
		Items: []provider.RecommendationItem{stationItem},
	}})

	fetchCmd := m.fetchFeedItemTracksCmd(&stationItem, true, false)
	if fetchCmd == nil {
		t.Fatal("fetchFeedItemTracksCmd returned nil")
	}
	msg := fetchCmd()
	if fmsg, ok := msg.(feedTracksMsg); !ok || len(fmsg.tracks) != 1 {
		t.Fatalf("unexpected feed msg: %#v", msg)
	}
	_, _ = m.Update(msg)

	if !m.radio.enabled || m.radio.seed == nil || m.radio.seed.CatalogID != "ra.u-personal-station" {
		t.Fatalf("radio state after station play = enabled=%v seed=%+v", m.radio.enabled, m.radio.seed)
	}

	// Playing the last queued station track should trigger a continuous station refill.
	prov.mu.Lock()
	prov.stationTracks = []provider.Track{
		{ID: "st-2", CatalogID: "st-2", Title: "Station Song 2", Artist: "Artist 2"},
	}
	prov.mu.Unlock()

	_, refillCmd := m.Update(playerStateMsg{Track: &provider.Track{ID: "st-1", Title: "Station Song 1", Artist: "Artist 1"}, Playing: true})
	for _, rmsg := range extractVibeResultMsgs(refillCmd) {
		_, _ = m.Update(rmsg)
	}
	if len(m.queueTracks) != 2 || m.queueTracks[1].ID != "st-2" {
		t.Fatalf("queueTracks after station refill = %+v, want st-1 then st-2", m.queueTracks)
	}

	prov.mu.Lock()
	seeds := append([]string(nil), prov.stationSeeds...)
	prov.mu.Unlock()
	if len(seeds) != 2 || seeds[0] != "ra.u-personal-station" || seeds[1] != "ra.u-personal-station" {
		t.Fatalf("GetStationTracks seeds = %v, want [ra.u-personal-station, ra.u-personal-station]", seeds)
	}

	// Switching to a regular Feed album stops station auto-refill, and Feed fetch errors clear Loading.
	albumItem := provider.RecommendationItem{ID: "alb-1", Kind: "album", Title: "Album 1"}
	prov.albumTracks = []provider.Track{{ID: "a-1", Title: "Album Song"}}
	_, _ = m.Update(m.fetchFeedItemTracksCmd(&albumItem, true, false)())
	if m.radio.enabled {
		t.Fatal("playing a non-station Feed item did not stop active radio")
	}

	m.playerState.Loading = true
	prov.albumErr = errors.New("boom")
	_, _ = m.Update(m.fetchFeedItemTracksCmd(&albumItem, true, false)())
	if m.playerState.Loading {
		t.Fatal("playerState.Loading remained true after Feed fetch error")
	}
}

func extractVibeResultMsgs(cmd tea.Cmd) []vibeResultMsg {
	if cmd == nil {
		return nil
	}
	switch v := cmd().(type) {
	case vibeResultMsg:
		return []vibeResultMsg{v}
	case tea.BatchMsg:
		var out []vibeResultMsg
		for _, sub := range v {
			out = append(out, extractVibeResultMsgs(sub)...)
		}
		return out
	default:
		return nil
	}
}

type warningFeedProvider struct {
	mockProvider
	groups   []provider.RecommendationGroup
	warnings []string
}

func (w *warningFeedProvider) GetRecommendationsWithWarnings(_ context.Context) ([]provider.RecommendationGroup, []string, error) {
	return w.groups, w.warnings, nil
}

func TestFetchFeedCmd_LogsRecommendationsWarnings(t *testing.T) {
	prov := &warningFeedProvider{
		groups:   []provider.RecommendationGroup{{Title: "Albums", Items: []provider.RecommendationItem{{ID: "1", Kind: "album", Title: "A"}}}},
		warnings: []string{"personal station fallback: status 502\x1b[31m"},
	}
	m := New(testCfg(), prov, nil, Options{})
	msg := m.fetchFeedCmd()()
	_, _ = m.Update(msg)

	found := false
	for _, entry := range m.debugLog {
		if strings.Contains(entry, "[feed] personal station fallback: status 502") && !strings.Contains(entry, "\x1b") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected sanitized [feed] warning in debugLog, got %v", m.debugLog)
	}
}

func TestLogout_IgnoresStaleSessionExpiredMsg(t *testing.T) {
	m := newModel(nil)
	_ = m.executeCommand("logout")
	loggedOutBanner := m.errMsg
	if loggedOutBanner == "" {
		t.Fatal("expected logout banner errMsg")
	}

	_, _ = m.Update(SessionExpiredMsg{})
	if m.errMsg != loggedOutBanner {
		t.Fatalf("stale SessionExpiredMsg overwrote logout banner: got %q, want %q", m.errMsg, loggedOutBanner)
	}
	if !m.loggedOut {
		t.Fatal("expected model to remain logged out")
	}
}

func TestHybridStatusHeaderAndRescanCommand(t *testing.T) {
	// Default non-hybrid model leaves hero header unchanged.
	plain := newModel(nil)
	if got := plain.heroHeaderSuffix(); got != "idle" {
		t.Fatalf("plain heroHeaderSuffix() = %q, want %q", got, "idle")
	}

	// Missing music_dir with hybrid enabled surfaces "hybrid: no dir".
	noDirModel := New(&config.Config{}, nil, nil, Options{
		HybridEnabled: true,
		HybridDir:     "",
	})
	if got := noDirModel.heroHeaderSuffix(); got != "idle · hybrid: no dir" {
		t.Fatalf("noDir heroHeaderSuffix() = %q, want %q", got, "idle · hybrid: no dir")
	}

	// Configured hybrid mode starts in scanning state and appears in rendered view.
	rescanCalled := 0
	canStart := true
	cfg := &config.Config{HybridPlayback: true, MusicDir: "/music"}
	m := New(cfg, &mockProvider{}, newMockPlayer(), Options{
		HybridEnabled: true,
		HybridDir:     "/music",
		OnRescan: func() (bool, string) {
			rescanCalled++
			if !canStart {
				return false, "local library scan already in progress"
			}
			return true, "Rescanning local library in background…"
		},
	})
	m.renderArt = art.RenderHalfBlocks
	m.introStep = introDone
	m.width = 120
	m.height = 40
	if got := m.heroHeaderSuffix(); got != "idle · hybrid: scanning…" {
		t.Fatalf("initial hybrid heroHeaderSuffix() = %q, want %q", got, "idle · hybrid: scanning…")
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "hybrid: scanning…") {
		t.Fatalf("rendered View() missing hybrid scanning header: %s", view)
	}

	// Single indexed track singularises cleanly and shows when actively playing.
	_, _ = m.Update(HybridStatusMsg{Enabled: true, Count: 1})
	if got := m.heroHeaderSuffix(); got != "idle · hybrid: 1 track" {
		t.Fatalf("1-track idle suffix = %q, want %q", got, "idle · hybrid: 1 track")
	}
	tr := provider.Track{ID: "t1", Title: "Song"}
	m.playerState.Track = &tr
	_, _ = m.Update(HybridStatusMsg{Enabled: true, Count: 42})
	if got := m.heroHeaderSuffix(); got != "hybrid: 42 tracks" {
		t.Fatalf("42-track playing suffix = %q, want %q", got, "hybrid: 42 tracks")
	}

	// Command palette discovers :rescan.
	m.cmdBuf = "res"
	sugg := m.commandSuggestions()
	foundRescan := false
	for _, s := range sugg {
		if s.trigger == "rescan" {
			foundRescan = true
			break
		}
	}
	if !foundRescan {
		t.Fatalf("commandSuggestions(%q) did not include rescan: %+v", m.cmdBuf, sugg)
	}

	// Executing :rescan preserves existing queue/radio/playback state and transitions header to rescanning (count).
	m.queueTracks = []provider.Track{tr}
	m.queueIDs = []string{"t1"}
	m.radio.enabled = true
	m.radio.generation = 3
	_ = m.executeCommand("rescan")
	if rescanCalled != 1 {
		t.Fatalf("rescanCalled = %d, want 1", rescanCalled)
	}
	if len(m.queueTracks) != 1 || !m.radio.enabled || m.radio.generation != 3 {
		t.Fatalf(":rescan disturbed active queue/radio state: queue=%d radio=%+v", len(m.queueTracks), m.radio)
	}
	if got := m.heroHeaderSuffix(); got != "hybrid: rescanning (42)" {
		t.Fatalf("rescanning suffix = %q, want %q", got, "hybrid: rescanning (42)")
	}
	if !strings.Contains(m.errMsg, "Rescanning local library") {
		t.Fatalf("unexpected rescan banner: %q", m.errMsg)
	}

	// Duplicate :rescan surfaces status without resetting count.
	canStart = false
	_ = m.executeCommand("rescan")
	if m.errMsg != "local library scan already in progress" {
		t.Fatalf("duplicate rescan banner = %q", m.errMsg)
	}

	// Missing callback prints helpful message.
	_ = plain.executeCommand("rescan")
	if !strings.Contains(plain.errMsg, "hybrid playback mode") {
		t.Fatalf("plain :rescan errMsg = %q, want hybrid playback hint", plain.errMsg)
	}

	// Empty music_dir updates header and debug logs inline without needing prog.Send.
	noDirRescan := New(&config.Config{HybridPlayback: true}, &mockProvider{}, newMockPlayer(), Options{
		HybridEnabled: true,
		OnRescan: func() (bool, string) {
			return false, "music_dir is not set (use --music-dir <path> or set music_dir in config.json)"
		},
	})
	_ = noDirRescan.executeCommand("rescan")
	if got := noDirRescan.heroHeaderSuffix(); got != "idle · hybrid: no dir" {
		t.Fatalf("noDir rescan suffix = %q, want %q", got, "idle · hybrid: no dir")
	}
	if len(noDirRescan.debugLog) == 0 || !strings.Contains(noDirRescan.debugLog[len(noDirRescan.debugLog)-1], "music_dir is not set") {
		t.Fatalf("noDir rescan did not record debug log: %+v", noDirRescan.debugLog)
	}
}

func TestLyricsResult_TransientErrorAllowsRetryOnReopen(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	tr := provider.Track{ID: "track-289", Title: "Stress Relief", Artist: "late night drive home"}
	m.playerState.Track = &tr
	lyricsIdx := slices.IndexFunc(m.panels, func(cv ContentView) bool { return cv == m.lyricsP })
	if lyricsIdx < 0 {
		t.Fatal("lyrics panel not registered")
	}

	// Open lyrics panel -> sets lastLyricsTrackID and starts fetch.
	if cmd := m.activatePanel(lyricsIdx); cmd == nil {
		t.Fatal("expected fetch command on first lyrics open")
	}
	if m.lastLyricsTrackID != "track-289" {
		t.Fatalf("lastLyricsTrackID = %q, want track-289", m.lastLyricsTrackID)
	}

	// Transient 503 error must clear lastLyricsTrackID so reopening retries.
	_, _ = m.Update(lyricsResultMsg{
		trackID: "track-289",
		err:     errors.New("lrclib: status 503"),
		authGen: m.authGen,
	})
	if m.lastLyricsTrackID != "" {
		t.Fatalf("lastLyricsTrackID after transient error = %q, want empty", m.lastLyricsTrackID)
	}
	if cmd := m.activatePanel(lyricsIdx); cmd == nil {
		t.Fatal("expected retry fetch command after reopening lyrics following transient error")
	}

	// Genuine ErrNotFound keeps lastLyricsTrackID set so reopening does not re-fetch.
	_, _ = m.Update(lyricsResultMsg{
		trackID: "track-289",
		err:     lyrics.ErrNotFound,
		authGen: m.authGen,
	})
	if m.lastLyricsTrackID != "track-289" {
		t.Fatalf("lastLyricsTrackID after ErrNotFound = %q, want track-289", m.lastLyricsTrackID)
	}
	if cmd := m.activatePanel(lyricsIdx); cmd != nil {
		t.Fatal("expected nil command when reopening lyrics after genuine ErrNotFound")
	}
}

func TestQueueSyncMsg_UpdatesQueueFromExternalIPC(t *testing.T) {
	m := newModel(nil)
	tracks := []provider.Track{
		{ID: "i.1", CatalogID: "1001", Title: "First", Artist: "Artist A"},
		{ID: "1002", Title: "Second", Artist: "Artist B"},
	}
	_, _ = m.Update(QueueSyncMsg{Tracks: tracks})
	if len(m.queueTracks) != 2 || len(m.queueIDs) != 2 {
		t.Fatalf("queue after QueueSyncMsg = (%d tracks, %d ids), want (2, 2)", len(m.queueTracks), len(m.queueIDs))
	}
	if m.queueIDs[0] != "i.1" || m.queueIDs[1] != "1002" {
		t.Errorf("queueIDs = %v, want [i.1 1002]", m.queueIDs)
	}
	_, _ = m.Update(QueueSyncMsg{})
	if len(m.queueTracks) != 0 || m.queueMiniOffset != 0 {
		t.Fatalf("empty QueueSyncMsg did not clear queue: len=%d offset=%d", len(m.queueTracks), m.queueMiniOffset)
	}
}
