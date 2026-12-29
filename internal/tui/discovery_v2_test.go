package tui

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/discovery"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/tui/views"
)

type indexedMockPlayer struct {
	*mockPlayer
	queueIdx   int
	removedIdx []int
}

func (p *indexedMockPlayer) QueueIndex() int { return p.queueIdx }

func (p *indexedMockPlayer) RemoveFromQueue(idx int) error {
	p.removedIdx = append(p.removedIdx, idx)
	return p.mockPlayer.RemoveFromQueue(idx)
}

func TestDiscoveryV2_AutoModeDropsQueueOnResultsAndUsesLookaheadRefill(t *testing.T) {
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

	// Confirming a metric starts auto-discovery with lookahead cap, preserving
	// the existing queue until results arrive so a failed search loses nothing.
	_, cmd := m.Update(views.DiscoveryMetricSelectedMsg{Similarity: 0.75})
	if !m.discovery.enabled || !m.discovery.autoMode {
		t.Fatalf("expected auto discovery enabled, got enabled=%v auto=%v", m.discovery.enabled, m.discovery.autoMode)
	}
	if m.discovery.refillCap != discovery.DefaultAutoRefillCap {
		t.Errorf("refillCap = %d, want %d", m.discovery.refillCap, discovery.DefaultAutoRefillCap)
	}
	if len(m.queueTracks) != 3 {
		t.Fatalf("queue should be preserved until results arrive, got %+v", m.queueTracks)
	}
	if cmd == nil {
		t.Fatal("expected discovery search cmd")
	}

	// Simulate refill landing (4 tracks replace old1/old2 atomically -> total 5).
	_, _ = m.Update(vibeResultMsg{
		discovery:       true,
		discoveryGen:    m.discovery.generation,
		discoverySource: "Apple similar · Last.fm",
		tracks:          prov.tracks,
	})
	if len(m.queueTracks) != 5 || m.queueTracks[0].ID != "seed" || m.queueTracks[1].ID != "d1" {
		t.Fatalf("expected leftover tracks replaced atomically on arrival, got %+v", m.queueTracks)
	}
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

func TestDiscoveryV2_FailedFirstSearchAndRefreshPreserveQueue(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	seed := provider.Track{ID: "seed", Title: "Current", Artist: "Seed Artist"}
	old1 := provider.Track{ID: "old1", Title: "Album Track 2", Artist: "Seed Artist"}
	old2 := provider.Track{ID: "old2", Title: "Album Track 3", Artist: "Seed Artist"}
	m.playerState.Track = &seed
	m.queueTracks = []provider.Track{seed, old1, old2}
	m.queueIDs = []string{"seed", "old1", "old2"}

	// First search fails: queue must survive and triggeredForID stays empty.
	_ = m.startDiscovery(true, 4)
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: m.discovery.generation,
		err:          errors.New("network error"),
	})
	if len(m.queueTracks) != 3 || m.queueTracks[1].ID != "old1" || m.queueTracks[2].ID != "old2" {
		t.Fatalf("failed first search wiped queue: %+v", m.queueTracks)
	}
	if m.discovery.triggeredForID != "" {
		t.Errorf("failed search left triggeredForID = %q, want empty", m.discovery.triggeredForID)
	}

	// Failed ':discover refresh' must also preserve upcoming tracks.
	_ = m.executeCommand("discover refresh")
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: m.discovery.generation,
		err:          errors.New("network error"),
	})
	if len(m.queueTracks) != 3 {
		t.Fatalf("failed refresh wiped queue: %+v", m.queueTracks)
	}
}

