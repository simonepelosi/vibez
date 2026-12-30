//go:build linux

package cmd

import (
	"fmt"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/player/browserless"
	"github.com/simone-vibes/vibez/internal/player/mpris"
)

type mprisServer interface {
	Update(player.State)
	Close() error
}

var newMPRISServer = func(p *browserless.Player) (mprisServer, error) {
	return mpris.NewServer(p)
}

func browserlessBackendLabel(audioBitrateKbps int) string {
	return fmt.Sprintf("Browserless (In-Process Widevine + GStreamer) · %d kbps AAC", audioBitrateKbps)
}

func setupBrowserlessPlatform(p *browserless.Player, _ func(string)) {
	if srv, mprisErr := newMPRISServer(p); mprisErr == nil {
		updates := p.Subscribe()
		go func() {
			defer func() { _ = srv.Close() }()
			for st := range updates {
				srv.Update(st)
			}
		}()
	}
}
