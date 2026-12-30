//go:build linux || darwin || windows

package browserless

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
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

func TestPlayerQueueIndexAdjustments(t *testing.T) {
	tracks := []provider.Track{
		{ID: "0"},
		{ID: "1"},
		{ID: "2"},
		{ID: "3"},
	}

	p := &Player{
		queue: tracks,
		idx:   2, // playing track "2"
	}

	// Move playing item (index 2) to 0
	_ = p.MoveInQueue(2, 0)
	if p.idx != 0 {
		t.Errorf("expected idx 0 after moving playing item to 0, got %d", p.idx)
	}
	if p.queue[p.idx].ID != "2" {
		t.Errorf("expected playing track to remain ID '2', got ID %s", p.queue[p.idx].ID)
	}

	// Queue is now: [2, 0, 1, 3], idx is 0 ("2")
	// Move item from 3 ("3") to 0. It shifts playing item rightwards!
	_ = p.MoveInQueue(3, 0)
	// Queue is now: [3, 2, 0, 1], idx should have incremented to 1
	if p.idx != 1 {
		t.Errorf("expected idx 1 after inserting before playing item, got %d", p.idx)
	}
	if p.queue[p.idx].ID != "2" {
		t.Errorf("expected playing track to remain ID '2', got ID %s", p.queue[p.idx].ID)
	}

	// Move item from 0 ("3") to 3 (after playing item). It shifts playing item leftwards!
	_ = p.MoveInQueue(0, 3)
	// Queue is now: [2, 0, 3, 1] or similar, idx should have decremented to 0
	if p.idx != 0 {
		t.Errorf("expected idx 0 after moving item past playing item, got %d", p.idx)
	}
	if p.queue[p.idx].ID != "2" {
		t.Errorf("expected playing track to remain ID '2', got ID %s", p.queue[p.idx].ID)
	}

	// Remove item before playing index
	p.idx = 2 // say playing item at index 2
	_ = p.RemoveFromQueue(0)
	// Item before index removed, playing item shifts left: idx becomes 1
	if p.idx != 1 {
		t.Errorf("expected idx 1 after removing prior item, got %d", p.idx)
	}

	// Remove current playing item
	_ = p.RemoveFromQueue(1)
	if p.state.Track != nil {
		t.Errorf("expected Track to be cleared after removing playing item, got %+v", p.state.Track)
	}
}

func TestStreamServerSecurity(t *testing.T) {
	dummyHex := "0123456789abcdef0123456789abcdef"
	s := &StreamServer{
		authToken: dummyHex,
		streams:   make(map[string]*trackStream),
	}

	// Non-loopback RemoteAddr should be forbidden
	req := httptest.NewRequest(http.MethodGet, "/stream/fake/"+dummyHex+".aac", nil)
	req.RemoteAddr = "192.168.1.100:12345"
	rr := httptest.NewRecorder()
	s.handleStream(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403 Forbidden for non-loopback remote addr, got %d", rr.Code)
	}

	// Foreign Host header should be forbidden
	req = httptest.NewRequest(http.MethodGet, "/stream/fake/"+dummyHex+".aac", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Host = "evil-rebinding-domain.com"
	rr = httptest.NewRecorder()
	s.handleStream(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("expected 403 Forbidden for invalid host header, got %d", rr.Code)
	}

	// Valid host + loopback, but invalid auth token
	req = httptest.NewRequest(http.MethodGet, "/stream/fake/wrong-hex.aac", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Host = "127.0.0.1:8080"
	rr = httptest.NewRecorder()
	s.handleStream(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 Unauthorized for wrong token, got %d", rr.Code)
	}

	// Valid host, loopback, and auth token, but stream does not exist
	req = httptest.NewRequest(http.MethodGet, "/stream/fake/"+dummyHex+".aac", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Host = "127.0.0.1:8080"
	rr = httptest.NewRecorder()
	s.handleStream(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404 Not Found for non-existent stream, got %d", rr.Code)
	}
}

type noopSink struct{}

func (noopSink) PlayURI(string)             {}
func (noopSink) SetNextURI(string)          {}
func (noopSink) Play()                      {}
func (noopSink) Pause()                     {}
func (noopSink) Stop()                      {}
func (noopSink) Seek(time.Duration)         {}
func (noopSink) SetVolume(float64)          {}
func (noopSink) SetEqualizer([]float64)     {}
func (noopSink) Position() time.Duration    { return 0 }
func (noopSink) OnEOS(func())               {}
func (noopSink) OnError(func(error))        {}
func (noopSink) OnStreamStart(func(string)) {}
func (noopSink) Destroy()                   {}

type rewriteTransport struct {
	target string
	rt     http.RoundTripper
}

func (t rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	u, _ := url.Parse(t.target)
	clone.URL.Scheme = u.Scheme
	clone.URL.Host = u.Host
	return t.rt.RoundTrip(clone)
}

func TestPlayTrack_TriggersOnSessionExpiredOn401(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)

	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "expired"}
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
		Timeout:   5 * time.Second,
	})

	streamer, err := NewStreamServer(nil, lic)
	if err != nil {
		t.Fatal(err)
	}

	var expiredCalls atomic.Int32
	done := make(chan struct{}, 1)
	p := &Player{
		cfg:       cfg,
		licClient: lic,
		streamer:  streamer,
		sink:      noopSink{},
		OnSessionExpired: func() {
			expiredCalls.Add(1)
			select {
			case done <- struct{}{}:
			default:
			}
		},
	}
	t.Cleanup(func() { _ = p.Close() })

	p.playTrack(provider.Track{ID: "123", Title: "Song"})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnSessionExpired")
	}
	if got := expiredCalls.Load(); got != 1 {
		t.Errorf("OnSessionExpired called %d times, want 1", got)
	}
}

