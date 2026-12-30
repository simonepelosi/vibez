package cmd

import (
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/notify"
	playerpkg "github.com/simone-vibes/vibez/internal/player"
)

var desktopNotifications bool

var notifyStart = func(player interface {
	Subscribe() <-chan playerpkg.State
}, opts notify.Options) closer {
	return notify.Start(player, opts)
}

// startDesktopNotifications starts standalone OS track-change toast
// notifications when opted in via --notifications or "desktop_notifications": true.
func startDesktopNotifications(cfg *config.Config, player interface {
	Subscribe() <-chan playerpkg.State
}, iconPath string, debugLog func(string)) func() {
	if !desktopNotifications && !cfg.DesktopNotificationsEnabled() {
		return func() {}
	}
	svc := notifyStart(player, notify.Options{
		IconPath: iconPath,
		Log:      debugLog,
	})
	return func() {
		_ = svc.Close()
	}
}
