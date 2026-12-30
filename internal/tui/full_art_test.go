package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/simone-vibes/vibez/internal/provider"
)

func fullArtRows(t *testing.T, m *Model) []string {
	t.Helper()
	rows := strings.Split(m.View().Content, "\n")
	if len(rows) != m.height {
		t.Fatalf("%dx%d: view has %d rows, want %d", m.width, m.height, len(rows), m.height)
	}
	for i, r := range rows {
		if w := lipgloss.Width(r); w > m.width {
			t.Fatalf("%dx%d: row %d is %d wide", m.width, m.height, i, w)
		}
		rows[i] = ansi.Strip(r)
	}
	return rows
}

func TestFullArt_FillsWindowAtAnySize(t *testing.T) {
	for _, size := range [][2]int{{200, 60}, {110, 34}, {80, 24}, {60, 70}, {40, 16}} {
		m := newModernTestModel(t, newMockPlayer(), size[0], size[1])
		small := m.nowPlayingHeight()
		_ = m.executeCommand("art full")
		view := strings.Join(fullArtRows(t, m), "\n")
		if strings.Contains(view, "Queue ─") || strings.Contains(view, "Vibe ─") {
			t.Errorf("%v: home cards still shown:\n%s", size, view)
		}
		if !strings.Contains(view, "The Testers") {
			t.Errorf("%v: track missing:\n%s", size, view)
		}
		if got := m.nowPlayingHeight(); got <= small {
			t.Errorf("%v: Now Playing height = %d, want more than %d", size, got, small)
		}
	}
}

func TestFullArt_CoverGrowsWithoutChangingArtSetting(t *testing.T) {
	m := newModernTestModel(t, newMockPlayer(), 200, 60)
	_ = m.executeCommand("art full")
	_ = m.View()
	for size := range m.artwork.rendered {
		if size.Height < 40 {
			t.Errorf("cover is %d rows, want at least 40", size.Height)
		}
	}
	if len(m.artwork.rendered) != 1 {
		t.Errorf("rendered %d covers, want 1", len(m.artwork.rendered))
	}
	if m.artMode || m.cfg.AlbumArt {
		t.Error(":art full must not turn on the saved :art setting")
	}
}

func TestFullArt_Leaving(t *testing.T) {
	leave := map[string]func(*Model){
		"esc":        func(m *Model) { _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape}) },
		"command":    func(m *Model) { _ = m.executeCommand("art full") },
		"art toggle": func(m *Model) { _ = m.executeCommand("art") },
		"home tab": func(m *Model) {
			_, zones := m.buildTopBar(m.width)
			for _, z := range zones {
				if z.kind == topHitTab && z.panelIdx < 0 {
					sendMouse(t, m, tea.MouseClickMsg{X: z.x0, Y: 0, Button: tea.MouseLeft})
				}
			}
		},
	}
	for name, fn := range leave {
		t.Run(name, func(t *testing.T) {
			m := newModernTestModel(t, newMockPlayer(), 140, 40)
			_ = m.executeCommand("art full")
			if !m.fullArtActive() {
				t.Fatal("full screen did not start")
			}
			fn(m)
			if m.fullArt {
				t.Error("still full screen")
			}
			if view := strings.Join(fullArtRows(t, m), "\n"); !strings.Contains(view, "Queue") {
				t.Error("home layout did not come back")
			}
		})
	}
}

// Panels, search and the palette need the space below, so they show the normal
// layout, and closing them goes back to full screen.
func TestFullArt_StepsAsideForPanels(t *testing.T) {
	m := newModernTestModel(t, newMockPlayer(), 140, 40)
	_ = m.executeCommand("art full")
	esc := tea.KeyPressMsg{Code: tea.KeyEscape}
	for _, open := range []string{"q", ":", "/", "v"} {
		_ = m.handleKey(tea.KeyPressMsg{Code: rune(open[0]), Text: open})
		if m.fullArtActive() {
			t.Errorf("%q: still full screen", open)
		}
		fullArtRows(t, m)
		_ = m.handleKey(esc)
		if !m.fullArtActive() {
			t.Errorf("%q then esc: did not return to full screen", open)
		}
	}
}