func TestPlayTrack_SkipsUnavailableTrackAndAdvances(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"songList":[]}`))
	}))
	t.Cleanup(srv.Close)

	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user"}
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
		Timeout:   5 * time.Second,
	})

	streamer, err := NewStreamServer(nil, lic)
	if err != nil {
		t.Fatal(err)
	}

	p := &Player{
		cfg:       cfg,
		licClient: lic,
		streamer:  streamer,
		sink:      noopSink{},
		queue: []provider.Track{
			{ID: "unavail-1", Title: "Blocked"},
			{ID: "unavail-2", Title: "Next"},
		},
		idx: 0,
	}
	t.Cleanup(func() { _ = p.Close() })
	sub := p.Subscribe()
	p.playTrack(p.queue[0])

	deadline := time.After(2 * time.Second)
	sawSkipped := false
	for !sawSkipped {
		select {
		case st := <-sub:
			if st.SkippedID == "unavail-1" {
				sawSkipped = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for SkippedID=unavail-1 broadcast")
		}
	}
}

type spySink struct {
	noopSink
	plays         atomic.Int32
	pauses        atomic.Int32
	mu            sync.Mutex
	nextURI       string
	onStreamStart func(string)
}

func (s *spySink) Play()  { s.plays.Add(1) }
func (s *spySink) Pause() { s.pauses.Add(1) }

func (s *spySink) SetNextURI(uri string) {
	s.mu.Lock()
	s.nextURI = uri
	s.mu.Unlock()
}

func (s *spySink) OnStreamStart(fn func(string)) {
	s.mu.Lock()
	s.onStreamStart = fn
	s.mu.Unlock()
}
func TestPlayWhileLoadingDoesNotCallSinkPlay(t *testing.T) {
	sink := &spySink{}
	p := &Player{sink: sink}
	p.state.Loading = true

	if err := p.Play(); err != nil {
		t.Fatalf("Play: %v", err)
	}
	if got := sink.plays.Load(); got != 0 {
		t.Errorf("sink.Play() called %d times while Loading=true, want 0 (avoid GStreamer empty-URI error)", got)
	}
}

func TestSinkErrorDoesNotPersistInPlayerState(t *testing.T) {
	p := &Player{sink: noopSink{}}
	p.mu.Lock()
	p.streamErr = "stream 123: segment 1/10: decrypt: status 2"
	p.mu.Unlock()

	sub := p.Subscribe()
	// Simulate sink reporting a generic error after stream failure.
	p.mu.Lock()
	s := p.state
	s.Error = p.streamErr
	p.mu.Unlock()
	p.bcast.Send(s)

	got := <-sub
	if got.Error != "stream 123: segment 1/10: decrypt: status 2" {
		t.Errorf("broadcast Error = %q, want streamErr", got.Error)
	}
	st, _ := p.GetState()
	if st.Error != "" {
		t.Errorf("stored p.state.Error = %q, want empty so pollPosition does not re-broadcast it", st.Error)
	}
}

func TestRepeatOneChangesPlayID(t *testing.T) {
	track := provider.Track{ID: "1"}
	p := &Player{sink: noopSink{}, queue: []provider.Track{track}}
	t.Cleanup(func() { _ = p.Close() })
	p.state = player.State{Track: &track, Playing: true, PlayID: 1, RepeatMode: player.RepeatModeOne}
	prep := &preparedNext{track: track, streamURL: "file:///repeat.flac"}
	p.nextPrep = prep
	p.handleStreamStart(prep.streamURL)
	if p.state.PlayID != 2 {
		t.Fatal("gapless repeat kept the previous play ID")
	}
	if err := p.Seek(0); err != nil {
		t.Fatal(err)
	}
	if p.state.PlayID != 2 {
		t.Fatal("seek changed the play ID")
	}
	p.nextPrep = prep
	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	if p.state.PlayID != 3 {
		t.Fatal("prepared repeat kept the previous play ID")
	}
}

func TestGaplessStreamStartTransitionsToPreparedNextTrack(t *testing.T) {
	sink := &spySink{}
	breatheURL := "http://127.0.0.1:1234/stream/2-999/tok.aac"
	prep := &preparedNext{
		idx:       1,
		track:     provider.Track{ID: "2", Title: "Breathe"},
		streamURL: breatheURL,
		duration:  169 * time.Second,
	}
	p := &Player{
		sink: sink,
		queue: []provider.Track{
			{ID: "1", Title: "Speak to Me"},
			{ID: "2", Title: "Breathe"},
		},
		idx:         0,
		nextPrep:    prep,
		stagedPreps: map[string]*preparedNext{breatheURL: prep},
	}
	p.state.Track = &p.queue[0]
	p.state.Playing = true
	sink.OnStreamStart(p.handleStreamStart)

	sub := p.Subscribe()
	sink.onStreamStart(breatheURL)

	st := <-sub
	if st.Track == nil || st.Track.Title != "Breathe" || st.Track.Duration != 169*time.Second {
		t.Fatalf("after stream-start: Track = %+v, want Breathe (169s)", st.Track)
	}
	if p.QueueIndex() != 1 {
		t.Errorf("QueueIndex = %d, want 1", p.QueueIndex())
	}
}

func TestGaplessStreamStartUsesCommittedURIAfterLateQueueRemoval(t *testing.T) {
	sink := &spySink{}
	breatheURL := "http://127.0.0.1:1234/stream/2-999/tok.aac"
	onTheRunURL := "http://127.0.0.1:1234/stream/3-999/tok.aac"

	breathePrep := &preparedNext{
		idx:       1,
		track:     provider.Track{ID: "2", Title: "Breathe"},
		streamURL: breatheURL,
		duration:  169 * time.Second,
	}
	onTheRunPrep := &preparedNext{
		idx:       1,
		track:     provider.Track{ID: "3", Title: "On the Run"},
		streamURL: onTheRunURL,
		duration:  225 * time.Second,
	}

	p := &Player{
		sink: sink,
		queue: []provider.Track{
			{ID: "1", Title: "Speak to Me"},
			{ID: "2", Title: "Breathe"},
			{ID: "3", Title: "On the Run"},
		},
		idx:         0,
		nextPrep:    breathePrep,
		stagedPreps: map[string]*preparedNext{breatheURL: breathePrep},
	}
	p.state.Track = &p.queue[0]
	p.state.Playing = true
	sink.OnStreamStart(p.handleStreamStart)

	// Remove "Breathe" after playbin already committed to breatheURL on about-to-finish,
	// and simulate re-prefetching "On the Run" before the audible join completes.
	if err := p.RemoveFromQueue(1); err != nil {
		t.Fatalf("RemoveFromQueue(1): %v", err)
	}
	p.mu.Lock()
	p.nextPrep = onTheRunPrep
	p.stagedPreps[onTheRunURL] = onTheRunPrep
	p.mu.Unlock()

	sub := p.Subscribe()
	sink.onStreamStart(breatheURL)

	st := <-sub
	if st.Track == nil || st.Track.Title != "Breathe" {
		t.Fatalf("after stream-start for committed Breathe URI: Track = %+v, want Breathe", st.Track)
	}
	// Because Breathe was removed from the queue, idx must stay at 0 so the
	// subsequent join advances to On the Run (now at index 1) rather than skipping it.
	if gotIdx := p.QueueIndex(); gotIdx != 0 {
		t.Errorf("QueueIndex = %d, want 0 so On the Run (idx 1) plays next", gotIdx)
	}
	p.mu.RLock()
	nextIdx, nextTrack, ok := p.nextCandidateLocked()
	p.mu.RUnlock()
	if !ok || nextIdx != 1 || nextTrack.ID != "3" {
		t.Errorf("nextCandidate after committed removed track = (%d, %q, %v), want (1, \"3\", true)", nextIdx, nextTrack.ID, ok)
	}
}

func TestEndOfQueue_PlayRestartsFromBeginning(t *testing.T) {
	sink := &spySink{}
	p := &Player{
		sink: sink,
		queue: []provider.Track{
			{ID: "track-1", Title: "Song 1"},
			{ID: "track-2", Title: "Song 2"},
		},
		idx:          1,
		curStreamURL: "http://127.0.0.1:1234/stream/track-2/tok.aac",
	}
	p.state.Track = &p.queue[1]
	p.state.Playing = true
	p.state.Position = 180 * time.Second

	sub := p.Subscribe()

	// Reaching the end of the queue with RepeatModeOff stops playback and resets Position to 0.
	if err := p.Next(); err != nil {
		t.Fatalf("Next at end of queue: %v", err)
	}
	st := <-sub
	if st.Playing {
		t.Errorf("after Next at end of queue: Playing = true, want false")
	}
	if st.Position != 0 {
		t.Errorf("after Next at end of queue: Position = %v, want 0", st.Position)
	}
	if !p.ended || p.curStreamURL != "" {
		t.Errorf("after Next at end of queue: ended=%v curStreamURL=%q, want true and empty", p.ended, p.curStreamURL)
	}

	// Pressing Play after the queue ended restarts from index 0 via playTrack
	// instead of calling sink.Play() on an exhausted pipeline.
	if err := p.Play(); err != nil {
		t.Fatalf("Play after end of queue: %v", err)
	}
	st = <-sub
	if !st.Loading || st.Track == nil || st.Track.ID != "track-1" {
		t.Errorf("after Play at end of queue: Loading=%v Track=%+v, want Loading=true Track=track-1", st.Loading, st.Track)
	}
	if p.QueueIndex() != 0 {
		t.Errorf("QueueIndex after Play at end of queue = %d, want 0", p.QueueIndex())
	}
	if got := sink.plays.Load(); got != 0 {
		t.Errorf("sink.Play() called %d times on exhausted stream, want 0", got)
	}
	if p.playCtx != nil {
		p.playCtx()
	}
}

func TestEndOfQueue_AppendQueueStartsFirstAppendedTrack(t *testing.T) {
	sink := &spySink{}
	p := &Player{
		sink: sink,
		queue: []provider.Track{
			{ID: "seed-1", Title: "Seed"},
		},
		idx:   0,
		ended: true,
	}
	p.state.Track = &p.queue[0]
	p.state.Playing = false

	sub := p.Subscribe()
	if err := p.AppendQueue([]string{"radio-1", "radio-2"}); err != nil {
		t.Fatalf("AppendQueue: %v", err)
	}
	st := <-sub
	if !st.Loading || st.Track == nil || st.Track.ID != "radio-1" {
		t.Errorf("after AppendQueue on ended queue: Loading=%v Track=%+v, want Loading=true Track=radio-1", st.Loading, st.Track)
	}
	if got := p.QueueIndex(); got != 1 {
		t.Errorf("QueueIndex = %d, want 1 (first appended track)", got)
	}
	if p.playCtx != nil {
		p.playCtx()
	}
}

// A library song with no catalog equivalent (uploaded or unmatched) cannot be
// resolved to a catalog ID. Playback then asks Apple for the library ID,
// which comes back unavailable, so the failed lookup must be logged or the
// skip has no visible cause.
func TestPlayLogsLibraryResolveFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/me/library/songs/i.uploaded" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"i.uploaded","type":"library-songs","attributes":{"name":"Home Demo","playParams":{"id":"i.uploaded","kind":"song","isLibrary":true}}}]}`))
	}))
	t.Cleanup(srv.Close)

	prov := apple.New(&config.Config{ //nolint:gosec // G101: test credentials, not real secrets
		AppleDeveloperToken: "test-dev-token",
		AppleUserToken:      "test-user-token",
		StoreFront:          "us",
	})
	prov.SetBaseURL(srv.URL)

	p := &Player{provider: prov, sink: noopSink{}}
	t.Cleanup(func() { _ = p.Close() })
	states := p.bcast.Subscribe()
	if err := p.SetQueue([]string{"i.uploaded"}); err != nil {
		t.Fatalf("SetQueue: %v", err)
	}

	deadline := time.After(5 * time.Second)
	for {
		select {
		case s := <-states:
			for _, line := range s.Logs {
				if strings.HasPrefix(line, "[resolve] i.uploaded: ") && strings.Contains(line, "no Apple Music catalog equivalent") {
					return
				}
				if strings.HasPrefix(line, "[resolve] ") {
					t.Fatalf("unexpected resolve log %q", line)
				}
			}
		case <-deadline:
			t.Fatal("no [resolve] log for a library song without a catalog ID")
		}
	}
}

