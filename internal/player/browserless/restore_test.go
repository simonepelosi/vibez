//go:build linux || darwin || windows

package browserless

import (
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

func savedQueue() player.QueueSnapshot {
	return player.QueueSnapshot{
		Tracks: []provider.Track{
			{ID: "1", Title: "One", Duration: 3 * time.Minute},
			{ID: "2", Title: "Two", Duration: 3 * time.Minute, Container: provider.Container{Kind: "album", ID: "a"}},
			{ID: "3", Title: "Three", Duration: 3 * time.Minute},
		},
		Index:       1,
		Position:    80 * time.Second,
		RepeatMode:  player.RepeatModeAll,
		ShuffleMode: true,
	}
}

func TestRestoreQueueIsPausedAndLoadsNothing(t *testing.T) {
	sink := &hybridSpySink{}
	p := &Player{sink: sink}
	if err := p.RestoreQueue(savedQueue()); err != nil {
		t.Fatal(err)
	}
	s, _ := p.GetState()
	if s.Track == nil || s.Track.ID != "2" || s.Track.Container.ID != "a" {
		t.Fatalf("track = %+v, want 2 from album a", s.Track)
	}
	if s.Playing || s.Loading || s.PlayID != 0 {
		t.Errorf("playing=%v loading=%v playID=%d, want paused with no play", s.Playing, s.Loading, s.PlayID)
	}
	if s.Position != 80*time.Second || s.RepeatMode != player.RepeatModeAll || !s.ShuffleMode {
		t.Errorf("state = %+v", s)
	}
	if sink.playURI != "" || sink.nextURI != "" {
		t.Errorf("sink was given play=%q next=%q before Play", sink.playURI, sink.nextURI)
	}
	// Quitting without pressing play must save the same queue again.
	_ = p.Close()
	if q := p.QueueSnapshot(); len(q.Tracks) != 3 || q.Index != 1 || q.Position != 80*time.Second {
		t.Errorf("snapshot after Close = %+v", q)
	}
}

// playPosition returns where Play starts loading from.
func playPosition(t *testing.T, p *Player) (id string, pos time.Duration) {
	t.Helper()
	ch := p.Subscribe()
	if err := p.Play(); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case s := <-ch:
			if s.Loading && s.Track != nil {
				return s.Track.ID, s.Position
			}
		case <-deadline:
			t.Fatal("Play did not load a track")
		}
	}
}

func TestRestoredQueuePlaysFromSavedPosition(t *testing.T) {
	p := &Player{sink: noopSink{}}
	t.Cleanup(func() { _ = p.Close() })
	_ = p.RestoreQueue(savedQueue())
	if id, pos := playPosition(t, p); id != "2" || pos != 80*time.Second {
		t.Errorf("Play loads %s at %v, want 2 at 1m20s", id, pos)
	}
}

func TestSeekBeforePlayingRestoredQueue(t *testing.T) {
	p := &Player{sink: noopSink{}}
	t.Cleanup(func() { _ = p.Close() })
	_ = p.RestoreQueue(savedQueue())
	if err := p.Seek(30 * time.Second); err != nil {
		t.Fatal(err)
	}
	if s, _ := p.GetState(); s.Position != 30*time.Second || s.Playing {
		t.Errorf("after Seek: position %v, playing %v", s.Position, s.Playing)
	}
	if _, pos := playPosition(t, p); pos != 30*time.Second {
		t.Errorf("Play loads at %v, want 30s", pos)
	}
}

func TestRestoreQueueClampsBadIndex(t *testing.T) {
	for _, idx := range []int{-1, 3} {
		q := savedQueue()
		q.Index = idx
		p := &Player{sink: noopSink{}}
		_ = p.RestoreQueue(q)
		if s, _ := p.GetState(); s.Track == nil || s.Track.ID != "1" {
			t.Errorf("index %d: track = %+v, want the first", idx, s.Track)
		}
	}
}

func TestRestoreQueueNormalizesBadState(t *testing.T) {
	q := savedQueue()
	q.Position = time.Hour
	q.RepeatMode = 7
	p := &Player{sink: noopSink{}}
	_ = p.RestoreQueue(q)
	if s, _ := p.GetState(); s.Position != 3*time.Minute || s.RepeatMode != player.RepeatModeOff {
		t.Errorf("position %v, repeat %d, want 3m0s and off", s.Position, s.RepeatMode)
	}
}

func TestRestoreQueueReplacesActivePlayInOneUpdate(t *testing.T) {
	cancelled := false
	q := savedQueue()
	cur := q.Tracks[1]
	p := &Player{sink: noopSink{}, queue: q.Tracks[1:2], playCtx: func() { cancelled = true }}
	p.state = player.State{Track: &cur, Playing: true, Loading: true, PlayID: 4}
	t.Cleanup(func() { _ = p.Close() })
	ch := p.Subscribe()
	_ = p.RestoreQueue(q)
	select {
	case s := <-ch:
		if s.Track == nil || s.Track.ID != "2" || s.PlayID != 5 || s.Playing || s.Loading {
			t.Errorf("first update = %+v, want track 2 paused as play 5", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no update")
	}
	if !cancelled {
		t.Error("the load in progress was not cancelled")
	}
}

func TestQueueSnapshotOfFinishedQueueStartsOver(t *testing.T) {
	p := &Player{sink: noopSink{}, queue: savedQueue().Tracks, idx: 2, ended: true}
	if q := p.QueueSnapshot(); q.Index != 0 || q.Position != 0 || len(q.Tracks) != 3 {
		t.Errorf("snapshot = %+v, want the start of the queue", q)
	}
}
