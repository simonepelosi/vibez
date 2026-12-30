//go:build linux

package local

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

type fakeGSTFull struct {
	fakeGST
	onEOS   func()
	onError func(error)
	posHook func()
}

func (f *fakeGSTFull) OnEOS(fn func())        { f.onEOS = fn }
func (f *fakeGSTFull) OnError(fn func(error)) { f.onError = fn }
func (f *fakeGSTFull) Position() time.Duration {
	if f.posHook != nil {
		f.posHook()
	}
	return f.fakeGST.Position()
}

func TestLinuxPlayerFullMethodCoverage(t *testing.T) {
	t.Setenv("VIBEZ_NULL_AUDIO", "1")
	origNew := newGSTEngine
	origPoll := linuxPollInterval
	t.Cleanup(func() {
		newGSTEngine = origNew
		linuxPollInterval = origPoll
	})
	linuxPollInterval = 5 * time.Millisecond

	// Real New() with VIBEZ_NULL_AUDIO=1 (covers default newGSTEngine closure & real gst.New).
	if realP, err := New(nil); err == nil {
		_ = realP.Close()
	}

	// New() error path.
	newGSTEngine = func() (gstPlayerEngine, error) {
		return nil, errors.New("gst init failed")
	}
	if _, err := New(nil); err == nil {
		t.Fatal("expected New error")
	}

	// New() success with fakeGSTFull to exercise OnEOS and OnError callbacks.
	fg := &fakeGSTFull{}
	newGSTEngine = func() (gstPlayerEngine, error) { return fg, nil }
	p, err := New(nil)
	if err != nil {
		t.Fatalf("New(fake): %v", err)
	}
	defer func() { _ = p.Close() }()

	// signalPoll with nil pollWakeCh.
	(&Player{}).signalPoll()

	// Empty queue no-ops
	_ = p.Next()
	_ = p.Previous()
	_ = p.SetQueue(nil)
	_ = p.SetQueue([]string{"unknown"})
	_ = p.SetPlaylist("", 0)
	_ = p.AppendQueue([]string{"unknown"})
	if p.QueueIndex() != -1 {
		t.Fatalf("QueueIndex empty = %d, want -1", p.QueueIndex())
	}

	dir := t.TempDir()
	f1 := filepath.Join(dir, "1.wav")
	f2 := filepath.Join(dir, "2.wav")
	for _, f := range []string{f1, f2} {
		if err := os.WriteFile(f, []byte("RIFF"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	tracks := []provider.Track{
		{ID: "local:" + f1, Title: "One"},
		{ID: "local:" + f2, Title: "Two"},
	}
	p.LoadTracks(tracks)
	if len(p.Queue()) != 2 || p.QueueIndex() != 0 {
		t.Fatalf("Queue=%d idx=%d", len(p.Queue()), p.QueueIndex())
	}

	// Exercise OnError and OnEOS callbacks wired in New().
	if fg.onError != nil {
		fg.onError(errors.New("pipeline boom"))
	}
	if fg.onEOS != nil {
		fg.onEOS()
	}

	// Next advances to second track.
	_ = p.Next()

	// Play starts from queue when nothing loaded; Play resumes when loaded.
	_ = p.Play()
	_ = p.Play()
	_ = p.Pause()
	_ = p.Stop()
	_ = p.Seek(5 * time.Second)

	// SetAudioBitrate valid & invalid
	if err := p.SetAudioBitrate(999); err == nil {
		t.Fatal("expected invalid bitrate error")
	}
	if err := p.SetAudioBitrate(256); err != player.ErrAudioBitrateSavedPreferenceOnly {
		t.Fatalf("SetAudioBitrate(256) = %v", err)
	}

	// SetShuffle (on and off so non-shuffle Previous wrap is also exercised) & SetEqualizer
	_ = p.SetShuffle(true)
	_ = p.SetShuffle(false)
	_ = p.SetEqualizer([]player.EQBand{{Frequency: 60, Gain: 2}})

	// SetQueue & SetPlaylist out-of-range fallback
	_ = p.SetQueue([]string{tracks[0].ID, tracks[1].ID})
	_ = p.SetPlaylist("", 99)

	// Previous when pos > 3s seeks to 0
	fg.mu.Lock()
	fg.pos = 5 * time.Second
	fg.mu.Unlock()
	_ = p.Previous()

	// Previous when pos <= 3s wraps from 0 to last and decrements
	fg.mu.Lock()
	fg.pos = 0
	fg.mu.Unlock()
	_ = p.Previous()
	_ = p.Previous()

	// Next with RepeatModeOff reaches end, then Play restarts, AppendQueue after end starts
	_ = p.SetRepeat(player.RepeatModeOff)
	_ = p.Next()
	_ = p.Next() // ended
	_ = p.Play() // restart after ended
	_ = p.Next()
	_ = p.Next() // ended again
	_ = p.AppendQueue([]string{tracks[0].ID})

	// Next with RepeatModeAll wraps
	_ = p.SetRepeat(player.RepeatModeAll)
	_ = p.Next()

	// MoveInQueue branches
	_ = p.MoveInQueue(0, 1)
	_ = p.MoveInQueue(2, 0)
	_ = p.MoveInQueue(0, 2)

	// RemoveFromQueue before cur, then remove current with successor (then Play with Track==nil & !ended).
	_ = p.SetPlaylist("", 1)
	_ = p.RemoveFromQueue(0)
	_ = p.RemoveFromQueue(0)
	_ = p.Play()
	_ = p.SetQueue([]string{tracks[0].ID, tracks[1].ID})

	// Previous when queue is emptied between RLock and Lock
	fg.posHook = func() {
		fg.posHook = nil
		p.mu.Lock()
		p.q.clear()
		p.mu.Unlock()
	}
	_ = p.Previous()

	// ClearQueue and AppendQueue on empty
	_ = p.ClearQueue()
	_ = p.AppendQueue([]string{tracks[0].ID})

	// Wait for pollState ticks while playing, then clear Playing without waking pollWakeCh to hit !playing tick branch.
	time.Sleep(25 * time.Millisecond)
	p.mu.Lock()
	p.state.Playing = false
	p.mu.Unlock()
	time.Sleep(25 * time.Millisecond)

	_ = p.Close()
	// Broadcast after close is a no-op
	p.broadcast(player.State{})
}
