//go:build linux || darwin || windows

package browserless

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/player/browserless/license"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/provider/apple"
	"github.com/simone-vibes/vibez/internal/provider/local"
)

type covPlayerCDM struct {
	covStrCDM
	closed atomic.Int32
}

func (c *covPlayerCDM) Close() error {
	c.closed.Add(1)
	return nil
}

type covPlayerSink struct {
	mu            sync.Mutex
	pos           time.Duration
	posFn         func() time.Duration
	playedURIs    []string
	nextURIs      []string
	seeks         []time.Duration
	plays         int
	pauses        int
	stops         int
	destroyed     int
	onEOS         func()
	onError       func(error)
	onStreamStart func(string)
}

func (s *covPlayerSink) PlayURI(u string) {
	s.mu.Lock()
	s.playedURIs = append(s.playedURIs, u)
	s.mu.Unlock()
}
func (s *covPlayerSink) SetNextURI(u string) {
	s.mu.Lock()
	s.nextURIs = append(s.nextURIs, u)
	s.mu.Unlock()
}
func (s *covPlayerSink) Play()  { s.mu.Lock(); s.plays++; s.mu.Unlock() }
func (s *covPlayerSink) Pause() { s.mu.Lock(); s.pauses++; s.mu.Unlock() }
func (s *covPlayerSink) Stop()  { s.mu.Lock(); s.stops++; s.mu.Unlock() }
func (s *covPlayerSink) Seek(d time.Duration) {
	s.mu.Lock()
	s.seeks = append(s.seeks, d)
	s.mu.Unlock()
}
func (s *covPlayerSink) SetVolume(float64)      {}
func (s *covPlayerSink) SetEqualizer([]float64) {}
func (s *covPlayerSink) Position() time.Duration {
	s.mu.Lock()
	fn := s.posFn
	pos := s.pos
	s.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return pos
}
func (s *covPlayerSink) OnEOS(fn func())        { s.mu.Lock(); s.onEOS = fn; s.mu.Unlock() }
func (s *covPlayerSink) OnError(fn func(error)) { s.mu.Lock(); s.onError = fn; s.mu.Unlock() }
func (s *covPlayerSink) OnStreamStart(fn func(string)) {
	s.mu.Lock()
	s.onStreamStart = fn
	s.mu.Unlock()
}
func (s *covPlayerSink) Destroy() { s.mu.Lock(); s.destroyed++; s.mu.Unlock() }

