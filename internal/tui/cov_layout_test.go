package tui

import (
	"errors"
	"image"
	"image/color"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/tui/art"
	"github.com/simone-vibes/vibez/internal/tui/styles"
)

type covCustomPanel struct{}

func (covCustomPanel) NavKey() string                 { return "z" }
func (covCustomPanel) NavLabel() string               { return "Custom" }
func (covCustomPanel) SetSize(int, int)               {}
func (covCustomPanel) Update(tea.KeyPressMsg) tea.Cmd { return nil }
func (covCustomPanel) View() string                   { return "custom panel" }
func (covCustomPanel) Back() bool                     { return false }

func TestCovCellAspectMemStatsAndSavedQueue(t *testing.T) {
	// saved_queue.go uncovered paths
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := &config.Config{}
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatal(err)
	}

	// 1. loadSavedQueue when player is nil
	mNil := New(cfg, nil, nil, Options{})
	if cmd := mNil.loadSavedQueue(); cmd != nil || !strings.Contains(mNil.errMsg, "still starting") {
		t.Fatalf("loadSavedQueue(nil player) = (%v, %q)", cmd, mNil.errMsg)
	}

	// 2. restoreSavedQueue when player does not implement QueueRestorer
	mNoRestorer := New(cfg, nil, newMockPlayer(), Options{})
	if cmd := mNoRestorer.restoreSavedQueue(savedQueueMsg{authGen: mNoRestorer.authGen}); cmd != nil {
		t.Fatal("restoreSavedQueue on non-restorer returned non-nil cmd")
	}

	// 3. restoreSavedQueue with 1 track ("track" singular)
	rp := &restorePlayer{mockPlayer: newMockPlayer()}
	mRest := New(cfg, nil, rp, Options{})
	cmd := mRest.restoreSavedQueue(savedQueueMsg{
		authGen: mRest.authGen,
		queue: player.QueueSnapshot{
			Tracks: []provider.Track{{ID: "1", Title: "Solo"}},
			Index:  0,
		},
	})
	if cmd == nil || !strings.Contains(mRest.errMsg, "1 track,") {
		t.Fatalf("restoreSavedQueue(1 track) = (%v, %q)", cmd, mRest.errMsg)
	}
	_ = cmd()

	// 4. removeSavedQueue error branch (portable across Unix and Windows via removeSavedSession seam).
	origRemove := removeSavedSession
	t.Cleanup(func() { removeSavedSession = origRemove })
	removeSavedSession = func(string) error { return errors.New("remove failed") }
	mRest.removeSavedQueue()
}

