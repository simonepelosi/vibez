package tui

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/lastfm"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/vibe"
)

type covMdlLocalProvider struct {
	mockProvider
	tracks []provider.Track
}

func (p *covMdlLocalProvider) Name() string { return "Local Files" }

func (p *covMdlLocalProvider) GetLibraryTracks(_ context.Context) ([]provider.Track, error) {
	return p.tracks, nil
}

func (p *covMdlLocalProvider) Search(_ context.Context, _ string) (*provider.SearchResult, error) {
	return &provider.SearchResult{Tracks: p.tracks}, nil
}

type covMdlLastfmStub struct{}

func (covMdlLastfmStub) GetSimilarTracks(_ context.Context, _, _ string, _ int) ([]lastfm.SimilarTrack, error) {
	return nil, nil
}

func (covMdlLastfmStub) GetSimilarArtists(_ context.Context, _ string, _ int) ([]lastfm.SimilarArtist, error) {
	return nil, nil
}

func (covMdlLastfmStub) GetTrackTopTags(_ context.Context, _, _ string, _ int) ([]string, error) {
	return nil, nil
}

func (covMdlLastfmStub) GetTagTopTracks(_ context.Context, _ string, _ int) ([]lastfm.SimilarTrack, error) {
	return nil, nil
}

func TestCovModelForwardAndNormalKeys(t *testing.T) {
	p := newMockPlayer()
	m := newModel(p)
	m.introStep = introDone
	m.width = 100
	m.height = 30

	// forwardToActivePanel when activePanel < 0.
	m.activePanel = -1
	if cmd := m.forwardToActivePanel(tea.KeyPressMsg{Code: tea.KeyDown}); cmd != nil {
		t.Fatal("forwardToActivePanel(-1) should return nil")
	}

	// forwardToActivePanel with feedP active (empty -> enter returns nil; with item -> r, enter, tab, shift+tab, default).
	feedIdx := -1
	queueIdx := -1
	eqIdx := -1
	for i, pnl := range m.panels {
		switch pnl {
		case m.feedP:
			feedIdx = i
		case m.queue:
			queueIdx = i
		case m.eqP:
			eqIdx = i
		}
	}
	m.activePanel = feedIdx
	m.feedP.SetSize(80, 20)
	if cmd := m.forwardToActivePanel(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		t.Fatal("feed enter with no selected item should return nil")
	}
	m.feedP.m.SetRecommendations([]provider.RecommendationGroup{{
		Title: "For You",
		Items: []provider.RecommendationItem{{ID: "al1", Kind: "album", Title: "Album 1"}},
	}})
	if cmd := m.forwardToActivePanel(tea.KeyPressMsg{Code: tea.KeyEnter}); cmd == nil {
		t.Fatal("feed enter should return fetchFeedItemTracksCmd")
	}
	if cmd := m.forwardToActivePanel(tea.KeyPressMsg{Code: tea.KeyTab}); cmd == nil {
		t.Fatal("feed tab should return fetchFeedItemTracksCmd")
	}
	if cmd := m.forwardToActivePanel(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}); cmd == nil {
		t.Fatal("feed shift+tab should return fetchFeedItemTracksCmd")
	}
	_ = m.forwardToActivePanel(tea.KeyPressMsg{Code: tea.KeyDown})
	if cmd := m.forwardToActivePanel(tea.KeyPressMsg{Text: "r", Code: 'r'}); cmd == nil {
		t.Fatal("feed 'r' should return fetchFeedCmd")
	}

	// handleNormalKey: queue panel enter & default navigation.
	tr1 := provider.Track{ID: "t1", Title: "One", Artist: "Artist", Duration: 30 * time.Second}
	tr2 := provider.Track{ID: "t2", Title: "Two", Artist: "Artist", Duration: 30 * time.Second}
	m.queueTracks = []provider.Track{tr1, tr2}
	m.queueIDs = []string{"t1", "t2"}
	m.queue.SetTracks(m.queueTracks)
	m.activePanel = queueIdx
	if cmd := m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyEnter}, "enter"); cmd == nil {
		t.Fatal("queue enter should return playQueueFrom cmd")
	}
	_ = m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyDown}, "down")

	// handleNormalKey: eq panel esc.
	m.activePanel = eqIdx
	_ = m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyEsc}, "esc")
	if m.activePanel != -1 {
		t.Fatalf("activePanel after eq esc = %d, want -1", m.activePanel)
	}

	// handleNormalKey: left/right with activePanel >= 0 forwards to active panel.
	m.activePanel = feedIdx
	_ = m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyLeft}, "left")
	_ = m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyRight}, "right")

	// handleNormalKey: left/right with no active panel seeks and clamps to duration.
	m.activePanel = -1
	m.playerState.Track = &tr1
	m.playerState.Position = 25 * time.Second
	leftCmd := m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyLeft}, "left")
	_ = leftCmd()
	if !p.seekCalled || p.seekPos != 15*time.Second {
		t.Fatalf("left seek: called=%v pos=%v", p.seekCalled, p.seekPos)
	}
	rightCmd := m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyRight}, "right")
	_ = rightCmd()
	if p.seekPos != 30*time.Second {
		t.Fatalf("right seek clamped pos = %v, want 30s", p.seekPos)
	}

	// handleNormalKey: j/k mini-queue scroll, G, enter/a with search selected track, default key.
	m.queueMiniOffset = 0
	_ = m.handleNormalKey(tea.KeyPressMsg{Text: "j", Code: 'j'}, "j")
	if m.queueMiniOffset != 1 {
		t.Fatalf("queueMiniOffset after j = %d, want 1", m.queueMiniOffset)
	}
	_ = m.handleNormalKey(tea.KeyPressMsg{Text: "k", Code: 'k'}, "k")
	if m.queueMiniOffset != 0 {
		t.Fatalf("queueMiniOffset after k = %d, want 0", m.queueMiniOffset)
	}
	m.lastKey = "g"
	_ = m.handleNormalKey(tea.KeyPressMsg{Text: "G", Code: 'G'}, "G")
	if m.lastKey != "" {
		t.Fatalf("lastKey after G = %q, want empty", m.lastKey)
	}
	m.search.SetResults(&provider.SearchResult{Tracks: []provider.Track{tr1}}, false, nil)
	entCmd := m.handleNormalKey(tea.KeyPressMsg{Code: tea.KeyEnter}, "enter")
	_ = entCmd()
	addCmd := m.handleNormalKey(tea.KeyPressMsg{Text: "a", Code: 'a'}, "a")
	_ = addCmd()
	_ = m.handleNormalKey(tea.KeyPressMsg{Text: "z", Code: 'z'}, "z")
}

