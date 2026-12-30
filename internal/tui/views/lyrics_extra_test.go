package views

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/lyrics"
)

func TestLyrics_LoadingResetEmptyAndResize(t *testing.T) {
	l := NewLyrics()
	l.SetSize(80, 10)
	l.SetSize(80, 10) // idempotent early return

	if v := l.View(); !strings.Contains(v, "no lyrics found") {
		t.Fatalf("empty View = %q, want 'no lyrics found'", v)
	}
	if cmd := l.Update(tea.KeyPressMsg{Text: "j"}); cmd != nil {
		t.Fatal("Update on empty lyrics must return nil")
	}
	if idx := l.findLineIndex(time.Second); idx != -1 {
		t.Fatalf("findLineIndex on empty = %d, want -1", idx)
	}
	l.SetPosition(time.Second) // no-op when empty
	l.ensureCursorVisible()    // no-op when cursor < 0

	l.SetLoading()
	if v := l.View(); !strings.Contains(v, "fetching lyrics") {
		t.Fatalf("loading View = %q, want 'fetching lyrics'", v)
	}

	l.Reset()
	if l.loading || len(l.lines) != 0 || !strings.Contains(l.View(), "no lyrics found") {
		t.Fatalf("Reset did not clear state: loading=%v view=%q", l.loading, l.View())
	}
}

func TestLyrics_UnsortedAndFastPathAndWordProgress(t *testing.T) {
	// Unsorted synced lyrics exercise linesAreSorted == false and linear scan in findLineIndex.
	l := NewLyrics()
	l.SetSize(80, 5)
	l.SetLyrics(&lyrics.Result{
		Synced: true,
		Lines: []lyrics.Line{
			{Start: 5 * time.Second, Text: "Line 1"},
			{Start: 2 * time.Second, Text: "Line 2"},
			{Start: 10 * time.Second, Text: "Line 3"},
		},
	}, nil)
	if l.sorted {
		t.Fatal("expected sorted=false for out-of-order timestamps")
	}
	l.SetPosition(6 * time.Second)
	if l.currentIdx != 1 {
		t.Fatalf("unsorted currentIdx = %d, want 1", l.currentIdx)
	}

	// Sorted synced lyrics: fast path cur+1, word progression on same line,
	// wordless active line rendering, and empty-line rendering.
	l.SetLyrics(&lyrics.Result{
		Synced: true,
		Lines: []lyrics.Line{
			{
				Start: 1 * time.Second,
				Text:  "one two",
				Words: []lyrics.Word{
					{Start: 1 * time.Second, Text: "one "},
					{Start: 2 * time.Second, Text: "two"},
				},
			},
			{Start: 3 * time.Second, Text: "plain active line"},
			{Start: 6 * time.Second, Text: ""},
			{Start: 9 * time.Second, Text: "line four"},
		},
	}, nil)

	// Start on line 0 with 1 word active, then advance within the same line to 2 words.
	l.SetPosition(1500 * time.Millisecond)
	if l.currentIdx != 0 || l.activeWords != 1 {
		t.Fatalf("initial word state: idx=%d words=%d", l.currentIdx, l.activeWords)
	}
	l.SetPosition(2500 * time.Millisecond)
	if l.currentIdx != 0 || l.activeWords != 2 {
		t.Fatalf("updated word state: idx=%d words=%d", l.currentIdx, l.activeWords)
	}

	// Advance by exactly one line -> hits fast path `return cur + 1` and wordless active line.
	l.SetPosition(4 * time.Second)
	if l.currentIdx != 1 {
		t.Fatalf("fast-path currentIdx = %d, want 1", l.currentIdx)
	}
	v := l.View()
	if !strings.Contains(v, "plain active line") {
		t.Fatalf("View missing active wordless line:\n%s", v)
	}

	// Move cursor onto the empty line (index 2) while not following -> renders "▸ ♪".
	l.Update(tea.KeyPressMsg{Text: "j"})
	if l.cursor != 2 || l.follow {
		t.Fatalf("after j: cursor=%d follow=%v", l.cursor, l.follow)
	}
	if v := l.View(); !strings.Contains(v, "▸ ♪") {
		t.Fatalf("View missing empty-line indicator:\n%s", v)
	}
}

func TestLyrics_SyncedAndUnsyncedNavigationAndBack(t *testing.T) {
	// Synced lyrics: cursor < 0 init on Update, Back() when currentIdx < 0, k/g/G/scroll up.
	l := NewLyrics()
	l.SetSize(80, 2)
	l.SetLyrics(&lyrics.Result{
		Synced: true,
		Lines: []lyrics.Line{
			{Start: 1 * time.Second, Text: "L0"},
			{Start: 2 * time.Second, Text: "L1"},
			{Start: 3 * time.Second, Text: "L2"},
			{Start: 4 * time.Second, Text: "L3"},
			{Start: 5 * time.Second, Text: "L4"},
		},
	}, nil)

	// cursor starts at -1, currentIdx is -1.
	l.Update(tea.KeyPressMsg{Text: "j"})
	if l.cursor != 1 || l.follow {
		t.Fatalf("after first j: cursor=%d follow=%v", l.cursor, l.follow)
	}
	if !l.Back() || !l.follow || l.cursor != 0 || l.scroll != 0 {
		t.Fatalf("Back() with currentIdx=-1: follow=%v cursor=%d scroll=%d", l.follow, l.cursor, l.scroll)
	}

	// Jump to bottom (G) then step up (k) so cursor < scroll triggers scroll adjustment, then g.
	l.Update(tea.KeyPressMsg{Text: "G"})
	if l.cursor != 4 || l.scroll != 3 {
		t.Fatalf("after G: cursor=%d scroll=%d", l.cursor, l.scroll)
	}
	l.Update(tea.KeyPressMsg{Text: "k"})
	l.Update(tea.KeyPressMsg{Text: "k"})
	if l.cursor != 2 || l.scroll != 2 {
		t.Fatalf("after two k: cursor=%d scroll=%d", l.cursor, l.scroll)
	}
	l.Update(tea.KeyPressMsg{Text: "g"})
	if l.cursor != 0 || l.scroll != 0 {
		t.Fatalf("after g: cursor=%d scroll=%d", l.cursor, l.scroll)
	}

	// Unsynced lyrics scrolling: j/down, k/up, G, g, and SetPosition no-op.
	plain := NewLyrics()
	plain.SetSize(80, 2)
	plain.SetLyrics(&lyrics.Result{
		Synced: false,
		Lines: []lyrics.Line{
			{Text: "A"}, {Text: "B"}, {Text: "C"}, {Text: "D"}, {Text: "E"},
		},
	}, nil)
	plain.SetPosition(5 * time.Second) // no-op for unsynced
	plain.Update(tea.KeyPressMsg{Text: "j"})
	if plain.scroll != 1 {
		t.Fatalf("unsynced j scroll = %d, want 1", plain.scroll)
	}
	plain.Update(tea.KeyPressMsg{Text: "k"})
	if plain.scroll != 0 {
		t.Fatalf("unsynced k scroll = %d, want 0", plain.scroll)
	}
	plain.Update(tea.KeyPressMsg{Text: "G"})
	if plain.scroll != 3 {
		t.Fatalf("unsynced G scroll = %d, want 3", plain.scroll)
	}
	plain.Update(tea.KeyPressMsg{Text: "g"})
	if plain.scroll != 0 {
		t.Fatalf("unsynced g scroll = %d, want 0", plain.scroll)
	}
}
