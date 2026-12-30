//go:build darwin || linux

package openurl

import (
	"os/exec"
	"runtime"
	"testing"
)

func TestOpen(t *testing.T) {
	if err := Open("javascript:alert(1)"); err == nil {
		t.Fatal("Open(invalid) = nil, want error")
	}

	origExec := execCommand
	origWait := waitCmd
	t.Cleanup(func() {
		execCommand = origExec
		waitCmd = origWait
	})

	execCommand = func(name string, args ...string) *exec.Cmd {
		return exec.Command("/nonexistent-vibez-binary-for-test")
	}
	if err := Open("https://example.com"); err == nil {
		t.Fatal("Open with missing binary = nil, want error")
	}

	var gotName string
	var gotArgs []string
	done := make(chan struct{})
	execCommand = func(name string, args ...string) *exec.Cmd {
		gotName = name
		gotArgs = append([]string(nil), args...)
		return exec.Command("/usr/bin/true")
	}
	waitCmd = func(cmd *exec.Cmd) {
		origWait(cmd)
		close(done)
	}

	if err := Open("https://example.com/path"); err != nil {
		t.Fatalf("Open(valid) = %v, want nil", err)
	}
	<-done

	if runtime.GOOS == "darwin" {
		if gotName != "open" || len(gotArgs) != 2 || gotArgs[0] != "--" || gotArgs[1] != "https://example.com/path" {
			t.Fatalf("darwin command = %q %v", gotName, gotArgs)
		}
	} else {
		if gotName != "xdg-open" || len(gotArgs) != 1 || gotArgs[0] != "https://example.com/path" {
			t.Fatalf("linux command = %q %v", gotName, gotArgs)
		}
	}
}
