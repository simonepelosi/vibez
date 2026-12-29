package browserless

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/player"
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

// A working replacement is cached for subsequent plays and cleared on re-login
// (in case the user switches accounts or storefronts).
func TestPrepareTrackWith_CachesWorkingReplacementAndClearsOnReset(t *testing.T) {
	var lookups int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/catalog/us/songs" {
			http.NotFound(w, req)
			return
		}
		lookups++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"new","attributes":{"durationInMillis":200000,"contentRating":"explicit","playParams":{"id":"new","kind":"song"}}}]}`))
	}))
	t.Cleanup(srv.Close)

	prov := apple.New(&config.Config{AppleDeveloperToken: "dev", AppleUserToken: "user", StoreFront: "us"}) //nolint:gosec // G101: test credentials
	prov.SetBaseURL(srv.URL)

	var prepared []string
	prepareFn := func(_ context.Context, id string) (string, time.Duration, error) {
		prepared = append(prepared, id)
		if id == "old" {
			return "", 0, fmt.Errorf("fetch playback info: %w (song old)", license.ErrTrackUnavailable)
		}
		return "http://127.0.0.1/stream/" + id + ".aac", 200 * time.Second, nil
	}

	p := &Player{}
	track := provider.Track{ID: "i.lib", CatalogID: "old", Title: "Abacab", Duration: 200 * time.Second, ContentRating: "explicit"}
	ctx := t.Context()

	// First play resolves "old" -> "new" and caches the working replacement.
	gotID, gotURL, gotDur, err := p.prepareTrackWith(ctx, prov, prepareFn, track, "old")
	if err != nil || gotID != "new" || gotURL != "http://127.0.0.1/stream/new.aac" || gotDur != 200*time.Second {
		t.Fatalf("first prepare = (%q, %q, %v, %v); want (new, stream/new.aac, 200s, nil)", gotID, gotURL, gotDur, err)
	}
	if !slices.Equal(prepared, []string{"old", "new"}) || lookups != 1 {
		t.Fatalf("first play: prepared=%v lookups=%d; want [old new] and 1", prepared, lookups)
	}

	// Second play goes straight to "new" with no dead webPlayback call and no lookup.
	gotID, _, _, err = p.prepareTrackWith(ctx, prov, prepareFn, track, "old")
	if err != nil || gotID != "new" {
		t.Fatalf("second prepare = (%q, %v); want (new, nil)", gotID, err)
	}
	if !slices.Equal(prepared, []string{"old", "new", "new"}) || lookups != 1 {
		t.Fatalf("second play: prepared=%v lookups=%d; want [old new new] and 1", prepared, lookups)
	}

	// Re-login resets session state and drops storefront-specific cached equivalents.
	p.ResetSessionExpired()
	if _, ok := p.equivIDs.Load("old"); ok {
		t.Fatal("ResetSessionExpired must clear cached equivIDs")
	}
	gotID, _, _, err = p.prepareTrackWith(ctx, prov, prepareFn, track, "old")
	if err != nil || gotID != "new" {
		t.Fatalf("post-reset prepare = (%q, %v); want (new, nil)", gotID, err)
	}
	if lookups != 2 {
		t.Fatalf("post-reset lookups = %d, want 2", lookups)
	}
}

func TestEquivIDCache_BoundedGrowthAndReset(t *testing.T) {
	p := &Player{}
	for i := range maxEquivIDCache + 200 {
		p.storeEquivID(fmt.Sprintf("old-%d", i), fmt.Sprintf("new-%d", i))
	}
	var count int
	p.equivIDs.Range(func(_, _ any) bool {
		count++
		return true
	})
	if count > maxEquivIDCache {
		t.Fatalf("equivIDs entry count = %d, exceeds cap %d", count, maxEquivIDCache)
	}
	latestOld := fmt.Sprintf("old-%d", maxEquivIDCache+199)
	latestNew := fmt.Sprintf("new-%d", maxEquivIDCache+199)
	if v, ok := p.equivIDs.Load(latestOld); !ok || v != latestNew {
		t.Fatalf("latest equivID missing after cap reset: got (%v, %v), want %q", v, ok, latestNew)
	}
	p.ResetSessionExpired()
	if got := p.equivIDCount.Load(); got != 0 {
		t.Fatalf("equivIDCount after ResetSessionExpired = %d, want 0", got)
	}
}

func TestUnavailableStopsAfterOnePass(t *testing.T) {
	for _, tc := range []struct {
		name    string
		repeat  int
		shuffle bool
		start   int
		want    []string
	}{
		{"repeat one", player.RepeatModeOne, false, 0, []string{"123", "456"}},
		{"repeat all wraps", player.RepeatModeAll, false, 1, []string{"456", "123"}},
		{"shuffle repeat all", player.RepeatModeAll, true, 0, []string{"123", "456"}},
		{"no repeat", player.RepeatModeOff, false, 1, []string{"456"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &equivalentRig{}
			p, _ := r.player(t, provider.Track{ID: "123"})
			p.queue = append(p.queue, provider.Track{ID: "456"})
			p.idx = tc.start
			p.state.RepeatMode = tc.repeat
			p.state.ShuffleMode = tc.shuffle
			p.playTrack(p.queue[p.idx])
			done := make(chan struct{})
			go func() { p.bgWg.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("unavailable queue kept retrying")
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			if !slices.Equal(r.played, tc.want) {
				t.Fatalf("played %v, want %v", r.played, tc.want)
			}
			if !p.ended || p.state.Loading || p.state.Playing || p.state.RepeatMode != tc.repeat {
				t.Fatal("expected stopped queue with repeat preserved")
			}
		})
	}
}

// Shuffle turned on partway through a chain of skips clears the played set,
// so the picker must not land on a track that already failed and stop early.
func TestUnavailableShuffleSkipsEarlierFailures(t *testing.T) {
	for range 50 {
		p := &Player{queue: []provider.Track{{ID: "A"}, {ID: "B"}, {ID: "C"}}, idx: 1}
		p.state.ShuffleMode = true
		got, ok := p.afterUnavailableLocked(map[string]bool{"A": true, "B": true})
		if !ok || got.ID != "C" || p.idx != 2 {
			t.Fatalf("afterUnavailableLocked = (%q, %v), idx %d; want C at 2", got.ID, ok, p.idx)
		}
	}
}

func TestUnavailableShuffleClearsPickWhenAllFail(t *testing.T) {
	p := &Player{queue: []provider.Track{{ID: "A"}, {ID: "B"}}, idx: 1}
	p.state.ShuffleMode = true
	p.state.RepeatMode = player.RepeatModeAll
	if got, ok := p.afterUnavailableLocked(map[string]bool{"A": true, "B": true}); ok {
		t.Fatalf("afterUnavailableLocked picked %q from an all-failed queue", got.ID)
	}
	if p.shuffleNextID != "" || p.shuffleNewPass {
		t.Fatalf("stale shuffle pick: shuffleNextID=%q shuffleNewPass=%v", p.shuffleNextID, p.shuffleNewPass)
	}
}
