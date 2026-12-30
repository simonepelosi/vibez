package tui

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/tui/views"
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
				// A library song's own ID, with no title, makes the player look
				// up its catalog details on load.
				if tr.CatalogID != tr.ID {
					t.Errorf("%s: catalog ID %q, want %q", tr.Title, tr.CatalogID, tr.ID)
				}
			}
			if want := []string{"10", "i.lib", "30"}; !slices.Equal(ids, want) {
				t.Errorf("player got %v, want %v", ids, want)
			}
			if want := []string{"Catalog", "", "Mapped"}; !slices.Equal(titles, want) {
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

// slowLookupPlayer models a player that asks Apple about a track queued by ID
// before it touches the queue. SetQueue's answer waits for release.
type slowLookupPlayer struct {
	*mockPlayer
	mu      sync.Mutex
	queue   []string
	release chan struct{}
}

func (p *slowLookupPlayer) SetQueue(ids []string) error {
	<-p.release
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = slices.Clone(ids)
	return nil
}

func (p *slowLookupPlayer) AppendQueue(ids []string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = append(p.queue, ids...)
	return nil
}

func (p *slowLookupPlayer) SetQueueTracks(tracks []provider.Track, _ provider.Container) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = trackIDs(tracks)
	return nil
}

func (p *slowLookupPlayer) AppendQueueTracks(tracks []provider.Track, _ provider.Container) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = append(p.queue, trackIDs(tracks)...)
	return nil
}

func trackIDs(tracks []provider.Track) []string {
	ids := make([]string, len(tracks))
	for i, t := range tracks {
		ids[i] = t.ID
	}
	return ids
}

func searchingModel(p player.Player) *Model {
	m := newModel(p)
	m.mode = modeSearch
	m.search.SetSize(80, 20)
	m.search.SetResults(&provider.SearchResult{Tracks: []provider.Track{
		{ID: "1", CatalogID: "1", Title: "One", Artist: "A"},
		{ID: "2", CatalogID: "2", Title: "Two", Artist: "B"},
	}}, false, nil)
	return m
}

func TestSlowPlayNowKeepsTracksQueuedAfterIt(t *testing.T) {
	p := &slowLookupPlayer{mockPlayer: newMockPlayer(), release: make(chan struct{})}
	m := searchingModel(p)

	played := make(chan struct{})
	play := m.handleSearchKey("enter", tea.KeyPressMsg{Code: tea.KeyEnter})
	go func() {
		defer close(played)
		play()
	}()
	select {
	case <-played:
	case <-time.After(100 * time.Millisecond): // still waiting for Apple
	}
	m.mode = modeSearch
	m.handleSearchKey("down", tea.KeyPressMsg{Code: tea.KeyDown})
	m.handleSearchKey("tab", tea.KeyPressMsg{Code: tea.KeyTab})()
	close(p.release)
	<-played

	if want := []string{"1", "2"}; !slices.Equal(p.queue, want) {
		t.Errorf("player queue = %v, want %v", p.queue, want)
	}
	if !slices.Equal(p.queue, m.queueIDs) {
		t.Errorf("player queue = %v, but the TUI shows %v", p.queue, m.queueIDs)
	}
}

// runCmds runs cmd and everything it batches, skipping what doesn't finish,
// such as timers.
func runCmds(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				runCmds(c)
			}
		}
	case <-time.After(100 * time.Millisecond):
	}
}

