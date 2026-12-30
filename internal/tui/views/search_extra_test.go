package views

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/provider"
)

func TestPlaybackID_FallbackToID(t *testing.T) {
	if got := PlaybackID(provider.Track{ID: "raw-id"}); got != "raw-id" {
		t.Fatalf("PlaybackID fallback = %q, want %q", got, "raw-id")
	}
}

func TestSearchModel_ResetEmptyHelpersAndArtistErrView(t *testing.T) {
	prov := &mockProvider{
		searchResult: &provider.SearchResult{
			Tracks: []provider.Track{{ID: "t1", Title: "Found"}},
		},
	}
	m := NewSearch(prov)
	m.SetSize(80, 12)

	// Empty-state guards
	if m.SelectedArtist() != nil {
		t.Fatal("SelectedArtist on empty model must be nil")
	}
	m.CloseArtist() // no-op when no artist open
	m.Focus()
	m.SetCursor(0)

	// Artist drill-down error view and empty-albums view
	m.OpenArtist(provider.Artist{ID: "a1", Name: "The Artist"})
	m.SetArtistAlbums("a1", nil, errors.New("albums unavailable"))
	if v := m.View(); !strings.Contains(v, "albums unavailable") {
		t.Fatalf("artist error view missing error:\n%s", v)
	}
	m.SetArtistAlbums("a1", nil, nil)
	if v := m.View(); !strings.Contains(v, "no albums") {
		t.Fatalf("artist empty view missing 'no albums':\n%s", v)
	}

	// Reset clears everything
	m.Reset()
	if m.results != nil || m.rows != nil || m.artist != nil || m.loading || m.err != nil {
		t.Fatalf("Reset did not clear model state: %+v", m)
	}

	// scheduleSearch execution
	cmd := m.scheduleSearch("ambient")
	if cmd == nil {
		t.Fatal("scheduleSearch returned nil cmd")
	}
	msg, ok := cmd().(searchResultMsg)
	if !ok || msg.err != nil || msg.result == nil || len(msg.result.Tracks) != 1 {
		t.Fatalf("scheduleSearch msg = %+v, want 1 track result", msg)
	}
}

func TestSearchModel_PageUpAndPageDown(t *testing.T) {
	tracks := make([]provider.Track, 8)
	for i := range tracks {
		tracks[i] = provider.Track{ID: string(rune('a' + i)), Title: "T"}
	}
	m := NewSearch(&mockProvider{})
	m.SetSize(80, 6)
	m.SetResults(&provider.SearchResult{Tracks: tracks}, false, nil)

	// First pgdown moves 5 items (0 -> 5), second hits the end (5 -> 7) and breaks early.
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if m.SelectedIndex() != 5 {
		t.Fatalf("after 1st pgdown: index = %d, want 5", m.SelectedIndex())
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if m.SelectedIndex() != 7 {
		t.Fatalf("after 2nd pgdown: index = %d, want 7", m.SelectedIndex())
	}

	// First pgup moves 5 items (7 -> 2), second hits the top (2 -> 0) and breaks early.
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if m.SelectedIndex() != 2 {
		t.Fatalf("after 1st pgup: index = %d, want 2", m.SelectedIndex())
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if m.SelectedIndex() != 0 {
		t.Fatalf("after 2nd pgup: index = %d, want 0", m.SelectedIndex())
	}
}
