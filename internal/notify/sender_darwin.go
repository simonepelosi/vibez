//go:build darwin

package notify

import (
	"context"
	"os/exec"
)

const macOSNotifyScript = `on run argv
	display notification (item 2 of argv) with title (item 1 of argv) subtitle "vibez"
end run`

var execCommandContext = exec.CommandContext

type darwinSender struct{}

func newPlatformSender() Sender {
	return &darwinSender{}
}

func (s *darwinSender) Send(ctx context.Context, n Notification) error {
	body := n.Body
	if body == "" {
		body = "Now playing"
	}
	// Pass untrusted track title/body strictly via argv so AppleScript source
	// is constant and immune to quoting or script injection.
	cmd := execCommandContext(ctx, "/usr/bin/osascript", "-e", macOSNotifyScript, "--", n.Title, body) //nolint:gosec // G204: fixed /usr/bin/osascript and constant script; sanitized metadata passed strictly as argv after --
	return cmd.Run()
}

func (s *darwinSender) Close() error { return nil }
