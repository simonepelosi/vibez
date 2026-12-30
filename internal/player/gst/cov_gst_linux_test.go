//go:build linux && cgo

package gst

import (
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGSTCoverageEdgeCases(t *testing.T) {
	t.Setenv("VIBEZ_NULL_AUDIO", "1")

	origFail := gstFailNewPipeline
	origAAC := gstHasAACDecoder
	origHasEl := gstHasElement
	origWait := gstWaitBus
	t.Cleanup(func() {
		gstFailNewPipeline = origFail
		gstHasAACDecoder = origAAC
		gstHasElement = origHasEl
		gstWaitBus = origWait
	})

	// New() pipeline creation failure path.
	gstFailNewPipeline = true
	if _, err := New(); err == nil {
		t.Fatal("expected New error when pipeline creation fails")
	}
	gstFailNewPipeline = false

	// EnsureAACDecoder() failure path.
	gstHasAACDecoder = func() bool { return false }
	if err := EnsureAACDecoder(); err == nil {
		t.Fatal("expected EnsureAACDecoder error")
	}
	gstHasAACDecoder = origAAC

	// isAllowedPlayURI bracketed IPv4 host mismatch branch.
	if isAllowedPlayURI("http://[127.0.0.1]:8080/stream") {
		t.Error("bracketed IPv4 host should be rejected")
	}

	// Nil-pipeline guards on zero-value Player.
	empty := &Player{}
	empty.SetNextURI("")
	empty.PlayURI("file:///tmp/a.wav")
	empty.Play()
	empty.Pause()
	empty.Stop()
	empty.Seek(time.Second)
	empty.SetVolume(math.NaN())
	empty.SetEqualizer(nil)
	if empty.Position() != 0 || empty.Duration() != 0 {
		t.Fatal("expected 0 position and duration for nil pipeline")
	}

	// Active player controls: Pause, Play, SetNextURI(""), SetVolume(NaN/-1/2), Position/Duration before playback (ns < 0 -> 0).
	p, err := New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	p.SetNextURI("")
	p.Pause()
	p.Play()
	p.SetVolume(math.NaN())
	p.SetVolume(-0.5)
	p.SetVolume(1.5)
	if pos := p.Position(); pos != 0 {
		t.Errorf("idle Position() = %v, want 0", pos)
	}
	if dur := p.Duration(); dur != 0 {
		t.Errorf("idle Duration() = %v, want 0", dur)
	}
	p.Destroy()

	// wakeBus full-channel default branch + dispatchCallback(nil) + dispatchCallback on closed stop.
	stub := &Player{
		stop:    make(chan struct{}),
		busWake: make(chan struct{}, 1),
		cbCh:    make(chan func(), 1),
	}
	stub.wakeBus()
	stub.wakeBus() // hits default branch
	stub.dispatchCallback(nil)

	// callbackLoop inner select <-p.stop when both stop and cbCh are ready.
	for range 32 {
		stop := make(chan struct{})
		cbCh := make(chan func(), 1)
		cbCh <- func() {}
		close(stop)
		cp := &Player{stop: stop, cbCh: cbCh}
		cp.cbWg.Add(1)
		cp.callbackLoop()
	}

	// dispatchCallback when stop is closed and cbCh is full.
	fullCh := make(chan func(), 1)
	fullCh <- func() {}
	closedStop := make(chan struct{})
	close(closedStop)
	(&Player{stop: closedStop, cbCh: fullCh}).dispatchCallback(func() {})

	// busLoop: t < 0 continue, t == 0 busWake, t > 0 message dispatch, and stop exit.
	var step atomic.Int32
	gotErrCh := make(chan string, 4)
	busP := &Player{
		stop:    make(chan struct{}),
		busWake: make(chan struct{}, 1),
		cbCh:    make(chan func(), 8),
	}
	busP.OnError(func(e error) { gotErrCh <- e.Error() })
	busP.cbWg.Add(1)
	go busP.callbackLoop()

	gstHasElement = func(string) bool { return false }
	gstWaitBus = func(*Player) (int, string) {
		switch step.Add(1) {
		case 1:
			return -1, "" // t < 0 continue
		case 2:
			busP.wakeBus()
			return 0, "" // t == 0 -> busWake
		case 3:
			return gstMsgError, "missing a plug-in"
		case 4:
			return gstMsgError, "avdemux_aiff error"
		case 5:
			// Wait for both error callbacks before stopping callbackLoop.
			e1 := <-gotErrCh
			e2 := <-gotErrCh
			if !strings.Contains(e1, aacDecoderHelp) || !strings.Contains(e2, aiffParserHelp) {
				t.Errorf("unexpected gst errors: %q | %q", e1, e2)
			}
			close(busP.stop)
			return 0, "" // t == 0 -> <-p.stop
		default:
			return 0, ""
		}
	}
	busP.wg.Add(1)
	busP.busLoop()
	busP.cbWg.Wait()

	// busLoop top select <-p.stop when already closed.
	busClosed := &Player{stop: closedStop}
	busClosed.wg.Add(1)
	busClosed.busLoop()
}
