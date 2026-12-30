//go:build windows

package cmd

import (
	"strings"
	"testing"

	"github.com/simone-vibes/vibez/internal/player/browserless"
)

func TestBrowserlessPlatformWindows(t *testing.T) {
	got := browserlessBackendLabel(256)
	if !strings.Contains(got, "Media Foundation") || !strings.Contains(got, "256") {
		t.Fatalf("browserlessBackendLabel(256) = %q", got)
	}
	var logged []string
	p := &browserless.Player{}
	setupBrowserlessPlatform(p, func(msg string) { logged = append(logged, msg) })
	_ = p.Close()
}
