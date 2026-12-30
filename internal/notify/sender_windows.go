//go:build windows

package notify

import (
	"context"
	"os"
	"os/exec"
)

// windowsPowerShellAUMID is the built-in registered AppUserModelID for Windows
// PowerShell. Unregistered custom AUMIDs are silently dropped by Windows 10/11
// ToastNotificationManager unless tied to an installed Start Menu shortcut.
const windowsPowerShellAUMID = `{1AC14E77-02E7-4E5D-B744-2EB1AE5198B7}\WindowsPowerShell\v1.0\powershell.exe`

const windowsToastScript = `$ErrorActionPreference = 'Stop'
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] | Out-Null
[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime] | Out-Null
$title = [System.Security.SecurityElement]::Escape($env:VIBEZ_NOTIFY_TITLE)
$body = [System.Security.SecurityElement]::Escape($env:VIBEZ_NOTIFY_BODY)
$xml = New-Object Windows.Data.Xml.Dom.XmlDocument
$xml.LoadXml("<toast><visual><binding template='ToastGeneric'><text>$title</text><text>$body</text><text placement='attribution'>vibez</text></binding></visual></toast>")
$toast = New-Object Windows.UI.Notifications.ToastNotification $xml
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('` + windowsPowerShellAUMID + `').Show($toast)`

type windowsSender struct{}

var windowsExecCommandContext = exec.CommandContext

func newPlatformSender() Sender {
	return &windowsSender{}
}

func (s *windowsSender) Send(ctx context.Context, n Notification) error {
	body := n.Body
	if body == "" {
		body = "Now playing"
	}
	cmd := windowsExecCommandContext(ctx, "powershell.exe",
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
