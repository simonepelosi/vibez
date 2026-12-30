//go:build windows

package vibe

import (
	"os/exec"
	"testing"
)

func TestACPProcWindows(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/c", "echo", "ok")
	configureSubprocessGroup(cmd)
	configureSubprocessCancel(cmd)
	if cmd.Cancel == nil {
		t.Fatal("expected Cancel func to be set")
	}
	// Process is nil before Start: Cancel and killACPCommand should be no-ops.
	if err := cmd.Cancel(); err != nil {
		t.Fatalf("Cancel with nil process: %v", err)
	}
	killACPCommand(nil)
	killACPCommand(cmd)
}