type lifecycleSink struct {
	noopSink
	destroyed       atomic.Bool
	useAfterDestroy atomic.Bool
	playURICalls    atomic.Int32
}

func (s *lifecycleSink) PlayURI(string) {
	if s.destroyed.Load() {
		s.useAfterDestroy.Store(true)
	}
	s.playURICalls.Add(1)
}

func (s *lifecycleSink) SetNextURI(string) {
	if s.destroyed.Load() {
		s.useAfterDestroy.Store(true)
	}
}

func (s *lifecycleSink) Play() {
	if s.destroyed.Load() {
		s.useAfterDestroy.Store(true)
	}
}

func (s *lifecycleSink) Pause() {
	if s.destroyed.Load() {
		s.useAfterDestroy.Store(true)
	}
}

func (s *lifecycleSink) Stop() {
	if s.destroyed.Load() {
		s.useAfterDestroy.Store(true)
	}
}

func (s *lifecycleSink) SetVolume(float64) {
	if s.destroyed.Load() {
		s.useAfterDestroy.Store(true)
	}
}

func (s *lifecycleSink) SetEqualizer([]float64) {
	if s.destroyed.Load() {
		s.useAfterDestroy.Store(true)
	}
}

func (s *lifecycleSink) Seek(time.Duration) {
	if s.destroyed.Load() {
		s.useAfterDestroy.Store(true)
	}
}

func (s *lifecycleSink) Position() time.Duration {
	if s.destroyed.Load() {
		s.useAfterDestroy.Store(true)
	}
	return 0
}

func (s *lifecycleSink) Destroy() {
	s.destroyed.Store(true)
}

func TestClose_CancelsAndWaitsForInFlightPlayTrackBeforeDestroy(t *testing.T) {
	reqStarted := make(chan struct{}, 1)
	releaseHandler := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reqStarted <- struct{}{}:
		default:
		}
		select {
		case <-releaseHandler:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(releaseHandler) })

	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user"}
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
		Timeout:   10 * time.Second,
	})
	streamer, err := NewStreamServer(nil, lic)
	if err != nil {
		t.Fatal(err)
	}

	sink := &lifecycleSink{}
	p := &Player{
		cfg:       cfg,
		licClient: lic,
		streamer:  streamer,
		sink:      sink,
		doneCh:    make(chan struct{}),
		queue:     []provider.Track{{ID: "slow-1", Title: "Slow"}},
	}
	p.bgWg.Go(p.pollPosition)

	p.playTrack(p.queue[0])
	select {
	case <-reqStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for upstream request to start")
	}

	var wg sync.WaitGroup
	wg.Go(func() { _ = p.Close() })
	wg.Go(func() { _ = p.Close() }) // idempotent concurrent Close
	wg.Go(func() { _ = p.Play() })
	wg.Go(func() { _ = p.SetVolume(0.5) })
	wg.Wait()

	if !sink.destroyed.Load() {
		t.Fatal("expected sink.Destroy() to be called")
	}
	if sink.useAfterDestroy.Load() {
		t.Fatal("sink method invoked after Destroy() (Use-After-Free)")
	}
	if got := sink.playURICalls.Load(); got != 0 {
		t.Fatalf("PlayURI called %d times after Close, want 0", got)
	}
}

func TestClearQueueAndRemoveFromQueue_CancelInFlightPlayTrack(t *testing.T) {
	reqStarted := make(chan struct{}, 2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reqStarted <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"songList":[]}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user"}
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
		Timeout:   5 * time.Second,
	})
	streamer, err := NewStreamServer(nil, lic)
	if err != nil {
		t.Fatal(err)
	}

	sink := &lifecycleSink{}
	p := &Player{
		cfg:       cfg,
		licClient: lic,
		streamer:  streamer,
		sink:      sink,
		queue:     []provider.Track{{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}},
	}
	t.Cleanup(func() { _ = p.Close() })

	// 1. ClearQueue while loading cancels in-flight playTrack and resets Loading.
	p.playTrack(p.queue[0])
	waitReq := func(step string) {
		t.Helper()
		select {
		case <-reqStarted:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: timed out waiting for upstream request to start", step)
		}
	}
	waitReq("ClearQueue")
	if err := p.ClearQueue(); err != nil {
		t.Fatalf("ClearQueue: %v", err)
	}
	st, _ := p.GetState()
	if st.Loading || st.Playing || st.Track != nil {
		t.Fatalf("state after ClearQueue = %+v, want Loading=false Playing=false Track=nil", st)
	}

	// 2. RemoveFromQueue(0) while loading cancels in-flight playTrack and resets Loading.
	p.mu.Lock()
	p.queue = []provider.Track{{ID: "t1", Title: "One"}, {ID: "t2", Title: "Two"}}
	p.idx = 0
	p.mu.Unlock()
	p.playTrack(p.queue[0])
	waitReq("RemoveFromQueue")
	if err := p.RemoveFromQueue(0); err != nil {
		t.Fatalf("RemoveFromQueue(0): %v", err)
	}
	st, _ = p.GetState()
	if st.Loading || st.Playing || st.Track != nil {
		t.Fatalf("state after RemoveFromQueue(0) = %+v, want Loading=false Playing=false Track=nil", st)
	}
	if got := sink.playURICalls.Load(); got != 0 {
		t.Fatalf("PlayURI called %d times on cleared/removed tracks, want 0", got)
	}
}

func TestSetVolume_NilSinkSafeAndClamped(t *testing.T) {
	p := &Player{}
	if err := p.SetVolume(1.8); err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	st, _ := p.GetState()
	if st.Volume != 1.0 {
		t.Errorf("Volume = %v, want 1.0", st.Volume)
	}
	if err := p.SetVolume(-0.5); err != nil {
		t.Fatalf("SetVolume: %v", err)
	}
	st, _ = p.GetState()
	if st.Volume != 0.0 {
		t.Errorf("Volume = %v, want 0.0", st.Volume)
	}
	if err := p.SetVolume(math.NaN()); err != nil {
		t.Fatalf("SetVolume(NaN): %v", err)
	}
	st, _ = p.GetState()
	if math.IsNaN(st.Volume) || st.Volume != 0.0 {
		t.Errorf("Volume after NaN = %v, want 0.0", st.Volume)
	}
}

