package tui

import (
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/lyrics"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/tui/art"
	"github.com/simone-vibes/vibez/internal/tui/views"
	"github.com/simone-vibes/vibez/internal/vibe"
)

type covMdlErrProvider struct {
	mockProvider
	libTracksErr    error
	libPlaylistsErr error
	searchResult    *provider.SearchResult
	searchErr       error
}

func (p *covMdlErrProvider) GetLibraryTracks(_ context.Context) ([]provider.Track, error) {
	if p.libTracksErr != nil {
		return nil, p.libTracksErr
	}
	return nil, nil
}

func (p *covMdlErrProvider) GetLibraryPlaylists(_ context.Context) ([]provider.Playlist, error) {
	if p.libPlaylistsErr != nil {
		return nil, p.libPlaylistsErr
	}
	return nil, nil
}

func (p *covMdlErrProvider) Search(_ context.Context, _ string) (*provider.SearchResult, error) {
	return p.searchResult, p.searchErr
}

// covMdlUnwritableCfg returns a config whose Save("") always fails because its
// parent directory was replaced with a regular file inside t.TempDir().
func covMdlUnwritableCfg(t *testing.T) *config.Config {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "blocked")
	cfgPath := filepath.Join(dir, "config.json")
	cfg := testCfg()
	if err := cfg.Save(cfgPath); err != nil {
		t.Fatalf("seed cfg.Save: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("remove dir: %v", err)
	}
	if err := os.WriteFile(dir, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	return cfg
}

// covMdlCollectMsgs runs a tea.Cmd (recursively expanding tea.BatchMsg) and
// returns all produced messages. Only pass commands that terminate quickly.
func covMdlCollectMsgs(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if msg == nil {
		return nil
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, sub := range batch {
			out = append(out, covMdlCollectMsgs(sub)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func covMdlSolidImg() image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	return img
}

func TestCovModelPanelsNewAndTimers(t *testing.T) {
	cfg := testCfg()
	cfg.SetVolume(0.45)
	cfg.SetEQBands([]config.EQBand{{Frequency: 60, Q: 1.0, Gain: 2.5}})

	p := newMockPlayer()
	m := New(cfg, &mockProvider{}, p, Options{
		InitialLogs:   []string{"boot-line"},
		Backend:       "stub-backend",
		HybridEnabled: true,
		HybridDir:     "",
		ScanNotice:    "empty scan notice",
	})

	if m.hybrid.err != "no dir" {
		t.Fatalf("hybrid.err = %q, want %q", m.hybrid.err, "no dir")
	}
	if m.errMsg != "empty scan notice" {
		t.Fatalf("errMsg = %q, want scan notice", m.errMsg)
	}

	// Exercise panel wrapper methods not hit by existing tests.
	if m.queue.Back() {
		t.Fatal("queue.Back() should be false")
	}
	if m.lyricsP.NavLabel() != "lyrics" {
		t.Fatalf("lyricsP.NavLabel() = %q", m.lyricsP.NavLabel())
	}
	_ = m.lyricsP.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.feedP.NavLabel() != "feed" || m.feedP.Back() {
		t.Fatalf("feedP NavLabel/Back unexpected")
	}
	_ = m.feedP.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.eqP.NavLabel() != "equalizer" || m.eqP.Back() {
		t.Fatalf("eqP NavLabel/Back unexpected")
	}
	if cmd := m.eqP.Update(tea.KeyPressMsg{Text: "e", Code: 'e'}); cmd != nil {
		t.Fatal("eqP.Update('e') should return nil")
	}
	if m.aboutP.NavLabel() != "about" || m.aboutP.Back() {
		t.Fatalf("aboutP NavLabel/Back unexpected")
	}
	if cmd := m.aboutP.Update(tea.KeyPressMsg{Text: "?", Code: '?'}); cmd != nil {
		t.Fatal("aboutP.Update('?') should return nil")
	}
	_ = m.aboutP.Update(tea.KeyPressMsg{Code: tea.KeyDown})

	// artworkCache.touchSize appending a new size.
	ac := artworkCache{rendered: map[art.Size][]string{}}
	ac.touchSize(art.Size{Width: 12, Height: 6})
	if len(ac.renderedOrder) != 1 {
		t.Fatalf("touchSize len = %d, want 1", len(ac.renderedOrder))
	}

	// restoreAudioSettings with saved volume and EQ bands.
	cmds := m.restoreAudioSettings()
	if len(cmds) != 2 {
		t.Fatalf("restoreAudioSettings cmds = %d, want 2", len(cmds))
	}
	for _, cmd := range cmds {
		_ = cmd()
	}

	// errTickDeadlineFor edge cases: zero expiry and <50ms expiry.
	now := time.Now()
	if _, d := errTickDeadlineFor(now, time.Time{}); d != time.Second {
		t.Fatalf("zero expiry d = %v, want 1s", d)
	}
	if _, d := errTickDeadlineFor(now, now.Add(5*time.Millisecond)); d != 50*time.Millisecond {
		t.Fatalf("short expiry d = %v, want 50ms", d)
	}

	// resumeFastGlow when glowSlow is true and shouldGlow is false.
	m.introStep = introDone
	m.playerState.Playing = false
	m.playerState.Loading = false
	m.glowSlow = true
	m.glowRunning = true
	var resumeCmds []tea.Cmd
	m.resumeFastGlow(&resumeCmds)
	if m.glowRunning || m.glowSlow {
		t.Fatalf("resumeFastGlow did not stop glow: running=%v slow=%v", m.glowRunning, m.glowSlow)
	}
}

func TestCovModelTickCallbacks(t *testing.T) {
	// Run all slow timer callbacks concurrently so total wall time is ~3s.
	m := newModel(newMockPlayer())
	m.errExpiry = time.Now().Add(5 * time.Millisecond)
	var armCmds []tea.Cmd
	m.armErrTick(&armCmds, time.Now())

	_, volCmd := m.Update(saveVolumeMsg{vol: 0.5})

	var wg sync.WaitGroup
	errs := make(chan string, 4)

	wg.Add(4)
	go func() {
		defer wg.Done()
		msg := armCmds[0]()
		if _, ok := msg.(errTickMsg); !ok {
			errs <- "armErrTick did not produce errTickMsg"
		}
	}()
	go func() {
		defer wg.Done()
		msg := glowSlowTick(9)()
		if gsm, ok := msg.(glowSlowTickMsg); !ok || gsm.gen != 9 {
			errs <- "glowSlowTick did not produce expected glowSlowTickMsg"
		}
	}()
	go func() {
		defer wg.Done()
		msg := memTick()()
		if _, ok := msg.(memTickMsg); !ok {
			errs <- "memTick did not produce memTickMsg"
		}
	}()
	go func() {
		defer wg.Done()
		msgs := covMdlCollectMsgs(volCmd)
		found := false
		for _, msg := range msgs {
			if _, ok := msg.(flushVolumeSaveMsg); ok {
				found = true
			}
		}
		if !found {
			errs <- "saveVolumeMsg did not produce flushVolumeSaveMsg"
		}
	}()

	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}

func TestCovModelUpdatePlayerStateAndIntro(t *testing.T) {
	p := newMockPlayer()
	m := newModel(p)
	m.width = 100
	m.height = 14
	m.introStep = introDone

	// glowSlowTickMsg when !shouldGlow().
	m.glowGen = 3
	m.glowRunning = true
	m.glowSlow = true
	m.playerState.Playing = false
	_, _ = m.Update(glowSlowTickMsg{gen: 3})
	if m.glowRunning || m.glowSlow {
		t.Fatal("glowSlowTickMsg should clear glowRunning and glowSlow")
	}

	// introTickMsg at final frame with nil player holds, with non-nil completes.
	mNil := New(testCfg(), &mockProvider{}, nil, Options{})
	mNil.introStep = len(introFrames) - 1
	_, _ = mNil.Update(introTickMsg(time.Now()))
	if mNil.introStep != len(introFrames)-1 {
		t.Fatalf("introStep with nil player = %d, want %d", mNil.introStep, len(introFrames)-1)
	}
	m.introStep = len(introFrames) - 1
	_, _ = m.Update(introTickMsg(time.Now()))
	if m.introStep != introDone {
		t.Fatalf("introStep with player = %d, want introDone", m.introStep)
	}

	// playerStateMsg: SkippedID re-arming discovery and radio, plus max-retries branch.
	m.discovery.enabled = true
	m.discovery.seed = &provider.Track{ID: "seed-1", Title: "Seed", Artist: "Artist"}
	m.discovery.retries = 0
	m.radio.enabled = true
	m.radio.seed = &provider.Track{ID: "seed-1", Title: "Seed", Artist: "Artist"}
	m.radio.retries = 0
	_, _ = m.Update(playerStateMsg(player.State{SkippedID: "skip-1"}))
	if m.discovery.retries != 1 || m.radio.retries != 1 {
		t.Fatalf("retries = (%d, %d), want (1, 1)", m.discovery.retries, m.radio.retries)
	}

	m.discovery.refilling = false
	m.discovery.retries = discoveryMaxRetries
	m.radio.refilling = false
	m.radio.retries = radioMaxRetries
	_, _ = m.Update(playerStateMsg(player.State{SkippedID: "skip-2"}))
	m.discovery.enabled = false
	m.radio.enabled = false

	// Clearing artwork when track becomes nil increments artworkGen.
	m.artwork = artworkCache{url: "https://example.com/old.jpg", rendered: map[art.Size][]string{}}
	prevGen := m.artworkGen
	_, _ = m.Update(playerStateMsg(player.State{Track: nil}))
	if m.artworkGen != prevGen+1 {
		t.Fatalf("artworkGen = %d, want %d", m.artworkGen, prevGen+1)
	}

	// New track with artMode, prefetchNextArtworkCmd, library ID ("i."), catalog ID,
	// lyrics panel open, and mini-queue auto-scroll.
	var tracks []provider.Track
	var ids []string
	for i := range 20 {
		id := "t-" + string(rune('a'+i))
		if i == 15 {
			id = "i.lib15"
		}
		tr := provider.Track{
			ID:         id,
			CatalogID:  "cat-15",
			Title:      "Track " + string(rune('A'+i)),
			Artist:     "Artist",
			ArtworkURL: "https://example.com/cover-" + id + ".jpg",
		}
		tracks = append(tracks, tr)
		ids = append(ids, views.PlaybackID(tr))
	}
	m.queueTracks = tracks
	m.queueIDs = ids
	m.artMode = true
	m.supportsArtColor = func() bool { return true }
	m.queueMiniOffset = 0
	// Activate lyrics panel.
	for i, pnl := range m.panels {
		if pnl == m.lyricsP {
			m.activePanel = i
			break
		}
	}
	playing := tracks[15]
	_, _ = m.Update(playerStateMsg(player.State{Track: &playing, Playing: true}))
	if m.lastLyricsTrackID != views.PlaybackID(playing) {
		t.Fatalf("lastLyricsTrackID = %q, want %q", m.lastLyricsTrackID, views.PlaybackID(playing))
	}
	if m.queueMiniOffset == 0 {
		t.Fatal("expected queueMiniOffset to auto-scroll for track 15")
	}
}

func TestCovModelUpdateMessages(t *testing.T) {
	p := newMockPlayer()
	m := newModel(p)
	m.introStep = introDone
	m.width = 100
	m.height = 30

	// artworkPrefetchMsg while logged in.
	_, _ = m.Update(artworkPrefetchMsg{url: "https://example.com/p.jpg", img: covMdlSolidImg()})
	if _, ok := m.getCachedArtwork("https://example.com/p.jpg"); !ok {
		t.Fatal("expected artworkPrefetchMsg to cache image")
	}

	// songRatingMsg stale authGen.
	_, _ = m.Update(songRatingMsg{trackID: "t1", rating: provider.RatingLoved, authGen: m.authGen + 1})
	if m.trackRating(&provider.Track{ID: "t1"}) != provider.RatingNone {
		t.Fatal("stale songRatingMsg should be ignored")
	}

	// DebugLogMsg.
	_, _ = m.Update(DebugLogMsg("[test] debug msg"))

	// lyricsResultMsg: stale authGen, then valid loaded result.
	_, _ = m.Update(lyricsResultMsg{trackID: "t1", authGen: m.authGen + 1})
	m.lastLyricsTrackID = "t1"
	_, _ = m.Update(lyricsResultMsg{
		trackID: "t1",
		authGen: m.authGen,
		result:  &lyrics.Result{Synced: true, Lines: []lyrics.Line{{Start: time.Second, Text: "hi"}}},
	})

	// views.LyricsSeekMsg + execute seek cmd.
	_, seekCmd := m.Update(views.LyricsSeekMsg{Position: 12 * time.Second})
	_ = covMdlCollectMsgs(seekCmd)
	if !p.seekCalled || p.seekPos != 12*time.Second {
		t.Fatalf("seekCalled=%v seekPos=%v", p.seekCalled, p.seekPos)
	}

	// feedResultMsg error.
	_, _ = m.Update(feedResultMsg{err: errors.New("feed boom"), authGen: m.authGen})

	// views.EQChangeMsg with player error and cfg.Save error.
	pErr := newMockPlayer()
	pErr.err = errors.New("eq fail")
	mEQ := New(covMdlUnwritableCfg(t), &mockProvider{}, pErr, Options{})
	_, _ = mEQ.Update(views.EQChangeMsg{Bands: []player.EQBand{{Frequency: 60, Q: 1, Gain: 3}}})

	// feedTracksMsg: stale authGen, empty with play=true, playNext=true.
	_, _ = m.Update(feedTracksMsg{authGen: m.authGen + 1})
	m.playerState.Loading = true
	_, _ = m.Update(feedTracksMsg{play: true, authGen: m.authGen})
	if m.playerState.Loading {
		t.Fatal("feedTracksMsg with empty tracks should clear Loading")
	}
	tr1 := provider.Track{ID: "f1", Title: "Feed 1", Artist: "A"}
	_, _ = m.Update(feedTracksMsg{
		item:     provider.RecommendationItem{Kind: "album", ID: "al1", Title: "Album"},
		tracks:   []provider.Track{tr1},
		playNext: true,
		authGen:  m.authGen,
	})

	// rateSongMsg stale authGen.
	_, _ = m.Update(rateSongMsg{trackID: "t1", authGen: m.authGen + 1})

	// searchDebounceMsg matching gen -> run cmd to produce searchResultMsg.
	prov := &covMdlErrProvider{
		searchResult: &provider.SearchResult{
			Tracks:   []provider.Track{tr1},
			Warnings: []string{"local timed out"},
		},
	}
	mSearch := New(testCfg(), prov, p, Options{})
	mSearch.searchGen = 4
	mSearch.searchQuery = "jazz"
	_, searchCmd := mSearch.Update(searchDebounceMsg{query: "jazz", gen: 4})
	if searchCmd == nil {
		t.Fatal("expected searchCmd")
	}
	resMsg := searchCmd()
	_, _ = mSearch.Update(resMsg)
	// searchResultMsg with error.
	_, _ = mSearch.Update(searchResultMsg{query: "jazz", err: errors.New("search err"), authGen: mSearch.authGen})

	// artistAlbumsMsg: stale authGen, and error.
	_, _ = m.Update(artistAlbumsMsg{authGen: m.authGen + 1})
	_, _ = m.Update(artistAlbumsMsg{
		artist:  provider.Artist{ID: "ar1", Name: "Miles"},
		err:     errors.New("albums err"),
		authGen: m.authGen,
	})

	// searchCollectionTracksMsg: stale, err, empty, playNext, append (with cmd run).
	_, _ = m.Update(searchCollectionTracksMsg{authGen: m.authGen + 1})
	_, _ = m.Update(searchCollectionTracksMsg{err: errors.New("col err"), authGen: m.authGen})
	_, _ = m.Update(searchCollectionTracksMsg{tracks: nil, authGen: m.authGen})
	_, _ = m.Update(searchCollectionTracksMsg{
		label:    "Alb",
		tracks:   []provider.Track{tr1},
		playNext: true,
		authGen:  m.authGen,
	})
	_, appCmd := m.Update(searchCollectionTracksMsg{
		label:   "Alb",
		tracks:  []provider.Track{tr1},
		authGen: m.authGen,
	})
	_ = covMdlCollectMsgs(appCmd)

	// views.QueueTracksMsg: empty and PlayNext.
	_, _ = m.Update(views.QueueTracksMsg{})
	_, _ = m.Update(views.QueueTracksMsg{
		Label:    "Lib",
		Tracks:   []provider.Track{tr1},
		IDs:      []string{"f1"},
		PlayNext: true,
	})

	// InitStatusMsg when introDone.
	_, _ = m.Update(InitStatusMsg("starting engine"))
	if m.errMsg != "starting engine" {
		t.Fatalf("errMsg = %q, want starting engine", m.errMsg)
	}

	// EngineReadyMsg with searchQuery and memProfiling.
	mReady := New(testCfg(), nil, nil, Options{MemProfiling: true})
	mReady.searchQuery = "ambient"
	_, _ = mReady.Update(EngineReadyMsg{
		Player:   newMockPlayer(),
		Provider: &mockProvider{},
		Backend:  "mock",
	})

	// vibePlannerDetectedMsg.
	_, _ = m.Update(vibePlannerDetectedMsg{planner: &vibe.KeywordAgent{}})
	if m.vibePlanner == nil {
		t.Fatal("expected vibePlanner to be set")
	}

	// savedQueueMsg.
	_, _ = m.Update(savedQueueMsg{authGen: m.authGen})

	// saveAudioQualityMsg: invalid bitrate, and Save("") failure.
	_, _ = m.Update(saveAudioQualityMsg{kbps: 999})
	mBadSave := New(covMdlUnwritableCfg(t), &mockProvider{}, p, Options{})
	_, _ = mBadSave.Update(saveAudioQualityMsg{kbps: 256})

	// playlistCreatedMsg stale authGen.
	_, _ = m.Update(playlistCreatedMsg{name: "Mix", authGen: m.authGen + 1})

	// playlistsForPickerMsg resetting out-of-range cursor.
	m.playlistPickerGen = 2
	m.playlistPickerCursor = 10
	_, _ = m.Update(playlistsForPickerMsg{
		gen:       2,
		authGen:   m.authGen,
		playlists: []provider.Playlist{{ID: "pl1", Name: "My List"}},
	})
	if m.playlistPickerCursor != 0 {
		t.Fatalf("playlistPickerCursor = %d, want 0", m.playlistPickerCursor)
	}

	// trackAddedToPlaylistMsg stale authGen.
	_, _ = m.Update(trackAddedToPlaylistMsg{authGen: m.authGen + 1})

	// RestartMsg.
	_, restartCmd := m.Update(RestartMsg{})
	if restartCmd == nil {
		t.Fatal("RestartMsg should return tea.Quit")
	}

	// Default branch: library load error.
	errProv := &covMdlErrProvider{
		libTracksErr:    errors.New("tracks boom"),
		libPlaylistsErr: errors.New("playlists boom"),
	}
	mLib := New(testCfg(), errProv, p, Options{})
	mLib.library.SetSize(80, 20)
	openCmd := mLib.library.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	for _, libMsg := range covMdlCollectMsgs(openCmd) {
		_, _ = mLib.Update(libMsg)
	}
	if mLib.library.m.LoadErr() == nil {
		t.Fatal("expected library LoadErr to be set")
	}
}

func TestCovModelUpdateVibeResultBranches(t *testing.T) {
	p := newMockPlayer()
	m := newModel(p)
	m.introStep = introDone

	// Stale authGen.
	_, _ = m.Update(vibeResultMsg{authGen: m.authGen + 1})

	// Discovery error hitting max retries.
	m.discovery.enabled = true
	m.discovery.generation = 1
	m.discovery.retries = discoveryMaxRetries - 1
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: 1,
		err:          errors.New("disc fail"),
		authGen:      m.authGen,
	})
	if m.discovery.retries != discoveryMaxRetries {
		t.Fatalf("discovery.retries = %d, want %d", m.discovery.retries, discoveryMaxRetries)
	}

	// Discovery filtering: warnings, skipped track, disliked artist, exact artist||title dup,
	// normalized TrackKey dup, then empty filtered list retrying (<max) and giving up (>=max).
	m.queueTracks = []provider.Track{
		{ID: "q1", Title: "Blue in Green", Artist: "Miles Davis"},
		{ID: "q2", Title: "So What", Artist: "Miles Davis"},
	}
	m.queueIDs = []string{"q1", "q2"}
	m.discovery.skipped = map[string]bool{"skip-id": true}
	m.discovery.dislikedArtists = map[string]bool{"bad artist": true}
	m.discovery.similarity = 0.5
	m.discovery.retries = 0
	m.discovery.seed = &provider.Track{ID: "q1", Title: "Blue in Green", Artist: "Miles Davis"}
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: 1,
		warnings:     []string{"partial warn"},
		tracks: []provider.Track{
			{ID: "skip-id", Title: "Skip", Artist: "Other"},
			{ID: "dis-id", Title: "Disliked", Artist: "Bad Artist"},
			{ID: "dup1", Title: "Blue in Green", Artist: "Miles Davis"},
			{ID: "dup2", Title: "So What (Remastered)", Artist: "Miles Davis"},
		},
		authGen: m.authGen,
	})
	if m.discovery.retries != 1 || !m.discovery.refilling {
		t.Fatalf("expected discovery retry: retries=%d refilling=%v", m.discovery.retries, m.discovery.refilling)
	}

	// Empty filtered discovery at max retries -> stops refilling.
	m.discovery.retries = discoveryMaxRetries
	_, _ = m.Update(vibeResultMsg{
		discovery:    true,
		discoveryGen: 1,
		tracks:       nil,
		authGen:      m.authGen,
	})
	if m.discovery.refilling {
		t.Fatal("expected discovery.refilling false at max retries")
	}
	m.discovery.enabled = false

	// Empty filtered radio at max retries -> stops refilling.
	m.radio.enabled = true
	m.radio.generation = 2
	m.radio.retries = radioMaxRetries
	m.radio.refilling = true
	_, _ = m.Update(vibeResultMsg{
		radio:    true,
		radioGen: 2,
		tracks:   nil,
		authGen:  m.authGen,
	})
	if m.radio.refilling {
		t.Fatal("expected radio.refilling false at max retries")
	}
	m.radio.enabled = false

	// Normal vibe prompt with empty tracks -> "no streamable results".
	_, _ = m.Update(vibeResultMsg{query: "empty", tracks: nil, authGen: m.authGen})

	// Normal vibe prompt: ActionStartRadio.
	tr := provider.Track{ID: "v1", Title: "Vibe 1", Artist: "Vibe Artist"}
	_, _ = m.Update(vibeResultMsg{
		query:   "radio mood",
		action:  vibe.ActionStartRadio,
		tracks:  []provider.Track{tr},
		authGen: m.authGen,
	})
	m.stopRadio()

	// Normal vibe prompt: ActionPlayNext when player is not idle.
	m.playerState.Track = &tr
	_, _ = m.Update(vibeResultMsg{
		query:   "next mood",
		action:  vibe.ActionPlayNext,
		tracks:  []provider.Track{{ID: "v2", Title: "Vibe 2", Artist: "Artist"}},
		authGen: m.authGen,
	})

	// Normal vibe prompt: ActionPlayNow with SetQueue error, and append with AppendQueue error.
	pErr := newMockPlayer()
	pErr.err = errors.New("player boom")
	mErr := newModel(pErr)
	mErr.introStep = introDone
	_, _ = mErr.Update(vibeResultMsg{
		query:   "play fail",
		action:  vibe.ActionPlayNow,
		tracks:  []provider.Track{tr},
		authGen: mErr.authGen,
	})
	mErr.playerState.Track = &tr
	mErr.queueTracks = []provider.Track{tr}
	_, _ = mErr.Update(vibeResultMsg{
		query:   "append fail",
		action:  vibe.ActionQueueAppend,
		tracks:  []provider.Track{{ID: "v3", Title: "Vibe 3", Artist: "Artist"}},
		authGen: mErr.authGen,
	})
	if len(mErr.queueTracks) != 1 {
		t.Fatalf("queueTracks = %d, want 1 after AppendQueue error", len(mErr.queueTracks))
	}
}
