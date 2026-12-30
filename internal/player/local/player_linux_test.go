//go:build linux

package local

import (
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

type fakeGST struct {
	mu      sync.Mutex
	uris    []string
	stopped int
	pos     time.Duration
}

func (f *fakeGST) PlayURI(u string) {
	f.mu.Lock()
	f.uris = append(f.uris, u)
	f.mu.Unlock()
}
func (f *fakeGST) Play()                   {}
func (f *fakeGST) Pause()                  {}
func (f *fakeGST) Seek(d time.Duration)    { f.mu.Lock(); f.pos = d; f.mu.Unlock() }
func (f *fakeGST) SetVolume(float64)       {}
func (f *fakeGST) SetEqualizer([]float64)  {}
func (f *fakeGST) Destroy()                {}
func (f *fakeGST) Position() time.Duration { f.mu.Lock(); defer f.mu.Unlock(); return f.pos }
func (f *fakeGST) Stop()                   { f.mu.Lock(); f.stopped++; f.mu.Unlock() }

// Position updates stop while paused, so Seek has to report the new one.
func TestLinuxSeekWhilePausedIsReported(t *testing.T) {
	f := filepath.Join(t.TempDir(), "a.flac")
	if err := os.WriteFile(f, []byte("fLaC"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := newWithEngine(&fakeGST{})
	defer func() { _ = p.Close() }()
	id := "local:" + f
	p.LoadTracks([]provider.Track{{ID: id, Title: "A"}})
	_ = p.SetQueue([]string{id})
	_ = p.Pause()
	states := p.Subscribe()
	wait := func(want time.Duration) {
		t.Helper()
		timeout := time.After(2 * time.Second)
		for {
			select {
			case s := <-states:
				if s.Position == want && !s.Playing {
					return
				}
			case <-timeout:
				t.Fatalf("no paused state at %v", want)
			}
		}
	}
	for _, tc := range []struct{ to, want time.Duration }{
		{10 * time.Second, 10 * time.Second},
		{30 * time.Second, 30 * time.Second},
		{-time.Second, 0},
	} {
		_ = p.Seek(tc.to)
		wait(tc.want)
	}

	// After the queue ends, Play starts the track over, so there is no
	// position to move.
	_ = p.Next()
	_ = p.Seek(20 * time.Second)
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.state.Position != 0 {
		t.Errorf("position after the end = %v, want 0", p.state.Position)
	}
}

func TestLinuxRemoveLastTrackResetsIndexAndNextDoesNotPanic(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "a.flac")
	f2 := filepath.Join(dir, "b.flac")
	for _, f := range []string{f1, f2} {
		if err := os.WriteFile(f, []byte("fLaC"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	fg := &fakeGST{}
	p := newWithEngine(fg)
	defer func() { _ = p.Close() }()

	tracks := []provider.Track{
		{ID: "local:" + f1, Title: "A"},
		{ID: "local:" + f2, Title: "B"},
	}
	p.LoadTracks(tracks)
	if err := p.SetRepeat(player.RepeatModeOne); err != nil {
		t.Fatal(err)
	}
	// Advance to last track (index 1) via SetPlaylist, then remove it.
	if err := p.SetPlaylist("", 1); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveFromQueue(1); err != nil {
		t.Fatal(err)
	}
	// RepeatModeOne Next() used to panic with index out of range [1] with length 1.
	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	st, _ := p.GetState()
	if st.Track == nil || st.Track.ID != tracks[0].ID {
		t.Fatalf("expected wrap/reset to first track, got %+v", st.Track)
	}
}

func TestLinuxShuffle(t *testing.T) {
	dir := t.TempDir()
	var tracks []provider.Track
	for _, id := range numberedIDs(12) {
		path := filepath.Join(dir, id+".flac")
		if err := os.WriteFile(path, []byte("fLaC"), 0o600); err != nil {
			t.Fatal(err)
		}
		tracks = append(tracks, provider.Track{ID: "local:" + path})
	}
	p := newWithEngine(&fakeGST{})
	defer func() { _ = p.Close() }()
	checkShuffle(t, p, tracks)
}

func TestLinuxAppendQueueConcurrentWithLoadTracks(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "a.flac")
	if err := os.WriteFile(f1, []byte("fLaC"), 0o600); err != nil {
		t.Fatal(err)
	}

	fg := &fakeGST{}
	p := newWithEngine(fg)
	defer func() { _ = p.Close() }()

	t1 := provider.Track{ID: "local:" + f1, Title: "A"}
	p.LoadTracks([]provider.Track{t1})

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 25 {
				_ = p.AppendQueue([]string{t1.ID})
				p.LoadTracks([]provider.Track{t1})
			}
		})
	}
	wg.Wait()
}

func TestLinuxPlayTrackRejectsNonRegularPaths(t *testing.T) {
	dir := t.TempDir()
	reg := filepath.Join(dir, "valid.wav")
	if err := os.WriteFile(reg, []byte("RIFF"), 0o600); err != nil {
		t.Fatal(err)
	}

	fg := &fakeGST{}
	p := newWithEngine(fg)
	defer func() { _ = p.Close() }()

	bad := []provider.Track{
		{ID: "local:" + dir, Title: "dir"},
		{ID: "local:relative/path.wav", Title: "rel"},
		{ID: "local:" + reg + "\x00bad", Title: "nul"},
		{ID: "other:" + reg, Title: "scheme"},
	}
	p.LoadTracks(bad)
	for i := range bad {
		if err := p.SetPlaylist("", i); err != nil {
			t.Fatal(err)
		}
		st, _ := p.GetState()
		if st.Error == "" {
			t.Fatalf("expected error for bad track %+v", bad[i])
		}
	}

	fg.mu.Lock()
	gotBad := len(fg.uris)
	fg.mu.Unlock()
	if gotBad != 0 {
		t.Fatalf("expected 0 PlayURI calls for bad paths, got %d", gotBad)
	}

	p.LoadTracks([]provider.Track{{ID: "local:" + reg, Title: "ok"}})
	if err := p.SetPlaylist("", 0); err != nil {
		t.Fatal(err)
	}
	fg.mu.Lock()
	gotGood := len(fg.uris)
	fg.mu.Unlock()
	if gotGood != 1 {
		t.Fatalf("expected 1 PlayURI call for regular file, got %d", gotGood)
	}
}

func TestLinuxCloseClosesSubscriptions(t *testing.T) {
	p := newWithEngine(&fakeGST{})
	ch := p.Subscribe()
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("expected subscription channel to close on Player.Close")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for closed subscription channel")
	}
}