func TestDiscoveryV2_DuplicateQueueEntriesUseQueueIndex(t *testing.T) {
	// Queue is [A, B, A, C] with the SECOND A (index 2) playing.
	// Using QueueIndex() ensures neither atomic drop nor dislike purge touches slot 2.
	imp := &indexedMockPlayer{mockPlayer: newMockPlayer(), queueIdx: 2}
	m := New(testCfg(), &mockProvider{}, imp, Options{})
	a := provider.Track{ID: "A", Title: "Track A", Artist: "Artist A"}
	b := provider.Track{ID: "B", Title: "Track B", Artist: "Artist B"}
	c := provider.Track{ID: "C", Title: "Track C", Artist: "Artist A"}
	m.playerState.Track = &a
	m.queueTracks = []provider.Track{a, b, a, c}
	m.queueIDs = []string{"A", "B", "A", "C"}

	// 1. Atomic drop on discovery arrival must only remove index 3 (C), keeping [A, B, A].
	_ = m.startDiscovery(true, 4)
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: m.discovery.generation,
		tracks:       []provider.Track{{ID: "D", Title: "Track D", Artist: "Artist D"}},
	})
	if len(imp.removedIdx) != 1 || imp.removedIdx[0] != 3 {
		t.Fatalf("removedIdx = %v, want only [3] (never touching playing index 2)", imp.removedIdx)
	}
	if len(m.queueTracks) != 4 || m.queueTracks[2].ID != "A" || m.queueTracks[3].ID != "D" {
		t.Fatalf("queueTracks = %+v, want [A, B, A, D]", m.queueTracks)
	}

	// 2. Dislike purge on [A, B, A, C2] with second A playing (index 2) only purges index 3.
	imp.removedIdx = nil
	m.queueTracks = []provider.Track{a, b, a, c}
	m.queueIDs = []string{"A", "B", "A", "C"}
	m.discovery.similarity = 0.70
	m.discovery.refilling = true // suppress refill trigger
	_, _ = m.Update(rateSongMsg{
		trackID: "A",
		title:   "Track A",
		track:   a,
		rating:  provider.RatingDisliked,
	})
	if len(m.queueTracks) != 3 || m.queueTracks[0].ID != "A" || m.queueTracks[2].ID != "A" {
		t.Fatalf("dislike purge touched playing/earlier duplicate slot: %+v", m.queueTracks)
	}
}

func TestDiscoveryV2_StaleGenerationAndPlusMinusCancelDebounce(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	seed := provider.Track{ID: "seed", Title: "Seed", Artist: "Artist"}
	m.playerState.Track = &seed
	_ = m.startDiscovery(true, 4)
	oldGen := m.discovery.generation

	var cancelled atomic.Bool
	m.discovery.cancel = func() { cancelled.Store(true) }

	// Stopping discovery cancels active context and bumps generation; stale result is ignored.
	m.stopDiscovery(true)
	if !cancelled.Load() {
		t.Fatal("stopDiscovery should cancel in-flight search context")
	}
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: oldGen,
		tracks:       []provider.Track{{ID: "stale", Title: "Stale Track", Artist: "Other"}},
	})
	if len(m.queueTracks) != 0 {
		t.Fatalf("stale discovery result leaked into queue: %+v", m.queueTracks)
	}

	// Adjusting similarity with '+' while refilling cancels old search and debounces re-search.
	_ = m.startDiscovery(true, 4)
	cancelled.Store(false)
	m.discovery.cancel = func() { cancelled.Store(true) }
	simGen := m.discovery.generation
	_, tickCmd := m.Update(tea.KeyPressMsg{Code: '+', Text: "+"})
	if !cancelled.Load() {
		t.Fatal("'+' while refilling should cancel in-flight search")
	}
	if m.discovery.generation == simGen {
		t.Fatal("'+' in discovery mode should bump generation")
	}
	if tickCmd == nil {
		t.Fatal("'+' while refilling should schedule debounce tick")
	}
	// A second rapid '+' bumps generation again so the first debounce tick is ignored.
	firstDebounceGen := m.discovery.generation
	_, _ = m.Update(tea.KeyPressMsg{Code: '+', Text: "+"})
	_, staleDebounceCmd := m.Update(discoveryDebounceMsg{gen: firstDebounceGen, authGen: m.authGen})
	if staleDebounceCmd != nil {
		t.Fatal("stale debounce tick should not launch a search")
	}
	// Latest debounce tick launches exactly one search.
	_, liveDebounceCmd := m.Update(discoveryDebounceMsg{gen: m.discovery.generation, authGen: m.authGen})
	if liveDebounceCmd == nil {
		t.Fatal("current debounce tick should launch a discovery search")
	}
}