func TestCovModelDebounceTicks(t *testing.T) {
	// Run discovery +/- debounce ticks and scheduleSearch debounce concurrently (~400ms total).
	m := newModel(newMockPlayer())
	m.discovery.enabled = true
	m.discovery.similarity = 0.5
	m.discovery.refilling = true

	plusCmd := m.handleNormalKey(tea.KeyPressMsg{Text: "+", Code: '+'}, "+")
	minusCmd := m.handleNormalKey(tea.KeyPressMsg{Text: "-", Code: '-'}, "-")
	searchCmd := m.scheduleSearch("miles")

	var wg sync.WaitGroup
	errs := make(chan string, 3)
	wg.Add(3)
	go func() {
		defer wg.Done()
		if _, ok := plusCmd().(discoveryDebounceMsg); !ok {
			errs <- "plus debounce did not return discoveryDebounceMsg"
		}
	}()
	go func() {
		defer wg.Done()
		if _, ok := minusCmd().(discoveryDebounceMsg); !ok {
			errs <- "minus debounce did not return discoveryDebounceMsg"
		}
	}()
	go func() {
		defer wg.Done()
		if _, ok := searchCmd().(searchDebounceMsg); !ok {
			errs <- "scheduleSearch did not return searchDebounceMsg"
		}
	}()
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}

