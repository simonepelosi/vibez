//go:build windows

package local

import (
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

type failingCallEngine struct {
	fakeEngine
	callErr map[string]error
}

func (e *failingCallEngine) call(method string, args ...any) (snapshot, error) {
	if err := e.callErr[method]; err != nil {
		return snapshot{}, err
	}
	return e.fakeEngine.call(method, args...)
}

func TestPlayerWindowsFullCoverage(t *testing.T) {
	// New() error (default openNativeEngine in nocgo) and success via seam.
	origOpen := openNativeEngineFn
	t.Cleanup(func() { openNativeEngineFn = origOpen })
	openNativeEngineFn = func(*Player) (engine, error) { return nil, errors.New("boom") }
	if _, err := New(nil); err == nil {
		t.Fatal("expected New error")
	}
	openNativeEngineFn = func(*Player) (engine, error) {
		return &fakeEngine{fail: map[string]string{}}, nil
	}
	pNew, err := New(nil)
	if err != nil {
		t.Fatalf("New(fake): %v", err)
	}
	_ = pNew.Close()

	// Exercise core controls, error branches, Queue/QueueIndex, SetPlaylist, SetShuffle, Stop, Seek, SetVolume.
	p, eng, tracks := newTestPlayer(t, "A", "B")
	if got := p.Queue(); len(got) != 2 || p.QueueIndex() != 0 {
		t.Fatalf("Queue=%d QueueIndex=%d", len(got), p.QueueIndex())
	}
	if err := p.SetPlaylist("pl1", 0); err == nil {
		t.Fatal("expected SetPlaylist error")
	}
	if err := p.SetQueue(nil); err == nil {
		t.Fatal("expected empty SetQueue error")
	}
	if err := p.AppendQueue(nil); err != nil {
		t.Fatalf("AppendQueue(nil): %v", err)
	}
	if err := p.AppendQueue([]string{"local:missing"}); err == nil {
		t.Fatal("expected unknown AppendQueue error")
	}

	// Pause/Stop when nothing is loaded are no-ops.
	if err := p.Pause(); err != nil {
		t.Fatalf("Pause idle: %v", err)
	}
	if err := p.Stop(); err != nil {
		t.Fatalf("Stop idle: %v", err)
	}
	// RemoveFromQueue when nothing is loaded (p.gen == 0).
	if err := p.RemoveFromQueue(0); err != nil {
		t.Fatalf("RemoveFromQueue idle: %v", err)
	}
	p.LoadTracks(tracks)

	// Negative seek and invalid volume bounds.
	if err := p.Seek(-time.Second); err == nil {
		t.Fatal("expected negative Seek error")
	}
	for _, v := range []float64{math.NaN(), -0.1, 1.5} {
		if err := p.SetVolume(v); err == nil {
			t.Fatalf("expected invalid volume error for %v", v)
		}
	}

	// SetShuffle on/off.
	if err := p.SetShuffle(true); err != nil {
		t.Fatal(err)
	}
	if err := p.SetShuffle(false); err != nil {
		t.Fatal(err)
	}

	// Start playback, then test Play (resume when loaded), Seek, Stop, SetVolume error.
	if err := p.Play(); err != nil {
		t.Fatal(err)
	}
	if err := p.Play(); err != nil {
		t.Fatalf("Play resume: %v", err)
	}
	if err := p.Seek(2 * time.Second); err != nil {
		t.Fatalf("Seek loaded: %v", err)
	}
	if err := p.Stop(); err != nil {
		t.Fatalf("Stop loaded: %v", err)
	}
	eng.fail["setVolume"] = "vol error"
	if err := p.SetVolume(0.5); err == nil {
		t.Fatal("expected SetVolume engine error")
	}
	delete(eng.fail, "setVolume")

	// Empty queue errors in Next/Previous/loadCurrent.
	if err := p.ClearQueue(); err != nil {
		t.Fatal(err)
	}
	if err := p.Next(); !errors.Is(err, errEmptyQueue) {
		t.Fatalf("Next empty = %v, want errEmptyQueue", err)
	}
	if err := p.Previous(); !errors.Is(err, errEmptyQueue) {
		t.Fatalf("Previous empty = %v, want errEmptyQueue", err)
	}
	p.cmdMu.Lock()
	err = p.loadCurrent(true, nil)
	p.cmdMu.Unlock()
	if !errors.Is(err, errEmptyQueue) {
		t.Fatalf("loadCurrent empty = %v, want errEmptyQueue", err)
	}

	// Error events (with Track != nil and Track == nil) and ignored events.
	p.LoadTracks(tracks)
	if err := p.SetQueue(ids(tracks...)); err != nil {
		t.Fatal(err)
	}
	sub := p.Subscribe()
	gen := eng.loadedGen()
	p.onEvent(eng.event("error", gen, 0))
	st := <-sub
	if st.Error == "" {
		t.Fatal("expected error broadcast from onEvent(error)")
	}
	// Error event with nil Track.
	p.mu.Lock()
	p.state.Track = nil
	p.mu.Unlock()
	p.onEvent(eng.event("error", gen, 0))
	st = <-sub
	if st.Error == "" {
		t.Fatal("expected error broadcast when Track is nil")
	}
	// Event with Gen == 0 is ignored.
	p.onEvent(snapshot{Gen: 0, Seq: 9999})
	// apply() with stale snapshot returns without broadcasting.
	p.apply(snapshot{Gen: 0})

	// applyEqualizer early return when !eqDirty.
	p.applyEqualizer()
	// applyEqualizer command error sends error.
	eng.fail["setEqualizer"] = "eq failed"
	p.mu.Lock()
	p.eq = nil
	p.eqDirty = true
	p.mu.Unlock()
	p.applyEqualizer()
	st = <-sub
	if st.Error == "" {
		t.Fatal("expected error broadcast from applyEqualizer")
	}
	delete(eng.fail, "setEqualizer")

	// advanceAfterEnd early return when already playing/wrong gen, and error path when load fails.
	p.advanceAfterEnd(gen + 99)
	eng.fail["load"] = "load failed on advance"
	p.mu.Lock()
	p.state.Playing = false
	p.state.Loading = false
	p.mu.Unlock()
	p.advanceAfterEnd(gen)
	gotAdvanceErr := false
	deadline := time.After(2 * time.Second)
	for !gotAdvanceErr {
		select {
		case st = <-sub:
			if st.Error != "" {
				gotAdvanceErr = true
			}
		case <-deadline:
			t.Fatal("expected error broadcast from advanceAfterEnd")
		}
	}
	delete(eng.fail, "load")

	// Engine call errors: load, command, unload, bad-path unload error, LoadTracks unload error, stalled().
	p2 := newPlayer()
	fe := &failingCallEngine{
		fakeEngine: fakeEngine{fail: map[string]string{}},
		callErr:    map[string]error{},
	}
	p2.eng = fe
	dir := t.TempDir()
	goodTracks := []provider.Track{
		{ID: "local:" + filepath.Join(dir, "ok.wav"), Title: "OK"},
		{ID: "local:relative.wav", Title: "Bad"},
	}
	p2.LoadTracks(goodTracks)
	if err := p2.SetQueue([]string{goodTracks[0].ID}); err != nil {
		t.Fatal(err)
	}
	// command() eng.call error calls stalled() while Playing == true (broadcasts), then stalled() again while !Playing (early return).
	fe.callErr["play"] = errors.New("ipc broken")
	if err := p2.Play(); err == nil {
		t.Fatal("expected Play eng.call error")
	}
	p2.stalled(p2.gen) // !Playing && !Loading early return
	delete(fe.callErr, "play")

	// unload() eng.call error via LoadTracks and via invalid path in loadCurrent.
	fe.callErr["unload"] = errors.New("unload broken")
	p2.LoadTracks(goodTracks) // hits p.sendError(err)
	if err := p2.SetQueue([]string{goodTracks[1].ID}); err == nil {
		t.Fatal("expected unload error on invalid path")
	}
	delete(fe.callErr, "unload")

	// loadCurrent() eng.call("load") error.
	fe.callErr["load"] = errors.New("load transport broken")
	if err := p2.SetQueue([]string{goodTracks[0].ID}); err == nil {
		t.Fatal("expected load transport error")
	}
	delete(fe.callErr, "load")
	_ = p2.Close()

	// Closed-player paths across every method.
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p.LoadTracks(tracks) // closed early return
	if err := p.Pause(); !errors.Is(err, errClosed) {
		t.Fatalf("Pause closed = %v", err)
	}
	if err := p.Stop(); !errors.Is(err, errClosed) {
		t.Fatalf("Stop closed = %v", err)
	}
	if err := p.Next(); !errors.Is(err, errClosed) {
		t.Fatalf("Next closed = %v", err)
	}
	if err := p.Previous(); !errors.Is(err, errClosed) {
		t.Fatalf("Previous closed = %v", err)
	}
	if err := p.Seek(time.Second); !errors.Is(err, errClosed) {
		t.Fatalf("Seek closed = %v", err)
	}
	if err := p.SetVolume(0.5); !errors.Is(err, errClosed) {
		t.Fatalf("SetVolume closed = %v", err)
	}
	if err := p.SetQueue(ids(tracks...)); !errors.Is(err, errClosed) {
		t.Fatalf("SetQueue closed = %v", err)
	}
	if err := p.AppendQueue(ids(tracks...)); !errors.Is(err, errClosed) {
		t.Fatalf("AppendQueue closed = %v", err)
	}
	if err := p.SetRepeat(player.RepeatModeAll); !errors.Is(err, errClosed) {
		t.Fatalf("SetRepeat closed = %v", err)
	}
	if err := p.SetShuffle(true); !errors.Is(err, errClosed) {
		t.Fatalf("SetShuffle closed = %v", err)
	}
	if err := p.SetEqualizer(nil); !errors.Is(err, errClosed) {
		t.Fatalf("SetEqualizer closed = %v", err)
	}
	if err := p.RemoveFromQueue(0); !errors.Is(err, errClosed) {
		t.Fatalf("RemoveFromQueue closed = %v", err)
	}
	if err := p.MoveInQueue(0, 1); !errors.Is(err, errClosed) {
		t.Fatalf("MoveInQueue closed = %v", err)
	}
	if err := p.ClearQueue(); !errors.Is(err, errClosed) {
		t.Fatalf("ClearQueue closed = %v", err)
	}
	p.cmdMu.Lock()
	err = p.loadCurrent(true, nil)
	p.cmdMu.Unlock()
	if !errors.Is(err, errClosed) {
		t.Fatalf("loadCurrent closed = %v", err)
	}
}
