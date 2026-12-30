package views

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/provider"
)

func feedWithItems(n, height int) *FeedModel {
	items := make([]provider.RecommendationItem, n)
	for i := range items {
		items[i] = provider.RecommendationItem{ID: string(rune('a' + i)), Kind: "album", Title: "T", Subtitle: "S"}
	}
	f := NewFeed()
	f.SetSize(80, height)
	f.SetRecommendations([]provider.RecommendationGroup{{Title: "G", Items: items}})
	return f
}

func TestFeedModel_StateTransitions(t *testing.T) {
	f := NewFeed()
	if !f.NeedsLoad() {
		t.Fatal("new feed should need load")
	}
	if f.SelectedItem() != nil {
		t.Fatal("empty feed has no selection")
	}
	if !strings.Contains(f.View(), "no recommendations") {
		t.Fatal("empty view missing text")
	}
	f.SetLoading()
	if f.NeedsLoad() || !strings.Contains(f.View(), "loading") {
		t.Fatal("loading state wrong")
	}
	f.SetError(errors.New("boom"))
	if !f.NeedsLoad() || !strings.Contains(f.View(), "could not load") {
		t.Fatal("error state wrong")
	}
	if f.errMsg == "" {
		t.Fatal("errMsg not set")
	}
	f.SetRecommendations(nil)
	if f.state != feedStateEmpty {
		t.Fatal("nil groups should reset to empty")
	}
	f = feedWithItems(2, 10)
	f.Reset()
	if f.state != feedStateEmpty || f.rows != nil {
		t.Fatal("Reset did not clear")
	}
}

func TestFeedModel_AdvanceWithoutItems(t *testing.T) {
	f := NewFeed()
	f.SetRecommendations([]provider.RecommendationGroup{{Title: "Empty"}})
	if f.cursor != 0 {
		t.Fatalf("cursor = %d, want 0", f.cursor)
	}
	if f.SelectedItem() != nil {
		t.Fatal("header row must not be selectable")
	}
	f.cursor = 99
	if f.SelectedItem() != nil {
		t.Fatal("out of range cursor must yield nil")
	}
}

func TestFeedModel_Navigation(t *testing.T) {
	f := NewFeed()
	if cmd := f.Update(tea.KeyPressMsg{Text: "j"}); cmd != nil {
		t.Fatal("update before load must be a no-op")
	}
	f = feedWithItems(8, 4)
	for range 7 {
		f.Update(tea.KeyPressMsg{Text: "j"})
	}
	if f.scroll == 0 {
		t.Fatal("expected scrolling down")
	}
	last := f.cursor
	f.Update(tea.KeyPressMsg{Text: "down"})
	if f.cursor != last {
		t.Fatal("cursor should clamp at last item")
	}
	f.Update(tea.KeyPressMsg{Text: "g"})
	if f.cursor != 1 || f.scroll != 0 {
		t.Fatalf("g: cursor=%d scroll=%d", f.cursor, f.scroll)
	}
	f.Update(tea.KeyPressMsg{Text: "G"})
	if f.cursor != last || f.scroll == 0 {
		t.Fatalf("G: cursor=%d scroll=%d", f.cursor, f.scroll)
	}
	for range 7 {
		f.Update(tea.KeyPressMsg{Text: "k"})
	}
	if f.cursor != 1 || f.scroll != 1 && f.scroll != 0 {
		t.Fatalf("k: cursor=%d scroll=%d", f.cursor, f.scroll)
	}
	f.Update(tea.KeyPressMsg{Text: "up"})
	f.Update(tea.KeyPressMsg{Text: "x"})
	if f.cursor != 1 {
		t.Fatal("cursor should stay at first item")
	}
	// G without needing scroll (short list)
	s := feedWithItems(1, 20)
	s.Update(tea.KeyPressMsg{Text: "G"})
	if s.scroll != 0 {
		t.Fatal("short list should not scroll")
	}
}

func TestFeedModel_ViewRows(t *testing.T) {
	f := feedWithItems(3, 10)
	f.scroll = -5
	v := f.View()
	if f.scroll != 0 {
		t.Fatal("negative scroll should clamp")
	}
	if !strings.Contains(v, "▶") || !strings.Contains(v, "[album]") {
		t.Fatalf("view missing content:\n%s", v)
	}
	f.SetSize(80, 0)
	if f.View() == "" {
		t.Fatal("height 0 should still render one row")
	}
}
