//go:build darwin && cgo

package local

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/audioquality"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

func disableDarwinAudioStart(t *testing.T) {
	t.Helper()
	orig := darwinStart
	t.Cleanup(func() { darwinStart = orig })
	darwinStart = func(*darwinAudioState) {}
}

func makeSilentTracks(t *testing.T, names ...string) ([]provider.Track, []string) {
	t.Helper()
	dir := t.TempDir()
	tracks := make([]provider.Track, len(names))
	ids := make([]string, len(names))
	for i, name := range names {
		path := filepath.Join(dir, name+".wav")
		writeSilentWAV(t, path)
		id := "local:" + path
		tracks[i] = provider.Track{ID: id, Title: name}
		ids[i] = id
	}
	return tracks, ids
}

func TestDarwinAudioRefAndSignalHelpers(t *testing.T) {
	var zeroRef audioRef
	if zeroRef.acquire() {
		t.Fatal("acquire on zero-ref audioRef returned true, want false")
	}

	// signalPoll with nil channel and with already-full channel.
	var bare Player
	bare.signalPoll()
	bare.pollWakeCh = make(chan struct{}, 1)
	bare.signalPoll()
	bare.signalPoll() // hits default branch

	// broadcast after closed is a no-op.
	bare.closed = true
	bare.broadcast(player.State{Playing: true})
}

func TestDarwinClampSeekFrame(t *testing.T) {
	if got := clampSeekFrame(math.NaN()); got != 0 {
		t.Errorf("clampSeekFrame(NaN) = %d, want 0", got)
	}
	if got := clampSeekFrame(-42.5); got != 0 {
		t.Errorf("clampSeekFrame(-42.5) = %d, want 0", got)
	}
	if got := clampSeekFrame(math.Inf(-1)); got != 0 {
		t.Errorf("clampSeekFrame(-Inf) = %d, want 0", got)
	}
	if got := clampSeekFrame(math.Inf(1)); got != math.MaxInt64 {
		t.Errorf("clampSeekFrame(+Inf) = %d, want MaxInt64", got)
	}
	if got := clampSeekFrame(1e20); got != math.MaxInt64 {
		t.Errorf("clampSeekFrame(1e20) = %d, want MaxInt64", got)
	}
	if got := clampSeekFrame(44100.0); got != 44100 {
		t.Errorf("clampSeekFrame(44100.0) = %d, want 44100", got)
	}
}