// A load that hits its deadline (no user action superseded it) must clear
// Loading and surface an error, otherwise Play() bails forever.
func TestPlayTrack_TimeoutClearsLoadingAndReportsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Delay longer than loadTimeout (50ms) to trigger ctx deadline
		select {
		case <-time.After(300 * time.Millisecond):
			w.WriteHeader(http.StatusGatewayTimeout)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)

	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user"}
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
	})
	streamer, err := NewStreamServer(nil, lic)
	if err != nil {
		t.Fatal(err)
	}
	p := &Player{
		cfg:         cfg,
		licClient:   lic,
		streamer:    streamer,
		sink:        &lifecycleSink{},
		loadTimeout: 50 * time.Millisecond,
		queue:       []provider.Track{{ID: "slow", Title: "Slow"}},
	}
	t.Cleanup(func() { _ = p.Close() })

	p.playTrack(p.queue[0])
	deadline := time.After(3 * time.Second)
	for {
		st, _ := p.GetState()
		if !st.Loading {
			if st.Playing {
				t.Fatalf("state after timeout = %+v, want Playing=false", st)
			}
			return
		}
		select {
		case <-deadline:
			t.Fatal("Loading still true long after the load deadline expired")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// The prefetched Next() fast path must supersede an in-flight playTrack so the
// older load cannot commit and play A while idx points at B.
func TestNextPrefetchedPath_SupersedesInFlightPlayTrack(t *testing.T) {
	sink := &lifecycleSink{}
	p := &Player{
		sink:  sink,
		queue: []provider.Track{{ID: "a"}, {ID: "b"}},
		idx:   0,
	}
	p.state.Playing = true
	p.playGen = 7
	cancelled := false
	p.playCtx = func() { cancelled = true }
	p.nextPrep = &preparedNext{idx: 1, track: provider.Track{ID: "b"}, streamURL: "http://127.0.0.1:1/stream/b-1/tok.aac"}

	if err := p.Next(); err != nil {
		t.Fatalf("Next: %v", err)
	}
	if p.playGen == 7 {
		t.Error("Next() prefetched path did not bump playGen")
	}
	if !cancelled {
		t.Error("Next() prefetched path did not cancel the in-flight playCtx")
	}
	if p.idx != 1 || p.state.Track == nil || p.state.Track.ID != "b" {
		t.Errorf("after Next idx=%d track=%v, want idx=1 track=b", p.idx, p.state.Track)
	}
}

// Public methods racing Close() must never reach the sink after Destroy.
func TestPublicMethodsAfterClose_NeverTouchDestroyedSink(t *testing.T) {
	sink := &lifecycleSink{}
	p := &Player{sink: sink, queue: []provider.Track{{ID: "a"}}}
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { _ = p.SetVolume(0.3) })
		wg.Go(func() { _ = p.Pause() })
		wg.Go(func() { _ = p.SetEqualizer(nil) })
	}
	wg.Go(func() { _ = p.Close() })
	wg.Wait()
	_ = p.SetVolume(0.5)
	_ = p.Pause()
	_ = p.Stop()
	if !sink.destroyed.Load() {
		t.Fatal("expected Destroy")
	}
	if sink.useAfterDestroy.Load() {
		t.Fatal("sink used after Destroy")
	}
}

