package playactivity

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

type posted struct {
	header http.Header
	body   struct {
		ClientID  string           `json:"client_id"`
		EventType string           `json:"event_type"`
		Data      []map[string]any `json:"data"`
	}
}

type rig struct {
	t   *testing.T
	r   *Reporter
	got chan posted
}

func newRig(t *testing.T, creds Credentials) *rig {
	t.Helper()
	got := make(chan posted, 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		var p posted
		p.header = req.Header.Clone()
		if err := json.Unmarshal(raw, &p.body); err != nil {
			t.Errorf("bad body: %v", err)
		}
		got <- p
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	if creds == nil {
		creds = func() (string, string, string) { return "dev", "user", "us" }
	}
	r := New(creds, nil, nil)
	r.url = srv.URL
	t.Cleanup(r.Close)
	return &rig{t: t, r: r, got: got}
}

func (g *rig) next() map[string]any {
	g.t.Helper()
	select {
	case p := <-g.got:
		if p.body.ClientID != "JSCLIENT" || p.body.EventType != "JSPLAY" || len(p.body.Data) != 1 {
			g.t.Fatalf("envelope = %+v", p.body)
		}
		if p.header.Get("Authorization") != "Bearer dev" || p.header.Get("media-user-token") != "user" {
			g.t.Errorf("auth headers = %v", p.header)
		}
		return p.body.Data[0]
	case <-time.After(3 * time.Second):
		g.t.Fatal("timed out waiting for a play activity event")
		return nil
	}
}

func (g *rig) none() {
	g.t.Helper()
	select {
	case p := <-g.got:
		g.t.Fatalf("unexpected event: %+v", p.body.Data)
	case <-time.After(150 * time.Millisecond):
	}
}

func track(id string) *provider.Track {
	return &provider.Track{ID: id, CatalogID: "1001", Title: "T" + id, Artist: "A", Duration: 200 * time.Second}
}

func num(t *testing.T, m map[string]any, key string) int {
	t.Helper()
	v, ok := m[key].(float64)
	if !ok {
		t.Fatalf("%s = %v (%T), want a number", key, m[key], m[key])
	}
	return int(v)
}

func TestStartPauseResumeAndChange(t *testing.T) {
	g := newRig(t, nil)

	g.r.Update(player.State{Track: track("i.a"), Playing: true})
	start := g.next()
	if num(t, start, "event-type") != 1 || num(t, start, "source-type") != 10 || num(t, start, "type") != 1 {
		t.Errorf("start = %v", start)
	}
	ids := start["ids"].(map[string]any)
	if ids["cloud-id"] != "i.a" || ids["subscription-adam-id"] != "1001" {
		t.Errorf("ids = %v", ids)
	}
	if start["store-front"] != "us" || start["developer-token"] != "dev" || start["user-token"] != "user" {
		t.Errorf("start identity fields = %v", start)
	}
	if num(t, start, "media-duration-in-milliseconds") != 200000 {
		t.Errorf("duration = %v", start["media-duration-in-milliseconds"])
	}
	if _, ok := start["end-reason-type"]; ok {
		t.Error("PLAY_START must not carry an end reason")
	}

	g.r.Update(player.State{Track: track("i.a"), Playing: false, Position: 42 * time.Second})
	pause := g.next()
	if num(t, pause, "event-type") != 0 || num(t, pause, "end-reason-type") != 3 || num(t, pause, "end-position-in-milliseconds") != 42000 {
		t.Errorf("pause = %v", pause)
	}
	if pause["persistent-id"] != start["persistent-id"] {
		t.Error("one song must keep one persistent ID across pause and resume")
	}

	g.r.Update(player.State{Track: track("i.a"), Playing: true, Position: 42 * time.Second})
	resume := g.next()
	if num(t, resume, "event-type") != 1 || num(t, resume, "start-position-in-milliseconds") != 42000 {
		t.Errorf("resume = %v", resume)
	}

	g.r.Update(player.State{Track: track("i.b"), Playing: true, Position: 0})
	end := g.next()
	if num(t, end, "event-type") != 0 || num(t, end, "end-reason-type") != 5 {
		t.Errorf("change end = %v", end)
	}
	if end["ids"].(map[string]any)["cloud-id"] != "i.a" {
		t.Errorf("the end must name the song that ended: %v", end["ids"])
	}
	next := g.next()
	if num(t, next, "event-type") != 1 || next["ids"].(map[string]any)["cloud-id"] != "i.b" {
		t.Errorf("next start = %v", next)
	}
	if next["persistent-id"] == start["persistent-id"] {
		t.Error("a new song needs a new persistent ID")
	}
}

func TestRepeatedTrackStartsNewPlay(t *testing.T) {
	r := &Reporter{queue: make(chan event, 8)}
	st := player.State{Track: track("1001"), Playing: true, PlayID: 1, RepeatMode: player.RepeatModeOne}
	r.Update(st)
	start := <-r.queue
	st.Position = 199 * time.Second
	r.Update(st)
	st.Position = 0
	r.Update(st)
	if len(r.queue) != 0 {
		t.Fatal("seeking back started another play")
	}

	// Simulate the next gapless transition without waiting for the song.
	r.cur.resumeAt = time.Now().Add(-st.Track.Duration)
	st.PlayID++
	r.Update(st)
	if len(r.queue) != 2 {
		t.Fatalf("repeat emitted %d events, want end and start", len(r.queue))
	}
	end, next := <-r.queue, <-r.queue
	if end.typ != eventPlayEnd || end.endReason != endNaturalEndOfTrack || end.endPos != st.Track.Duration || end.persist != start.persist {
		t.Fatalf("first play ended incorrectly: %+v", end)
	}
	if next.typ != eventPlayStart || next.persist == start.persist || next.startPos != 0 {
		t.Fatalf("repeat did not start independently: %+v", next)
	}
}

func TestPauseAtTheEndIsANaturalEnd(t *testing.T) {
	g := newRig(t, nil)
	g.r.Update(player.State{Track: track("1001"), Playing: true})
	g.next()
	g.r.Update(player.State{Track: track("1001"), Playing: false, Position: 199 * time.Second})
	end := g.next()
	if num(t, end, "end-reason-type") != 7 {
		t.Errorf("end = %v, want natural end (7)", end)
	}
	if ids := end["ids"].(map[string]any); ids["subscription-adam-id"] != "1001" || ids["cloud-id"] != nil {
		t.Errorf("catalog song ids = %v", ids)
	}
}

func TestBufferingIsNotAPause(t *testing.T) {
	g := newRig(t, nil)
	g.r.Update(player.State{Track: track("i.a"), Playing: true})
	g.next()
	g.r.Update(player.State{Track: track("i.a"), Playing: false, Loading: true})
	g.r.Update(player.State{Track: track("i.a"), Playing: true})
	g.none()
}

func TestNothingIsReportedUntilPlaying(t *testing.T) {
	g := newRig(t, nil)
	g.r.Update(player.State{Track: track("i.a"), Playing: false, Loading: true})
	g.r.Update(player.State{})
	g.none()
}

func TestStopEndsTheSong(t *testing.T) {
	g := newRig(t, nil)
	g.r.Update(player.State{Track: track("i.a"), Playing: true})
	g.next()
	g.r.Update(player.State{})
	end := g.next()
	if num(t, end, "event-type") != 0 || num(t, end, "end-reason-type") != 1 {
		t.Errorf("end = %v", end)
	}
	g.r.Update(player.State{})
	g.none()
}

func TestCloseReportsExit(t *testing.T) {
	g := newRig(t, nil)
	g.r.Update(player.State{Track: track("i.a"), Playing: true})
	g.next()
	g.r.Close()
	end := g.next()
	if num(t, end, "end-reason-type") != 17 {
		t.Errorf("end = %v, want exited application (17)", end)
	}
	// Updates after Close must neither panic nor send.
	g.r.Update(player.State{Track: track("i.b"), Playing: true})
	g.none()
}

func TestPlayModeFollowsState(t *testing.T) {
	g := newRig(t, nil)
	g.r.Update(player.State{Track: track("i.a"), Playing: true, RepeatMode: player.RepeatModeAll, ShuffleMode: true})
	pm := g.next()["play-mode"].(map[string]any)
	if pm["repeat-play-mode"] != float64(3) || pm["shuffle-play-mode"] != float64(2) {
		t.Errorf("play-mode = %v", pm)
	}
}

func TestSignedOutSendsNothing(t *testing.T) {
	var mu sync.Mutex
	var logs []string
	r := New(func() (string, string, string) { return "dev", "", "us" }, nil, func(s string) {
		mu.Lock()
		logs = append(logs, s)
		mu.Unlock()
	})
	hit := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit <- struct{}{} }))
	defer srv.Close()
	r.url = srv.URL
	r.Update(player.State{Track: track("i.a"), Playing: true})
	r.Close()
	select {
	case <-hit:
		t.Fatal("a request was sent without a user token")
	default:
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logs) == 0 {
		t.Error("the failure should be logged")
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	other := make(chan struct{}, 1)
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { other <- struct{}{} }))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, elsewhere.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	var mu sync.Mutex
	var logs []string
	r := New(func() (string, string, string) { return "dev", "user", "us" }, nil, func(s string) {
		mu.Lock()
		logs = append(logs, s)
		mu.Unlock()
	})
	r.url = srv.URL
	r.Update(player.State{Track: track("i.a"), Playing: true})
	r.Close()
	select {
	case <-other:
		t.Fatal("the tokens followed a redirect to another host")
	default:
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logs) == 0 {
		t.Error("a non-2xx answer should be logged")
	}
}