func TestDiscoveryV2_DislikeCollabUndoAndUnknownArtist(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	collab := provider.Track{ID: "c1", CatalogID: "c1", Title: "Rich Flex", Artist: "Drake & 21 Savage"}
	drakeSolo := provider.Track{ID: "d1", CatalogID: "d1", Title: "Passionfruit", Artist: "Drake"}
	savageSolo := provider.Track{ID: "s1", CatalogID: "s1", Title: "Bank Account", Artist: "21 Savage"}
	good := provider.Track{ID: "g1", CatalogID: "g1", Title: "Good 1", Artist: "Great Band"}

	m.playerState.Track = &collab
	m.queueTracks = []provider.Track{collab, drakeSolo, savageSolo, good}
	m.queueIDs = []string{"c1", "d1", "s1", "g1"}
	m.discovery.enabled = true
	m.discovery.autoMode = true
	m.discovery.similarity = 0.70
	m.discovery.seed = &good

	// Disliking "Drake & 21 Savage" must ban and purge both Drake and 21 Savage solo tracks.
	_, cmd := m.Update(rateSongMsg{
		trackID:   "c1",
		catalogID: "c1",
		title:     "Rich Flex",
		track:     collab,
		rating:    provider.RatingDisliked,
		prev:      provider.RatingNone,
	})
	if cmd == nil {
		t.Fatal("expected sequenced queue-removal + next + refill cmd")
	}
	if len(m.queueTracks) != 2 || m.queueTracks[0].ID != "c1" || m.queueTracks[1].ID != "g1" {
		t.Fatalf("queueTracks after collab dislike = %+v, want [c1, g1]", m.queueTracks)
	}
	if !discovery.IsDislikedArtist("Drake", m.discovery.dislikedArtists) ||
		!discovery.IsDislikedArtist("21 Savage", m.discovery.dislikedArtists) {
		t.Fatalf("collab ban missing individual artists: %v", m.discovery.dislikedArtists)
	}

	// Undoing the dislike (RatingNone with prev=RatingDisliked) must lift both skipped and artist ban.
	_, _ = m.Update(rateSongMsg{
		trackID:   "c1",
		catalogID: "c1",
		title:     "Rich Flex",
		track:     collab,
		rating:    provider.RatingNone,
		prev:      provider.RatingDisliked,
	})
	if m.discovery.skipped["c1"] {
		t.Error("undoing dislike did not clear skipped entry")
	}
	if discovery.IsDislikedArtist("Drake", m.discovery.dislikedArtists) ||
		discovery.IsDislikedArtist("21 Savage", m.discovery.dislikedArtists) {
		t.Errorf("undoing dislike did not clear dislikedArtists: %v", m.discovery.dislikedArtists)
	}

	// Disliking an untagged "Unknown Artist" local file must NOT purge other Unknown Artist files.
	unk1 := provider.Track{ID: "local:1", Title: "Demo 1", Artist: "Unknown Artist"}
	unk2 := provider.Track{ID: "local:2", Title: "Demo 2", Artist: "Unknown Artist"}
	m.playerState.Track = &unk1
	m.queueTracks = []provider.Track{unk1, unk2}
	m.queueIDs = []string{"local:1", "local:2"}
	m.discovery.refilling = true
	_, _ = m.Update(rateSongMsg{
		trackID: "local:1",
		title:   "Demo 1",
		track:   unk1,
		rating:  provider.RatingDisliked,
		prev:    provider.RatingNone,
	})
	if !m.discovery.skipped["local:1"] {
		t.Error("disliked untagged track itself should be skipped")
	}
	if len(m.queueTracks) != 2 {
		t.Fatalf("disliking Unknown Artist purged unrelated untagged file: %+v", m.queueTracks)
	}
	if len(m.discovery.dislikedArtists) != 0 {
		t.Errorf("Unknown Artist should not populate dislikedArtists: %v", m.discovery.dislikedArtists)
	}
}