func TestPlayTrackAndPrefetch_KeepSegment0WarmupAlive(t *testing.T) {
	mp3Data := mp3Frame()
	seg0Warmed := make(chan struct{}, 4)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"songList":[{"assets":[{"flavor":"128:ctrp256","URL":"` + srvURL + `/upload.mp3"}]}]}`))
			return
		}
		// fetchRawHead requests bytes=0-65535; segment-0 warm-up requests bytes=0-63.
		if r.Header.Get("Range") == "bytes=0-63" {
			select {
			case <-time.After(30 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			http.ServeContent(w, r, "upload.mp3", time.Time{}, bytes.NewReader(mp3Data))
			seg0Warmed <- struct{}{}
			return
		}
		http.ServeContent(w, r, "upload.mp3", time.Time{}, bytes.NewReader(mp3Data))
	}))
	srvURL = srv.URL
	t.Cleanup(srv.Close)

	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user"}
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
		Timeout:   5 * time.Second,
	})
	streamer, err := NewStreamServer(nil, lic)
	if err != nil {
		t.Fatal(err)
	}

	sink := &lifecycleSink{}
	p := &Player{
		cfg:       cfg,
		licClient: lic,
		streamer:  streamer,
		sink:      sink,
		queue: []provider.Track{
			{ID: "i.up1", Title: "Upload 1"},
			{ID: "i.up2", Title: "Upload 2"},
		},
	}
	t.Cleanup(func() { _ = p.Close() })

	p.playTrack(p.queue[0])

	// Both playTrack (Upload 1) and scheduleNextPrefetch (Upload 2) must keep
	// their contexts alive long enough for async segment-0 warming to finish.
	for i := range 2 {
		select {
		case <-seg0Warmed:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for segment-0 warm-up #%d (prematurely cancelled?)", i+1)
		}
	}
}

type hybridSpySink struct {
	noopSink
	mu      sync.Mutex
	playURI string
	nextURI string
	seekPos time.Duration
	playCh  chan string
	nextCh  chan string
}

func (s *hybridSpySink) PlayURI(uri string) {
	s.mu.Lock()
	s.playURI = uri
	s.mu.Unlock()
	select {
	case s.playCh <- uri:
	default:
	}
}

func (s *hybridSpySink) SetNextURI(uri string) {
	s.mu.Lock()
	s.nextURI = uri
	s.mu.Unlock()
	if uri != "" {
		select {
		case s.nextCh <- uri:
		default:
		}
	}
}

func (s *hybridSpySink) Seek(d time.Duration) {
	s.mu.Lock()
	s.seekPos = d
	s.mu.Unlock()
}

func writeTestFLAC(t *testing.T, path string, d time.Duration, comments map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("fLaC")
	buf.Write([]byte{0x00, 0x00, 0x00, 34})
	var si [34]byte
	const sr = 44100
	totalSamples := uint64(d.Seconds() * sr)
	packed := (uint64(sr)&0xFFFFF)<<44 | (uint64(1)&0x7)<<41 | (uint64(15)&0x1F)<<36 | (totalSamples & 0xFFFFFFFFF)
	binary.BigEndian.PutUint64(si[10:18], packed)
	buf.Write(si[:])

	var vc bytes.Buffer
	vendor := "vibez-test"
	_ = binary.Write(&vc, binary.LittleEndian, uint32(len(vendor))) //nolint:gosec
	vc.WriteString(vendor)
	_ = binary.Write(&vc, binary.LittleEndian, uint32(len(comments))) //nolint:gosec
	for k, v := range comments {
		entry := k + "=" + v
		_ = binary.Write(&vc, binary.LittleEndian, uint32(len(entry))) //nolint:gosec
		vc.WriteString(entry)
	}
	vcBytes := vc.Bytes()
	l := len(vcBytes)
	buf.Write([]byte{0x84, byte(l >> 16), byte(l >> 8), byte(l)}) //nolint:gosec
	buf.Write(vcBytes)
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHybridPlaybackRoutesMatchedTracksToLocalLosslessFile(t *testing.T) {
	dir := t.TempDir()
	track1Path := filepath.Join(dir, "01 - Airbag.flac")
	track2Path := filepath.Join(dir, "02 - Paranoid Android.flac")

	writeTestFLAC(t, track1Path, 4*time.Minute+44*time.Second, map[string]string{
		"TITLE":       "Airbag",
		"ARTIST":      "Radiohead",
		"ALBUM":       "OK Computer",
		"TRACKNUMBER": "1",
		"ISRC":        "GBAYE9701370",
	})
	writeTestFLAC(t, track2Path, 6*time.Minute+23*time.Second, map[string]string{
		"TITLE":       "Paranoid Android",
		"ARTIST":      "Radiohead",
		"ALBUM":       "OK Computer",
		"TRACKNUMBER": "2",
	})

	matcher, err := local.NewMatcher(dir)
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}

	sink := &hybridSpySink{
		playCh: make(chan string, 1),
		nextCh: make(chan string, 1),
	}
	p := &Player{
		sink:   sink,
		doneCh: make(chan struct{}),
		queue: []provider.Track{
			{
				ID:          "1097861387",
				Title:       "Airbag",
				Artist:      "Radiohead",
				Album:       "OK Computer",
				TrackNumber: 1,
				Duration:    4*time.Minute + 44*time.Second,
				ISRC:        "GBAYE9701370",
			},
			{
				ID:          "1097861388",
				Title:       "Paranoid Android",
				Artist:      "Radiohead",
				Album:       "OK Computer",
				TrackNumber: 2,
				Duration:    6*time.Minute + 23*time.Second,
			},
		},
	}
	p.SetLocalMatcher(matcher)
	t.Cleanup(func() { _ = p.Close() })
	eventsCh := p.Subscribe()

	p.playTrack(p.queue[0])

	select {
	case uri := <-sink.playCh:
		if !strings.HasPrefix(uri, "file://") || !strings.HasSuffix(uri, ".flac") {
			t.Fatalf("PlayURI = %q, want file://...flac", uri)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for hybrid local PlayURI")
	}

	var nextURI string
	select {
	case nextURI = <-sink.nextCh:
		if !strings.HasPrefix(nextURI, "file://") || !strings.HasSuffix(nextURI, ".flac") {
			t.Fatalf("SetNextURI = %q, want file://...flac", nextURI)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for hybrid local SetNextURI prefetch")
	}

	st, _ := p.GetState()
	if st.Track == nil || st.Track.LocalPath != track1Path || st.Track.LocalFormat != "FLAC" {
		t.Fatalf("state.Track = %+v, want LocalPath=%q LocalFormat=FLAC", st.Track, track1Path)
	}
	if st.Track.ID != "1097861387" {
		t.Errorf("state.Track.ID = %q, want catalog ID preserved", st.Track.ID)
	}

	if err := p.Seek(42 * time.Second); err != nil {
		t.Fatalf("Seek: %v", err)
	}
	sink.mu.Lock()
	seeked := sink.seekPos
	sink.mu.Unlock()
	if seeked != 42*time.Second {
		t.Errorf("sink.Seek = %v, want 42s", seeked)
	}

	// Simulate gapless transition to the prefetched local track and verify
	// LocalPath, LocalFormat, and the [hybrid] playing local log are emitted.
	p.handleStreamStart(nextURI)
	st, _ = p.GetState()
	if st.Track == nil || st.Track.LocalPath != track2Path || st.Track.LocalFormat != "FLAC" {
		t.Fatalf("gapless state.Track = %+v, want LocalPath=%q LocalFormat=FLAC", st.Track, track2Path)
	}
	var sawPlayLog, sawGaplessLog bool
	deadline := time.After(2 * time.Second)
	for !sawPlayLog || !sawGaplessLog {
		select {
		case ev, ok := <-eventsCh:
			if !ok {
				goto checkedLogs
			}
			for _, line := range ev.Logs {
				if strings.Contains(line, "[hybrid] playing local FLAC: 01 - Airbag.flac") {
					sawPlayLog = true
				}
				if strings.Contains(line, "[hybrid] playing local FLAC: 02 - Paranoid Android.flac") {
					sawGaplessLog = true
				}
			}
		case <-deadline:
			goto checkedLogs
		}
	}
checkedLogs:
	if !sawPlayLog {
		t.Error("expected [hybrid] playing local FLAC log on initial playTrack")
	}
	if !sawGaplessLog {
		t.Error("expected [hybrid] playing local FLAC log on gapless handleStreamStart")
	}
}

type eqCaptureSink struct {
	noopSink
	mu    sync.Mutex
	gains []float64
}

func (s *eqCaptureSink) SetEqualizer(gains []float64) {
	s.mu.Lock()
	s.gains = append([]float64(nil), gains...)
	s.mu.Unlock()
}

func TestPlayer_RepeatModeOneBoundsAndEQClamping(t *testing.T) {
	sink := &eqCaptureSink{}
	p := &Player{
		sink: sink,
		queue: []provider.Track{
			{ID: "track-1", Title: "Song 1"},
		},
		idx: -1,
	}
	p.state.RepeatMode = player.RepeatModeOne

	if err := p.Next(); err != nil {
		t.Fatalf("Next with out-of-range idx returned error: %v", err)
	}
	if p.QueueIndex() != 0 {
		t.Errorf("QueueIndex after RepeatModeOne Next from -1 = %d, want 0", p.QueueIndex())
	}
	p.mu.Lock()
	if p.playCtx != nil {
		p.playCtx()
	}
	p.mu.Unlock()
	p.bgWg.Wait()

	bands := []player.EQBand{
		{Frequency: 32, Gain: math.NaN()},
		{Frequency: 64, Gain: math.Inf(1)},
		{Frequency: 125, Gain: 99},
		{Frequency: 250, Gain: -99},
		{Frequency: 500, Gain: 3.5},
	}
	if err := p.SetEqualizer(bands); err != nil {
		t.Fatalf("SetEqualizer: %v", err)
	}
	sink.mu.Lock()
	got := sink.gains
	sink.mu.Unlock()
	want := []float64{0, 0, 24, -24, 3.5}
	if len(got) != len(want) {
		t.Fatalf("gains = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("gains[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}

type pollSpySink struct {
	posCalls atomic.Int32
}

func (s *pollSpySink) PlayURI(string)             {}
func (s *pollSpySink) SetNextURI(string)          {}
func (s *pollSpySink) Play()                      {}
func (s *pollSpySink) Pause()                     {}
func (s *pollSpySink) Stop()                      {}
func (s *pollSpySink) Seek(time.Duration)         {}
func (s *pollSpySink) SetVolume(float64)          {}
func (s *pollSpySink) SetEqualizer([]float64)     {}
func (s *pollSpySink) OnEOS(func())               {}
func (s *pollSpySink) OnError(func(error))        {}
func (s *pollSpySink) OnStreamStart(func(string)) {}
func (s *pollSpySink) Destroy()                   {}
func (s *pollSpySink) Position() time.Duration {
	s.posCalls.Add(1)
	return time.Second
}

func TestPollPositionParksWhenIdleOrPaused(t *testing.T) {
	sink := &pollSpySink{}
	p := &Player{
		sink:         sink,
		doneCh:       make(chan struct{}),
		pollWakeCh:   make(chan struct{}, 1),
		curStreamURL: "http://127.0.0.1/stream/s1/tok.aac",
	}
	p.bgWg.Go(p.pollPosition)
	t.Cleanup(func() { _ = p.Close() })

	// While idle (Playing=false), pollPosition must stay parked.
	time.Sleep(320 * time.Millisecond)
	if got := sink.posCalls.Load(); got != 0 {
		t.Fatalf("posCalls while idle = %d, want 0", got)
	}

	// Resuming playback wakes the 250ms ticker.
	if err := p.Play(); err != nil {
		t.Fatalf("Play: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for sink.posCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if sink.posCalls.Load() == 0 {
		t.Fatal("pollPosition did not wake after Play()")
	}

	// Pausing must park the ticker again without ongoing wakeups.
	if err := p.Pause(); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	afterPause := sink.posCalls.Load()
	time.Sleep(320 * time.Millisecond)
	if got := sink.posCalls.Load(); got != afterPause {
		t.Fatalf("posCalls grew while paused: before=%d after=%d", afterPause, got)
	}
}

func TestPollPositionAdaptiveCadence(t *testing.T) {
	sink := &pollSpySink{}
	p := &Player{
		sink:         sink,
		doneCh:       make(chan struct{}),
		pollWakeCh:   make(chan struct{}, 1),
		curStreamURL: "http://127.0.0.1/stream/s1/tok.aac",
	}
	p.bgWg.Go(p.pollPosition)
	t.Cleanup(func() { _ = p.Close() })

	if err := p.Play(); err != nil {
		t.Fatalf("Play: %v", err)
	}
	// Play() itself samples sink.Position() once; measure pollPosition ticks after Play.
	afterPlay := sink.posCalls.Load()

	// Default cadence is 500ms: in 320ms no poll tick should have fired yet.
	time.Sleep(320 * time.Millisecond)
	if got := sink.posCalls.Load() - afterPlay; got != 0 {
		t.Fatalf("poll ticks after 320ms at default 500ms cadence = %d, want 0", got)
	}

	// Switching to high-frequency (250ms) resets the ticker and produces faster polls.
	beforeHi := sink.posCalls.Load()
	p.SetHighFreqPosition(true)
	time.Sleep(650 * time.Millisecond)
	hiCalls := sink.posCalls.Load() - beforeHi
	if hiCalls < 2 {
		t.Fatalf("poll ticks after 650ms at 250ms high-freq cadence = %d, want >= 2", hiCalls)
	}

	// Disabling high-frequency restores the 500ms cadence cleanly.
	p.SetHighFreqPosition(false)
	p.SetHighFreqPosition(false) // idempotent
	time.Sleep(20 * time.Millisecond)
	beforeDefault := sink.posCalls.Load()
	time.Sleep(320 * time.Millisecond)
	if got := sink.posCalls.Load() - beforeDefault; got != 0 {
		t.Fatalf("poll ticks within 320ms after returning to 500ms cadence = %d, want 0", got)
	}
}

func TestHybridRejectsSymlinkSwapBeforeSink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink test")
	}
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "01 - Track.flac")
	writeTestFLAC(t, trackPath, time.Minute, map[string]string{
		"TITLE":       "Track",
		"ARTIST":      "Artist",
		"ALBUM":       "Album",
		"TRACKNUMBER": "1",
	})

	matcher, err := local.NewMatcher(dir)
	if err != nil {
		t.Fatalf("NewMatcher: %v", err)
	}

	// Swap indexed regular file with a symlink after indexing.
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.flac")
	writeTestFLAC(t, outside, time.Minute, map[string]string{
		"TITLE":       "Track",
		"ARTIST":      "Artist",
		"ALBUM":       "Album",
		"TRACKNUMBER": "1",
	})
	if err := os.Remove(trackPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, trackPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	sink := &hybridSpySink{
		playCh: make(chan string, 1),
		nextCh: make(chan string, 1),
	}
	p := &Player{
		sink:   sink,
		doneCh: make(chan struct{}),
		queue: []provider.Track{
			{ID: "1", Title: "Track", Artist: "Artist", Album: "Album", TrackNumber: 1},
		},
	}
	p.SetLocalMatcher(matcher)
	t.Cleanup(func() { _ = p.Close() })

	p.playTrack(p.queue[0])

	select {
	case uri := <-sink.playCh:
		t.Fatalf("unexpected PlayURI for symlinked hybrid match: %q", uri)
	case <-time.After(150 * time.Millisecond):
	}
}

type recoverySpySink struct {
	noopSink
	mu       sync.Mutex
	pos      time.Duration
	playURIs []string
	nextURIs []string
	plays    int
	stops    int
	playCh   chan string
	stopCh   chan struct{}
}

func newRecoverySpySink() *recoverySpySink {
	return &recoverySpySink{
		playCh: make(chan string, 8),
		stopCh: make(chan struct{}, 8),
	}
}

func (s *recoverySpySink) PlayURI(uri string) {
	s.mu.Lock()
	s.playURIs = append(s.playURIs, uri)
	s.mu.Unlock()
	select {
	case s.playCh <- uri:
	default:
	}
}

func (s *recoverySpySink) SetNextURI(uri string) {
	s.mu.Lock()
	s.nextURIs = append(s.nextURIs, uri)
	s.mu.Unlock()
}

func (s *recoverySpySink) Play() {
	s.mu.Lock()
	s.plays++
	s.mu.Unlock()
}

func (s *recoverySpySink) Stop() {
	s.mu.Lock()
	s.stops++
	s.mu.Unlock()
	select {
	case s.stopCh <- struct{}{}:
	default:
	}
}

func (s *recoverySpySink) Position() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pos
}

func newRawMP3StreamTestServer(t *testing.T, totalSize int) *httptest.Server {
	t.Helper()
	payload := make([]byte, totalSize)
	copy(payload, mp3Frame())

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"songList":[{"assets":[{"flavor":"128:ctrp256","URL":"` + srvURL + `/upload.mp3"}]}]}`))
			return
		}
		http.ServeContent(w, r, "upload.mp3", time.Time{}, bytes.NewReader(payload))
	}))
	srvURL = srv.URL
	t.Cleanup(srv.Close)
	return srv
}

