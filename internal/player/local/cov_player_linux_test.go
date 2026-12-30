//go:build linux

package local

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

func TestLinuxPlayerFullMethodCoverage(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "1.wav")
	f2 := filepath.Join(dir, "2.wav")
	for _, f := range []string{f1, f2} {
		if err := os.WriteFile(f, []byte("RIFF"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	fg := &fakeGST{}
	p := newWithEngine(fg)
	defer func() { _ = p.Close() }()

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

	tracks := []provider.Track{
		{ID: "local:" + f1, Title: "One"},
		{ID: "local:" + f2, Title: "Two"},
	}
	p.LoadTracks(tracks)
	if len(p.Queue()) != 2 || p.QueueIndex() != 0 {
		t.Fatalf("Queue=%d idx=%d", len(p.Queue()), p.QueueIndex())
	}

	// Play starts from queue when nothing loaded
	_ = p.Play()
	// Play when already loaded resumes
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

	// SetShuffle & SetEqualizer
	_ = p.SetShuffle(true)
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
	_ = p.AppendQueue([]string{tracks[0].ID})

	// Next with RepeatModeAll wraps
	_ = p.SetRepeat(player.RepeatModeAll)
	_ = p.Next()

	// MoveInQueue branches
	_ = p.MoveInQueue(0, 1)
	_ = p.MoveInQueue(2, 0)
	_ = p.MoveInQueue(0, 2)

	// RemoveFromQueue before idx
	_ = p.SetPlaylist("", 1)
	_ = p.RemoveFromQueue(0)

	// ClearQueue and AppendQueue on empty
	_ = p.ClearQueue()
	_ = p.AppendQueue([]string{tracks[0].ID})

	// Wait briefly for pollState tick while playing
	time.Sleep(600 * time.Millisecond)
	_ = p.Pause()
	time.Sleep(50 * time.Millisecond)
	_ = p.Close()
	// Broadcast after close is a no-op
	p.broadcast(player.State{})
}
