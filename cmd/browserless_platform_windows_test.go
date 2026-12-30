//go:build windows

package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/player/browserless"
)

type fakeSMTCServer struct {
	updated chan player.State
	closed  chan struct{}
}

func (f *fakeSMTCServer) Update(st player.State) {
	select {
	case f.updated <- st:
	default:
	}
}

func (f *fakeSMTCServer) Close() error {
	close(f.closed)
	return nil
}

func TestBrowserlessPlatformWindows(t *testing.T) {
	got := browserlessBackendLabel(256)
	if !strings.Contains(got, "Media Foundation") || !strings.Contains(got, "256") {
		t.Fatalf("browserlessBackendLabel(256) = %q", got)
	}
	var logged []string
	p := &browserless.Player{}
	setupBrowserlessPlatform(p, func(msg string) { logged = append(logged, msg) })
	_ = p.Close()

	orig := newSMTCServer
	t.Cleanup(func() { newSMTCServer = orig })
	srv := &fakeSMTCServer{
		updated: make(chan player.State, 1),
		closed:  make(chan struct{}),
	}
	newSMTCServer = func(*browserless.Player, func(string)) (smtcServer, error) {
		return srv, nil
	}

	p2 := &browserless.Player{}
	setupBrowserlessPlatform(p2, func(string) {})
	_ = p2.SetRepeat(player.RepeatModeAll)
	select {
	case st := <-srv.updated:
		if st.RepeatMode != player.RepeatModeAll {
			t.Fatalf("RepeatMode = %d, want %d", st.RepeatMode, player.RepeatModeAll)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SMTC Update")
	}
	_ = p2.Close()
	select {
	case <-srv.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SMTC Close")
	}
}
