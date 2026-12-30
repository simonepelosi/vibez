package cmd

import (
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/discord"
	playerpkg "github.com/simone-vibes/vibez/internal/player"
)

type closer interface {
	Close() error
}

var discordStart = func(clientID string, player interface {
	Subscribe() <-chan playerpkg.State
}, log func(string)) closer {
	return discord.Start(clientID, player, log)
}

func startDiscordRPC(cfg *config.Config, player interface {
	Subscribe() <-chan playerpkg.State
}, log func(string)) func() {
	if noDiscord || !cfg.DiscordRPCEnabled() {
		return func() {}
	}
	clientID := cfg.DiscordClientID
	if clientID == "" {
		clientID = discord.DefaultClientID
	}
	svc := discordStart(clientID, player, log)
	return func() {
		_ = svc.Close()
	}
}
