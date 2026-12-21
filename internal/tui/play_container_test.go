package tui

import (
	"slices"
	"testing"

	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/tui/views"
)

// containerSpy records the sources passed with queue operations.
type containerSpy map[string]provider.Container

func (s containerSpy) set(ids []string, c provider.Container) {
	for _, id := range ids {
		s[id] = c
	}
}

type containerPlayer struct {
	*mockPlayer
	spy containerSpy
}

func (p *containerPlayer) SetQueueFrom(ids []string, c provider.Container) error {
	p.spy.set(ids, c)
	return p.SetQueue(ids)
}

func (p *containerPlayer) AppendQueueFrom(ids []string, c provider.Container) error {
	p.spy.set(ids, c)
	return p.AppendQueue(ids)
}

func spyModel(t *testing.T) (*Model, containerSpy) {
	t.Helper()
	spy := containerSpy{}
	m := newModel(&containerPlayer{newMockPlayer(), spy})
	return m, spy
}

func wantContainer(t *testing.T, spy containerSpy, ids []string, want provider.Container) {
	t.Helper()
	for _, id := range ids {
		got, ok := spy[id]
		if !ok {
			t.Errorf("%s: no container recorded", id)
			continue
		}
		if got != want {
			t.Errorf("%s: container = %+v, want %+v", id, got, want)
		}
	}
}

func TestContainer_SearchAlbum(t *testing.T) {
	m, spy := spyModel(t)
	tracks, ids := fourTracks()
	_, cmd := m.Update(searchCollectionTracksMsg{
		label:     "A Moon Shaped Pool",
		container: provider.Container{Kind: "album", ID: "1111577933"},
		tracks:    tracks,
		play:      true,
	})
	runCmdTree(cmd)
	wantContainer(t, spy, ids, provider.Container{Kind: "album", ID: "1111577933"})
}

func TestContainer_FeedItem(t *testing.T) {
	for _, queueOnly := range []bool{false, true} {
		m, spy := spyModel(t)
		tracks, ids := fourTracks()
		_, cmd := m.Update(feedTracksMsg{
			item:   provider.RecommendationItem{ID: "pl.1", Kind: "playlist", Title: "P"},
			tracks: tracks,
			play:   !queueOnly,
		})
		runCmdTree(cmd)
		wantContainer(t, spy, ids, provider.Container{Kind: "playlist", ID: "pl.1"})
	}
}

func TestContainer_LibraryMessages(t *testing.T) {
	pl := provider.Container{Kind: "playlist", ID: "p.abc"}

	m, spy := spyModel(t)
	tracks, ids := fourTracks()
	_, cmd := m.Update(views.PlayTracksMsg{IDs: ids, Tracks: tracks, Track: &tracks[0], Container: pl})
	runCmdTree(cmd)
	wantContainer(t, spy, ids, pl)

	m, spy = spyModel(t)
	_, cmd = m.Update(views.QueueTracksMsg{IDs: ids, Tracks: tracks, Label: "P", Container: pl})
	runCmdTree(cmd)
	wantContainer(t, spy, ids, pl)

	// An album grouped from library songs has no ID, so its tracks are
	// recorded as queued on their own.
	m, spy = spyModel(t)
	_, cmd = m.Update(views.QueueTracksMsg{IDs: ids, Tracks: tracks, Label: "Album"})
	runCmdTree(cmd)
	wantContainer(t, spy, ids, provider.Container{})
}

func TestContainer_StationRadioRefill(t *testing.T) {
	m, _ := spyModel(t)
	m.startStationRadio("ra.123", "Station")
	if got := m.radioContainer(true); got != (provider.Container{Kind: "station", ID: "ra.123"}) {
		t.Errorf("station refill container = %+v", got)
	}
	if got := m.radioContainer(false); got != (provider.Container{}) {
		t.Errorf("vibe results container = %+v, want none", got)
	}
	m.enableRadio(provider.Track{ID: "1001"}, false, "song radio")
	if got := m.radioContainer(true); got != (provider.Container{}) {
		t.Errorf("song radio container = %+v, want none", got)
	}
}

func TestContainer_FallsBackToSetQueue(t *testing.T) {
	m := newModel(newMockPlayer())
	tracks, ids := fourTracks()
	_, cmd := m.Update(views.PlayTracksMsg{IDs: ids, Tracks: tracks, Track: &tracks[0], Container: provider.Container{Kind: "album", ID: "1"}})
	runCmdTree(cmd)
	if !slices.Equal(m.queueIDs, ids) {
		t.Errorf("queue = %v", m.queueIDs)
	}
}