func TestContainerIsReported(t *testing.T) {
	cases := []struct {
		name    string
		c       provider.Container
		typ     int
		feature string
		ids     map[string]any
	}{
		{"catalog album", provider.Container{Kind: "album", ID: "1111577933"}, 3, "album", map[string]any{"album-adam-id": "1111577933"}},
		{"library album", provider.Container{Kind: "album", ID: "l.AbC123"}, 3, "album", map[string]any{"cloud-album-id": "l.AbC123"}},
		{"catalog playlist", provider.Container{Kind: "playlist", ID: "pl.9311dcccb1784eb3"}, 2, "playlist", map[string]any{"global-playlist-id": "pl.9311dcccb1784eb3"}},
		{"library playlist", provider.Container{Kind: "playlist", ID: "p.NpML3C53leo"}, 2, "playlist", map[string]any{"universal-library-id": "p.NpML3C53leo"}},
		{"station", provider.Container{Kind: "station", ID: "ra.978194965"}, 1, "station", map[string]any{"station-id": "ra.978194965"}},
		{"personal station", provider.Container{Kind: "station", ID: "st.42"}, 1, "station", map[string]any{"station-id": "st.42", "station-personalized-id": float64(42)}},
		{"vibez favorites", provider.Container{Kind: "playlist", ID: "vibez:favorites"}, 0, "music_kit-integration", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil)
			song := track("1001")
			song.Container = tc.c
			g.r.Update(player.State{Track: song, Playing: true})
			start := g.next()
			g.r.Update(player.State{Track: song, Playing: false, Position: 10 * time.Second})
			end := g.next()
			for _, ev := range []map[string]any{start, end} {
				if num(t, ev, "container-type") != tc.typ || ev["feature-name"] != tc.feature {
					t.Errorf("container-type = %v, feature-name = %v", ev["container-type"], ev["feature-name"])
				}
				got, _ := ev["container-ids"].(map[string]any)
				if len(got) != len(tc.ids) {
					t.Fatalf("container-ids = %v, want %v", got, tc.ids)
				}
				for k, v := range tc.ids {
					if got[k] != v {
						t.Errorf("container-ids[%s] = %v, want %v", k, got[k], v)
					}
				}
			}
		})
	}
}