func TestCovModelVibeRatingsAndHelpers(t *testing.T) {
	// vibeDetectOptions with custom timeout + detectVibePlannerCmd (keyword backend = instant, no network).
	cfg := testCfg()
	cfg.VibeTimeout = "10s"
	cfg.VibeBackend = "keyword"
	localProv := &covMdlLocalProvider{
		tracks: []provider.Track{{ID: "local:1", Title: "Chill Song", Artist: "Lo-Fi Artist", Album: "Chill"}},
	}
	m := New(cfg, localProv, newMockPlayer(), Options{})

	opts, planTimeout := m.vibeDetectOptions()
	if planTimeout != 10*time.Second || opts.PlanTimeout != 10*time.Second {
		t.Fatalf("vibeDetectOptions timeout = (%v, %v)", planTimeout, opts.PlanTimeout)
	}

	detMsg := m.detectVibePlannerCmd()()
	if d, ok := detMsg.(vibePlannerDetectedMsg); !ok || d.planner == nil {
		t.Fatalf("detectVibePlannerCmd = %#v", detMsg)
	}

	// runVibeSearch:
	// 1. Local Files provider + nil vibePlanner (auto-detects keyword) + nowPlaying + queueSummary -> success.
	tr := provider.Track{ID: "local:1", Title: "Chill Song", Artist: "Lo-Fi Artist"}
	m.playerState.Track = &tr
	m.queueTracks = []provider.Track{tr}
	m.vibePlanner = nil
	okMsg := m.runVibeSearch("chill lo-fi")()
	if vr, ok := okMsg.(vibeResultMsg); !ok || vr.err != nil {
		t.Fatalf("runVibeSearch ok = %#v", okMsg)
	}

	// 2. Empty query with explicit planner -> PlanWithFallback error.
	m.vibePlanner = &vibe.KeywordAgent{}
	planErrMsg := m.runVibeSearch("")()
	if vr, ok := planErrMsg.(vibeResultMsg); !ok || vr.err == nil {
		t.Fatalf("runVibeSearch empty query = %#v", planErrMsg)
	}

	// 3. Nil provider with non-empty query -> ResolvePlan error.
	m.provider = nil
	resErrMsg := m.runVibeSearch("chill jazz")()
	if vr, ok := resErrMsg.(vibeResultMsg); !ok || vr.err == nil {
		t.Fatalf("runVibeSearch nil prov = %#v", resErrMsg)
	}
	m.provider = localProv

	// trackRating: nil track, and lookup via CatalogID when ID is not rated.
	if m.trackRating(nil) != provider.RatingNone {
		t.Fatal("trackRating(nil) != RatingNone")
	}
	m.ratings = nil
	m.setRating("cat-only", "", provider.RatingLoved)
	if got := m.trackRating(&provider.Track{ID: "lib-unrated", CatalogID: "cat-only"}); got != provider.RatingLoved {
		t.Fatalf("trackRating(via CatalogID) = %v, want RatingLoved", got)
	}

	// markSkippedKey empty key.
	var sk map[string]bool
	markSkippedKey(&sk, "")
	if sk != nil {
		t.Fatal("markSkippedKey empty should not allocate")
	}

	// setTrackRating(nil, ...).
	m.setTrackRating(nil, provider.RatingLoved)

	// toggleCurrentTrackRating enriches missing CatalogID from queueTracks.
	m.queueTracks = []provider.Track{{ID: "i.5", CatalogID: "c.5", Title: "Song"}}
	m.playerState.Track = &provider.Track{ID: "i.5", Title: "Song"}
	_ = m.toggleCurrentTrackRating(provider.RatingLoved)
	if m.playerState.Track.CatalogID != "c.5" {
		t.Fatalf("CatalogID = %q, want c.5", m.playerState.Track.CatalogID)
	}

	// isPlayingRatedTrack: nil track, and match via catalogID.
	m.playerState.Track = nil
	if m.isPlayingRatedTrack("x", "y") {
		t.Fatal("isPlayingRatedTrack(nil) should be false")
	}
	m.playerState.Track = &provider.Track{ID: "i.5", CatalogID: "c.5"}
	if !m.isPlayingRatedTrack("other", "c.5") {
		t.Fatal("isPlayingRatedTrack should match via catalogID")
	}

	// vibeBackendTag: backend+usage, and usage-only.
	usage := vibe.TokenUsage{InputTokens: 100, OutputTokens: 50}
	if got := vibeBackendTag("ollama", usage); got == "" {
		t.Fatal("vibeBackendTag(backend, usage) empty")
	}
	if got := vibeBackendTag("", usage); got == "" {
		t.Fatal("vibeBackendTag('', usage) empty")
	}

	// ratingStatusMessage with empty title.
	if got := ratingStatusMessage(provider.RatingLoved, provider.RatingNone, ""); got != "✓ ♥ Favorited" {
		t.Fatalf("ratingStatusMessage(empty title) = %q", got)
	}

	// flushPendingVolumeSave with unwritable cfg.
	mBadVol := New(covMdlUnwritableCfg(t), &mockProvider{}, newMockPlayer(), Options{})
	mBadVol.volSaveDirty = true
	mBadVol.flushPendingVolumeSave()

	// markRatingChecked: nil map init, and overflow clear at maxCheckedRatings.
	m.checkedRatings = nil
	m.markRatingChecked("k0", "")
	for i := range maxCheckedRatings {
		m.checkedRatings[fmt.Sprintf("k-%d", i)] = true
	}
	m.markRatingChecked("overflow-key", "")
	if len(m.checkedRatings) != 1 || !m.checkedRatings["overflow-key"] {
		t.Fatalf("checkedRatings after overflow = %d", len(m.checkedRatings))
	}

	// checkSongRatingCmd(nil).
	if cmd := m.checkSongRatingCmd(nil); cmd != nil {
		t.Fatal("checkSongRatingCmd(nil) should be nil")
	}

	// purgeSkippedFromQueue with both maps empty.
	m.discovery.skipped = nil
	m.radio.skipped = nil
	m.purgeSkippedFromQueue()

	// discoveryLastfmClient: cached client, and nil cfg.
	m.lastfmClient = covMdlLastfmStub{}
	if m.discoveryLastfmClient() == nil {
		t.Fatal("expected cached lastfmClient")
	}
	m.lastfmClient = nil
	m.cfg = nil
	if m.discoveryLastfmClient() != nil {
		t.Fatal("expected nil lastfmClient when cfg is nil")
	}

	// runDiscoverySearch: disabled -> nil; enabled with nil provider -> error result.
	m.discovery.enabled = false
	if cmd := m.runDiscoverySearch(); cmd != nil {
		t.Fatal("runDiscoverySearch(disabled) should be nil")
	}
	m.discovery.enabled = true
	m.discovery.seed = &provider.Track{ID: "s1", Title: "Seed", Artist: "Artist"}
	m.provider = nil
	discCmd := m.runDiscoverySearch()
	if vr, ok := discCmd().(vibeResultMsg); !ok || vr.err == nil {
		t.Fatalf("runDiscoverySearch(nil prov) = %#v", vr)
	}

	// playerCmd with nil player.
	mNilP := New(testCfg(), &mockProvider{}, nil, Options{})
	if msg := mNilP.playerCmd(func(_ player.Player) error { return nil })(); msg == nil {
		t.Fatal("playerCmd(nil player) should return errMsg")
	}
}