func TestDiscoveryV2_DislikeWithDriftRevertsSeedBeforeRefill(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	origin := provider.Track{ID: "s1", Title: "Origin Song", Artist: "Origin Artist"}
	drifted := provider.Track{ID: "s2", Title: "Bad Song", Artist: "Bad Artist"}

	m.playerState.Track = &origin
	m.queueTracks = []provider.Track{origin, drifted}
	m.queueIDs = []string{"s1", "s2"}
	_ = m.startDiscovery(true, 4)
	m.discovery.refilling = false
	m.discovery.drift = true

	// Playback advances to drifted track -> seed drifts onto it.
	_, _ = m.Update(playerStateMsg(player.State{Track: &drifted, Playing: true}))
	if m.discovery.seed == nil || m.discovery.seed.ID != "s2" {
		t.Fatalf("expected seed to drift to s2, got %+v", m.discovery.seed)
	}
	m.discovery.refilling = false

	// User dislikes the currently playing drifted track: seed MUST revert to origin before refill.
	_, _ = m.Update(rateSongMsg{
		trackID: "s2",
		title:   "Bad Song",
		track:   drifted,
		rating:  provider.RatingDisliked,
		prev:    provider.RatingNone,
	})
	if m.discovery.seed == nil || m.discovery.seed.ID != "s1" {
		t.Fatalf("seed after disliking drifted track = %+v, want reverted to origin s1", m.discovery.seed)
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

	// ':discover refresh' bumps generation, keeps queue intact until arrival, then replaces.
	genBefore := m.discovery.generation
	m.playerState.Track = &seed
	m.queueTracks = []provider.Track{seed, next, loved}
	m.queueIDs = []string{"s1", "s2", "s3"}
	cmd := m.executeCommand("discover refresh")
	if cmd == nil || m.discovery.generation <= genBefore {
		t.Fatalf(":discover refresh should bump generation and return refill cmd (gen %d -> %d)", genBefore, m.discovery.generation)
	}
	if len(m.queueTracks) != 3 || len(m.discovery.pendingDrop) == 0 {
		t.Fatalf(":discover refresh should defer drop until results arrive, got len=%d pendingDrop=%v", len(m.queueTracks), m.discovery.pendingDrop)
	}
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: m.discovery.generation,
		tracks:       []provider.Track{{ID: "fresh", Title: "Fresh", Artist: "Fresh Artist"}},
	})
	if len(m.queueTracks) != 2 || m.queueTracks[1].ID != "fresh" {
		t.Fatalf("queueTracks after refresh arrival = %+v, want [s1, fresh]", m.queueTracks)
	}
}

func TestDiscoveryV2_RadioKeepsPart2DistinctAndLastfmConfigToggle(t *testing.T) {
	// Radio refills must not collapse "Song (Part 1)" and "Song (Part 2)".
	mp := newMockPlayer()
	m := newModel(mp)
	m.radio.enabled = true
	m.radio.refilling = true
	m.queueTracks = []provider.Track{{ID: "p1", Title: "Shine On (Part 1)", Artist: "Pink Floyd"}}
	m.queueIDs = []string{"p1"}

	_, _ = m.Update(vibeResultMsg{
		radio:  true,
		tracks: []provider.Track{{ID: "p2", Title: "Shine On (Part 2)", Artist: "Pink Floyd"}},
	})
	if len(m.queueTracks) != 2 || m.queueTracks[1].ID != "p2" {
		t.Fatalf("radio dropped Part 2 as duplicate: %+v", m.queueTracks)
	}

	// discovery_lastfm: false disables Last.fm similarity even when an API key is embedded.
	off := false
	cfg := &config.Config{LastfmAPIKey: "embedded-key", DiscoveryLastfm: &off}
	mOff := New(cfg, &mockProvider{}, newMockPlayer(), Options{})
	if mOff.discoveryLastfmClient() != nil {
		t.Fatal("discoveryLastfmClient() should return nil when discovery_lastfm is false")
	}

	cfgOn := &config.Config{LastfmAPIKey: "embedded-key"}
	mOn := New(cfgOn, &mockProvider{}, newMockPlayer(), Options{})
	if mOn.discoveryLastfmClient() == nil {
		t.Fatal("discoveryLastfmClient() should return client by default when API key is configured")
	}
}

func TestDiscoveryV2_OutageBackoffAndRetryResetOnTrackChange(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	t1 := provider.Track{ID: "t1", Title: "Track 1", Artist: "Artist 1"}
	t2 := provider.Track{ID: "t2", Title: "Track 2", Artist: "Artist 2"}
	m.playerState.Track = &t1
	m.queueTracks = []provider.Track{t1, t2}
	m.queueIDs = []string{"t1", "t2"}

	_ = m.startDiscovery(true, 4)
	// First search errors: backoff gate must prevent the immediate next player
	// tick on the same track from burning all retries at once.
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: m.discovery.generation,
		err:          errors.New("temporary outage"),
	})
	if m.discovery.retries != 1 || m.discovery.retryAfter.IsZero() {
		t.Fatalf("expected retries=1 and non-zero retryAfter, got retries=%d retryAfter=%v", m.discovery.retries, m.discovery.retryAfter)
	}
	_, _ = m.Update(playerStateMsg(player.State{Track: &t1, Playing: true}))
	if m.discovery.refilling {
		t.Fatal("immediate player update during retry backoff should not start another search")
	}

	// Even if retries were exhausted on t1, advancing to t2 resets retries and recovers auto-discovery.
	m.discovery.retries = discoveryMaxRetries
	_, _ = m.Update(playerStateMsg(player.State{Track: &t2, Playing: true}))
	if m.discovery.retries != 0 {
		t.Errorf("retries after advancing to next track = %d, want 0", m.discovery.retries)
	}
	if !m.discovery.refilling {
		t.Fatal("auto-discovery did not recover on the next track after outage")
	}
}

