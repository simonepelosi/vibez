//go:build windows

package notify

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestWindowsSenderHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_WINDOWS_NOTIFY_HELPER") != "1" {
		return
	}
	os.Exit(0)
}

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

func TestWindowsSenderSendAndClose(t *testing.T) {
	t.Setenv("GO_WANT_WINDOWS_NOTIFY_HELPER", "1")
	orig := windowsExecCommandContext
	t.Cleanup(func() { windowsExecCommandContext = orig })

	var lastName string
	var lastArgs []string
	var lastCmd *exec.Cmd
	windowsExecCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		lastName = name
		lastArgs = append([]string(nil), args...)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWindowsSenderHelperProcess$") //nolint:gosec // test helper
		lastCmd = cmd
		return cmd
	}

	s := newPlatformSender()
	if err := s.Send(context.Background(), Notification{Title: "Song"}); err != nil {
		t.Fatalf("Send empty body: %v", err)
	}
	if lastName != "powershell.exe" || !slices.Contains(lastArgs, windowsToastScript) {
		t.Fatalf("unexpected powershell command: %q %v", lastName, lastArgs)
	}
	if !slices.Contains(lastCmd.Env, "VIBEZ_NOTIFY_TITLE=Song") || !slices.Contains(lastCmd.Env, "VIBEZ_NOTIFY_BODY=Now playing") {
		t.Fatalf("unexpected env: %v", lastCmd.Env)
	}

	if err := s.Send(context.Background(), Notification{Title: "Song", Body: "Artist"}); err != nil {
		t.Fatalf("Send with body: %v", err)
	}
	if !slices.Contains(lastCmd.Env, "VIBEZ_NOTIFY_BODY=Artist") {
		t.Fatalf("expected custom body in env: %v", lastCmd.Env)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