func TestDarwinPlaybackControlsAndQueueOperations(t *testing.T) {
	disableDarwinAudioStart(t)

	tracks, ids := makeSilentTracks(t, "a", "b", "c")
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	// Empty queue edge cases.
	if got := p.QueueIndex(); got != -1 {
		t.Fatalf("empty QueueIndex() = %d, want -1", got)
	}
	if err := p.SetQueue(nil); err != nil {
		t.Fatal(err)
	}
	if err := p.SetQueue([]string{"local:/nonexistent"}); err != nil {
		t.Fatal(err)
	}
	if err := p.SetPlaylist("p.empty", 0); err != nil {
		t.Fatal(err)
	}
	if err := p.AppendQueue([]string{"local:/nonexistent"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	if err := p.Previous(); err != nil {
		t.Fatal(err)
	}
	if err := p.ClearQueue(); err != nil {
		t.Fatal(err)
	}

	// Audio bitrate validation.
	if err := p.SetAudioBitrate(128); err == nil {
		t.Fatal("SetAudioBitrate(128) = nil, want validation error")
	}
	if err := p.SetAudioBitrate(audioquality.HighKbps); !errors.Is(err, player.ErrAudioBitrateSavedPreferenceOnly) {
		t.Fatalf("SetAudioBitrate(HighKbps) = %v, want ErrAudioBitrateSavedPreferenceOnly", err)
	}

	// Shuffle mode (toggle on and back off so subsequent deterministic order checks stay non-shuffled).
	if err := p.SetShuffle(true); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.GetState(); !st.ShuffleMode {
		t.Fatal("expected ShuffleMode = true")
	}
	if err := p.SetShuffle(false); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.GetState(); st.ShuffleMode {
		t.Fatal("expected ShuffleMode = false")
	}

	// Volume muted.
	if err := p.SetVolume(0); err != nil {
		t.Fatal(err)
	}

	// Equalizer before any audio ref exists (clamped high/low + finite + non-finite).
	if err := p.SetEqualizer([]player.EQBand{
		{Frequency: 31, Gain: 30},
		{Frequency: 62, Gain: -30},
		{Frequency: 125, Gain: 3.5},
		{Frequency: 250, Gain: math.NaN()},
		{Frequency: 500, Gain: math.Inf(1)},
	}); err != nil {
		t.Fatal(err)
	}

	p.LoadTracks(tracks)
	if got := p.QueueIndex(); got != 0 {
		t.Fatalf("QueueIndex() after LoadTracks = %d, want 0", got)
	}

	// Play when audio == nil starts from queue.
	if err := p.Play(); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.GetState(); !st.Playing || st.Track == nil || st.Track.ID != ids[0] {
		t.Fatalf("Play() with nil audio gave state %+v", st)
	}

	// Equalizer while audio != nil (non-empty and empty).
	if err := p.SetEqualizer([]player.EQBand{{Frequency: 31, Gain: 6}, {Frequency: 62, Gain: -6}}); err != nil {
		t.Fatal(err)
	}
	if err := p.SetEqualizer(nil); err != nil {
		t.Fatal(err)
	}

	// Resume, Pause, Stop, Seek with huge sampleRate clamping.
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	if err := p.Play(); err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.sampleRate = 1e10
	p.mu.Unlock()
	if err := p.Seek(time.Duration(math.MaxInt64)); err != nil {
		t.Fatal(err)
	}

	// SetPlaylist valid and out-of-range indices.
	if err := p.SetPlaylist("p.1", 1); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueIndex(); got != 1 {
		t.Fatalf("QueueIndex() after SetPlaylist(1) = %d, want 1", got)
	}
	if err := p.SetPlaylist("p.1", 99); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueIndex(); got != 0 {
		t.Fatalf("QueueIndex() after SetPlaylist(99) = %d, want 0", got)
	}

	// Previous when position > 3s seeks to 0 instead of changing track.
	if err := p.Seek(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := p.Previous(); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.GetState(); st.Position != 0 || p.QueueIndex() != 0 {
		t.Fatalf("Previous() >3s gave pos=%v idx=%d", st.Position, p.QueueIndex())
	}

	// Previous at idx 0 wraps to last track; Previous at idx > 0 decrements.
	if err := p.Previous(); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueIndex(); got != 2 {
		t.Fatalf("Previous() wrap gave idx=%d, want 2", got)
	}
	if err := p.Previous(); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueIndex(); got != 1 {
		t.Fatalf("Previous() decrement gave idx=%d, want 1", got)
	}

	// RemoveFromQueue with idx < cur decrements cur; removing current with successor keeps playing index valid.
	if err := p.RemoveFromQueue(0); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueIndex(); got != 0 {
		t.Fatalf("QueueIndex() after removing index before current = %d, want 0", got)
	}
	if err := p.RemoveFromQueue(0); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueIndex(); got != 0 {
		t.Fatalf("QueueIndex() after removing current with successor = %d, want 0", got)
	}

	// Next with RepeatModeOne replays the current track.
	if err := p.SetRepeat(player.RepeatModeOne); err != nil {
		t.Fatal(err)
	}
	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueIndex(); got != 0 {
		t.Fatalf("Next() with RepeatModeOne gave %d, want 0", got)
	}

	// Next with RepeatModeOff at end of queue marks ended.
	if err := p.SetQueue([]string{ids[0]}); err != nil {
		t.Fatal(err)
	}
	if err := p.SetRepeat(player.RepeatModeOff); err != nil {
		t.Fatal(err)
	}
	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.GetState(); st.Playing {
		t.Fatal("expected Playing = false after RepeatModeOff end of queue")
	}

	// Play after ended restarts from index 0.
	if err := p.Play(); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.GetState(); !st.Playing {
		t.Fatal("expected Playing = true after Play() on ended queue")
	}

	// End queue again, then AppendQueue starts the newly appended track (wasEnded).
	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	if err := p.AppendQueue([]string{ids[1]}); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueIndex(); got != 1 {
		t.Fatalf("QueueIndex() after AppendQueue(wasEnded) = %d, want 1", got)
	}

	// ClearQueue releases active audio and empties queue; AppendQueue(wasEmpty) plays again.
	if err := p.ClearQueue(); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueIndex(); got != -1 {
		t.Fatalf("QueueIndex() after ClearQueue = %d, want -1", got)
	}
	if err := p.AppendQueue([]string{ids[2]}); err != nil {
		t.Fatal(err)
	}
	if got := p.QueueIndex(); got != 0 {
		t.Fatalf("QueueIndex() after AppendQueue(wasEmpty) = %d, want 0", got)
	}
}

func TestDarwinPlayTrackEdgeCases(t *testing.T) {
	disableDarwinAudioStart(t)

	tracks, ids := makeSilentTracks(t, "t1", "t2")
	corruptPath := filepath.Join(t.TempDir(), "corrupt.wav")
	if err := os.WriteFile(corruptPath, []byte("not-a-valid-audio-file"), 0o600); err != nil {
		t.Fatal(err)
	}

	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	// Invalid track ID (missing prefix and empty path).
	for _, badID := range []string{"other:/tmp/a.wav", "local:"} {
		p.LoadTracks([]provider.Track{{ID: badID}})
		if err := p.SetQueue([]string{badID}); err != nil {
			t.Fatal(err)
		}
		if st, _ := p.GetState(); st.Error == "" {
			t.Fatalf("expected error for invalid track ID %q", badID)
		}
	}

	// Corrupt regular file triggers darwinOpen returning nil.
	corruptID := "local:" + corruptPath
	p.LoadTracks([]provider.Track{{ID: corruptID}})
	if err := p.SetQueue([]string{corruptID}); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.GetState(); st.Error == "" {
		t.Fatal("expected error for corrupt audio file")
	}

	// Start a valid track so p.audio != nil, then trigger VerifyRegularAudioPath error to release old.
	p.LoadTracks(tracks)
	if err := p.SetQueue([]string{ids[0]}); err != nil {
		t.Fatal(err)
	}
	missingID := "local:" + filepath.Join(t.TempDir(), "missing.wav")
	p.LoadTracks([]provider.Track{{ID: missingID}})
	if err := p.SetQueue([]string{missingID}); err != nil {
		t.Fatal(err)
	}
	if st, _ := p.GetState(); st.Error == "" || st.Track != nil {
		t.Fatalf("expected error and nil track after path check failure, got %+v", st)
	}

	// Invalid sampleRate returned by darwinGetSampleRate falls back to 44100.0.
	t.Run("invalid sample rate fallback", func(t *testing.T) {
		origRate := darwinGetSampleRate
		t.Cleanup(func() { darwinGetSampleRate = origRate })
		darwinGetSampleRate = func(*darwinAudioState) float64 { return 0 }

		p.LoadTracks(tracks)
		if err := p.SetQueue([]string{ids[0]}); err != nil {
			t.Fatal(err)
		}
		p.mu.RLock()
		gotSR := p.sampleRate
		p.mu.RUnlock()
		if gotSR != 44100.0 {
			t.Fatalf("sampleRate = %v, want 44100.0", gotSR)
		}
	})

	// queueVolume when no audio ref is active returns -1.
	if got := (&Player{}).queueVolume(); got != -1 {
		t.Fatalf("empty queueVolume() = %v, want -1", got)
	}

	// Ref released before acquire inside playTrackLocked (via old.release hook).
	t.Run("ref acquire fails during swap", func(t *testing.T) {
		p.LoadTracks(tracks)
		if err := p.SetQueue([]string{ids[0]}); err != nil {
			t.Fatal(err)
		}

		origDestroy := darwinDestroy
		t.Cleanup(func() { darwinDestroy = origDestroy })
		var fired atomic.Bool
		darwinDestroy = func(s *darwinAudioState) {
			origDestroy(s)
			if fired.CompareAndSwap(false, true) {
				p.mu.Lock()
				cur := p.audio
				p.audio = nil
				p.mu.Unlock()
				if cur != nil {
					cur.release()
				}
			}
		}

		if err := p.SetQueue([]string{ids[1]}); err != nil {
			t.Fatal(err)
		}
	})

	// Player closed concurrently while darwinOpen is running.
	t.Run("closed during open", func(t *testing.T) {
		p2, err := New(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = p2.Close() }()

		origOpen := darwinOpen
		t.Cleanup(func() { darwinOpen = origOpen })
		darwinOpen = func(path string) *darwinAudioState {
			raw := origOpen(path)
			p2.mu.Lock()
			p2.closed = true
			p2.mu.Unlock()
			return raw
		}

		p2.LoadTracks(tracks)
		if err := p2.SetQueue([]string{ids[0]}); err != nil {
			t.Fatal(err)
		}
		// Calling playTrackLocked after closed hits the early closed check.
		p2.cmdMu.Lock()
		p2.playTrackLocked(tracks[0])
		p2.cmdMu.Unlock()
	})
}

func TestDarwinPollStateAndGetStatePlaybackTime(t *testing.T) {
	disableDarwinAudioStart(t)

	origInterval := darwinPollInterval
	t.Cleanup(func() { darwinPollInterval = origInterval })
	darwinPollInterval = 2 * time.Millisecond

	var secsBits atomic.Uint64
	secsBits.Store(math.Float64bits(1.25))
	negSeen := make(chan struct{}, 1)

	origTime := darwinGetPlaybackTime
	t.Cleanup(func() { darwinGetPlaybackTime = origTime })
	darwinGetPlaybackTime = func(*darwinAudioState) float64 {
		v := math.Float64frombits(secsBits.Load())
		if v < 0 {
			select {
			case negSeen <- struct{}{}:
			default:
			}
		}
		return v
	}

	tracks, ids := makeSilentTracks(t, "poll")
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	sub := p.Subscribe()
	p.LoadTracks(tracks)
	if err := p.SetQueue([]string{ids[0]}); err != nil {
		t.Fatal(err)
	}

	// Verify GetState reads positive playback time.
	st, err := p.GetState()
	if err != nil {
		t.Fatal(err)
	}
	if st.Position != 1250*time.Millisecond {
		t.Fatalf("GetState().Position = %v, want 1.25s", st.Position)
	}

	// Wait for pollState to broadcast the polled position.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case got := <-sub:
			if got.Position == 1250*time.Millisecond {
				goto polledValid
			}
		case <-deadline:
			t.Fatal("timed out waiting for pollState position broadcast")
		}
	}
polledValid:

	// Negative playback time causes pollState to skip update.
	secsBits.Store(math.Float64bits(-1.0))
	select {
	case <-negSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for negative playback time poll")
	}

	// Swap in a zero-ref audioRef so pollState hits the !ref.acquire() branch.
	p.cmdMu.Lock()
	p.mu.Lock()
	realRef := p.audio
	p.audio = &audioRef{refs: 0}
	p.mu.Unlock()
	p.cmdMu.Unlock()
	time.Sleep(20 * time.Millisecond)

	// Restore realRef, then set Playing=false without signaling pollWakeCh so
	// pollState's tick branch hits (closed || !playing || ref == nil).
	p.cmdMu.Lock()
	p.mu.Lock()
	p.audio = realRef
	p.state.Playing = false
	p.mu.Unlock()
	p.cmdMu.Unlock()
	time.Sleep(20 * time.Millisecond)
}

func TestDarwinVibezOnEOSDirect(t *testing.T) {
	disableDarwinAudioStart(t)

	tracks, ids := makeSilentTracks(t, "e1", "e2")
	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()

	p.LoadTracks(tracks)
	if err := p.SetRepeat(player.RepeatModeAll); err != nil {
		t.Fatal(err)
	}
	if err := p.SetQueue(ids); err != nil {
		t.Fatal(err)
	}

	// Grab current handle, swap to second track, then fire EOS for the stale handle.
	p.mu.RLock()
	ref1 := p.audio
	p.mu.RUnlock()
	if ref1 == nil || !ref1.acquire() {
		t.Fatal("expected active audio ref")
	}
	if err := p.SetPlaylist("p", 1); err != nil {
		ref1.release()
		t.Fatal(err)
	}
	vibezOnEOS(darwinHandle(ref1.handle))
	ref1.release()

	// Fire EOS for current handle while eosCh is full (hits default) and when drained (triggers Next).
	p.cmdMu.Lock()
	p.mu.RLock()
	ref2 := p.audio
	p.mu.RUnlock()
	if ref2 == nil || !ref2.acquire() {
		p.cmdMu.Unlock()
		t.Fatal("expected second active audio ref")
	}
	// Hold cmdMu so eosLoop blocks inside Next() after consuming the first EOS,
	// letting the next two vibezOnEOS calls fill eosCh and hit default.
	vibezOnEOS(darwinHandle(ref2.handle))
	vibezOnEOS(darwinHandle(ref2.handle))
	vibezOnEOS(darwinHandle(ref2.handle))
	ref2.release()
	p.cmdMu.Unlock()
}
