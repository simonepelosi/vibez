//go:build windows

package notify

import (
	"strings"
	"testing"
)

func TestWindowsToastScript_UsesRegisteredAUMIDAndAttribution(t *testing.T) {
	for _, want := range []string{
		windowsPowerShellAUMID,
		"ToastGeneric",
		"placement='attribution'",
		"SecurityElement]::Escape($env:VIBEZ_NOTIFY_TITLE)",
		"SecurityElement]::Escape($env:VIBEZ_NOTIFY_BODY)",
	} {
		if !strings.Contains(windowsToastScript, want) {
			t.Errorf("windowsToastScript missing %q", want)
		}
	}
}
