package lastfm

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

type scrobbleReq struct {
	method string
	form   url.Values
}

type fakeTransport struct {
	mu          sync.Mutex
	errByMethod map[string]error
	reqs        chan scrobbleReq
	bodyClosed  chan struct{}
}

func newFakeTransport() *fakeTransport {
	return &fakeTransport{
		errByMethod: make(map[string]error),
		reqs:        make(chan scrobbleReq, 16),
		bodyClosed:  make(chan struct{}, 16),
	}
}

func (f *fakeTransport) setError(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.errByMethod, method)
	} else {
		f.errByMethod[method] = err
	}
}

type signalCloseReader struct {
	io.Reader
	closed chan<- struct{}
}

func (s *signalCloseReader) Close() error {
	s.closed <- struct{}{}
	return nil
}

func (f *fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	bodyBytes, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	form, err := url.ParseQuery(string(bodyBytes))
	if err != nil {
		return nil, err
	}
	method := form.Get("method")
	f.reqs <- scrobbleReq{method: method, form: form}

	f.mu.Lock()
	injected := f.errByMethod[method]
	f.mu.Unlock()
	if injected != nil {
		return nil, injected
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body: &signalCloseReader{
			Reader: strings.NewReader(`{}`),
			closed: f.bodyClosed,
		},
	}, nil
}

func newTestScrobblerWithTransport() (*Scrobbler, *fakeTransport, chan string) {
	tr := newFakeTransport()
	c := NewClient("key", "secret", "sk")
	c.http = &http.Client{Transport: tr}
	s := NewScrobbler(c)
	logs := make(chan string, 32)
	s.SetLogger(func(msg string) {
		logs <- msg
	})
	return s, tr, logs
}

func waitReq(t *testing.T, ch <-chan scrobbleReq) scrobbleReq {
	t.Helper()
	select {
	case req := <-ch:
		return req
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Last.fm request")
		return scrobbleReq{}
	}
}

func waitLog(t *testing.T, ch <-chan string, substr string) string {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case msg := <-ch:
			if strings.Contains(msg, substr) {
				return msg
			}
		case <-deadline:
			t.Fatalf("timed out waiting for log containing %q", substr)
			return ""
		}
	}
}

func waitClosed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for response body close")
	}
}

func TestNowPlayingSentOnTrackStart(t *testing.T) {
	s, tr, logs := newTestScrobblerWithTransport()

	track := &provider.Track{Title: "Song A", Artist: "Artist A", Album: "Album A", Duration: 3 * time.Minute}
	s.Update(player.State{Track: track, Playing: true})

	req := waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)
	if req.method != "track.updateNowPlaying" {
		t.Fatalf("method = %q, want track.updateNowPlaying", req.method)
	}
	if req.form.Get("artist") != "Artist A" || req.form.Get("track") != "Song A" {
		t.Errorf("unexpected form: %v", req.form)
	}
	waitLog(t, logs, "[lastfm] now playing: Artist A — Song A")
}

func TestNowPlayingErrorIsLogged(t *testing.T) {
	s, tr, logs := newTestScrobblerWithTransport()
	tr.setError("track.updateNowPlaying", errors.New("network down"))

	track := &provider.Track{Title: "Song A", Artist: "Artist A", Duration: 3 * time.Minute}
	s.Update(player.State{Track: track, Playing: true})

	waitReq(t, tr.reqs)
	waitLog(t, logs, "[lastfm] now playing error:")
}

func TestNowPlayingSentOnlyOnceAndNilLoggerSafe(t *testing.T) {
	s, tr, _ := newTestScrobblerWithTransport()
	s.SetLogger(nil)

	track := &provider.Track{Title: "Song A", Artist: "Artist A", Duration: 3 * time.Minute}
	s.Update(player.State{Track: track, Playing: true})
	waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)

	s.Update(player.State{Track: track, Playing: true, Position: time.Second})
	s.Update(player.State{Track: track, Playing: true, Position: 2 * time.Second})

	select {
	case extra := <-tr.reqs:
		t.Errorf("unexpected second request: %+v", extra)
	default:
	}
}

func TestShortTrackNotScrobbled(t *testing.T) {
	s, tr, _ := newTestScrobblerWithTransport()

	track := &provider.Track{Title: "Short", Artist: "Artist", Duration: 20 * time.Second}
	s.Update(player.State{Track: track, Playing: true})
	waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)

	s.mu.Lock()
	s.playedTime = 15 * time.Second
	s.isPlaying = false
	s.checkScrobble(track, s.trackStart, s.playedTime)
	s.mu.Unlock()

	select {
	case req := <-tr.reqs:
		t.Errorf("short track should not be scrobbled, got %+v", req)
	default:
	}
}