func TestHandleSinkError_StopsSinkClearsPrefetchAndPreservesResumePos(t *testing.T) {
	sink := newRecoverySpySink()
	sink.pos = 75 * time.Second
	nextURL := "http://127.0.0.1:1234/stream/i.next/tok.aac"
	p := &Player{
		sink: sink,
		queue: []provider.Track{
			{ID: "i.cur", Title: "Current", Duration: 200 * time.Second},
			{ID: "i.next", Title: "Next", Duration: 200 * time.Second},
		},
		idx:          0,
		curStream:    "i.cur-1",
		curStreamURL: "http://127.0.0.1:1234/stream/i.cur-1/tok.aac",
		nextPrep: &preparedNext{
			idx:       1,
			track:     provider.Track{ID: "i.next", Title: "Next"},
			streamURL: nextURL,
		},
		stagedPreps: map[string]*preparedNext{nextURL: {}},
	}
	p.state.Track = &p.queue[0]
	p.state.Playing = true

	p.handleSinkError(errors.New("gst: Internal data stream error"))

	// Even if a delayed EOS arrives from the dying sink, it must not advance to Next.
	p.handleSinkEOS()

	sink.mu.Lock()
	stops := sink.stops
	nextURIs := append([]string(nil), sink.nextURIs...)
	sink.mu.Unlock()
	if stops != 1 {
		t.Fatalf("sink.Stop() calls = %d, want 1 (prevent stale about-to-finish transition)", stops)
	}
	if len(nextURIs) == 0 || nextURIs[len(nextURIs)-1] != "" {
		t.Fatalf("SetNextURI history = %v, want trailing empty URI clear", nextURIs)
	}
	if p.QueueIndex() != 0 {
		t.Fatalf("QueueIndex = %d, want 0 (must not skip track on sink error)", p.QueueIndex())
	}
	if p.state.Playing {
		t.Fatal("state.Playing remained true after unrecovered sink error")
	}
	if p.resumeTrackID != "i.cur" || p.resumePos != 75*time.Second || p.state.Position != 75*time.Second {
		t.Fatalf("resume state = (%q, %v), pos=%v; want (\"i.cur\", 75s)", p.resumeTrackID, p.resumePos, p.state.Position)
	}
}

func TestHandleActiveStreamFailure_AutoRecoversFromSavedSegmentViaStartSeg(t *testing.T) {
	srv := newRawMP3StreamTestServer(t, 1<<20) // ~43.7s CBR MP3 across 4 raw segments (~10.9s each)
	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user"}
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
		Timeout:   5 * time.Second,
	})
	streamer, err := NewStreamServer(nil, lic)
	if err != nil {
		t.Fatal(err)
	}

	sink := newRecoverySpySink()
	sink.pos = 15 * time.Second // falls cleanly inside segment 1 (> 10.9s)
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)

	p := &Player{
		cfg:          cfg,
		licClient:    lic,
		streamer:     streamer,
		sink:         sink,
		doneCh:       make(chan struct{}),
		nowFn:        func() time.Time { return now },
		queue:        []provider.Track{{ID: "i.up1", Title: "Eco", Duration: 43 * time.Second}},
		idx:          0,
		curStream:    "i.up1-1",
		curStreamURL: "http://127.0.0.1:1234/stream/i.up1-1/tok.mp3",
		curStreamAt:  now,
	}
	p.state.Track = &p.queue[0]
	p.state.Playing = true
	t.Cleanup(func() { _ = p.Close() })

	// First mid-stream error must automatically re-prepare and resume at ?start_seg=1.
	p.handleSinkError(errors.New("gst: Internal data stream error"))

	var resumedURI string
	select {
	case resumedURI = <-sink.playCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for auto-recovery PlayURI")
	}
	if !strings.Contains(resumedURI, "?start_seg=1") {
		t.Fatalf("resumed PlayURI = %q, want ?start_seg=1", resumedURI)
	}
	st, _ := p.GetState()
	if st.Position <= 0 {
		t.Fatalf("resumed Position = %v, want > 0 matching start_seg=1 offset", st.Position)
	}

	// Second failure within the 30s cooldown must stop cleanly instead of looping,
	// while still saving resumePos so a manual Play() resumes from the saved position.
	sink.pos = 5 * time.Second // added onto segOffset (~10.9s + 5s = ~15.9s)
	p.handleSinkError(errors.New("gst: second interruption"))

	p.mu.RLock()
	playing := p.state.Playing
	savedTrack := p.resumeTrackID
	savedPos := p.resumePos
	p.mu.RUnlock()
	if playing {
		t.Fatal("expected second interruption within cooldown to pause instead of loop")
	}
	if savedTrack != "i.up1" || savedPos < 15*time.Second {
		t.Fatalf("saved resume state = (%q, %v), want (i.up1, >=15s)", savedTrack, savedPos)
	}

	// Manual Play() after error must resume at savedPos rather than restarting from 0:00.
	if err := p.Play(); err != nil {
		t.Fatalf("Play: %v", err)
	}
	select {
	case manualURI := <-sink.playCh:
		if !strings.Contains(manualURI, "?start_seg=1") {
			t.Fatalf("manual PlayURI = %q, want ?start_seg=1", manualURI)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for manual resume PlayURI")
	}
}