func TestCovLayoutRenderingAndCaches(t *testing.T) {
	p := newMockPlayer()
	cfg := &config.Config{HybridPlayback: true}
	m := New(cfg, nil, p, Options{HybridEnabled: true})
	m.introStep = introDone
	m.width = 100
	m.height = 30

	// ensureHoriz(0) & renderModernLayout with width==0
	if m.ensureHoriz(0) != "" {
		t.Fatal("ensureHoriz(0) != empty")
	}
	m.width = 0
	if m.renderModernLayout() != "" {
		t.Fatal("renderModernLayout(0) != empty")
	}
	m.width = 100

	// activeFullPanelSpec default custom panel
	m.panels = append(m.panels, covCustomPanel{})
	m.activePanel = len(m.panels) - 1
	fn, title, _, _, _ := m.activeFullPanelSpec()
	if title != "Custom" || fn == nil {
		t.Fatalf("custom panel spec = (%q, nil=%v)", title, fn == nil)
	}
	_ = fn(40, 5)
	m.activePanel = -1

	// splitCardWidths narrow (<56) + renderSplitCards discovery drift & live & vibe focus
	lw, gap, rw := m.splitCardWidths(40)
	if gap != 0 || lw+rw != 40 {
		t.Fatalf("narrow split = (%d, %d, %d)", lw, gap, rw)
	}
	m.discovery.enabled = true
	m.discovery.drift = true
	m.vibe.Focus()
	var sb strings.Builder
	m.renderSplitCards(&sb, 40, 5)
	m.discovery.drift = false
	sb.Reset()
	m.renderSplitCards(&sb, 80, 5)
	m.discovery.enabled = false
	m.vibe.Blur()

	// renderCardTopRule edge cases: <=0, 1, 2, empty title/avail<5, truncated suffix, fill==0
	st := styles.CardBorder
	ts := styles.CardTitleActive
	ms := styles.QueueItemMuted
	if m.renderCardTopRule("T", "", 0, st, ts, ms) != "" {
		t.Fatal("top rule width 0")
	}
	_ = m.renderCardTopRule("T", "", 1, st, ts, ms)
	_ = m.renderCardTopRule("T", "", 2, st, ts, ms)
	_ = m.renderCardTopRule("", "", 10, st, ts, ms)
	_ = m.renderCardTopRule("Title", "very long suffix that must be truncated cleanly", 20, st, ts, ms)
	// Exact fill == 0: cardW=10, avail=8, used=1 + 1+len("ABCDEF")=8 -> fill=0
	_ = m.renderCardTopRule("ABCDEF", "", 10, st, ts, ms)

	// renderCardBottomRule: <=0, 1, 2
	if m.renderCardBottomRule(0, st) != "" {
		t.Fatal("bot rule width 0")
	}
	_ = m.renderCardBottomRule(1, st)
	_ = m.renderCardBottomRule(2, st)

	// writeStyledCardRow & writePrePaddedCardRow innerW<=0
	sb.Reset()
	writeStyledCardRow(&sb, "hi", 0, "│ ", " │")
	writePrePaddedCardRow(&sb, "hi", 0, "│ ", " │")

	// vibePanelLinesPadded w<=0 || h<=0
	if m.vibePanelLinesPadded(0, 5) != nil {
		t.Fatal("vibePanelLinesPadded(0,5) != nil")
	}

	// navTabSpecs when a panel is missing from m.panels (panelIdxFor -> -1)
	origPanels := m.panels
	m.panels = nil
	_ = m.navTabSpecs()
	m.panels = origPanels

	// renderNavTab compact "?"
	_ = m.renderNavTab(7, navTabDef{key: "?", label: "About", shortLabel: "?"}, false, true)

	// buildTopBar w<=0, ultra-narrow fallback (w=18)
	if out, hits := m.buildTopBar(0); out != "" || hits != nil {
		t.Fatalf("buildTopBar(0) = (%q, %v)", out, hits)
	}
	_, _ = m.buildTopBar(18)
	_, _ = m.buildTopBar(10)

	// artModeActive supportsArtColor==nil + canFitSideBySideArt aspect<=0 & shrink loop
	m.artMode = true
	m.supportsArtColor = nil
	if m.artModeActive() {
		t.Fatal("artModeActive with nil supportsArtColor")
	}
	m.supportsArtColor = func() bool { return true }
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	track := &provider.Track{
		ID:                   "t1",
		Title:                "Test Song",
		Artist:               "Test Artist",
		Album:                "Test Album",
		ReleaseDate:          "2022-05-01",
		Duration:             720 * time.Second, // 12:00 -> mins >= 10
		ArtworkURL:           "https://example.com/a.jpg",
		ContentRating:        "explicit",
		IsAppleDigitalMaster: true,
	}
	m.playerState = player.State{
		Track:       track,
		Playing:     true,
		Position:    100 * time.Second,
		Bitrate:     256,
		RepeatMode:  player.RepeatModeOne,
		ShuffleMode: true,
	}
	m.artwork.url = track.ArtworkURL
	m.artwork.img = img
	m.artCellAsp = 0 // triggers aspect<=0 default 2.0
	if ok, rows, _ := m.canFitSideBySideArt(44, 10); !ok || rows >= 10 {
		t.Fatalf("canFitSideBySideArt shrink = (%v, %d)", ok, rows)
	}
	// Too narrow even at 5 rows + nowPlayingHeight fallback to 7
	if ok, _, _ := m.canFitSideBySideArt(20, 10); ok {
		t.Fatal("expected canFitSideBySideArt false on width 20")
	}
	m.width = 20
	if got := m.nowPlayingHeight(); got != 7 {
		t.Fatalf("nowPlayingHeight(narrow) = %d, want 7", got)
	}
	m.width = 100

	// buildHeroContentCached artMatch default (len==0 twice) & len mismatch branches
	m.artwork.img = nil
	m.artwork.rendered = nil
	_, _, _ = m.buildHeroContentCached(80, 7, 0)
	_, _, _ = m.buildHeroContentCached(80, 7, 0) // hits default: artMatch = m.artwork.img == nil
	m.artwork.img = img
	_, _, _ = m.buildHeroContentCached(80, 7, 0) // img!=nil -> renders artLines
	m.artwork.rendered[art.Size{Width: 14, Height: 7}] = []string{"a", "b"}
	_, _, _ = m.buildHeroContentCached(80, 7, 0) // hits len(artLines) != len(c.heroArtRef)
	m.artwork.rendered = nil

	// nowPlayingLines / nowPlayingArtLines / nowPlayingTextLines / renderAlbumMetaLine
	_ = m.nowPlayingLines(80, 7)
	_ = m.nowPlayingArtLines(80, 7)
	_ = m.nowPlayingTextLines(80, 7)
	_ = m.renderAlbumMetaLine(track, 80, true)
	if lines, _ := m.buildHeroContent(80, 0, 0); lines != nil {
		t.Fatal("buildHeroContent h=0 != nil")
	}
	if lines, _ := m.buildHeroTextContent(80, 0, 0); lines != nil {
		t.Fatal("buildHeroTextContent h=0 != nil")
	}

	// formattedDurationWidth negative & >=10 min; progressBarFilled edge cases
	if formattedDurationWidth(-5) < 5 {
		t.Fatal("formattedDurationWidth(-5) < 5")
	}
	if formattedDurationWidth(720) < 5 {
		t.Fatal("formattedDurationWidth(720) < 5")
	}
	if progressBarFilled(10, 10, 0) != 0 {
		t.Fatal("progressBarFilled width=0 != 0")
	}
	if progressBarFilled(20*time.Second, 10*time.Second, 10) != 10 {
		t.Fatal("progressBarFilled ratio>1 != 10")
	}

	// buildHeroControlsRow narrow pills (<44) for Loading, Playing, Paused, Disliked, and pad==0
	m.ratings[track.ID] = provider.RatingDisliked
	m.playerState.Loading = true
	_, _, _ = m.buildHeroControlsRow(track, 20, 0, false)
	m.playerState.Loading = false
	m.playerState.Playing = true
	_, _, _ = m.buildHeroControlsRow(track, 20, 0, false)
	m.playerState.Playing = false
	_, _, _ = m.buildHeroControlsRow(track, 20, 0, false)
	m.playerState.Playing = true

	// statusLineInline centered true & false with error & success messages
	m.errMsg = "something failed"
	_ = m.statusLineInline(40, true)
	m.errMsg = "✓ ok"
	_ = m.statusLineInline(40, false)

	// buildHeroArtContent edge cases:
	// 1) t == nil fallback
	savedTrack := m.playerState.Track
	m.playerState.Track = nil
	_, _ = m.buildHeroArtContent(80, 7, 0)
	// Also buildHeroTextContent with t==nil and errMsg != ""
	_, _ = m.buildHeroTextContent(80, 7, 0)
	m.playerState.Track = savedTrack

	// 2) !canFitSideBySideArt fallback
	_, _ = m.buildHeroArtContent(20, 7, 0)

	// 3) h == 5 (default branch in buildHeroArtContent) + nil rendered map + eviction with & without renderedOrder
	m.artwork.rendered = nil
	_, _ = m.buildHeroArtContent(80, 5, 0)

	// Fill rendered cache to 16 with renderedOrder populated -> evicts oldest
	m.artwork.rendered = make(map[art.Size][]string)
	m.artwork.renderedOrder = nil
	for i := range 16 {
		sz := art.Size{Width: 10 + i, Height: 5}
		m.artwork.rendered[sz] = []string{"x"}
		m.artwork.renderedOrder = append(m.artwork.renderedOrder, sz)
	}
	_, _ = m.buildHeroArtContent(90, 8, 0)

	// Fill rendered cache to 16 with empty renderedOrder -> hits else clear branch
	m.artwork.rendered = make(map[art.Size][]string)
	m.artwork.renderedOrder = nil
	for i := range 16 {
		sz := art.Size{Width: 30 + i, Height: 5}
		m.artwork.rendered[sz] = []string{"x"}
	}
	_, _ = m.buildHeroArtContent(92, 9, 0)

	// buildHeroTextContent heights: >=10, 7, 5, 4
	for _, h := range []int{10, 7, 5, 4} {
		_, _ = m.buildHeroTextContent(80, h, 0)
	}

	// queuePanelLines + queuePanelLinesCached edge cases
	if m.queuePanelLines(40, 0) != nil {
		t.Fatal("queuePanelLines h=0 != nil")
	}
	// Empty queue cache miss then hit
	_ = m.queuePanelLines(40, 4)
	_ = m.queuePanelLines(40, 4)

	// Non-empty queue: offset clamp, cache hit, cache miss on title mutation, narrow width without " — "
	qTracks := []provider.Track{
		{ID: "q1", Artist: "VeryLongArtistName", Title: "Song 1", Duration: 120 * time.Second},
		{ID: "q2", Artist: "AnotherLongArtist", Title: "Song 2", Duration: 90 * time.Second},
		{ID: "q3", Artist: "Third", Title: "Song 3"},
	}
	m.queue.SetTracks(qTracks)
	m.queueTracks = qTracks
	m.queueMiniOffset = 99 // clamped to maxOffset
	_ = m.queuePanelLines(50, 2)
	_ = m.queuePanelLines(50, 2) // cache hit
	// Mutate visible track title (index 1 since queueMiniOffset==1) to trigger rowSig mismatch
	qTracks[1].Title = "Changed Title"
	m.queue.SetTracks(qTracks)
	_ = m.queuePanelLines(50, 2)
	// Narrow width truncates label before " — " -> hits else branch in queuePanelLinesCached
	_ = m.queuePanelLines(12, 2)

	// panelHeight & activePanelInnerWidth
	_ = m.panelHeight()
	_ = m.activePanelInnerWidth()

	// activatePanel out-of-range, feedP NeedsLoad, lyricsP initial load
	if m.activatePanel(-1) != nil || m.activatePanel(999) != nil {
		t.Fatal("out-of-range activatePanel returned non-nil")
	}
	for i, pan := range m.panels {
		if pan == m.feedP {
			_ = m.activatePanel(i)
		}
		if pan == m.lyricsP {
			m.lastLyricsTrackID = ""
			_ = m.activatePanel(i)
		}
	}

	// cycleRepeatMode full cycle Off -> All -> One -> Off
	m.playerState.RepeatMode = player.RepeatModeOff
	_ = m.cycleRepeatMode()
	_ = m.cycleRepeatMode()
	_ = m.cycleRepeatMode()

	// playQueueFrom out-of-range, idx >= len(queueIDs) rebuild path, and idx < len(queueIDs) slice path + executing returned cmd
	if m.playQueueFrom(-1) != nil || m.playQueueFrom(99) != nil {
		t.Fatal("out-of-range playQueueFrom")
	}
	m.queueIDs = nil
	if cmd := m.playQueueFrom(1); cmd == nil {
		t.Fatal("playQueueFrom(1) returned nil")
	} else {
		_ = cmd()
	}
	m.queueTracks = qTracks
	m.queueIDs = []string{"q1", "q2", "q3"}
	if cmd := m.playQueueFrom(1); cmd == nil {
		t.Fatal("playQueueFrom(1 with ids) returned nil")
	} else {
		_ = cmd()
	}
}

