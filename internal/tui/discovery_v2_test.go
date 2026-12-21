package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/discovery"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/tui/views"
)

func TestDiscoveryV2_AutoModeDropsQueueAheadAndUsesLookaheadRefill(t *testing.T) {
	mp := newMockPlayer()
	prov := &searchMockProvider{tracks: []provider.Track{
		{ID: "d1", Title: "Fresh 1", Artist: "Artist 1"},
		{ID: "d2", Title: "Fresh 2", Artist: "Artist 2"},
		{ID: "d3", Title: "Fresh 3", Artist: "Artist 3"},
		{ID: "d4", Title: "Fresh 4", Artist: "Artist 4"},
	}}
	m := New(testCfg(), prov, mp, Options{})
	seed := provider.Track{ID: "seed", Title: "Current", Artist: "Seed Artist"}
	m.playerState.Track = &seed
	m.queueTracks = []provider.Track{
		seed,
		{ID: "old1", Title: "Leftover 1", Artist: "Album Artist"},
		{ID: "old2", Title: "Leftover 2", Artist: "Album Artist"},
	}
	m.queueIDs = []string{"seed", "old1", "old2"}

	// Confirming a metric starts continuous auto-discovery with lookahead cap.
	_, cmd := m.Update(views.DiscoveryMetricSelectedMsg{Similarity: 0.75})
	if !m.discovery.enabled || !m.discovery.autoMode {
		t.Fatalf("expected auto discovery enabled, got enabled=%v auto=%v", m.discovery.enabled, m.discovery.autoMode)
	}
	if m.discovery.refillCap != discovery.DefaultAutoRefillCap {
		t.Errorf("refillCap = %d, want %d", m.discovery.refillCap, discovery.DefaultAutoRefillCap)
	}
	if len(m.queueTracks) != 1 || m.queueTracks[0].ID != "seed" {
		t.Fatalf("auto discovery should clear tracks ahead of seed, got %+v", m.queueTracks)
	}
	if cmd == nil {
		t.Fatal("expected sequenced drop + discovery search cmd")
	}

	// Simulate refill landing (4 tracks ahead -> total 5).
	_, _ = m.Update(vibeResultMsg{
		discovery:       true,
		discoveryGen:    m.discovery.generation,
		discoverySource: "Apple similar · Last.fm",
		tracks:          prov.tracks,
	})
	if m.discovery.discoveredCount != 4 {
		t.Errorf("discoveredCount = %d, want 4", m.discovery.discoveredCount)
	}
	if m.discovery.lastSource != "Apple similar · Last.fm" {
		t.Errorf("lastSource = %q, want Apple similar · Last.fm", m.discovery.lastSource)
	}

	// Advancing to track index 1 (3 tracks remaining ahead) must NOT trigger refill yet.
	_, _ = m.Update(playerStateMsg(player.State{Track: &prov.tracks[0], Playing: true}))
	if m.discovery.refilling {
		t.Error("refill should not trigger with 3 tracks remaining ahead")
	}

	// Advancing to track index 2 (2 tracks remaining ahead <= AutoRefillThreshold) MUST trigger refill.
	_, _ = m.Update(playerStateMsg(player.State{Track: &prov.tracks[1], Playing: true}))
	if !m.discovery.refilling {
		t.Error("lookahead refill should trigger once <= 2 tracks remain ahead")
	}
}

func TestDiscoveryV2_StaleGenerationResultsAreDropped(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	seed := provider.Track{ID: "seed", Title: "Seed", Artist: "Artist"}
	m.playerState.Track = &seed
	_ = m.startDiscovery(true, 4)
	oldGen := m.discovery.generation

	// Stopping discovery bumps generation; stale result from oldGen must be ignored.
	m.stopDiscovery(true)
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: oldGen,
		tracks:       []provider.Track{{ID: "stale", Title: "Stale Track", Artist: "Other"}},
	})
	if len(m.queueTracks) != 0 {
		t.Fatalf("stale discovery result leaked into queue: %+v", m.queueTracks)
	}

	// Adjusting similarity with '+' while refilling also bumps generation.
	_ = m.startDiscovery(true, 4)
	simGen := m.discovery.generation
	_, _ = m.Update(tea.KeyPressMsg{Code: '+', Text: "+"})
	if m.discovery.generation == simGen {
		t.Fatal("'+' in discovery mode should bump generation")
	}
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: simGen,
		tracks:       []provider.Track{{ID: "stale2", Title: "Old Sim Track", Artist: "Other"}},
	})
	if len(m.queueTracks) != 0 {
		t.Fatalf("stale pre-similarity-change discovery result leaked into queue: %+v", m.queueTracks)
	}
}