func TestStalePrefetchAndPausedStream_RefreshedOnPlayAndNext(t *testing.T) {
	srv := newRawMP3StreamTestServer(t, 1<<20)
	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user"}
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
		Timeout:   5 * time.Second,
	})
	streamer, err := NewStreamServer(nil, lic)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	curTime := time.Date(2026, 11, 19, 9, 24, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curTime
	}

	sink := newRecoverySpySink()
	staleNextURL := "http://127.0.0.1:1234/stream/i.up2-stale/tok.mp3"
	p := &Player{
		cfg:       cfg,
		licClient: lic,
		streamer:  streamer,
		sink:      sink,
		doneCh:    make(chan struct{}),
		nowFn:     clock,
		queue: []provider.Track{
			{ID: "i.up1", Title: "Eco", Duration: 43 * time.Second},
			{ID: "i.up2", Title: "Higher", Duration: 43 * time.Second},
		},
		idx:          0,
		curStream:    "i.up1-old",
		curStreamURL: "http://127.0.0.1:1234/stream/i.up1-old/tok.mp3",
		curStreamAt:  curTime,
		nextPrep: &preparedNext{
			idx:        1,
			track:      provider.Track{ID: "i.up2", Title: "Higher"},
			streamURL:  staleNextURL,
			preparedAt: curTime,
		},
	}
	p.state.Track = &p.queue[0]
	p.state.Position = 15 * time.Second
	t.Cleanup(func() { _ = p.Close() })

	// Advance clock by 64 minutes (paused meeting + shower).
	mu.Lock()
	curTime = curTime.Add(64 * time.Minute)
	mu.Unlock()

	// Resuming via Play() must re-prepare current track at saved Position instead of calling sink.Play() on stale stream.
	if err := p.Play(); err != nil {
		t.Fatalf("Play after long pause: %v", err)
	}
	var refreshedURI string
	select {
	case refreshedURI = <-sink.playCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stale stream refresh on Play")
	}
	if !strings.Contains(refreshedURI, "?start_seg=1") {
		t.Fatalf("refreshed PlayURI = %q, want ?start_seg=1", refreshedURI)
	}
	sink.mu.Lock()
	rawPlays := sink.plays
	sink.mu.Unlock()
	if rawPlays != 0 {
		t.Fatalf("sink.Play() called %d times on stale paused stream, want 0", rawPlays)
	}

	// Now plant a stale nextPrep and verify Next() skips using it and prepares fresh.
	mu.Lock()
	p.mu.Lock()
	p.nextPrep = &preparedNext{
		idx:        1,
		track:      p.queue[1],
		streamURL:  staleNextURL,
		preparedAt: curTime.Add(-20 * time.Minute),
	}
	p.mu.Unlock()
	mu.Unlock()

	if err := p.Next(); err != nil {
		t.Fatalf("Next with stale prefetch: %v", err)
	}
	select {
	case nextURI := <-sink.playCh:
		if nextURI == staleNextURL {
			t.Fatalf("Next() reused stale prefetched URL %q", staleNextURL)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fresh track load on Next")
	}
}

