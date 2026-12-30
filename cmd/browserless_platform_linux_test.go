//go:build linux

package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/player/browserless"
)

type fakeMPRISServer struct {
	updated chan player.State
	closed  chan struct{}
}

func (f *fakeMPRISServer) Update(st player.State) {
	select {
	case f.updated <- st:
	default:
	}
}

func (f *fakeMPRISServer) Close() error {
	close(f.closed)
	return nil
}

func TestBrowserlessBackendLabelLinux(t *testing.T) {
	got := browserlessBackendLabel(256)
	if !strings.Contains(got, "GStreamer") || !strings.Contains(got, "256") {
		t.Fatalf("browserlessBackendLabel(256) = %q", got)
	}

	orig := newMPRISServer
	t.Cleanup(func() { newMPRISServer = orig })
	srv := &fakeMPRISServer{
		updated: make(chan player.State, 1),
		closed:  make(chan struct{}),
	}
	newMPRISServer = func(*browserless.Player) (mprisServer, error) {
		return srv, nil
	}

	p := &browserless.Player{}
	setupBrowserlessPlatform(p, nil)
	_ = p.SetRepeat(player.RepeatModeAll)
	select {
	case st := <-srv.updated:
		if st.RepeatMode != player.RepeatModeAll {
			t.Fatalf("RepeatMode = %d, want %d", st.RepeatMode, player.RepeatModeAll)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for MPRIS Update")
	}
	_ = p.Close()
	select {
	case <-srv.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for MPRIS Close")
	}
}