func TestDiscoveryV2_DislikeExcludesArtistAndPurgesUpcomingQueue(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	bad1 := provider.Track{ID: "b1", CatalogID: "b1", Title: "Bad 1", Artist: "Annoying Band"}
	bad2 := provider.Track{ID: "b2", CatalogID: "b2", Title: "Bad 2", Artist: "Annoying Band"}
	good := provider.Track{ID: "g1", CatalogID: "g1", Title: "Good 1", Artist: "Great Band"}

	m.playerState.Track = &bad1
	m.queueTracks = []provider.Track{bad1, bad2, good}
	m.queueIDs = []string{"b1", "b2", "g1"}
	m.discovery.enabled = true
	m.discovery.autoMode = true
	m.discovery.similarity = 0.70
	m.discovery.seed = &good

	_, cmd := m.Update(rateSongMsg{
		trackID:   "b1",
		catalogID: "b1",
		title:     "Bad 1",
		track:     bad1,
		rating:    provider.RatingDisliked,
	})
	if cmd == nil {
		t.Fatal("expected sequenced queue-removal + next + refill cmd")
	}
	if !m.discovery.dislikedArtists[discovery.NormalizeArtist("Annoying Band")] {
		t.Fatal("disliked artist was not recorded in session blacklist")
	}
	// bad2 (strictly after current slot) should have been purged; bad1 & good remain.
	if len(m.queueTracks) != 2 || m.queueTracks[0].ID != "b1" || m.queueTracks[1].ID != "g1" {
		t.Fatalf("queueTracks after dislike = %+v, want [b1, g1]", m.queueTracks)
	}

	// In-flight refill returning another track by Annoying Band must be filtered out.
	m.discovery.refilling = true
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: m.discovery.generation,
		tracks: []provider.Track{
			{ID: "b3", Title: "Bad 3", Artist: "Annoying Band"},
			{ID: "g2", Title: "Good 2", Artist: "Another Good Band"},
		},
	})
	for _, qt := range m.queueTracks[1:] {
		if qt.Artist == "Annoying Band" {
			t.Errorf("disliked artist slipped into upcoming queue: %+v", qt)
		}
	}
}

func TestDiscoveryV2_AdaptiveDriftLoveAndCommands(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	seed := provider.Track{ID: "s1", Title: "Seed One", Artist: "Origin"}
	next := provider.Track{ID: "s2", Title: "Discovered Gem", Artist: "New Artist"}
	loved := provider.Track{ID: "s3", Title: "Loved Track", Artist: "Fav Artist"}

	m.playerState.Track = &seed
	m.queueTracks = []provider.Track{seed, next, loved}
	m.queueIDs = []string{"s1", "s2", "s3"}
	_ = m.startDiscovery(true, 4)
	m.discovery.refilling = false

	// Toggle drift via 'D'.
	_, _ = m.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
	if !m.discovery.drift {
		t.Fatal("'D' key in discovery mode should enable adaptive drift")
	}

	// Playing a new track while drift is ON shifts the active seed.
	_, _ = m.Update(playerStateMsg(player.State{Track: &next, Playing: true}))
	if m.discovery.seed == nil || m.discovery.seed.ID != "s2" {
		t.Fatalf("seed did not drift to playing track: %+v", m.discovery.seed)
	}

	// Loving a track records lovedSeeds and shifts seed when drift is ON.
	_, _ = m.Update(rateSongMsg{
		trackID: "s3",
		title:   "Loved Track",
		track:   loved,
		rating:  provider.RatingLoved,
	})
	if len(m.discovery.lovedSeeds) != 1 || m.discovery.lovedSeeds[0].ID != "s3" {
		t.Fatalf("lovedSeeds = %+v, want [s3]", m.discovery.lovedSeeds)
	}
	if m.discovery.seed == nil || m.discovery.seed.ID != "s3" {
		t.Fatalf("seed did not shift to loved track: %+v", m.discovery.seed)
	}

	// ':discover drift' toggles drift off.
	m.executeCommand("discover drift")
	if m.discovery.drift {
		t.Fatal(":discover drift should toggle drift off")
	}

	// ':discover refresh' bumps generation and refreshes upcoming queue.
	genBefore := m.discovery.generation
	m.playerState.Track = &seed
	m.queueTracks = []provider.Track{seed, next, loved}
	m.queueIDs = []string{"s1", "s2", "s3"}
	cmd := m.executeCommand("discover refresh")
	if cmd == nil || m.discovery.generation <= genBefore {
		t.Fatalf(":discover refresh should bump generation and return refill cmd (gen %d -> %d)", genBefore, m.discovery.generation)
	}
	if len(m.queueTracks) != 1 {
		t.Fatalf(":discover refresh should drop upcoming tracks, got %+v", m.queueTracks)
	}
}

func TestDiscoveryV2_VibeViewRendersSourceDriftAndCount(t *testing.T) {
	v := views.NewVibe()
	v.SetDiscovery(views.DiscoveryInfo{
		Active:     true,
		SeedArtist: "Daft Punk",
		SeedTitle:  "Digital Love",
		Similarity: 0.75,
		AutoMode:   true,
		Count:      4,
		Source:     "Apple similar · Last.fm",
		Discovered: 8,
		Drift:      true,
	})
	lines := v.Lines(54, 12, 0)
	if len(lines) != 12 {
		t.Fatalf("len(lines) = %d, want 12", len(lines))
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"Daft Punk", "drift", "+8 queued", "Apple similar"} {
		if !strings.Contains(joined, want) {
			t.Errorf("rendered discovery panel missing %q:\n%s", want, joined)
		}
	}
}