func TestHandleStreamFail_StagedPrefetchClearsNextURIAndPrevents10sSkip(t *testing.T) {
	srv := newRawMP3StreamTestServer(t, 1<<20)
	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user"}
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
		Timeout:   5 * time.Second,
	})
	streamer, err := NewStreamServer(nil, lic)
	if err != nil {
		t.Fatal(err)
	}

	sink := newRecoverySpySink()
	stagedURL := "http://127.0.0.1:1234/stream/i.higher-staged/tok.mp3"
	prep := &preparedNext{
		idx:       1,
		track:     provider.Track{ID: "i.higher", Title: "Higher", Duration: 43 * time.Second},
		streamURL: stagedURL,
	}
	p := &Player{
		cfg:          cfg,
		licClient:    lic,
		streamer:     streamer,
		sink:         sink,
		doneCh:       make(chan struct{}),
		queue:        []provider.Track{{ID: "i.eco", Title: "Eco"}, prep.track},
		idx:          0,
		curStream:    "i.eco-1",
		curStreamURL: "http://127.0.0.1:1234/stream/i.eco-1/tok.mp3",
		nextPrep:     prep,
		stagedPreps:  map[string]*preparedNext{stagedURL: prep},
	}
	p.state.Track = &p.queue[0]
	p.state.Playing = true
	t.Cleanup(func() { _ = p.Close() })

	sub := p.Subscribe()

	// Segment 1 of the prefetched track fails before STREAM_START arrives.
	p.handleStreamFail("i.higher-staged", errors.New("segment 2/4: fetch: status 403 Forbidden"))

	// Must clear next_uri immediately and emit a [stream] log instead of dropping it.
	sink.mu.Lock()
	nextURIs := append([]string(nil), sink.nextURIs...)
	sink.mu.Unlock()
	if len(nextURIs) == 0 || nextURIs[0] != "" {
		t.Fatalf("SetNextURI history = %v, want leading empty URI clear", nextURIs)
	}
	if prep.failedErr == "" {
		t.Fatal("expected staged prep.failedErr to be recorded")
	}

	gotLog := false
	deadline := time.After(500 * time.Millisecond)
	for !gotLog {
		select {
		case st := <-sub:
			for _, l := range st.Logs {
				if strings.Contains(l, "[stream] prefetched track failed:") {
					gotLog = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for [stream] prefetched track failed log")
		}
	}

	// If playbin had already switched to stagedURL and fires STREAM_START anyway,
	// handleStreamStart must restart Higher fresh instead of playing truncated segment 0.
	p.handleStreamStart(stagedURL)
	select {
	case freshURI := <-sink.playCh:
		if freshURI == stagedURL {
			t.Fatalf("handleStreamStart committed failed staged URL %q", stagedURL)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fresh PlayURI after failed staged STREAM_START")
	}
}

func shuffleQueue(n int) []provider.Track {
	q := make([]provider.Track, n)
	for i := range q {
		q[i] = provider.Track{ID: fmt.Sprintf("t%d", i)}
	}
	return q
}

func TestShuffle_PlaysEveryTrackOnceThenEnds(t *testing.T) {
	p := &Player{queue: shuffleQueue(6)}
	p.state.Playing = true
	p.state.ShuffleMode = true

	seen := map[int]bool{0: true}
	for range 5 {
		p.mu.Lock()
		i, _, ok := p.nextCandidateLocked()
		again, _, _ := p.nextCandidateLocked()
		p.mu.Unlock()
		if !ok {
			t.Fatalf("shuffle ended after %d tracks, want 6", len(seen))
		}
		if again != i {
			t.Fatalf("repeated nextCandidate changed its pick: %d then %d", i, again)
		}
		if seen[i] {
			t.Fatalf("index %d picked twice in one pass (played %v)", i, seen)
		}
		seen[i] = true
		p.idx = i
	}
	p.mu.Lock()
	_, _, ok := p.nextCandidateLocked()
	p.mu.Unlock()
	if ok {
		t.Error("nextCandidate after every track played with repeat off: ok = true, want false")
	}
}

func TestShuffle_RepeatAllStartsNewPassWithoutReplayingCurrent(t *testing.T) {
	p := &Player{queue: shuffleQueue(3)}
	p.state.Playing = true
	p.state.ShuffleMode = true
	p.state.RepeatMode = player.RepeatModeAll

	for pass := range 20 {
		p.mu.Lock()
		i, _, ok := p.nextCandidateLocked()
		p.mu.Unlock()
		if !ok {
			t.Fatalf("step %d: repeat-all shuffle ended", pass)
		}
		if i == p.idx {
			t.Fatalf("step %d: picked the current track %d again", pass, i)
		}
		p.idx = i
	}
}

func TestShuffle_RemovedPickIsReplaced(t *testing.T) {
	p := &Player{queue: shuffleQueue(4)}
	p.state.Playing = true
	p.state.ShuffleMode = true

	p.mu.Lock()
	_, picked, _ := p.nextCandidateLocked()
	p.mu.Unlock()
	for i, tr := range p.Queue() {
		if tr.ID == picked.ID {
			_ = p.RemoveFromQueue(i)
			break
		}
	}
	p.mu.Lock()
	_, next, ok := p.nextCandidateLocked()
	p.mu.Unlock()
	if !ok || next.ID == picked.ID || next.ID == "t0" {
		t.Errorf("after removing pick %q: next = (%q, %v), want another unplayed track", picked.ID, next.ID, ok)
	}
}

func TestShuffle_NextStopsAtEndOfPass(t *testing.T) {
	sink := &spySink{}
	p := &Player{sink: sink, queue: shuffleQueue(2)}
	p.state.Playing = true
	p.state.ShuffleMode = true
	p.curStreamURL = "http://127.0.0.1/stream/a"

	p.mu.Lock()
	i, _, _ := p.nextCandidateLocked()
	p.idx = i
	p.mu.Unlock()

	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	st, _ := p.GetState()
	if st.Playing || !p.ended {
		t.Errorf("Next after the whole pass with repeat off: Playing=%v ended=%v, want stopped", st.Playing, p.ended)
	}
}

// shuffleToLastTrack plays a 3-track repeat-all shuffle pass up to its last
// unplayed track, then lets prefetch pick the track that opens the next pass.
func shuffleToLastTrack(t *testing.T) (*Player, provider.Track) {
	t.Helper()
	p := &Player{queue: shuffleQueue(3)}
	p.state.Playing = true
	p.state.ShuffleMode = true
	p.state.RepeatMode = player.RepeatModeAll
	p.mu.Lock()
	defer p.mu.Unlock()
	for range 2 {
		i, _, ok := p.nextCandidateLocked()
		if !ok {
			t.Fatal("pass ended early")
		}
		p.idx = i
	}
	_, wrap, ok := p.nextCandidateLocked()
	if !ok {
		t.Fatal("repeat-all did not pick a track for the next pass")
	}
	return p, wrap
}

func TestShuffle_RepeatOffOnLastTrackEndsPass(t *testing.T) {
	for range 50 {
		p, _ := shuffleToLastTrack(t)
		p.mu.Lock()
		p.state.RepeatMode = player.RepeatModeOff
		i, _, ok := p.nextCandidateLocked()
		p.mu.Unlock()
		if ok {
			t.Fatalf("repeat turned off on the last track: next = %d, want end of playback", i)
		}
	}
}

func TestShuffle_RemovingNewPassPickDoesNotReplayCurrent(t *testing.T) {
	for range 50 {
		p, wrap := shuffleToLastTrack(t)
		p.mu.RLock()
		cur := p.queue[p.idx].ID
		p.mu.RUnlock()
		for i, tr := range p.Queue() {
			if tr.ID == wrap.ID {
				_ = p.RemoveFromQueue(i)
				break
			}
		}
		p.mu.Lock()
		_, next, ok := p.nextCandidateLocked()
		p.mu.Unlock()
		if !ok || next.ID == cur || next.ID == wrap.ID {
			t.Fatalf("after removing pick %q on %q: next = (%q, %v), want the other track", wrap.ID, cur, next.ID, ok)
		}
	}
}

func TestShuffle_NewPassStartsOnceItsFirstTrackPlays(t *testing.T) {
	p, wrap := shuffleToLastTrack(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, tr := range p.queue {
		if tr.ID == wrap.ID {
			p.idx = i
		}
	}
	seen := map[string]bool{wrap.ID: true}
	for range 2 {
		i, tr, ok := p.nextCandidateLocked()
		if !ok || seen[tr.ID] {
			t.Fatalf("second pass: next = (%q, %v) after %v, want an unplayed track", tr.ID, ok, seen)
		}
		seen[tr.ID] = true
		p.idx = i
	}
}

func TestShuffle_RepeatAllWithOnlyDuplicateIDsKeepsPlaying(t *testing.T) {
	p := &Player{queue: []provider.Track{{ID: "a"}, {ID: "a"}}}
	p.state.Playing = true
	p.state.ShuffleMode = true
	p.state.RepeatMode = player.RepeatModeAll
	p.mu.Lock()
	defer p.mu.Unlock()
	for step := range 6 {
		i, _, ok := p.nextCandidateLocked()
		if !ok || i == p.idx {
			t.Fatalf("step %d: next = (%d, %v) from %d, want the other entry", step, i, ok, p.idx)
		}
		p.idx = i
	}
}

func TestDuplicateQueueEntriesKeepTheirContainers(t *testing.T) {
	album := provider.Container{Kind: "album", ID: "100"}
	playlist := provider.Container{Kind: "playlist", ID: "pl.test"}
	p := &Player{sink: noopSink{}, queue: []provider.Track{{ID: "1", Container: album}, {ID: "2", Container: album}}}
	if err := p.AppendQueueFrom([]string{"3", "2"}, playlist); err != nil {
		t.Fatal(err)
	}
	if err := p.AppendQueue([]string{"2"}); err != nil {
		t.Fatal(err)
	}
	if err := p.MoveInQueue(3, 1); err != nil {
		t.Fatal(err)
	}
	q := p.Queue()
	for i, want := range map[int]provider.Container{1: playlist, 2: album, 4: {}} {
		if q[i].ID != "2" || q[i].Container != want {
			t.Errorf("entry %d = %+v, want song 2 from %+v", i, q[i], want)
		}
	}
}

// The UI loop queues tracks it already has the details of, so that must not
// wait on the network.
func TestQueueTracksMakesNoRequests(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	prov := apple.New(&config.Config{AppleDeveloperToken: "dev", AppleUserToken: "usr", StoreFront: "us"})
	prov.SetBaseURL(srv.URL)
	p := &Player{sink: noopSink{}, provider: prov}
	defer func() { _ = p.Close() }()

	station := provider.Container{Kind: "station", ID: "ra.1"}
	first := []provider.Track{{ID: "1", CatalogID: "1", Title: "One"}}
	more := []provider.Track{{ID: "2", CatalogID: "2", Title: "Two"}, {ID: "3", CatalogID: "3", Title: "Three"}}
	if err := p.SetQueueTracks(first, provider.Container{}); err != nil {
		t.Fatal(err)
	}
	if err := p.AppendQueueTracks(more, station); err != nil {
		t.Fatal(err)
	}
	p.bgWg.Wait()

	if n := requests.Load(); n != 0 {
		t.Errorf("queueing made %d requests, want none", n)
	}
	if s, _ := p.GetState(); s.Track == nil || s.Track.ID != "1" {
		t.Errorf("playing %+v, want track 1", s.Track)
	}
	q := p.Queue()
	if len(q) != 3 || q[1].Title != "Two" || q[2].Title != "Three" {
		t.Fatalf("queue = %+v", q)
	}
	if q[0].Container != (provider.Container{}) || q[1].Container != station || q[2].Container != station {
		t.Errorf("containers = %+v %+v %+v", q[0].Container, q[1].Container, q[2].Container)
	}
	if more[0].Container != (provider.Container{}) {
		t.Error("the caller's tracks were modified")
	}
}