func TestCovPlayerNewAndLifecycle(t *testing.T) {
	origEnsure := playerEnsureCDM
	origCDM := playerNewCDM
	origSS := playerNewStreamServer
	origSink := playerNewAudioSink
	origAbs := playerFilepathAbs
	t.Cleanup(func() {
		playerEnsureCDM = origEnsure
		playerNewCDM = origCDM
		playerNewStreamServer = origSS
		playerNewAudioSink = origSink
		playerFilepathAbs = origAbs
	})

	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "usr"}

	// Exercise default playerNewCDM closure cleanly with invalid empty path
	if _, err := origCDM(""); err == nil {
		t.Fatal("expected default playerNewCDM('') error")
	}

	// 1. EnsureCDM fails
	playerEnsureCDM = func(...func(string)) (string, error) { return "", errors.New("no cdm") }
	if _, err := New(cfg, nil); err == nil {
		t.Fatal("expected EnsureCDM error")
	}

	// 2. cdm.New fails
	playerEnsureCDM = func(...func(string)) (string, error) { return "/fake/cdm", nil }
	playerNewCDM = func(string) (playerCDM, error) { return nil, errors.New("bad cdm") }
	if _, err := New(cfg, nil); err == nil {
		t.Fatal("expected cdm.New error")
	}

	// 3. NewStreamServer fails -> closes CDM
	mockCDM := &covPlayerCDM{}
	playerNewCDM = func(string) (playerCDM, error) { return mockCDM, nil }
	playerNewStreamServer = func(cdmRunner, *license.Client) (*StreamServer, error) {
		return nil, errors.New("ss fail")
	}
	if _, err := New(cfg, nil); err == nil || mockCDM.closed.Load() != 1 {
		t.Fatalf("expected ss error and cdm close, err=%v closed=%d", err, mockCDM.closed.Load())
	}

	// 4. newAudioSink fails -> closes streamer and CDM
	mockCDM2 := &covPlayerCDM{}
	playerNewCDM = func(string) (playerCDM, error) { return mockCDM2, nil }
	playerNewStreamServer = origSS
	playerNewAudioSink = func() (audioSink, error) { return nil, errors.New("sink fail") }
	if _, err := New(cfg, nil); err == nil || mockCDM2.closed.Load() != 1 {
		t.Fatalf("expected sink error and cdm close, err=%v closed=%d", err, mockCDM2.closed.Load())
	}

	// 5. Full success + streamer onLog open & closed + Close closes CDM
	mockCDM3 := &covPlayerCDM{}
	sink := &covPlayerSink{}
	playerNewCDM = func(string) (playerCDM, error) { return mockCDM3, nil }
	playerNewAudioSink = func() (audioSink, error) { return sink, nil }

	p, err := New(cfg, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sub := p.Subscribe()
	p.streamer.onLog("hello-log")
	select {
	case st := <-sub:
		if len(st.Logs) == 0 || st.Logs[0] != "hello-log" {
			t.Fatalf("unexpected log state: %+v", st.Logs)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for onLog")
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// onLog after Close is ignored cleanly
	p.streamer.onLog("after-close")
	if mockCDM3.closed.Load() != 1 {
		t.Fatalf("CDM closed = %d, want 1", mockCDM3.closed.Load())
	}

	// localFileURI when filepath.Abs returns a Windows-style path without leading slash
	playerFilepathAbs = func(string) (string, error) { return "C:/music/song.flac", nil }
	if got := localFileURI("song.flac"); got != "file:///C:/music/song.flac" {
		t.Fatalf("localFileURI = %q", got)
	}
}

func TestCovPlayerHelpersAndErrorHandling(t *testing.T) {
	// storeEquivID existing key update
	p := &Player{}
	p.storeEquivID("a", "b")
	p.storeEquivID("a", "c")
	if v, ok := p.equivIDs.Load("a"); !ok || v != "c" {
		t.Fatalf("storeEquivID update = (%v, %v)", v, ok)
	}

	// prepareTrackWith when EquivalentCatalogSongID returns error & backfillEquivalent when GetCatalogTracks returns error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	prov := apple.New(&config.Config{AppleDeveloperToken: "d", AppleUserToken: "u", StoreFront: "us"})
	prov.SetBaseURL(srv.URL)
	_, _, _, err := p.prepareTrackWith(t.Context(), prov, func(context.Context, string) (string, time.Duration, error) {
		return "", 0, license.ErrTrackUnavailable
	}, provider.Track{ID: "i.lib", CatalogID: "old"}, "old")
	if !errors.Is(err, license.ErrTrackUnavailable) {
		t.Fatalf("expected ErrTrackUnavailable, got %v", err)
	}
	bf := backfillEquivalent(t.Context(), prov, provider.Track{ID: "i.lib", CatalogID: "old"}, "new")
	if bf.CatalogID != "new" || bf.Title != "" {
		t.Fatalf("backfillEquivalent fallback = %+v", bf)
	}

	// sinkPosition with nil sink
	if pos, ok := p.sinkPosition(); ok || pos != 0 {
		t.Fatalf("sinkPosition nil = (%v, %v)", pos, ok)
	}

	// handleSinkEOS: nil sink, premature EOS, and real EOS calling Next()
	pEOS := &Player{
		curStreamURL: "http://127.0.0.1/stream/1/t.aac",
		queue:        []provider.Track{{ID: "1", Duration: 60 * time.Second}},
		idx:          0,
	}
	pEOS.state = player.State{Playing: true, Track: &pEOS.queue[0]}
	pEOS.handleSinkEOS() // nil sink -> returns early

	sink := &covPlayerSink{pos: 10 * time.Second}
	pEOS.sink = sink
	pEOS.handleSinkEOS() // premature EOS (10s < 55s) -> ignores
	if pEOS.ended {
		t.Fatal("premature EOS should be ignored")
	}

	sink.mu.Lock()
	sink.pos = 58 * time.Second
	sink.mu.Unlock()
	pEOS.handleSinkEOS() // triggers Next() -> endOfQueue
	if !pEOS.ended {
		t.Fatal("expected EOS near end to advance queue to ended")
	}

	// handleStreamFail: nil err, closed, and curStream match
	p.handleStreamFail("s1", nil)
	pClosed := &Player{closed: true}
	pClosed.handleStreamFail("s1", errors.New("boom"))
	pFail := &Player{
		sink:         &covPlayerSink{pos: 99 * time.Second},
		curStream:    "s1",
		curStreamURL: "http://127.0.0.1/stream/s1/tok.aac",
		queue:        []provider.Track{{ID: "1", Duration: 30 * time.Second}},
		idx:          0,
	}
	pFail.state = player.State{Playing: true, Position: 5 * time.Second} // Track nil -> falls back to queue[idx]
	pFail.handleStreamFail("s1", errors.New("decode error"))
	if pFail.state.Playing || pFail.state.Position != 30*time.Second {
		t.Fatalf("after active fail: playing=%v pos=%v", pFail.state.Playing, pFail.state.Position)
	}

	// handleSinkError(nil) and handleActiveStreamFailure idle/closed early return
	pFail.handleSinkError(nil)
	pFail.handleActiveStreamFailure("ignored", "[sink] ")

	// nextCandidateLocked: RepeatModeOne and RepeatModeAll wrap
	pCand := &Player{
		queue: []provider.Track{{ID: "1"}, {ID: "2"}},
		idx:   1,
	}
	pCand.state.Playing = true
	pCand.state.RepeatMode = player.RepeatModeOne
	if idx, tr, ok := pCand.nextCandidateLocked(); !ok || idx != 1 || tr.ID != "2" {
		t.Fatalf("RepeatModeOne candidate = (%d, %q, %v)", idx, tr.ID, ok)
	}
	pCand.state.RepeatMode = player.RepeatModeAll
	if idx, tr, ok := pCand.nextCandidateLocked(); !ok || idx != 0 || tr.ID != "1" {
		t.Fatalf("RepeatModeAll wrap candidate = (%d, %q, %v)", idx, tr.ID, ok)
	}

	// shuffleNextLocked on 1-track queue with RepeatModeAll -> returns (0, false)
	pShuf1 := &Player{
		queue: []provider.Track{{ID: "only"}},
		idx:   0,
	}
	pShuf1.state.RepeatMode = player.RepeatModeAll
	if _, ok := pShuf1.shuffleNextLocked(); ok {
		t.Fatal("expected false for 1-track queue shuffle repeat-all")
	}

	// shuffleAvailableLocked with RepeatModeOff when all unavailable -> returns (0, false)
	pShufOff := &Player{
		queue: []provider.Track{{ID: "a"}, {ID: "b"}},
		idx:   0,
	}
	pShufOff.state.RepeatMode = player.RepeatModeOff
	if _, ok := pShufOff.shuffleAvailableLocked(map[string]bool{"a": true, "b": true}); ok {
		t.Fatal("expected false when all tracks unavailable under RepeatModeOff")
	}

	// handleStreamStart: closed, nil prep, and track moved to different queue index
	pClosed.handleStreamStart("http://127.0.0.1/stream/x/t.aac")
	(&Player{}).handleStreamStart("")

	pMove := &Player{
		sink: &covPlayerSink{},
		queue: []provider.Track{
			{ID: "a"},
			{ID: "c"},
			{ID: "b"}, // moved from idx 1 to idx 2
		},
		idx: 0,
		nextPrep: &preparedNext{
			idx:       1,
			track:     provider.Track{ID: "b", LocalPath: "/tmp/b.flac"}, // empty LocalFormat -> exercises logHybridTrack fallback
			streamURL: "file:///tmp/b.flac",
		},
	}
	pMove.handleStreamStart("")
	if pMove.idx != 2 {
		t.Fatalf("handleStreamStart relocated idx = %d, want 2", pMove.idx)
	}
	_ = pMove.Close()
}

func TestCovPlayerPollPosition(t *testing.T) {
	origDef := defaultPositionPollInterval
	origHF := highFreqPositionPollInterval
	t.Cleanup(func() {
		defaultPositionPollInterval = origDef
		highFreqPositionPollInterval = origHF
	})
	defaultPositionPollInterval = 8 * time.Millisecond
	highFreqPositionPollInterval = 3 * time.Millisecond

	// 1. pollPosition exits immediately when already closed
	pClosed := &Player{closed: true, doneCh: make(chan struct{}), pollWakeCh: make(chan struct{}, 1)}
	pClosed.pollPosition()

	// 2. Normal ticks + high-freq interval reset + !active stop on tick + close on pollWakeCh
	sink := &covPlayerSink{pos: 2 * time.Second}
	p := &Player{
		sink:       sink,
		doneCh:     make(chan struct{}),
		pollWakeCh: make(chan struct{}, 1),
	}
	p.state.Playing = true
	sub := p.Subscribe()
	done := make(chan struct{})
	go func() {
		p.pollPosition()
		close(done)
	}()

	select {
	case st := <-sub:
		if st.Position != 2*time.Second {
			t.Fatalf("tick Position = %v, want 2s", st.Position)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for poll tick")
	}

	// Switch to high-freq polling while ticker is active -> exercises ticker.Reset
	p.SetHighFreqPosition(true)
	time.Sleep(15 * time.Millisecond)

	// Mark inactive WITHOUT waking pollWakeCh -> next tick hits !active -> stopTicker
	p.mu.Lock()
	p.state.Playing = false
	p.mu.Unlock()
	time.Sleep(15 * time.Millisecond)

	// Mark closed and wake pollWakeCh (without closing doneCh) -> hits pollWakeCh !syncTicker return
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	p.signalPoll()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pollPosition did not exit on closed wake")
	}

	// 3. Tick when sinkPosition returns !ok (nil sink)
	pNilSink := &Player{doneCh: make(chan struct{}), pollWakeCh: make(chan struct{}, 1)}
	pNilSink.state.Playing = true
	done2 := make(chan struct{})
	go func() {
		pNilSink.pollPosition()
		close(done2)
	}()
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("pollPosition did not exit on nil sink")
	}

	// 4. Tick sees closed == true directly
	pTickClosed := &Player{sink: &covPlayerSink{}, doneCh: make(chan struct{}), pollWakeCh: make(chan struct{}, 1)}
	pTickClosed.state.Playing = true
	// Start loop, wait for ticker creation, then set closed without signaling pollWakeCh
	done3 := make(chan struct{})
	go func() {
		pTickClosed.pollPosition()
		close(done3)
	}()
	time.Sleep(2 * time.Millisecond)
	pTickClosed.mu.Lock()
	pTickClosed.closed = true
	pTickClosed.mu.Unlock()
	select {
	case <-done3:
	case <-time.After(2 * time.Second):
		t.Fatal("pollPosition did not exit on closed tick")
	}

	// 5. Tick sees p.closed become true during sinkPosition()
	pRaceClose := &Player{doneCh: make(chan struct{}), pollWakeCh: make(chan struct{}, 1)}
	pRaceClose.sink = &covPlayerSink{posFn: func() time.Duration {
		pRaceClose.mu.Lock()
		pRaceClose.closed = true
		pRaceClose.mu.Unlock()
		return time.Second
	}}
	pRaceClose.state.Playing = true
	done4 := make(chan struct{})
	go func() {
		pRaceClose.pollPosition()
		close(done4)
	}()
	select {
	case <-done4:
	case <-time.After(2 * time.Second):
		t.Fatal("pollPosition did not exit when closed during sinkPosition")
	}
}

func TestCovPlayerControlsAndQueueOps(t *testing.T) {
	origSeek := playerSeekTarget
	t.Cleanup(func() { playerSeekTarget = origSeek })

	sink := &covPlayerSink{}
	p := &Player{
		sink: sink,
		queue: []provider.Track{
			{ID: "1", Title: "One", Duration: 60 * time.Second},
			{ID: "2", Title: "Two", Duration: 60 * time.Second},
			{ID: "3", Title: "Three", Duration: 60 * time.Second},
		},
		idx: 0,
	}

	// SetAudioBitrate invalid & valid
	if err := p.SetAudioBitrate(999); err == nil {
		t.Fatal("expected invalid bitrate error")
	}
	if err := p.SetAudioBitrate(256); err != nil {
		t.Fatalf("SetAudioBitrate(256): %v", err)
	}

	// SetRepeat & SetShuffle
	if err := p.SetRepeat(player.RepeatModeAll); err != nil {
		t.Fatal(err)
	}
	if err := p.SetShuffle(true); err != nil {
		t.Fatal(err)
	}
	if err := p.SetShuffle(false); err != nil {
		t.Fatal(err)
	}

	// SetQueueFrom / AppendQueueFrom / SetQueueTracks / AppendQueueTracks empty inputs
	if err := p.SetQueueFrom(nil, provider.Container{}); err != nil {
		t.Fatal(err)
	}
	if err := p.AppendQueueFrom(nil, provider.Container{}); err != nil {
		t.Fatal(err)
	}
	if err := p.SetQueueTracks(nil, provider.Container{}); err != nil {
		t.Fatal(err)
	}
	if err := p.AppendQueueTracks(nil, provider.Container{}); err != nil {
		t.Fatal(err)
	}

	// Pause while Loading with active playCtx and resumePos > 0
	_, cancel := context.WithCancel(t.Context())
	p.mu.Lock()
	p.state.Loading = true
	p.state.Track = &p.queue[0]
	p.state.Position = 12 * time.Second
	p.playCtx = cancel
	p.curStreamURL = ""
	p.mu.Unlock()
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	if p.resumeTrackID != "1" || p.resumePos != 12*time.Second {
		t.Fatalf("Pause while loading resume = (%q, %v)", p.resumeTrackID, p.resumePos)
	}

	// Stop with active playCtx
	_, cancel2 := context.WithCancel(t.Context())
	p.mu.Lock()
	p.playCtx = cancel2
	p.curStreamURL = "http://127.0.0.1/stream/1/t.aac"
	p.mu.Unlock()
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}

	// Previous: pos > 3s seeks to 0; pos <= 3s wraps from 0 to 2 and decrements to 1
	sink.mu.Lock()
	sink.pos = 10 * time.Second
	sink.mu.Unlock()
	p.idx = 0
	if err := p.Previous(); err != nil {
		t.Fatal(err)
	}
	if p.idx != 0 {
		t.Fatalf("Previous with pos>3s changed idx to %d", p.idx)
	}
	sink.mu.Lock()
	sink.pos = 0
	sink.mu.Unlock()
	if err := p.Previous(); err != nil {
		t.Fatal(err)
	}
	if p.idx != 2 {
		t.Fatalf("Previous from 0 wrapped to %d, want 2", p.idx)
	}
	if err := p.Previous(); err != nil {
		t.Fatal(err)
	}
	if p.idx != 1 {
		t.Fatalf("Previous from 2 = %d, want 1", p.idx)
	}

	// Next with endOfQueue & active playCtx
	_, cancel3 := context.WithCancel(t.Context())
	p.mu.Lock()
	p.state.RepeatMode = player.RepeatModeOff
	p.idx = len(p.queue) - 1
	p.playCtx = cancel3
	p.mu.Unlock()
	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	if !p.ended {
		t.Fatal("expected ended after Next at end of queue")
	}

	// Next with fresh nextPrep carrying duration & non-zero preparedAt
	now := time.Now()
	p.mu.Lock()
	p.idx = 0
	p.ended = false
	p.queue[1].Duration = 0
	p.nextPrep = &preparedNext{
		idx:        1,
		track:      p.queue[1],
		streamURL:  "http://127.0.0.1/stream/2/t.aac",
		duration:   45 * time.Second,
		preparedAt: now,
	}
	p.mu.Unlock()
	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	if p.state.Track == nil || p.state.Track.Duration != 45*time.Second || p.curStreamAt != now {
		t.Fatalf("Next prepared state = (%+v, %v)", p.state.Track, p.curStreamAt)
	}

	// Play with stale curStream, nil Track (fallback to queue[idx]), and sinkPos > savedPos
	sink.mu.Lock()
	sink.pos = 20 * time.Second
	sink.mu.Unlock()
	p.mu.Lock()
	p.state.Loading = false
	p.state.Track = nil
	p.state.Position = 5 * time.Second
	p.seekOffset = 0
	p.curStreamURL = "http://127.0.0.1/stream/2/t.aac"
	p.curStreamAt = time.Now().Add(-staleStreamAge - time.Minute)
	p.mu.Unlock()
	if err := p.Play(); err != nil {
		t.Fatal(err)
	}

	// Play with fresh curStream and stale nextPrep -> triggers reprefetch
	p.mu.Lock()
	p.state.Loading = false
	p.ended = false
	p.curStreamURL = "http://127.0.0.1/stream/2/t.aac"
	p.curStreamAt = time.Now()
	p.nextPrep = &preparedNext{
		idx:        2,
		track:      p.queue[2],
		streamURL:  "http://127.0.0.1/stream/3/t.aac",
		preparedAt: time.Now().Add(-staleStreamAge - time.Minute),
	}
	p.mu.Unlock()
	if err := p.Play(); err != nil {
		t.Fatal(err)
	}

	// Seek paths: empty stream -> sk.Seek; file:// stream -> updates pos; streamer !ok; streamer ok paused; streamer ok with closed race
	p.mu.Lock()
	p.curStream = ""
	p.curStreamURL = ""
	p.resumeTrackID = ""
	p.mu.Unlock()
	_ = p.Seek(5 * time.Second)

	p.mu.Lock()
	p.curStream = ""
	p.curStreamURL = "file:///tmp/a.flac"
	p.mu.Unlock()
	_ = p.Seek(7 * time.Second)

	ss := &StreamServer{}
	p.mu.Lock()
	p.streamer = ss
	p.curStream = "s1"
	p.curStreamURL = "http://127.0.0.1/stream/s1/tok.aac"
	p.state.Playing = false
	p.mu.Unlock()

	playerSeekTarget = func(*StreamServer, string, time.Duration) (int, time.Duration, bool) {
		return 0, 0, false
	}
	_ = p.Seek(10 * time.Second)

	playerSeekTarget = func(*StreamServer, string, time.Duration) (int, time.Duration, bool) {
		return 2, 10 * time.Second, true
	}
	_ = p.Seek(10 * time.Second)

	// PlayQueueIndex out of bounds & in bounds
	if err := p.PlayQueueIndex(-1); err == nil {
		t.Fatal("expected out of bounds error")
	}
	p.streamer = nil
	if err := p.PlayQueueIndex(0); err != nil {
		t.Fatalf("PlayQueueIndex(0): %v", err)
	}

	// RemoveFromQueue: idx == p.idx with playCtx at end of queue, then drain queue to 0
	_, cancel4 := context.WithCancel(t.Context())
	p.mu.Lock()
	p.queue = []provider.Track{{ID: "a"}, {ID: "b"}}
	p.idx = 1
	p.playCtx = cancel4
	p.mu.Unlock()
	_ = p.RemoveFromQueue(1)
	if p.idx != 0 {
		t.Fatalf("RemoveFromQueue last idx = %d, want 0", p.idx)
	}
	_ = p.RemoveFromQueue(0)
	if len(p.queue) != 0 || p.idx != 0 {
		t.Fatalf("RemoveFromQueue empty = (%d, %d)", len(p.queue), p.idx)
	}

	// RestoreQueue empty tracks
	if err := p.RestoreQueue(player.QueueSnapshot{}); err != nil {
		t.Fatal(err)
	}

	// SeekTarget closed race + all closed early returns
	p.mu.Lock()
	p.streamer = ss
	p.curStream = "s1"
	p.curStreamURL = "http://127.0.0.1/stream/s1/tok.aac"
	p.mu.Unlock()
	playerSeekTarget = func(*StreamServer, string, time.Duration) (int, time.Duration, bool) {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		return 1, 5 * time.Second, true
	}
	_ = p.Seek(5 * time.Second)

	// All closed no-op paths
	_ = p.Stop()
	_ = p.Next()
	_ = p.Previous()
	_ = p.Seek(0)
	_ = p.RemoveFromQueue(0)
	_ = p.ClearQueue()
	_ = p.RestoreQueue(player.QueueSnapshot{Tracks: []provider.Track{{ID: "1"}}})
	p.loadTrack(provider.Track{ID: "1"}, 0, nil, 0)
	p.bgWg.Wait()
}