func TestQueueActionsUseTracksAlreadyKnown(t *testing.T) {
	key := func(k string, code rune) func(*Model) tea.Cmd {
		return func(m *Model) tea.Cmd { return m.handleSearchKey(k, tea.KeyPressMsg{Code: code}) }
	}
	send := func(msg tea.Msg) func(*Model) tea.Cmd {
		return func(m *Model) tea.Cmd { _, cmd := m.Update(msg); return cmd }
	}
	two := func() []provider.Track {
		return []provider.Track{
			{ID: "1", CatalogID: "1", Title: "One", Artist: "A"},
			{ID: "2", CatalogID: "2", Title: "Two", Artist: "B"},
		}
	}
	ids := []string{"1", "2"}
	album := provider.Container{Kind: "album", ID: "al.1"}
	item := provider.RecommendationItem{Kind: album.Kind, ID: album.ID}
	for _, tc := range []struct {
		name     string
		act      func(*Model) tea.Cmd
		busy     bool // something is already queued
		set      []string
		appended []string
		from     provider.Container
	}{
		{name: "search play", act: key("enter", tea.KeyEnter), set: ids[:1]},
		{name: "search add", act: key("tab", tea.KeyTab), appended: ids[:1]},
		{name: "feed play", act: send(feedTracksMsg{item: item, tracks: two(), play: true}), set: ids, from: album},
		{name: "feed add", act: send(feedTracksMsg{item: item, tracks: two()}), appended: ids, from: album},
		{name: "feed play next", busy: true, act: send(feedTracksMsg{item: item, tracks: two(), playNext: true}), appended: ids, from: album},
		{name: "feed play next, idle", act: send(feedTracksMsg{item: item, tracks: two(), playNext: true}), set: ids, from: album},
		{name: "album play", act: send(searchCollectionTracksMsg{tracks: two(), play: true, container: album}), set: ids, from: album},
		{name: "album add", act: send(searchCollectionTracksMsg{tracks: two(), container: album}), appended: ids, from: album},
		{name: "library play", act: send(views.PlayTracksMsg{IDs: ids, Tracks: two(), Container: album}), set: ids, from: album},
		{name: "library add", act: send(views.QueueTracksMsg{IDs: ids, Tracks: two(), Container: album}), appended: ids, from: album},
		{name: "play from the queue", act: func(m *Model) tea.Cmd {
			m.queueTracks, m.queueIDs = append([]provider.Track{{ID: "0"}}, two()...), []string{"0", "1", "2"}
			return m.playQueueFrom(1)
		}, set: ids},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &trackQueuePlayer{mockPlayer: newMockPlayer(), t: t}
			m := searchingModel(p)
			if tc.busy {
				m.queueTracks, m.queueIDs = []provider.Track{{ID: "0"}}, []string{"0"}
			}
			runCmds(tc.act(m))
			if got := trackIDs(p.set); !slices.Equal(got, tc.set) {
				t.Errorf("played %v, want %v", got, tc.set)
			}
			if got := trackIDs(p.appended); !slices.Equal(got, tc.appended) {
				t.Errorf("added %v, want %v", got, tc.appended)
			}
			if p.container != tc.from {
				t.Errorf("container = %+v, want %+v", p.container, tc.from)
			}
		})
	}
}

func TestQueueCommandsIgnoreLaterChanges(t *testing.T) {
	p := &trackQueuePlayer{mockPlayer: newMockPlayer(), t: t}
	m := searchingModel(p)
	play := m.handleSearchKey("enter", tea.KeyPressMsg{Code: tea.KeyEnter})
	m.mode = modeSearch
	add := m.handleSearchKey("tab", tea.KeyPressMsg{Code: tea.KeyTab})
	play()
	add()
	if len(p.set) != 1 || len(p.appended) != 1 {
		t.Errorf("played %v and added %v, want one track each", trackIDs(p.set), trackIDs(p.appended))
	}
}

func TestQueueingFallsBackToIDsWithoutMatchingTracks(t *testing.T) {
	type both struct {
		*mockPlayer
		trackQueuer
	}
	p := both{mockPlayer: newMockPlayer()} // calling the nil trackQueuer panics
	one := []provider.Track{{ID: "1"}}
	ids := []string{"1", "2"}
	if err := setQueueTracks(p, one, ids, provider.Container{}); err != nil {
		t.Fatal(err)
	}
	if err := appendQueueTracks(p, one, ids, provider.Container{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.setQueueIDs, ids) || len(p.appendQueueIDs) != 1 || !slices.Equal(p.appendQueueIDs[0], ids) {
		t.Errorf("queued %v then %v, want %v for both", p.setQueueIDs, p.appendQueueIDs, ids)
	}
}

// A playlist dropped for a later choice isn't an error the listener needs to see.
func TestPlayerCmd_IgnoresSupersededRequest(t *testing.T) {
	m := &Model{player: &mockPlayer{}}
	if msg := m.playerCmd(func(player.Player) error { return player.ErrQueueChanged })(); msg != nil {
		t.Errorf("msg = %v, want nil", msg)
	}
	if msg := m.playerCmd(func(player.Player) error { return errors.New("boom") })(); msg == nil {
		t.Error("other errors must still be reported")
	}
}
