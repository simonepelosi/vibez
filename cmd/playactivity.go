package cmd

import (
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/playactivity"
	playerpkg "github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

// startPlayActivity reports plays to Apple Music so they show up in Recently
// Played and in the recommendations (#298). stop reports the end of the song
// being played and must be called on exit. setContainer records the album,
// playlist or station queued tracks came from.
func startPlayActivity(cfg *config.Config, player interface {
	Subscribe() <-chan playerpkg.State
}, log func(string)) (stop func(), setContainer func([]string, provider.Container)) {
	if !cfg.ListeningHistoryEnabled() {
		return func() {}, func([]string, provider.Container) {}
	}
	reporter := playactivity.New(func() (string, string, string) {
		dev, user := cfg.GetAppleTokens()
		return dev, user, cfg.Storefront()
	}, nil, log)
	go func() {
		for st := range player.Subscribe() {
			reporter.Update(st)
		}
	}()
	return reporter.Close, reporter.SetContainer
}
