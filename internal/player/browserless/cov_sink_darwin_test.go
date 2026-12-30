//go:build darwin && cgo

package browserless

import (
	"net"
	"testing"
	"time"
	"unsafe"
)

func TestCovDarwinSinkCreateFailure(t *testing.T) {
	origCreate := darwinCreateSink
	t.Cleanup(func() { darwinCreateSink = origCreate })

	darwinCreateSink = func(uintptr) unsafe.Pointer { return nil }
	s, err := newAudioSink()
	if s != nil || err == nil {
		t.Fatalf("newAudioSink() = (%v, %v), want nil sink and error", s, err)
	}
}

func TestCovDarwinSinkCallbacksNilHandle(t *testing.T) {
	vibezDarwinOnEOS(0)
	vibezDarwinOnError(0, nil)
	vibezDarwinOnStreamStart(0, nil)
}

func TestCovDarwinSinkControlsErrorAndPostDestroy(t *testing.T) {
	t.Setenv("VIBEZ_NULL_AUDIO", "1")

	s, err := newAudioSink()
	if err != nil {
		t.Fatalf("newAudioSink: %v", err)
	}

	// Keep audio muted even under null audio mode.
	s.SetVolume(0.0)
	s.SetEqualizer(nil)
	s.SetEqualizer([]float64{1, 0, -1})
	s.SetNextURI("")
	s.Play()
	s.Pause()

	// Allocate and immediately close a loopback listener to guarantee a
	// fast connection-refused error callback from the native worker.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.Destroy()
		t.Fatalf("net.Listen: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	errCh := make(chan error, 1)
	s.OnError(func(e error) {
		select {
		case errCh <- e:
		default:
		}
	})
	s.PlayURI("http://" + closedAddr + "/bad.aac")

	select {
	case gotErr := <-errCh:
		if gotErr == nil {
			s.Destroy()
			t.Fatal("OnError received nil error")
		}
	case <-time.After(5 * time.Second):
		s.Destroy()
		t.Fatal("timed out waiting for OnError callback")
	}

	s.Stop()
	s.Destroy()

	// Exercise nil-handle branches safely after Destroy.
	s.Play()
	s.Pause()
	s.Stop()
	s.Seek(time.Second)
	s.SetVolume(0.0)
	s.SetEqualizer(nil)
	s.SetEqualizer([]float64{1})
	s.SetNextURI("")
	s.PlayURI("http://" + closedAddr + "/after-destroy.aac")
	if pos := s.Position(); pos != 0 {
		t.Fatalf("Position() after Destroy = %v, want 0", pos)
	}
	s.Destroy()
}