func TestDiscoveryV2_MidSearchUserQueuedTrackIsPreserved(t *testing.T) {
	imp := &indexedMockPlayer{mockPlayer: newMockPlayer(), queueIdx: 0}
	m := New(testCfg(), &mockProvider{}, imp, Options{})
	seed := provider.Track{ID: "seed", Title: "Seed", Artist: "Seed Artist"}
	old1 := provider.Track{ID: "old1", Title: "Old 1", Artist: "Old Artist"}
	old2 := provider.Track{ID: "old2", Title: "Old 2", Artist: "Old Artist"}
	userPick := provider.Track{ID: "user1", Title: "User Pick", Artist: "Manual Artist"}

	m.playerState.Track = &seed
	m.queueTracks = []provider.Track{seed, old1, old2}
	m.queueIDs = []string{"seed", "old1", "old2"}

	_ = m.startDiscovery(true, 4)

	// User manually appends a track while the discovery search is in flight.
	m.queueTracks = append(m.queueTracks, userPick)
	m.queueIDs = append(m.queueIDs, "user1")

	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: m.discovery.generation,
		tracks:       []provider.Track{{ID: "d1", Title: "Discovered", Artist: "Fresh Artist"}},
	})
	if len(m.queueTracks) != 3 ||
		m.queueTracks[0].ID != "seed" ||
		m.queueTracks[1].ID != "user1" ||
		m.queueTracks[2].ID != "d1" {
		t.Fatalf("expected user-queued track preserved while old tail dropped, got %+v", m.queueTracks)
	}
}

func TestDiscoveryV2_UndoDislikeWhileDiscoveryStoppedClearsSkipped(t *testing.T) {
	mp := newMockPlayer()
	m := newModel(mp)
	tr := provider.Track{ID: "x1", CatalogID: "x1", Title: "Song X", Artist: "Artist X"}
	m.playerState.Track = &tr
	_ = m.startDiscovery(true, 4)
	m.discovery.refilling = false

	// Dislike records track in skipped.
	_, _ = m.Update(rateSongMsg{
		trackID:   "x1",
		catalogID: "x1",
		title:     "Song X",
		track:     tr,
		rating:    provider.RatingDisliked,
		prev:      provider.RatingNone,
	})
	if !m.discovery.skipped["x1"] {
		t.Fatal("expected x1 in skipped after dislike")
	}

	// Stop discovery, then undo dislike: skipped must be cleared so restarting discovery does not exclude it.
	m.stopDiscovery(true)
	_, _ = m.Update(rateSongMsg{
		trackID:   "x1",
		catalogID: "x1",
		title:     "Song X",
		track:     tr,
		rating:    provider.RatingNone,
		prev:      provider.RatingDisliked,
	})
	if m.discovery.skipped["x1"] || m.discovery.skipped[discovery.RawTrackKey(tr.Artist, tr.Title)] {
		t.Fatalf("undoing dislike while discovery stopped left track in skipped: %v", m.discovery.skipped)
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

// Removing the playing track leaves the player with a queue index but no
// track. Neither refill may run, or crash, until something plays again.
func TestRefill_NoTrackPlaying(t *testing.T) {
	for name, enable := range map[string]func(*Model){
		"discovery": func(m *Model) { m.discovery.enabled, m.discovery.autoMode = true, true },
		"radio":     func(m *Model) { m.radio.enabled = true },
	} {
		t.Run(name, func(t *testing.T) {
			m := newModel(&indexedMockPlayer{mockPlayer: newMockPlayer()})
			m.queueTracks = []provider.Track{{ID: "next"}}
			m.queueIDs = []string{"next"}
			enable(m)

			m.Update(playerStateMsg{})

			if m.discovery.refilling || m.radio.refilling {
				t.Error("refill started with no track playing")
			}
		})
	}
}