func TestFullArt_Mouse(t *testing.T) {
	mp := newMockPlayer()
	m := newModernTestModel(t, mp, 200, 60)
	m.queueTracks = make([]provider.Track, 100)
	_ = m.executeCommand("art full")
	_, meta := m.buildHeroViewData(m.width)
	sendMouse(t, m, tea.MouseClickMsg{X: (meta.progX0 + meta.progX1) / 2, Y: meta.progY, Button: tea.MouseLeft})
	if !mp.seekCalled || mp.seekPos < 75*time.Second || mp.seekPos > 105*time.Second {
		t.Errorf("clicking mid progress bar seeked to %v, want about 90s", mp.seekPos)
	}

	// The hidden queue and Vibe cards must not react to the status rows.
	sendMouse(t, m, tea.MouseClickMsg{X: 190, Y: 59, Button: tea.MouseLeft})
	if m.vibe.IsFocused() {
		t.Error("click focused the hidden Vibe card")
	}
	sendMouse(t, m, tea.MouseWheelMsg{X: 5, Y: 59, Button: tea.MouseWheelDown})
	if m.queueMiniOffset != 0 {
		t.Error("wheel scrolled the hidden queue")
	}
}

func TestFullArt_NeedsColour(t *testing.T) {
	m := newModernTestModel(t, newMockPlayer(), 140, 40)
	m.supportsArtColor = func() bool { return false }
	if _ = m.executeCommand("art full"); m.fullArt || m.errMsg == "" {
		t.Errorf("fullArt=%v errMsg=%q, want off with a message", m.fullArt, m.errMsg)
	}
}

func TestFullArt_FetchesCoverOnTrackChange(t *testing.T) {
	m := newModernTestModel(t, newMockPlayer(), 140, 40)
	m.stateCh = nil
	next := *m.playerState.Track
	next.ID, next.ArtworkURL = "track-2", "https://example.invalid/next.png"
	if m.wantsArt() {
		t.Fatal("covers wanted while both views are off")
	}
	_ = m.executeCommand("art full")
	s := m.playerState
	s.Track = &next
	_, cmd := m.Update(playerStateMsg(s))
	if cmd == nil || m.artwork.url != next.ArtworkURL {
		t.Errorf("no cover fetch for the new track (url %q)", m.artwork.url)
	}
	// Nothing drawn yet, so the text stands in without leaving full screen.
	if view := strings.Join(fullArtRows(t, m), "\n"); !strings.Contains(view, "The Testers") {
		t.Error("track missing while the cover loads")
	}
}

func TestFullArt_KeysLeaveHiddenQueueAlone(t *testing.T) {
	m := newModernTestModel(t, newMockPlayer(), 140, 40)
	m.queueTracks = make([]provider.Track, 100)
	m.queueMiniOffset = 5
	_ = m.executeCommand("art full")
	down := tea.KeyPressMsg{Code: 'j', Text: "j"}
	up := tea.KeyPressMsg{Code: 'k', Text: "k"}
	for _, key := range []tea.KeyPressMsg{down, down, up, up, up} {
		_ = m.handleKey(key)
		if m.queueMiniOffset != 5 {
			t.Fatalf("%q moved the hidden queue to %d", key.Text, m.queueMiniOffset)
		}
	}
	_ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if _ = m.handleKey(down); m.queueMiniOffset != 6 {
		t.Errorf("queue offset = %d after leaving, want 6", m.queueMiniOffset)
	}
}

// With the Discovery picker open, esc closes the picker, not full screen.
func TestFullArt_ExitHintOnlyWhileFullScreen(t *testing.T) {
	m := newModernTestModel(t, newMockPlayer(), 140, 40)
	hint := func() bool {
		return strings.Contains(ansi.Strip(strings.Join(m.statusLines(m.statusWidth()), " ")), "exit full screen")
	}
	_ = m.executeCommand("art full")
	if !hint() {
		t.Error("no exit hint in full screen")
	}
	_ = m.handleKey(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.vibe.PickerActive() || hint() {
		t.Errorf("picker open=%v, exit hint=%v, want true/false", m.vibe.PickerActive(), hint())
	}
	_ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !m.fullArtActive() || !hint() {
		t.Errorf("after closing the picker: full screen=%v, hint=%v, want true/true", m.fullArtActive(), hint())
	}
}
