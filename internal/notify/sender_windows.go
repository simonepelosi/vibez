//go:build windows

package notify

import (
	"context"
	"os"
	"os/exec"
)

const windowsToastScript = `$ErrorActionPreference = 'Stop'
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] | Out-Null
[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime] | Out-Null
$title = [System.Security.SecurityElement]::Escape($env:VIBEZ_NOTIFY_TITLE)
$body = [System.Security.SecurityElement]::Escape($env:VIBEZ_NOTIFY_BODY)
$xml = New-Object Windows.Data.Xml.Dom.XmlDocument
$xml.LoadXml("<toast><visual><binding template='ToastText02'><text id='1'>$title</text><text id='2'>$body</text></binding></visual></toast>")
$toast = New-Object Windows.UI.Notifications.ToastNotification $xml
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('vibez').Show($toast)`

type windowsSender struct{}

func newPlatformSender() Sender {
	return &windowsSender{}
}

func (s *windowsSender) Send(ctx context.Context, n Notification) error {
	body := n.Body
	if body == "" {
		body = "Now playing"
	}
	cmd := exec.CommandContext(ctx, "powershell.exe",
		"-NoProfile",
		"-NonInteractive",
		"-WindowStyle", "Hidden",
		"-Command", windowsToastScript,
	)
	// Pass track metadata via environment variables (XML-escaped inside the
	// constant script) rather than interpolating into the command line.
	cmd.Env = append(os.Environ(),
		"VIBEZ_NOTIFY_TITLE="+n.Title,
		"VIBEZ_NOTIFY_BODY="+body,
	)
	return cmd.Run()
}

func (s *windowsSender) Close() error { return nil }
