//go:build !windows

package vibe

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestSubprocessCancelAndKillACPCommand(t *testing.T) {
	// Nil process in cmd.Cancel returns nil without panicking.
	cmdNil := exec.Command("true")
	configureSubprocessCancel(cmdNil)
	if err := cmdNil.Cancel(); err != nil {
		t.Fatalf("cmdNil.Cancel() = %v, want nil", err)
	}

	// killACPCommand with nil cmd and cmd with nil Process are no-ops.
	killACPCommand(nil)
	killACPCommand(exec.Command("true"))

	// Start a sleeping subprocess, cancel it via configureSubprocessCancel (pgid kill succeeds).
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "sleep", "30")
	configureSubprocessCancel(cmd)
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("cmd.Start: %v", err)
	}
	cancel()
	_ = cmd.Wait()

	// Fallback path when killProcessGroup returns an error in both configureSubprocessCancel and killACPCommand.
	origKill := killProcessGroup
	t.Cleanup(func() { killProcessGroup = origKill })
	killProcessGroup = func(_ int, _ syscall.Signal) error {
		return errors.New("synthetic pgid kill failure")
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()
	cmd2 := exec.CommandContext(ctx2, "sleep", "30")
	configureSubprocessCancel(cmd2)
	if err := cmd2.Start(); err != nil {
		t.Fatalf("cmd2.Start: %v", err)
	}
	_ = cmd2.Wait()

	cmd3 := exec.Command("sleep", "30")
	configureSubprocessGroup(cmd3)
	if err := cmd3.Start(); err != nil {
		t.Fatalf("cmd3.Start: %v", err)
	}
	killACPCommand(cmd3)
	_ = cmd3.Wait()
}
