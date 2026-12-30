package tui

import (
	"slices"
	"testing"

	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/vibe"
)

// trackQueuePlayer records the tracks it is handed. Queueing by ID can wait on
// the network, so doing that from Update fails the test.
type trackQueuePlayer struct {
	*mockPlayer
	t         *testing.T
	set       []provider.Track
	appended  []provider.Track
	container provider.Container
}

func (p *trackQueuePlayer) SetQueueTracks(tracks []provider.Track, c provider.Container) error {
	p.set, p.container = tracks, c
	return nil
}

func (p *trackQueuePlayer) AppendQueueTracks(tracks []provider.Track, c provider.Container) error {
	p.appended, p.container = tracks, c
	return nil
}

func (p *trackQueuePlayer) SetQueue([]string) error {
	p.t.Error("SetQueue called from Update")
	return nil
}

func (p *trackQueuePlayer) AppendQueue([]string) error {
	p.t.Error("AppendQueue called from Update")
	return nil
}

func TestSearchResultsQueueWithoutLookingTracksUpAgain(t *testing.T) {
	results := func() []provider.Track {
		return []provider.Track{
			{ID: "10", Title: "Catalog", Artist: "A"},
			{ID: "i.lib", CatalogID: "20", Title: "Library", Artist: "B"},
			{ID: "x", CatalogID: "30", Title: "Mapped", Artist: "C"},
		}
	}
	for _, tc := range []struct {
		name  string
		idle  bool
		msg   vibeResultMsg
		setup func(*Model)
		want  provider.Container
	}{
		{name: "discovery", msg: vibeResultMsg{discovery: true}, setup: func(m *Model) { m.discovery.enabled = true }},
		{name: "radio", msg: vibeResultMsg{radio: true}, setup: func(m *Model) {
			m.radio.enabled = true
			m.radio.seed = &provider.Track{ID: "ra.1"}
		}, want: provider.Container{Kind: "station", ID: "ra.1"}},
		{name: "vibe append", msg: vibeResultMsg{action: vibe.ActionQueueAppend}},
		{name: "vibe play now", idle: true, msg: vibeResultMsg{action: vibe.ActionPlayNow}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &trackQueuePlayer{mockPlayer: newMockPlayer(), t: t}
			m := newModel(p)
			if !tc.idle {
				seed := provider.Track{ID: "1", Title: "Seed", Artist: "S"}
				m.playerState.Track = &seed
				m.playerState.Playing = true
				m.queueTracks, m.queueIDs = []provider.Track{seed}, []string{"1"}
			}
			if tc.setup != nil {
				tc.setup(m)
			}
			tc.msg.tracks = results()
			m.Update(tc.msg)

			got := p.appended
			if tc.idle {
				got = p.set
			}
			var ids, titles []string
			for _, tr := range got {
				ids = append(ids, tr.ID)
				titles = append(titles, tr.Title)
				// A library song's own ID makes the player resolve it on load.
				if tr.CatalogID != tr.ID {
					t.Errorf("%s: catalog ID %q, want %q", tr.Title, tr.CatalogID, tr.ID)
				}
			}
			if want := []string{"10", "i.lib", "30"}; !slices.Equal(ids, want) {
				t.Errorf("player got %v, want %v", ids, want)
			}
			if want := []string{"Catalog", "Library", "Mapped"}; !slices.Equal(titles, want) {
				t.Errorf("titles = %v, want %v", titles, want)
			}
			if p.container != tc.want {
				t.Errorf("container = %+v, want %+v", p.container, tc.want)
			}
			if n := len(m.queueIDs); !slices.Equal(m.queueIDs[n-3:], []string{"10", "i.lib", "30"}) {
				t.Errorf("TUI queue = %v", m.queueIDs)
			}
		})
	}
}
