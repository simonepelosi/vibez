//go:build linux || darwin || windows

package browserless

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/ipc"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/player/browserless/license"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/provider/apple"
)

// slowLookupPlayer returns a paused player on the first of a, b and c, whose
// track and playlist lookups wait for release. started reports each lookup.
func slowLookupPlayer(t *testing.T) (h *ipc.Handler, p *Player, started <-chan struct{}, release chan struct{}) {
	t.Helper()
	lookups := make(chan struct{}, 8)
	release = make(chan struct{})
	song := func(id string) string {
		return fmt.Sprintf(`{"id":%q,"type":"songs","attributes":{"name":%q,"durationInMillis":200000,"playParams":{"id":%q,"kind":"song"}}}`, id, "Song "+id, id)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var songs []string
		switch {
		case r.URL.Path == "/catalog/us/songs":
			for id := range strings.SplitSeq(r.URL.Query().Get("ids"), ",") {
				songs = append(songs, song(id))
			}
		case strings.HasSuffix(r.URL.Path, "/tracks"):
			songs = []string{song("pl1"), song("pl2")}
		default: // webPlayback
			_, _ = w.Write([]byte(`{"songList":[]}`))
			return
		}
		lookups <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(songs, ","))
	}))
	t.Cleanup(srv.Close)

	cfg := &config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user", StoreFront: "us"} //nolint:gosec // G101: test credentials
	lic := license.NewClientWithHTTP(cfg, &http.Client{
		Transport: rewriteTransport{target: srv.URL, rt: srv.Client().Transport},
		Timeout:   5 * time.Second,
	})
	streamer, err := NewStreamServer(nil, lic)
	if err != nil {
		t.Fatal(err)
	}
	prov := apple.New(cfg)
	prov.SetBaseURL(srv.URL)
	p = &Player{cfg: cfg, provider: prov, licClient: lic, streamer: streamer, sink: noopSink{}}
	t.Cleanup(func() { _ = p.Close() })
	if err := p.RestoreQueue(player.QueueSnapshot{Tracks: []provider.Track{{ID: "a"}, {ID: "b"}, {ID: "c"}}}); err != nil {
		t.Fatal(err)
	}
	return &ipc.Handler{Player: p, Provider: prov}, p, lookups, release
}

func queuedIDs(p *Player) []string {
	ids := []string{}
	for _, tr := range p.Queue() {
		ids = append(ids, tr.ID)
	}
	return ids
}

// Agents send track IDs, which take a network lookup. A choice made while that
// runs is the later one, so it has to stand.
func TestSlowLookupDoesNotUndoLaterQueueChange(t *testing.T) {
	play := func(params ipc.PlayTracksParams) func(*ipc.Handler) error {
		return func(h *ipc.Handler) error {
			_, err := h.PlayTracks(context.Background(), params)
			return err
		}
	}
	add := func(next bool) func(*ipc.Handler) error {
		return func(h *ipc.Handler) error {
			_, err := h.QueueTracks(context.Background(), ipc.QueueTracksParams{TrackIDs: []string{"x"}, PlayNext: next})
			return err
		}
	}
	requests := map[string]func(*ipc.Handler) error{
		"play tracks":           play(ipc.PlayTracksParams{TrackIDs: []string{"x"}}),
		"play library playlist": play(ipc.PlayTracksParams{PlaylistID: "p.lib"}),
		"play catalog playlist": play(ipc.PlayTracksParams{PlaylistID: "pl.cat"}),
		"add to queue":          add(false),
		"play next":             add(true),
	}
	changes := map[string]struct {
		do   func(*Player) error
		want []string
	}{
		"play now": {
			do: func(p *Player) error {
				return p.SetQueueTracks([]provider.Track{{ID: "new"}}, provider.Container{})
			},
			want: []string{"new"},
		},
		"clear": {do: (*Player).ClearQueue, want: []string{}},
	}
	for reqName, request := range requests {
		for changeName, change := range changes {
			t.Run(reqName+" then "+changeName, func(t *testing.T) {
				h, p, started, release := slowLookupPlayer(t)
				done := make(chan error, 1)
				go func() { done <- request(h) }()
				<-started
				if err := change.do(p); err != nil {
					t.Fatal(err)
				}
				close(release)
				if err := <-done; !errors.Is(err, player.ErrQueueChanged) {
					t.Errorf("request returned %v, want ErrQueueChanged", err)
				}
				if got := queuedIDs(p); !slices.Equal(got, change.want) {
					t.Errorf("queue = %v, want %v", got, change.want)
				}
			})
		}
	}
}

func TestPlayNextLandsAfterCurrentTrackDespiteQueueEdits(t *testing.T) {
	h, p, started, release := slowLookupPlayer(t)
	done := make(chan error, 1)
	go func() {
		_, err := h.QueueTracks(context.Background(), ipc.QueueTracksParams{TrackIDs: []string{"x", "y"}, PlayNext: true})
		done <- err
	}()
	<-started
	if err := p.RemoveFromQueue(2); err != nil {
		t.Fatal(err)
	}
	if err := p.AppendQueueTracks([]provider.Track{{ID: "d"}, {ID: "e"}}, provider.Container{}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, want := queuedIDs(p), []string{"a", "x", "y", "b", "d", "e"}; !slices.Equal(got, want) {
		t.Errorf("queue = %v, want %v", got, want)
	}
}

// Without a later change, every request still goes through.
func TestLookupRequestsApply(t *testing.T) {
	h, p, _, release := slowLookupPlayer(t)
	close(release)
	ctx := context.Background()
	if _, err := h.PlayTracks(ctx, ipc.PlayTracksParams{PlaylistID: "pl.cat", StartIndex: 1}); err != nil {
		t.Fatal(err)
	}
	if got := queuedIDs(p); !slices.Equal(got, []string{"pl2"}) {
		t.Errorf("catalog playlist from 1: queue = %v", got)
	}
	if got := p.Queue()[0].Title; got != "Song pl2" {
		t.Errorf("title = %q, want the playlist's details kept", got)
	}
	if _, err := h.PlayTracks(ctx, ipc.PlayTracksParams{TrackIDs: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.QueueTracks(ctx, ipc.QueueTracksParams{TrackIDs: []string{"y"}}); err != nil {
		t.Fatal(err)
	}
	if got := queuedIDs(p); !slices.Equal(got, []string{"x", "y"}) {
		t.Errorf("queue = %v, want [x y]", got)
	}
}
