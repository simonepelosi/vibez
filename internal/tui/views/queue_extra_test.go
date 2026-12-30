package views

import (
	"testing"

	"github.com/simone-vibes/vibez/internal/provider"
)

func TestQueue_SetSizeIdempotentSelectAndThemeRefresh(t *testing.T) {
	q := NewQueue()
	q.SetSize(80, 20)
	q.SetSize(80, 20) // idempotent early return

	q.SetTracks([]provider.Track{
		{Title: "First", Artist: "A", Album: "X"},
		{Title: "Second", Artist: "B", Album: "Y"},
	})
	q.Select(1)
	idx, tr := q.SelectedTrack()
	if idx != 1 || tr == nil || tr.Title != "Second" {
		t.Fatalf("SelectedTrack() = (%d, %+v), want index 1 Second", idx, tr)
	}

	// Simulate theme change so View re-applies the list theme.
	q.themeSig = listThemeSig{}
	if v := q.View(); v == "" {
		t.Fatal("View() after theme refresh returned empty")
	}
	if q.themeSig != currentListThemeSig() {
		t.Fatal("expected themeSig to refresh on View()")
	}
}