func TestTrackQueuedOnItsOwnHasNoContainer(t *testing.T) {
	g := newRig(t, nil)
	g.r.Update(player.State{Track: track("1001"), Playing: true})
	start := g.next()
	if num(t, start, "container-type") != 0 || start["feature-name"] != "music_kit-integration" {
		t.Errorf("start = %v", start)
	}
	if _, ok := start["container-ids"]; ok {
		t.Errorf("container-ids = %v, want none", start["container-ids"])
	}
}

func TestContainerIsFixedWhenTheSongStarts(t *testing.T) {
	g := newRig(t, nil)
	song := track("1001")
	song.Container = provider.Container{Kind: "album", ID: "555"}
	g.r.Update(player.State{Track: song, Playing: true})
	g.next()
	// Queuing the playing song again from elsewhere must not change the
	// container its current play is reported under.
	song.Container = provider.Container{Kind: "playlist", ID: "pl.x"}
	g.r.Update(player.State{Track: song, Playing: false, Position: 10 * time.Second})
	end := g.next()
	if num(t, end, "container-type") != 3 {
		t.Errorf("end container-type = %v, want album (3)", end["container-type"])
	}
}

type errRoundTripper struct{ err error }

func (e errRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, e.err
}

func TestEdgeCasesAndErrorPaths(t *testing.T) {
	// Not playing and not loading with nil cur returns early.
	r := &Reporter{queue: make(chan event, 1)}
	r.Update(player.State{Track: track("1001"), Playing: false, Loading: false})
	if len(r.queue) != 0 {
		t.Fatalf("expected no event, got %d", len(r.queue))
	}

	// Empty track ID returns "" from reportID.
	r.Update(player.State{Track: &provider.Track{ID: ""}, Playing: true})
	if len(r.queue) != 0 {
		t.Fatalf("expected no event for empty ID, got %d", len(r.queue))
	}

	// Duration backfilled when initially 0.
	r2 := &Reporter{queue: make(chan event, 4)}
	r2.Update(player.State{Track: &provider.Track{ID: "t1", Duration: 0}, Playing: true})
	r2.Update(player.State{Track: &provider.Track{ID: "t1", Duration: 180 * time.Second}, Playing: true})
	if r2.cur.track.Duration != 180*time.Second {
		t.Fatalf("duration = %v, want 180s", r2.cur.track.Duration)
	}

	// Queue full drops event and logs.
	var droppedLog string
	rFull := &Reporter{
		queue: make(chan event, 1),
		logFn: func(msg string) { droppedLog = msg },
	}
	rFull.enqueue(event{typ: eventPlayStart})
	rFull.enqueue(event{typ: eventPlayEnd})
	if !strings.Contains(droppedLog, "queue full") {
		t.Fatalf("droppedLog = %q, want queue full", droppedLog)
	}

	// buildIDs without CatalogID and without "i." prefix.
	ids := buildIDs(provider.Track{ID: "9999"})
	if ids["subscription-adam-id"] != "9999" {
		t.Fatalf("buildIDs = %v", ids)
	}

	// containerType unknown kind and repeatMode One.
	if got := containerType(provider.Container{Kind: "artist", ID: "123"}); got != containerUnknown {
		t.Fatalf("containerType(artist) = %d, want %d", got, containerUnknown)
	}
	if got := repeatMode(player.RepeatModeOne); got != repeatOne {
		t.Fatalf("repeatMode(One) = %d, want %d", got, repeatOne)
	}

	// send error paths: marshal error, bad URL, transport error.
	origMarshal := jsonMarshal
	t.Cleanup(func() { jsonMarshal = origMarshal })
	jsonMarshal = func(any) ([]byte, error) { return nil, errors.New("marshal boom") }
	rErr := &Reporter{
		creds:  func() (string, string, string) { return "dev", "user", "us" },
		client: &http.Client{Transport: errRoundTripper{err: errors.New("net boom")}},
		url:    "https://example.test/play",
	}
	if err := rErr.send(event{typ: eventPlayStart}); err == nil || !strings.Contains(err.Error(), "marshal boom") {
		t.Fatalf("send(marshal err) = %v", err)
	}
	jsonMarshal = origMarshal

	rErr.url = "://bad-url"
	if err := rErr.send(event{typ: eventPlayStart}); err == nil {
		t.Fatal("send(bad url) = nil, want error")
	}

	rErr.url = "https://example.test/play"
	if err := rErr.send(event{typ: eventPlayStart}); err == nil || !strings.Contains(err.Error(), "net boom") {
		t.Fatalf("send(transport err) = %v", err)
	}

	// newPersistentID fallback when rand.Read fails.
	origRand := randRead
	t.Cleanup(func() { randRead = origRand })
	randRead = func([]byte) (int, error) { return 0, errors.New("entropy boom") }
	if id := newPersistentID(); id == "" {
		t.Fatal("newPersistentID fallback returned empty string")
	}
}