func TestLinuxVolumeIsReported(t *testing.T) {
	p := newWithEngine(&fakeGST{})
	defer func() { _ = p.Close() }()
	if st, _ := p.GetState(); st.Volume != 1 {
		t.Errorf("starting volume = %v, want 1", st.Volume)
	}
	states := p.Subscribe()
	for _, tc := range []struct{ set, want float64 }{
		{0.65, 0.65}, {0, 0}, {-1, 0}, {2, 1}, {math.NaN(), 0},
	} {
		if err := p.SetVolume(tc.set); err != nil {
			t.Fatal(err)
		}
		select {
		case st := <-states:
			if st.Volume != tc.want {
				t.Errorf("SetVolume(%v) sent %v, want %v", tc.set, st.Volume, tc.want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("SetVolume(%v) sent no state", tc.set)
		}
		if st, _ := p.GetState(); st.Volume != tc.want {
			t.Errorf("after SetVolume(%v) state = %v, want %v", tc.set, st.Volume, tc.want)
		}
	}
}

func TestLinuxModeChangesReportTheLivePosition(t *testing.T) {
	fg := &fakeGST{pos: 42 * time.Second} // as after seeking while paused
	p := newWithEngine(fg)
	defer func() { _ = p.Close() }()
	states := p.Subscribe()
	for name, change := range map[string]func() error{
		"shuffle": func() error { return p.SetShuffle(true) },
		"repeat":  func() error { return p.SetRepeat(player.RepeatModeAll) },
	} {
		_ = change()
		select {
		case s := <-states:
			if s.Position != fg.pos {
				t.Errorf("%s sent position %v, want %v", name, s.Position, fg.pos)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s sent no state", name)
		}
	}
}
