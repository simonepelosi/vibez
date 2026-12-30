package views

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/player"
)

func TestNewEqualizer_DefaultsWhenEmpty(t *testing.T) {
	m := NewEqualizer(nil)
	if len(m.Bands()) == 0 {
		t.Fatal("expected default bands when none are given")
	}
	if m.Cursor() != 0 {
		t.Fatalf("Cursor() = %d, want 0", m.Cursor())
	}
}

func TestEQModel_SelectBandAtX(t *testing.T) {
	m := NewEqualizer([]player.EQBand{{Frequency: 32}, {Frequency: 64}, {Frequency: 125}})
	m.SetSize(30, 20)

	if m.SelectBandAtX(-1) {
		t.Fatal("negative x must not select a band")
	}
	// width=30 with 3 bands -> colW = max(7, (30-2)/3) = 9, so x=9 hits band 1.
	if !m.SelectBandAtX(9) || m.Cursor() != 1 {
		t.Fatalf("SelectBandAtX(9): cursor = %d, want 1", m.Cursor())
	}
	if m.SelectBandAtX(1000) {
		t.Fatal("x beyond the last band must not select")
	}
	empty := &EQModel{}
	if empty.SelectBandAtX(0) {
		t.Fatal("empty model must not select")
	}
}

func TestEQModel_CommandsEmitChange(t *testing.T) {
	m := NewEqualizer([]player.EQBand{{Frequency: 32}, {Frequency: 64}})
	for _, key := range []string{"up", "down", "0", "r"} {
		cmd := m.Update(tea.KeyPressMsg{Text: key})
		if cmd == nil {
			t.Fatalf("key %q returned a nil cmd", key)
		}
		if _, ok := cmd().(EQChangeMsg); !ok {
			t.Fatalf("key %q did not emit EQChangeMsg", key)
		}
	}
	if cmd := m.Update(tea.KeyPressMsg{Text: "left"}); cmd != nil {
		t.Fatal("left must not emit a cmd")
	}
}

func TestEQModel_ViewEmptyAndRender(t *testing.T) {
	if v := (&EQModel{}).View(); v != "" {
		t.Fatalf("empty model View = %q, want empty", v)
	}
	m := NewEqualizer([]player.EQBand{
		{Frequency: 250, Gain: -6},
		{Frequency: 1000, Gain: 6},
		{Frequency: 4000, Gain: 0},
		{Frequency: 16000, Gain: 0},
	})
	m.SetSize(60, 20)
	v := m.View()
	if !strings.Contains(v, "1k") || !strings.Contains(v, "4k") || !strings.Contains(v, "16k") || !strings.Contains(v, "250") {
		t.Fatalf("View missing frequency labels:\n%s", v)
	}
	if m.View() != v {
		t.Fatal("cached view should be stable")
	}
}
