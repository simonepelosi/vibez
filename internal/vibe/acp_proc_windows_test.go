//go:build windows

package vibe

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestACPProcWindowsHelper(t *testing.T) {
	if os.Getenv("VIBEZ_ACP_WIN_HELPER") != "1" {
		return
	}
	time.Sleep(10 * time.Second)
}

func TestACPProcWindows(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "cmd.exe", "/c", "echo", "ok")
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

	// Non-nil running process: cover Cancel() and killACPCommand() killing a live process.
	t.Setenv("VIBEZ_ACP_WIN_HELPER", "1")
	c1 := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestACPProcWindowsHelper$") //nolint:gosec // test helper
	configureSubprocessCancel(c1)
	if err := c1.Start(); err != nil {
		t.Fatalf("start helper 1: %v", err)
	}
	if err := c1.Cancel(); err != nil {
		t.Fatalf("Cancel live process: %v", err)
	}
	_ = c1.Wait()

	c2 := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestACPProcWindowsHelper$") //nolint:gosec // test helper
	if err := c2.Start(); err != nil {
		t.Fatalf("start helper 2: %v", err)
	}
	killACPCommand(c2)
	_ = c2.Wait()
}
