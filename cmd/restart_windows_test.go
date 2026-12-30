//go:build windows

package cmd

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"testing"
)

func TestRestartWindowsHelperProcess(t *testing.T) {
	codeStr := os.Getenv("VIBEZ_RESTART_HELPER_CODE")
	if codeStr == "" {
		return
	}
	code, err := strconv.Atoi(codeStr)
	if err != nil {
		os.Exit(2)
	}
	os.Exit(code)
}

func TestRestartProcessWindows(t *testing.T) {
	origExit := restartExit
	origStart := restartStart
	origWait := restartWait
	origArgs := os.Args
	t.Cleanup(func() {
		restartExit = origExit
		restartStart = origStart
		restartWait = origWait
		os.Args = origArgs
	})

	var exitCode int
	restartExit = func(code int) { exitCode = code }

	// Real child exiting with status 0 (covers default restartStart & restartWait).
	os.Args = []string{origArgs[0], "-test.run=^TestRestartWindowsHelperProcess$"}
	t.Setenv("VIBEZ_RESTART_HELPER_CODE", "0")
	exitCode = -1
	if err := restartProcess(origArgs[0]); err != nil {
		t.Fatalf("restartProcess(exit 0) error = %v", err)
	}
	if exitCode != 0 {
		t.Fatalf("exitCode = %d, want 0", exitCode)
	}

	// Real child exiting with non-zero status 7.
	t.Setenv("VIBEZ_RESTART_HELPER_CODE", "7")
	exitCode = -1
	if err := restartProcess(origArgs[0]); err == nil {
		t.Fatal("expected ExitError return after stubbed restartExit")
	}
	if exitCode != 7 {
		t.Fatalf("exitCode = %d, want 7", exitCode)
	}

	// Start error.
	restartStart = func(*exec.Cmd) error { return errors.New("start failed") }
	if err := restartProcess(origArgs[0]); err == nil {
		t.Fatal("expected start error")
	}

	// Non-ExitError wait error.
	restartStart = func(*exec.Cmd) error { return nil }
	restartWait = func(*exec.Cmd) error { return errors.New("wait failed") }
	exitCode = -1
	if err := restartProcess(origArgs[0]); err == nil {
		t.Fatal("expected wait error")
	}
	if exitCode != -1 {
		t.Fatalf("restartExit should not be called on non-ExitError, got %d", exitCode)
	}
}
