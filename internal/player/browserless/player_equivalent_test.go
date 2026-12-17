package browserless

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/player/browserless/license"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/provider/apple"
)

// equivalentRig serves webPlayback (every song unavailable) and the catalog
// equivalents lookup from one server, recording what the player asked for.
type equivalentRig struct {
	mu          sync.Mutex
	played      []string
	equivalents int
}

func (r *equivalentRig) player(t *testing.T, track provider.Track) (*Player, <-chan struct{}) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.URL.Path == "/me/library/songs/i.lib" {
			_, _ = w.Write([]byte(`{"data":[{"id":"i.lib","attributes":{"durationInMillis":200000,"playParams":{"id":"i.lib","catalogId":"old"}}}]}`))
			return
		}
		if req.URL.Path == "/catalog/us/songs" {
			r.mu.Lock()
			r.equivalents++
			r.mu.Unlock()
			_, _ = w.Write([]byte(`{"data":[{"id":"new","attributes":{"durationInMillis":200000,"playParams":{"id":"new","kind":"song"}}}]}`))
			return
		}
		var body struct {
			SalableAdamID string `json:"salableAdamId"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		r.mu.Lock()
		r.played = append(r.played, body.SalableAdamID)
		r.mu.Unlock()
		_, _ = w.Write([]byte(`{"songList":[]}`))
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

	p := &Player{
		cfg:       cfg,
		provider:  prov,
		licClient: lic,
		streamer:  streamer,
		sink:      noopSink{},
		queue:     []provider.Track{track},
	}
	t.Cleanup(func() { _ = p.Close() })
	sub := p.Subscribe()
	skipped := make(chan struct{})
	go func() {
		for st := range sub {
			if st.SkippedID == track.ID {
				close(skipped)
				return
			}
		}
	}()
	return p, skipped
}

func waitSkipped(t *testing.T, skipped <-chan struct{}) {
	t.Helper()
	select {
	case <-skipped:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the skip")
	}
}

// A library song whose catalog ID Apple withdrew is retried under the current
// catalog song before it is skipped (#297).
func TestPlayTrack_RetriesWithdrawnLibrarySongUnderEquivalent(t *testing.T) {
	rig := &equivalentRig{}
	track := provider.Track{ID: "i.lib", CatalogID: "old", Title: "Abacab", Duration: 200 * time.Second}
	p, skipped := rig.player(t, track)
	p.playTrack(track)
	waitSkipped(t, skipped)

	rig.mu.Lock()
	defer rig.mu.Unlock()
	if !slices.Equal(rig.played, []string{"old", "new"}) {
		t.Errorf("webPlayback asked for %v, want [old new]", rig.played)
	}
	if _, ok := p.equivIDs.Load("old"); ok {
		t.Error("a replacement that also failed must not be remembered")
	}
}

// A catalog track has no library copy to stand in for, so it is skipped
// without a lookup.
func TestPlayTrack_CatalogSongSkipsWithoutEquivalentLookup(t *testing.T) {
	rig := &equivalentRig{}
	track := provider.Track{ID: "old", CatalogID: "old", Title: "Abacab", Duration: 200 * time.Second}
	p, skipped := rig.player(t, track)
	p.playTrack(track)
	waitSkipped(t, skipped)

	rig.mu.Lock()
	defer rig.mu.Unlock()
	if rig.equivalents != 0 || !slices.Equal(rig.played, []string{"old"}) {
		t.Errorf("equivalents lookups = %d, webPlayback = %v; want 0 and [old]", rig.equivalents, rig.played)
	}
}

// Search queues a library song by ID alone, with no length; the stale catalog
// ID is resolved from the library and the library copy's length still guards
// the replacement.
func TestPlayTrack_RetriesWithdrawnSongQueuedByLibraryID(t *testing.T) {
	rig := &equivalentRig{}
	track := provider.Track{ID: "i.lib", CatalogID: "i.lib"}
	p, skipped := rig.player(t, track)
	p.playTrack(track)
	waitSkipped(t, skipped)

	rig.mu.Lock()
	defer rig.mu.Unlock()
	if !slices.Equal(rig.played, []string{"old", "new"}) {
		t.Errorf("webPlayback asked for %v, want [old new]", rig.played)
	}
}

// A track queued by ID alone gets its metadata from the replacement song.
func TestBackfillEquivalent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/catalog/us/songs" || req.URL.Query().Get("ids") != "new" {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"new","attributes":{"name":"Abacab","artistName":"Genesis","durationInMillis":418000}}]}`))
	}))
	t.Cleanup(srv.Close)
	prov := apple.New(&config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user", StoreFront: "us"}) //nolint:gosec // G101: test credentials
	prov.SetBaseURL(srv.URL)
	ctx := t.Context()

	got := backfillEquivalent(ctx, prov, provider.Track{ID: "i.lib", CatalogID: "old"}, "new")
	if got.ID != "i.lib" || got.CatalogID != "new" || got.Title != "Abacab" || got.Artist != "Genesis" {
		t.Errorf("bare track = %+v; want i.lib/new Genesis - Abacab", got)
	}
	got = backfillEquivalent(ctx, prov, provider.Track{ID: "i.lib", CatalogID: "old", Title: "Kept"}, "new")
	if got.Title != "Kept" || got.CatalogID != "new" {
		t.Errorf("titled track = %+v; want its own title kept, CatalogID new", got)
	}
}
