//go:build darwin && !cgo

package local

import (
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

func TestDarwinNoCGoStub(t *testing.T) {
	p, err := New(nil)
	if err == nil || p != nil {
		t.Fatalf("New(nil) = (%v, %v), want (nil, non-nil error)", p, err)
	}

	var stub player.Player = &Player{}
	lp := stub.(*Player)

	if err := lp.Play(); err != nil {
		t.Errorf("Play() = %v", err)
	}
	if err := lp.Pause(); err != nil {
		t.Errorf("Pause() = %v", err)
	}
	if err := lp.Stop(); err != nil {
		t.Errorf("Stop() = %v", err)
	}
	if err := lp.Next(); err != nil {
		t.Errorf("Next() = %v", err)
	}
	if err := lp.Previous(); err != nil {
		t.Errorf("Previous() = %v", err)
	}
	if err := lp.Seek(time.Second); err != nil {
		t.Errorf("Seek() = %v", err)
	}
	if err := lp.SetVolume(0); err != nil {
		t.Errorf("SetVolume() = %v", err)
	}
	if err := lp.SetAudioBitrate(256); err != nil {
		t.Errorf("SetAudioBitrate() = %v", err)
	}
	if err := lp.SetQueue([]string{"local:/tmp/a.wav"}); err != nil {
		t.Errorf("SetQueue() = %v", err)
	}
	if err := lp.SetPlaylist("p.1", 0); err != nil {
		t.Errorf("SetPlaylist() = %v", err)
	}
	if err := lp.AppendQueue([]string{"local:/tmp/a.wav"}); err != nil {
		t.Errorf("AppendQueue() = %v", err)
	}
	if err := lp.SetRepeat(player.RepeatModeAll); err != nil {
		t.Errorf("SetRepeat() = %v", err)
	}
	if err := lp.SetShuffle(true); err != nil {
		t.Errorf("SetShuffle() = %v", err)
	}
	if err := lp.SetEqualizer(player.DefaultEQBands()); err != nil {
		t.Errorf("SetEqualizer() = %v", err)
	}
	if err := lp.RemoveFromQueue(0); err != nil {
		t.Errorf("RemoveFromQueue() = %v", err)
	}
	if err := lp.MoveInQueue(0, 1); err != nil {
		t.Errorf("MoveInQueue() = %v", err)
	}
	if err := lp.ClearQueue(); err != nil {
		t.Errorf("ClearQueue() = %v", err)
	}
	if got := lp.Queue(); got != nil {
		t.Errorf("Queue() = %v, want nil", got)
	}
	if got := lp.QueueIndex(); got != -1 {
		t.Errorf("QueueIndex() = %d, want -1", got)
	}
	st, err := lp.GetState()
	if err != nil || st == nil {
		t.Errorf("GetState() = (%v, %v), want (non-nil, nil)", st, err)
	}
	if ch := lp.Subscribe(); ch != nil {
		t.Errorf("Subscribe() = %v, want nil", ch)
	}
	if err := lp.Close(); err != nil {
		t.Errorf("Close() = %v", err)
	}
	lp.LoadTracks([]provider.Track{{ID: "local:/tmp/a.wav"}})
}