func TestCovLayoutMouseHandling(t *testing.T) {
	p := newMockPlayer()
	m := New(&config.Config{}, nil, p, Options{})
	m.introStep = introDone
	m.width = 100
	m.height = 30
	m.artMode = false

	// handleMouse: width<=0, non-left click, unhandled mouse event (Motion)
	m.width = 0
	if m.handleMouse(tea.MouseClickMsg{Button: tea.MouseLeft}) != nil {
		t.Fatal("expected nil on width 0")
	}
	m.width = 100
	if m.handleMouse(tea.MouseClickMsg{Button: tea.MouseRight}) != nil {
		t.Fatal("expected nil on right click")
	}
	if m.handleMouse(tea.MouseMotionMsg{}) != nil {
		t.Fatal("expected nil on motion")
	}

	// handleMouseWheel: non-wheel button
	if m.handleMouseWheel(tea.Mouse{Button: tea.MouseLeft}) != nil {
		t.Fatal("expected nil on non-wheel button")
	}

	// modePlaylistPicker wheel up/down + click ignored
	m.mode = modePlaylistPicker
	m.playlistPickerItems = []provider.Playlist{{ID: "1"}, {ID: "2"}}
	m.playlistPickerCursor = 0
	m.handleMouseWheel(tea.Mouse{Button: tea.MouseWheelDown})
	if m.playlistPickerCursor != 1 {
		t.Fatalf("picker cursor = %d, want 1", m.playlistPickerCursor)
	}
	m.handleMouseWheel(tea.Mouse{Button: tea.MouseWheelUp})
	if m.playlistPickerCursor != 0 {
		t.Fatalf("picker cursor = %d, want 0", m.playlistPickerCursor)
	}
	if m.handleMouseClick(tea.Mouse{X: 5, Y: 0}) != nil {
		t.Fatal("click in playlist picker should return nil")
	}
	m.mode = modeNormal

	// Wheel on top bar Y==0 up and down
	_ = m.handleMouseWheel(tea.Mouse{Y: 0, Button: tea.MouseWheelUp})
	_ = m.handleMouseWheel(tea.Mouse{Y: 0, Button: tea.MouseWheelDown})
	// Wheel inside hero area (above panelTopY) -> nil
	if m.handleMouseWheel(tea.Mouse{Y: 2, Button: tea.MouseWheelDown}) != nil {
		t.Fatal("expected nil wheel on hero")
	}

	panelY := 1 + (2 + m.nowPlayingHeight()) + 2
	// Wheel in debugView
	m.debugView = true
	m.debugScroll = 0
	m.handleMouseWheel(tea.Mouse{Y: panelY, Button: tea.MouseWheelUp})
	m.handleMouseWheel(tea.Mouse{Y: panelY, Button: tea.MouseWheelDown})
	m.debugView = false

	// Wheel in modeSearch
	m.mode = modeSearch
	m.handleMouseWheel(tea.Mouse{Y: panelY, Button: tea.MouseWheelDown})
	m.mode = modeNormal

	// Wheel in modeCommand
	m.mode = modeCommand
	m.handleMouseWheel(tea.Mouse{Y: panelY, Button: tea.MouseWheelDown})
	m.handleMouseWheel(tea.Mouse{Y: panelY, Button: tea.MouseWheelUp})
	m.mode = modeNormal

	// Wheel in activePanel == eqP and activePanel == queue
	for i, pan := range m.panels {
		if pan == m.eqP {
			m.activePanel = i
			_ = m.handleMouseWheel(tea.Mouse{Y: panelY, Button: tea.MouseWheelUp})
		}
		if pan == m.queue {
			m.activePanel = i
			_ = m.handleMouseWheel(tea.Mouse{Y: panelY, Button: tea.MouseWheelDown})
		}
	}
	m.activePanel = -1

	// Wheel in Home split view (left queue scroll down & up)
	m.queueTracks = make([]provider.Track, 30)
	for i := range m.queueTracks {
		m.queueTracks[i] = provider.Track{ID: "t", Title: "Song"}
	}
	m.queueMiniOffset = 0
	m.handleMouseWheel(tea.Mouse{X: 5, Y: panelY, Button: tea.MouseWheelDown})
	m.handleMouseWheel(tea.Mouse{X: 5, Y: panelY, Button: tea.MouseWheelUp})

	// handleMouseClick Y==0: click every hit zone (volume, search, home tab, other tab, and miss)
	_, zones := m.buildTopBar(m.width)
	for _, z := range zones {
		_ = m.handleMouseClick(tea.Mouse{X: z.x0, Y: 0})
	}
	_ = m.handleMouseClick(tea.Mouse{X: m.width + 50, Y: 0})
	m.mode = modeNormal
	m.activePanel = -1

	// handleMouseClick on hero: nil track, then with track -> seek + all 4 buttons + miss
	m.playerState.Track = nil
	_ = m.handleMouseClick(tea.Mouse{X: 10, Y: 3})

	m.playerState.Track = &provider.Track{ID: "t1", Title: "S", Artist: "A", Duration: 100 * time.Second}
	_, meta := m.buildHeroViewData(m.width)
	if cmd := m.handleMouseClick(tea.Mouse{X: meta.progX0, Y: meta.progY}); cmd != nil {
		_ = cmd()
	}
	for i := range meta.btnN {
		if cmd := m.handleMouseClick(tea.Mouse{X: meta.btns[i].x0, Y: meta.ctrlY}); cmd != nil {
			_ = cmd()
		}
	}
	// Hero miss
	_ = m.handleMouseClick(tea.Mouse{X: 0, Y: 2})
	// triggerHeroAction unknown default
	if m.triggerHeroAction(heroAction(99)) != nil {
		t.Fatal("unknown hero action returned non-nil")
	}

	// Bottom panel clicks: below panel body (miss), active eqP click, Home split left blur + right picker & focus
	_ = m.handleMouseClick(tea.Mouse{X: 5, Y: m.height - 1})
	for i, pan := range m.panels {
		if pan == m.eqP {
			m.activePanel = i
			_ = m.handleMouseClick(tea.Mouse{X: 10, Y: panelY})
		}
	}
	m.activePanel = -1
	m.mode = modeNormal
	m.debugView = false
	leftW, gap, _ := m.splitCardWidths(m.width)
	// Click right half -> focuses vibe
	_ = m.handleMouseClick(tea.Mouse{X: leftW + gap + 2, Y: panelY})
	// Activate vibe discovery picker and click picker rows until one returns a cmd
	m.vibe.ShowPicker(0.5)
	_ = m.vibe.Lines(40, 10, 0)
	baseY := 1 + (2 + m.nowPlayingHeight()) + 1
	for dy := range 8 {
		if cmd := m.handleMouseClick(tea.Mouse{X: leftW + gap + 2, Y: baseY + dy}); cmd != nil {
			break
		}
	}
	// Click left half -> blurs vibe
	_ = m.handleMouseClick(tea.Mouse{X: 2, Y: panelY})
	// Click in gap (between leftW and leftW+gap) -> falls through returning nil
	if gap > 0 {
		_ = m.handleMouseClick(tea.Mouse{X: leftW, Y: panelY})
	}
	// Click on non-Home full panel that isn't eqP
	m.activePanel = 0
	_ = m.handleMouseClick(tea.Mouse{X: 10, Y: panelY})
}