func TestTrackScrobblesAtHalfDuration(t *testing.T) {
	s, tr, logs := newTestScrobblerWithTransport()

	track := &provider.Track{Title: "Song B", Artist: "Artist B", Duration: 4 * time.Minute}
	s.Update(player.State{Track: track, Playing: true})
	waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)

	// Fast-forward resumeTime by 2 minutes (50% of 4 minutes).
	s.mu.Lock()
	s.resumeTime = time.Now().Add(-2 * time.Minute)
	s.mu.Unlock()

	s.Update(player.State{Track: track, Playing: true})
	req := waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)
	if req.method != "track.scrobble" {
		t.Fatalf("method = %q, want track.scrobble", req.method)
	}
	waitLog(t, logs, "[lastfm] scrobbled: Artist B — Song B")
}

func TestTrackScrobbleErrorIsLogged(t *testing.T) {
	s, tr, logs := newTestScrobblerWithTransport()
	tr.setError("track.scrobble", errors.New("scrobble failed"))

	track := &provider.Track{Title: "Song Err", Artist: "Artist Err", Duration: 2 * time.Minute}
	s.Update(player.State{Track: track, Playing: true})
	waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)

	s.mu.Lock()
	s.resumeTime = time.Now().Add(-90 * time.Second)
	s.mu.Unlock()

	s.Update(player.State{Track: track, Playing: true})
	waitReq(t, tr.reqs)
	waitLog(t, logs, "[lastfm] scrobble error:")
}

func TestFourMinuteCap(t *testing.T) {
	s, tr, logs := newTestScrobblerWithTransport()

	track := &provider.Track{Title: "Long Song", Artist: "Artist C", Duration: 10 * time.Minute}
	s.Update(player.State{Track: track, Playing: true})
	waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)

	s.mu.Lock()
	s.playedTime = 4 * time.Minute
	s.isPlaying = false
	s.checkScrobble(track, s.trackStart, s.playedTime)
	s.mu.Unlock()

	req := waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)
	if req.method != "track.scrobble" {
		t.Fatalf("method = %q, want track.scrobble", req.method)
	}
	waitLog(t, logs, "[lastfm] scrobbled: Artist C — Long Song")
}

func TestNoScrobbleBeforeThreshold(t *testing.T) {
	s, tr, _ := newTestScrobblerWithTransport()

	track := &provider.Track{Title: "Song C", Artist: "Artist C", Duration: 4 * time.Minute}
	s.Update(player.State{Track: track, Playing: true})
	waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)

	s.mu.Lock()
	s.playedTime = time.Minute
	s.isPlaying = false
	s.checkScrobble(track, s.trackStart, s.playedTime)
	s.mu.Unlock()

	select {
	case req := <-tr.reqs:
		t.Errorf("should not scrobble before threshold, got %+v", req)
	default:
	}
}

func TestScrobbleOnlyOnce(t *testing.T) {
	s, tr, logs := newTestScrobblerWithTransport()

	track := &provider.Track{Title: "Song D", Artist: "Artist D", Duration: 3 * time.Minute}
	s.Update(player.State{Track: track, Playing: true})
	waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)

	s.mu.Lock()
	s.playedTime = 2 * time.Minute
	s.isPlaying = false
	s.checkScrobble(track, s.trackStart, s.playedTime)
	s.checkScrobble(track, s.trackStart, s.playedTime)
	s.mu.Unlock()

	req := waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)
	if req.method != "track.scrobble" {
		t.Fatalf("method = %q, want track.scrobble", req.method)
	}
	waitLog(t, logs, "[lastfm] scrobbled: Artist D — Song D")

	select {
	case extra := <-tr.reqs:
		t.Errorf("track should be scrobbled once, got extra %+v", extra)
	default:
	}
}

func TestStartPausedThenPlayPauseResumeAndStop(t *testing.T) {
	s, tr, logs := newTestScrobblerWithTransport()

	track := &provider.Track{Title: "Paused First", Artist: "Artist P", Duration: 2 * time.Minute}
	// First seen paused: trackStart stays zero, no now playing sent.
	s.Update(player.State{Track: track, Playing: false})

	// Starts playing on same track: sets trackStart from zero and sends now playing.
	s.Update(player.State{Track: track, Playing: true})
	req := waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)
	if req.method != "track.updateNowPlaying" {
		t.Fatalf("method = %q, want track.updateNowPlaying", req.method)
	}

	// Pause: accumulates playedTime.
	s.Update(player.State{Track: track, Playing: false})

	// Resume: trackStart is already non-zero.
	s.Update(player.State{Track: track, Playing: true})

	// Fast-forward past threshold and stop playback (Track == nil).
	s.mu.Lock()
	s.resumeTime = time.Now().Add(-90 * time.Second)
	s.mu.Unlock()
	s.Update(player.State{Track: nil, Playing: false})

	req = waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)
	if req.method != "track.scrobble" {
		t.Fatalf("method = %q, want track.scrobble", req.method)
	}
	waitLog(t, logs, "[lastfm] scrobbled: Artist P — Paused First")

	// Stopping again when already idle is a safe no-op.
	s.Update(player.State{Track: nil, Playing: false})
}

