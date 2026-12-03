package tui

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// searchTabX returns the X of the top bar's Search tab, whose click enters
// modeSearch: an easy, visible effect to assert a click was or wasn't handled.
func searchTabX(t *testing.T, m *Model) int {
	t.Helper()
	_, zones := m.buildTopBar(m.width)
	for _, z := range zones {
		if z.kind == topHitSearch {
			return (z.x0 + z.x1) / 2
		}
	}
	t.Fatal("no Search hit zone in top bar")
	return 0
}

func TestView_ReportFocus(t *testing.T) {
	m := newModernTestModel(t, nil, 0, 0)
	if !m.View().ReportFocus {
		t.Fatal("width=0 View().ReportFocus = false, want true")
	}
	m.width, m.height = 120, 36
	if !m.View().ReportFocus {
		t.Fatal("View().ReportFocus = false, want true")
	}
}

func TestMouse_ClickWhileBlurredIsDropped(t *testing.T) {
	m := newModernTestModel(t, newMockPlayer(), 140, 36)
	x := searchTabX(t, m)

	m.Update(tea.BlurMsg{})
	sendMouse(t, m, tea.MouseClickMsg{X: x, Y: 0, Button: tea.MouseLeft})
	if m.mode == modeSearch {
		t.Fatal("focusing click while blurred entered modeSearch")
	}

	// Only the focusing click is dropped; the next one acts.
	sendMouse(t, m, tea.MouseClickMsg{X: x, Y: 0, Button: tea.MouseLeft})
	if m.mode != modeSearch {
		t.Fatalf("second click did not enter modeSearch (mode=%v)", m.mode)
	}
}

func TestMouse_ClickJustAfterFocusIsDropped(t *testing.T) {
	m := newModernTestModel(t, newMockPlayer(), 140, 36)
	x := searchTabX(t, m)

	m.Update(tea.BlurMsg{})
	m.Update(tea.FocusMsg{})
	sendMouse(t, m, tea.MouseClickMsg{X: x, Y: 0, Button: tea.MouseLeft})
	if m.mode == modeSearch {
		t.Fatal("click right after FocusMsg entered modeSearch")
	}
}

func TestMouse_ClickAfterFocusGraceActs(t *testing.T) {
	m := newModernTestModel(t, newMockPlayer(), 140, 36)
	x := searchTabX(t, m)

	m.Update(tea.BlurMsg{})
	m.Update(tea.FocusMsg{})
	m.focusedAt = time.Now().Add(-2 * focusClickGrace)
	sendMouse(t, m, tea.MouseClickMsg{X: x, Y: 0, Button: tea.MouseLeft})
	if m.mode != modeSearch {
		t.Fatalf("click after the grace window did not enter modeSearch (mode=%v)", m.mode)
	}
}

func TestMouse_NoFocusReportingKeepsClicks(t *testing.T) {
	// A terminal without focus reporting never sends Focus/Blur: the first
	// click must act exactly as before.
	m := newModernTestModel(t, newMockPlayer(), 140, 36)
	sendMouse(t, m, tea.MouseClickMsg{X: searchTabX(t, m), Y: 0, Button: tea.MouseLeft})
	if m.mode != modeSearch {
		t.Fatalf("click without focus events did not enter modeSearch (mode=%v)", m.mode)
	}
}

func TestMouse_WheelWhileBlurredStillScrolls(t *testing.T) {
	m := newModernTestModel(t, newMockPlayer(), 140, 36)
	m.Update(tea.BlurMsg{})
	start := m.playerState.Volume
	sendMouse(t, m, tea.MouseWheelMsg{X: 1, Y: 0, Button: tea.MouseWheelDown})
	if m.playerState.Volume >= start {
		t.Fatalf("wheel while blurred did not adjust volume (%v -> %v)", start, m.playerState.Volume)
	}
	if !m.blurred {
		t.Fatal("wheel event cleared blurred")
	}
}
