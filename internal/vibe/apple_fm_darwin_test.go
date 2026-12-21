//go:build darwin

package vibe

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAppleFM_VerifyOwnedExecutable(t *testing.T) {
	dir := t.TempDir()

	if err := verifyOwnedExecutable("relative/path"); err == nil {
		t.Error("expected error for relative path")
	}

	good := filepath.Join(dir, "helper-ok")
	if err := os.WriteFile(good, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	if err := verifyOwnedExecutable(good); err != nil {
		t.Errorf("verifyOwnedExecutable(good): %v", err)
	}

	// Symlink must be rejected.
	link := filepath.Join(dir, "helper-link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if err := verifyOwnedExecutable(link); err == nil {
		t.Error("expected error for symlink helper")
	}

	// World-writable helper must be rejected.
	ww := filepath.Join(dir, "helper-ww")
	if err := os.WriteFile(ww, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	if err := os.Chmod(ww, 0o777); err != nil { //nolint:gosec // intentional test permission
		t.Fatal(err)
	}
	if err := verifyOwnedExecutable(ww); err == nil {
		t.Error("expected error for world-writable helper")
	}

	// Non-executable file must be rejected.
	noExec := filepath.Join(dir, "helper-noexec")
	if err := os.WriteFile(noExec, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyOwnedExecutable(noExec); err == nil {
		t.Error("expected error for non-executable helper")
	}
}

func TestAppleFM_CompileEmbeddedHelper_WhenSDKPresent(t *testing.T) {
	if !appleFMFrameworkFn() {
		t.Skip("FoundationModels.framework not present on this macOS host")
	}
	swiftc, sdk, ok := findConcreteSwiftToolchain()
	if !ok {
		t.Skip("Swift macOS 26+ FoundationModels SDK toolchain not installed")
	}

	cacheDir := t.TempDir()
	dst := filepath.Join(cacheDir, "apple-fm-"+appleFMHelperHash())

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	built, err := compileAppleFMHelper(ctx, swiftc, sdk, cacheDir, dst)
	if err != nil {
		t.Fatalf("compileAppleFMHelper failed: %v", err)
	}
	if built != dst {
		t.Fatalf("compileAppleFMHelper returned %q, want %q", built, dst)
	}

	// Running --check must return either available (nil error) or a clean
	// structured unavailable reason (on headless CI runners / disabled AI).
	if err := checkAppleFMHelper(ctx, built); err != nil {
		if !strings.Contains(err.Error(), "unavailable:") {
			t.Fatalf("unexpected --check failure: %v", err)
		}
	}
}