func TestScrobbleOnTrackChange_SuccessErrorAndEarlyReturn(t *testing.T) {
	s, tr, logs := newTestScrobblerWithTransport()

	// Track 1: short track (< 30s), switching away exercises maybeScrobble early return.
	shortTrack := &provider.Track{Title: "Intro", Artist: "Artist", Duration: 10 * time.Second}
	s.Update(player.State{Track: shortTrack, Playing: true})
	waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)

	// Track 2: starts playing; backdate and switch to Track 3 to scrobble Track 2 on track change.
	track2 := &provider.Track{Title: "Song 2", Artist: "Artist", Duration: 3 * time.Minute}
	s.Update(player.State{Track: track2, Playing: true})
	waitReq(t, tr.reqs)
	waitClosed(t, tr.bodyClosed)

	s.mu.Lock()
	s.resumeTime = time.Now().Add(-2 * time.Minute)
	s.mu.Unlock()

	track3 := &provider.Track{Title: "Song 3", Artist: "Artist", Duration: 3 * time.Minute}
	s.Update(player.State{Track: track3, Playing: true})

	// Expect both scrobble(Song 2) and nowPlaying(Song 3) in either goroutine order.
	seenScrobble := false
	seenNowPlaying := false
	for range 2 {
		req := waitReq(t, tr.reqs)
		waitClosed(t, tr.bodyClosed)
		switch req.method {
		case "track.scrobble":
			if req.form.Get("track") != "Song 2" {
				t.Errorf("scrobbled track = %q, want Song 2", req.form.Get("track"))
			}
			seenScrobble = true
		case "track.updateNowPlaying":
			seenNowPlaying = true
		}
	}
	if !seenScrobble || !seenNowPlaying {
		t.Fatalf("seenScrobble=%v seenNowPlaying=%v", seenScrobble, seenNowPlaying)
	}
	waitLog(t, logs, "[lastfm] scrobbled: Artist — Song 2")

	// Now force scrobble error on track change from Track 3 -> Track 4.
	tr.setError("track.scrobble", errors.New("boom"))
	s.mu.Lock()
	s.resumeTime = time.Now().Add(-2 * time.Minute)
	s.mu.Unlock()

	track4 := &provider.Track{Title: "Song 4", Artist: "Artist", Duration: 3 * time.Minute}
	s.Update(player.State{Track: track4, Playing: false})

	req := waitReq(t, tr.reqs)
	if req.method != "track.scrobble" {
		t.Fatalf("method = %q, want track.scrobble", req.method)
	}
	waitLog(t, logs, "[lastfm] scrobble error:")
}

// TestRepeatedPlaysCountSeparately plays a 3-minute song several times in a
// row. The player gives each play its own PlayID and nothing else changes.
func TestRepeatedPlaysCountSeparately(t *testing.T) {
	const half = 90 * time.Second
	for _, tc := range []struct {
		name       string
		listens    []time.Duration
		pause      bool // pause for a minute halfway through each play
		scrobbles  int
		nowPlaying int
	}{
		{"full plays", []time.Duration{2 * half, 2 * half, 2 * half}, false, 3, 3},
		{"short plays do not add up", []time.Duration{40 * time.Second, 40 * time.Second, 40 * time.Second}, false, 0, 3},
		{"only the long play counts", []time.Duration{40 * time.Second, 2 * half}, false, 1, 2},
		{"a pause is not a new play", []time.Duration{2 * half}, true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s, tr, _ := newTestScrobblerWithTransport()
				track := &provider.Track{Title: "Song", Artist: "Artist", Duration: 2 * half}
				st := player.State{Track: track, Playing: true, RepeatMode: player.RepeatModeOne}
				for _, listen := range tc.listens {
					st.PlayID++
					s.Update(st)
					time.Sleep(listen / 2)
					if tc.pause {
						st.Playing = false
						s.Update(st)
						time.Sleep(time.Minute)
						st.Playing = true
					}
					s.Update(st)
					time.Sleep(listen / 2)
					s.Update(st)
				}
				synctest.Wait()

				got := map[string]int{}
				for len(tr.reqs) > 0 {
					got[(<-tr.reqs).method]++
				}
				if got["track.scrobble"] != tc.scrobbles {
					t.Errorf("scrobbles = %d, want %d", got["track.scrobble"], tc.scrobbles)
				}
				if got["track.updateNowPlaying"] != tc.nowPlaying {
					t.Errorf("now playing updates = %d, want %d", got["track.updateNowPlaying"], tc.nowPlaying)
				}
			})
		})
	}
}