func TestCovPlayerProviderPlaylistResolveAndLoadPaths(t *testing.T) {
	// Create a local lossless file for local.Matcher ISRC matching
	dir := t.TempDir()
	flacPath := filepath.Join(dir, "song.flac")
	writeTestFLAC(t, flacPath, 200*time.Second, map[string]string{
		"TITLE":  "MatchTitle",
		"ARTIST": "MatchArtist",
		"ALBUM":  "MatchAlbum",
		"ISRC":   "USRC17607839",
	})
	matcher, err := local.NewMatcher(dir)
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}

	var (
		catalogErr      atomic.Bool
		playlistErr     atomic.Bool
		equivWin        atomic.Bool
		webPlaybackCode atomic.Int32
		afterResolve    func()
		afterPrepare    func()
		mu              sync.Mutex
	)
	webPlaybackCode.Store(200)
	kidB64 := base64.StdEncoding.EncodeToString(make([]byte, 16))
	licB64 := base64.StdEncoding.EncodeToString([]byte("LIC"))
	validPL := "#EXT-X-KEY:URI=\"data:;base64," + kidB64 + "\"\n#EXTINF:5.0,\nseg0.m4s\n#EXTINF:5.0,\nseg1.m4s\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/me/library/songs/i.lib"):
			_, _ = w.Write([]byte(`{"data":[{"id":"i.lib","attributes":{"durationInMillis":200000,"playParams":{"id":"i.lib","catalogId":"cat1"}}}]}`))
		case r.URL.Path == "/catalog/us/songs":
			if catalogErr.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			ids := r.URL.Query().Get("ids")
			if ids == "isrc1" || ids == "cat1" {
				mu.Lock()
				fn := afterResolve
				mu.Unlock()
				if fn != nil {
					fn()
				}
				if ids == "cat1" {
					_, _ = w.Write([]byte(`{"data":[{"id":"cat1","attributes":{"name":"MatchTitle","artistName":"MatchArtist","isrc":"USRC17607839","durationInMillis":200000,"playParams":{"id":"cat1","kind":"song"}}}]}`))
				} else {
					_, _ = w.Write([]byte(`{"data":[{"id":"isrc1","attributes":{"name":"MatchTitle","artistName":"MatchArtist","isrc":"USRC17607839","durationInMillis":200000,"playParams":{"id":"isrc1","kind":"song"}}}]}`))
				}
				return
			}
			if ids == "catOld" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if ids == "catNew" || r.URL.Query().Get("filter[equivalents]") != "" {
				_, _ = w.Write([]byte(`{"data":[{"id":"catNew","attributes":{"name":"Replaced","artistName":"Artist","durationInMillis":200000,"playParams":{"id":"catNew","kind":"song"}}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"101","attributes":{"name":"Track 101","artistName":"Art","durationInMillis":180000}}]}`))
		case strings.HasPrefix(r.URL.Path, "/me/library/playlists/"):
			if playlistErr.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"p1","attributes":{"name":"PL1","artistName":"A","durationInMillis":100000}},{"id":"p2","attributes":{"name":"PL2","artistName":"A","durationInMillis":100000}}]}`))
		case strings.Contains(r.URL.Path, "webPlayback"):
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			fn := afterPrepare
			mu.Unlock()
			if fn != nil {
				fn()
			}
			code := int(webPlaybackCode.Load())
			if code != 200 {
				w.WriteHeader(code)
				return
			}
			if equivWin.Load() && strings.Contains(string(body), `"catOld"`) {
				_, _ = w.Write([]byte(`{"songList":[]}`))
				return
			}
			_, _ = w.Write([]byte(`{"songList":[{"songId":"ok","hls-key-server-url":"https://play.itunes.apple.com/lic","widevine-cert-url":"https://play.itunes.apple.com/cert","assets":[{"flavor":"28:ctrp256","URL":"https://cdn.example.com/p/master.m3u8"}]}]}`))
		case strings.Contains(r.URL.Path, "cert"):
			_, _ = w.Write([]byte("CERT"))
		case strings.Contains(r.URL.Path, "lic"):
			_, _ = w.Write([]byte(`{"status":0,"license":"` + licB64 + `"}`))
		case strings.HasSuffix(r.URL.Path, "master.m3u8"):
			_, _ = w.Write([]byte(validPL))
		default:
			_, _ = w.Write(covStrMakeFMP4Segment(false))
		}
	}))
	t.Cleanup(srv.Close)

	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user", StoreFront: "us"}
	prov := apple.New(cfg)
	prov.SetBaseURL(srv.URL)
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
		Timeout:   5 * time.Second,
	})
	ss, err := newStreamServerWithCDM(&covStrCDM{}, lic)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	// 1. resolveTracksForIDs: all library IDs, catalog error, catalog success
	p := &Player{cfg: cfg, provider: prov, licClient: lic, sink: &covPlayerSink{}}
	if tr := p.resolveTracksForIDs(t.Context(), []string{"i.only"}); len(tr) != 1 {
		t.Fatalf("resolve library only = %d", len(tr))
	}
	catalogErr.Store(true)
	if tr := p.resolveTracksForIDs(t.Context(), []string{"101"}); len(tr) != 1 || tr[0].Title != "" {
		t.Fatalf("resolve catalog error = %+v", tr)
	}
	catalogErr.Store(false)
	if tr := p.resolveTracksForIDs(t.Context(), []string{"101"}); len(tr) != 1 || tr[0].Title != "Track 101" {
		t.Fatalf("resolve catalog success = %+v", tr)
	}

	// 2. SetPlaylist: error with empty queue, success with valid startIdx, success with out-of-range startIdx
	playlistErr.Store(true)
	if err := p.SetPlaylist("pl.1", 0); err != nil || len(p.Queue()) != 0 {
		t.Fatalf("SetPlaylist empty err = (%v, %d)", err, len(p.Queue()))
	}
	playlistErr.Store(false)
	if err := p.SetPlaylist("pl.1", 1); err != nil || p.QueueIndex() != 1 {
		t.Fatalf("SetPlaylist idx 1 = (%v, %d)", err, p.QueueIndex())
	}
	if err := p.SetPlaylist("pl.1", 99); err != nil || p.QueueIndex() != 0 {
		t.Fatalf("SetPlaylist idx 99 = (%v, %d)", err, p.QueueIndex())
	}
	p.bgWg.Wait()

	// 3. loadTrack early returns: resumePos < 0, stale previousGen
	p.loadTrack(provider.Track{ID: "x"}, -5*time.Second, nil, 0)
	p.bgWg.Wait()
	p.loadTrack(provider.Track{ID: "x"}, 0, map[string]bool{"prev": true}, p.playGen+99)

	// 4. loadTrack with localMatcher ISRC lookup + resumePos > 0 (exercises shouldSeek + sk.Seek)
	sink := &covPlayerSink{}
	pMatch := &Player{cfg: cfg, provider: prov, localMatcher: matcher, sink: sink}
	pMatch.playTrackAt(provider.Track{ID: "isrc1", CatalogID: "isrc1", Title: "UnmatchedName", Duration: 200 * time.Second}, 30*time.Second)
	pMatch.bgWg.Wait()
	sink.mu.Lock()
	gotSeeks := len(sink.seeks)
	sink.mu.Unlock()
	if gotSeeks != 1 {
		t.Fatalf("expected 1 local resume Seek, got %d", gotSeeks)
	}

	// 5. loadTrack localMatcher match superseded (playGen bumped during catalog lookup)
	mu.Lock()
	afterResolve = func() {
		pMatch.mu.Lock()
		pMatch.playGen++
		pMatch.mu.Unlock()
	}
	mu.Unlock()
	pMatch.playTrack(provider.Track{ID: "isrc1", CatalogID: "isrc1", Title: "UnmatchedName", Duration: 200 * time.Second})
	pMatch.bgWg.Wait()
	mu.Lock()
	afterResolve = nil
	mu.Unlock()

	// 6. scheduleNextPrefetch: library ID -> resolve -> backfill Title -> localMatcher ISRC match -> superseded & normal & streamer==nil no match
	pPref := &Player{
		cfg:          cfg,
		provider:     prov,
		localMatcher: matcher,
		sink:         &covPlayerSink{},
		queue: []provider.Track{
			{ID: "cur"},
			{ID: "i.lib", CatalogID: "i.lib"}, // Title empty -> resolves i.lib -> cat1 -> backfills -> matches local!
		},
		idx: 0,
	}
	pPref.state.Playing = true
	pPref.scheduleNextPrefetch()
	pPref.bgWg.Wait()
	if pPref.nextPrep == nil || !strings.HasPrefix(pPref.nextPrep.streamURL, "file://") {
		t.Fatalf("expected local prefetched URI, got %+v", pPref.nextPrep)
	}

	// scheduleNextPrefetch localMatcher ISRC backfill when Title already set (no match on title/artist, matches on fetched ISRC)
	pPref.queue[1] = provider.Track{ID: "isrc1", CatalogID: "isrc1", Title: "OtherTitle", Duration: 200 * time.Second}
	pPref.scheduleNextPrefetch()
	pPref.bgWg.Wait()
	if pPref.nextPrep == nil || !strings.HasPrefix(pPref.nextPrep.streamURL, "file://") {
		t.Fatalf("expected ISRC-matched prefetched URI, got %+v", pPref.nextPrep)
	}

	// scheduleNextPrefetch localMatcher superseded
	mu.Lock()
	afterResolve = func() {
		pPref.mu.Lock()
		pPref.prefetchGen++
		pPref.mu.Unlock()
	}
	mu.Unlock()
	pPref.scheduleNextPrefetch()
	pPref.bgWg.Wait()
	mu.Lock()
	afterResolve = nil
	mu.Unlock()

	// scheduleNextPrefetch with localMatcher != nil, no match, streamer == nil -> returns at if streamer == nil
	pPref.queue[1] = provider.Track{ID: "101", CatalogID: "101", Title: "NoLocalMatch"}
	pPref.scheduleNextPrefetch()
	pPref.bgWg.Wait()

	// 7. loadTrack & scheduleNextPrefetch with equivalent catalog ID replacement succeeding + superseded after prepareTrack
	equivWin.Store(true)
	pEq := &Player{
		cfg:       cfg,
		provider:  prov,
		licClient: lic,
		streamer:  ss,
		sink:      &covPlayerSink{},
		queue: []provider.Track{
			{ID: "cur"},
			{ID: "i.lib2", CatalogID: "catOld", Duration: 200 * time.Second},
		},
		idx: 0,
	}
	// First loadTrack with equivalent replacement succeeding
	pEq.playTrack(provider.Track{ID: "i.lib2", CatalogID: "catOld", Duration: 200 * time.Second})
	pEq.bgWg.Wait()
	if pEq.state.Track == nil || pEq.state.Track.CatalogID != "catNew" {
		t.Fatalf("expected equivalent CatalogID=catNew, got %+v", pEq.state.Track)
	}
	// Clear cache and test scheduleNextPrefetch with equivalent replacement succeeding
	pEq.ResetSessionExpired()
	pEq.state.Playing = true
	pEq.idx = 0
	pEq.scheduleNextPrefetch()
	pEq.bgWg.Wait()
	if pEq.nextPrep == nil || pEq.nextPrep.track.CatalogID != "catNew" {
		t.Fatalf("expected prefetched equivalent CatalogID=catNew, got %+v", pEq.nextPrep)
	}
	// scheduleNextPrefetch superseded after prepareTrack
	mu.Lock()
	afterPrepare = func() {
		pEq.mu.Lock()
		pEq.prefetchGen++
		pEq.mu.Unlock()
	}
	mu.Unlock()
	pEq.scheduleNextPrefetch()
	pEq.bgWg.Wait()
	// loadTrack superseded after prepareTrack succeeds
	equivWin.Store(false)
	mu.Lock()
	afterPrepare = func() {
		pEq.mu.Lock()
		pEq.playGen++
		pEq.mu.Unlock()
	}
	mu.Unlock()
	pEq.playTrack(provider.Track{ID: "101", CatalogID: "101", Title: "T"})
	pEq.bgWg.Wait()

	// 8. loadTrack error branches with resumePos > 0 and superseded variants:
	// 8a. 401 Unauthorized with resumePos > 0, then superseded
	webPlaybackCode.Store(http.StatusUnauthorized)
	mu.Lock()
	afterPrepare = nil
	mu.Unlock()
	pErr := &Player{cfg: cfg, licClient: lic, streamer: ss, sink: &covPlayerSink{}}
	pErr.playTrackAt(provider.Track{ID: "u1", Title: "U", Duration: 200 * time.Second}, 25*time.Second)
	pErr.bgWg.Wait()
	if pErr.resumeTrackID != "u1" || pErr.resumePos != 25*time.Second {
		t.Fatalf("401 resume = (%q, %v)", pErr.resumeTrackID, pErr.resumePos)
	}
	mu.Lock()
	afterPrepare = func() {
		pErr.mu.Lock()
		pErr.playGen++
		pErr.mu.Unlock()
	}
	mu.Unlock()
	pErr.playTrack(provider.Track{ID: "u1", Title: "U"})
	pErr.bgWg.Wait()

	// 8b. 500 generic error with resumePos > 0, then superseded
	webPlaybackCode.Store(http.StatusInternalServerError)
	mu.Lock()
	afterPrepare = nil
	mu.Unlock()
	pErr.playTrackAt(provider.Track{ID: "g1", Title: "G", Duration: 200 * time.Second}, 20*time.Second)
	pErr.bgWg.Wait()
	if pErr.resumeTrackID != "g1" || pErr.resumePos != 20*time.Second {
		t.Fatalf("500 resume = (%q, %v)", pErr.resumeTrackID, pErr.resumePos)
	}
	mu.Lock()
	afterPrepare = func() {
		pErr.mu.Lock()
		pErr.playGen++
		pErr.mu.Unlock()
	}
	mu.Unlock()
	pErr.playTrack(provider.Track{ID: "g1", Title: "G"})
	pErr.bgWg.Wait()

	// 8c. ErrTrackUnavailable with empty track.ID (skippedID = catalogID), then superseded
	webPlaybackCode.Store(http.StatusOK)
	equivWin.Store(true)
	mu.Lock()
	afterPrepare = nil
	mu.Unlock()
	pErr.playTrack(provider.Track{ID: "", CatalogID: "catOld", Title: "EmptyID"})
	pErr.bgWg.Wait()

	mu.Lock()
	afterPrepare = func() {
		pErr.mu.Lock()
		pErr.playGen++
		pErr.mu.Unlock()
	}
	mu.Unlock()
	pErr.playTrack(provider.Track{ID: "x", CatalogID: "catOld", Title: "SupersededUnavail"})
	pErr.bgWg.Wait()
	mu.Lock()
	afterPrepare = nil
	mu.Unlock()
}

func TestLoadQueueAndInsertNextEmptyBranches(t *testing.T) {
	p := &Player{}
	wantErr := errors.New("load failed")
	if err := p.LoadQueue(func() ([]provider.Track, error) { return nil, wantErr }, provider.Container{}); !errors.Is(err, wantErr) {
		t.Fatalf("LoadQueue error = %v, want %v", err, wantErr)
	}
	if err := p.LoadQueue(func() ([]provider.Track, error) { return nil, nil }, provider.Container{}); err != nil {
		t.Fatalf("LoadQueue empty = %v, want nil", err)
	}
	if err := p.InsertNext(nil); err != nil {
		t.Fatalf("InsertNext(nil) = %v, want nil", err)
	}
}
