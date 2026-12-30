//go:build darwin

package vibe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

func TestAppleFM_DarwinSeamsAndEdgeCases(t *testing.T) {
	// appleFMCacheDir: error, blank, and valid base dir.
	origCacheDir := osUserCacheDir
	t.Cleanup(func() { osUserCacheDir = origCacheDir })

	osUserCacheDir = func() (string, error) { return "", errors.New("no cache") }
	if _, err := appleFMCacheDir(); err == nil {
		t.Error("expected error from appleFMCacheDir on UserCacheDir failure")
	}
	osUserCacheDir = func() (string, error) { return "   ", nil }
	if _, err := appleFMCacheDir(); err == nil {
		t.Error("expected error from appleFMCacheDir on blank dir")
	}
	tmpCache := t.TempDir()
	osUserCacheDir = func() (string, error) { return tmpCache, nil }
	gotCache, err := appleFMCacheDir()
	if err != nil || gotCache != filepath.Join(tmpCache, "vibez") {
		t.Fatalf("appleFMCacheDir() = (%q, %v), want %q", gotCache, err, filepath.Join(tmpCache, "vibez"))
	}

	// verifyOwnedExecutable: wrong owner via osGetuid.
	origGetuid := osGetuid
	t.Cleanup(func() { osGetuid = origGetuid })
	ownedBin := filepath.Join(t.TempDir(), "owned")
	if err := os.WriteFile(ownedBin, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	osGetuid = func() int { return 99999 }
	if err := verifyOwnedExecutable(ownedBin); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Errorf("verifyOwnedExecutable(wrong uid) = %v, want owned by another user", err)
	}
	osGetuid = origGetuid

	// verifyToolchainBinary edge cases.
	rootDir := t.TempDir()
	outsideBin := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outsideBin, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	escapeLink := filepath.Join(rootDir, "escape-swiftc")
	if err := os.Symlink(outsideBin, escapeLink); err != nil {
		t.Fatal(err)
	}
	nonExec := filepath.Join(rootDir, "nonexec-swiftc")
	if err := os.WriteFile(nonExec, []byte("plain"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyToolchainBinary("rel", rootDir); err == nil {
		t.Error("expected error for relative path")
	}
	if _, err := verifyToolchainBinary(filepath.Join(rootDir, "x"), filepath.Join(rootDir, "missing-root")); err == nil {
		t.Error("expected error for missing rootDir")
	}
	if _, err := verifyToolchainBinary(filepath.Join(rootDir, "missing-bin"), rootDir); err == nil {
		t.Error("expected error for missing binary")
	}
	if _, err := verifyToolchainBinary(escapeLink, rootDir); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Errorf("verifyToolchainBinary(escape) = %v, want escapes error", err)
	}
	if _, err := verifyToolchainBinary(nonExec, rootDir); err == nil {
		t.Error("expected error for non-executable toolchain binary")
	}

	// findConcreteSwiftToolchain: DEVELOPER_DIR with valid SDK, and no toolchain found.
	origDefaults := appleFMDefaultToolchains
	t.Cleanup(func() { appleFMDefaultToolchains = origDefaults })
	appleFMDefaultToolchains = nil

	emptyDev := t.TempDir()
	t.Setenv("DEVELOPER_DIR", emptyDev)
	if _, _, ok := findConcreteSwiftToolchain(); ok {
		t.Error("expected findConcreteSwiftToolchain() = false when empty")
	}

	devDir := t.TempDir()
	fakeSwiftc := filepath.Join(devDir, "usr", "bin", "swiftc")
	fakeSDK := filepath.Join(devDir, "SDKs", "MacOSX.sdk")
	fmMod := filepath.Join(fakeSDK, "System", "Library", "Frameworks", "FoundationModels.framework", "Modules", "FoundationModels.swiftmodule")
	if err := os.MkdirAll(filepath.Dir(fakeSwiftc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fmMod, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeSwiftc, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	t.Setenv("DEVELOPER_DIR", devDir)
	gotSwiftc, gotSDK, ok := findConcreteSwiftToolchain()
	if !ok || gotSwiftc != fakeSwiftc || gotSDK != fakeSDK {
		t.Fatalf("findConcreteSwiftToolchain() = (%q, %q, %v), want (%q, %q, true)", gotSwiftc, gotSDK, ok, fakeSwiftc, fakeSDK)
	}

	// siblingAppleFMHelperPath: osExecutable error, no sibling, and symlinked exe with valid sibling.
	origExe := osExecutable
	t.Cleanup(func() { osExecutable = origExe })

	osExecutable = func() (string, error) { return "", errors.New("no exe") }
	if got := siblingAppleFMHelperPath(); got != "" {
		t.Errorf("siblingAppleFMHelperPath(err) = %q, want empty", got)
	}

	exeDir := t.TempDir()
	realExe := filepath.Join(exeDir, "vibez")
	if err := os.WriteFile(realExe, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	linkExe := filepath.Join(t.TempDir(), "vibez-link")
	if err := os.Symlink(realExe, linkExe); err != nil {
		t.Fatal(err)
	}
	osExecutable = func() (string, error) { return linkExe, nil }
	if got := siblingAppleFMHelperPath(); got != "" {
		t.Errorf("siblingAppleFMHelperPath(missing sibling) = %q, want empty", got)
	}

	sibPath := filepath.Join(exeDir, appleFMSiblingBinary)
	if err := os.WriteFile(sibPath, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	resolvedSib, _ := filepath.EvalSymlinks(sibPath)
	if got := siblingAppleFMHelperPath(); got != resolvedSib {
		t.Errorf("siblingAppleFMHelperPath(present) = %q, want %q", got, resolvedSib)
	}

	// resolveAppleFMHelper: all branches.
	origFramework := appleFMFrameworkFn
	origCompile := compileAppleFMHelperFn
	t.Cleanup(func() {
		appleFMFrameworkFn = origFramework
		compileAppleFMHelperFn = origCompile
		appleFMWarmupOnce = sync.Once{}
	})

	// 1. Framework missing.
	appleFMFrameworkFn = func() bool { return false }
	if _, err := resolveAppleFMHelper(context.Background(), true); !errors.Is(err, errAppleFMUnsupported) {
		t.Errorf("resolveAppleFMHelper(no framework) = %v, want errAppleFMUnsupported", err)
	}

	// 2. Sibling helper found.
	appleFMFrameworkFn = func() bool { return true }
	if got, err := resolveAppleFMHelper(context.Background(), false); err != nil || got != resolvedSib {
		t.Errorf("resolveAppleFMHelper(sibling) = (%q, %v), want %q", got, err, resolvedSib)
	}

	// Disable sibling for remaining resolveAppleFMHelper checks.
	osExecutable = func() (string, error) { return "", errors.New("none") }

	// 3. Cache dir error.
	osUserCacheDir = func() (string, error) { return "", errors.New("no cache") }
	if _, err := resolveAppleFMHelper(context.Background(), true); err == nil {
		t.Error("expected resolveAppleFMHelper error when cache dir fails")
	}

	// 4. Cached helper already exists.
	cacheBase := t.TempDir()
	osUserCacheDir = func() (string, error) { return cacheBase, nil }
	cachedBin := filepath.Join(cacheBase, "vibez", "apple-fm-"+appleFMHelperHash())
	if err := os.MkdirAll(filepath.Dir(cachedBin), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachedBin, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	if got, err := resolveAppleFMHelper(context.Background(), false); err != nil || got != cachedBin {
		t.Errorf("resolveAppleFMHelper(cached) = (%q, %v), want %q", got, err, cachedBin)
	}
	_ = os.Remove(cachedBin)

	// 5. Toolchain not found.
	t.Setenv("DEVELOPER_DIR", emptyDev)
	if _, err := resolveAppleFMHelper(context.Background(), true); err == nil || !strings.Contains(err.Error(), "toolchain not found") {
		t.Errorf("resolveAppleFMHelper(no toolchain) = %v, want toolchain not found", err)
	}

	// 6. allowCompile=false triggers background warmup once and returns compiling error.
	t.Setenv("DEVELOPER_DIR", devDir)
	appleFMWarmupOnce = sync.Once{}
	warmupDone := make(chan struct{})
	compileAppleFMHelperFn = func(_ context.Context, _, _, _, dst string) (string, error) {
		close(warmupDone)
		return dst, nil
	}
	if _, err := resolveAppleFMHelper(context.Background(), false); err == nil || !strings.Contains(err.Error(), "compiling in background") {
		t.Errorf("resolveAppleFMHelper(allowCompile=false) = %v, want compiling in background", err)
	}
	select {
	case <-warmupDone:
	case <-time.After(2 * time.Second):
		t.Fatal("background warmup goroutine did not invoke compileAppleFMHelperFn")
	}

	// 7. allowCompile=true invokes compileAppleFMHelperFn synchronously.
	compileAppleFMHelperFn = func(_ context.Context, _, _, _, dst string) (string, error) {
		return dst, nil
	}
	if got, err := resolveAppleFMHelper(context.Background(), true); err != nil || got != cachedBin {
		t.Errorf("resolveAppleFMHelper(allowCompile=true) = (%q, %v), want %q", got, err, cachedBin)
	}
}

func TestAppleFM_CompileAppleFMHelper_ErrorBranches(t *testing.T) {
	// 1. dstPath already exists as valid owned executable.
	dir := t.TempDir()
	existingDst := filepath.Join(dir, "existing")
	if err := os.WriteFile(existingDst, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	if got, err := compileAppleFMHelper(context.Background(), "/bin/true", "/sdk", dir, existingDst); err != nil || got != existingDst {
		t.Fatalf("compileAppleFMHelper(already built) = (%q, %v), want %q", got, err, existingDst)
	}

	// 2. MkdirAll fails when cacheDir parent is a regular file.
	fileAsDir := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(fileAsDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := compileAppleFMHelper(context.Background(), "/bin/true", "/sdk", filepath.Join(fileAsDir, "sub"), filepath.Join(dir, "dst")); err == nil {
		t.Error("expected MkdirAll error")
	}

	// 3. osMkdirTemp fails.
	origMkdirTemp := osMkdirTemp
	t.Cleanup(func() { osMkdirTemp = origMkdirTemp })
	osMkdirTemp = func(string, string) (string, error) { return "", errors.New("temp fail") }
	if _, err := compileAppleFMHelper(context.Background(), "/bin/true", "/sdk", dir, filepath.Join(dir, "dst")); err == nil {
		t.Error("expected osMkdirTemp error")
	}

	// 4. os.WriteFile fails when apple_fm_helper.swift is a pre-existing directory.
	badBuildDir := filepath.Join(t.TempDir(), "build")
	if err := os.MkdirAll(filepath.Join(badBuildDir, "apple_fm_helper.swift"), 0o700); err != nil {
		t.Fatal(err)
	}
	osMkdirTemp = func(string, string) (string, error) { return badBuildDir, nil }
	if _, err := compileAppleFMHelper(context.Background(), "/bin/true", "/sdk", dir, filepath.Join(dir, "dst")); err == nil || !strings.Contains(err.Error(), "write apple-fm helper source") {
		t.Errorf("compileAppleFMHelper(write fail) = %v, want write error", err)
	}
	osMkdirTemp = origMkdirTemp

	// Helper script builder for fake swiftc modes (also uses context.Background() with no deadline!).
	writeFakeSwiftc := func(name, body string) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil { //nolint:gosec // test script
			t.Fatal(err)
		}
		return p
	}

	// 5. swiftc fails (non-zero exit).
	failSwiftc := writeFakeSwiftc("fail-swiftc", "echo 'compile boom' >&2\nexit 1\n")
	if _, err := compileAppleFMHelper(context.Background(), failSwiftc, "/sdk", dir, filepath.Join(dir, "dst1")); err == nil || !strings.Contains(err.Error(), "compile boom") {
		t.Errorf("compileAppleFMHelper(swiftc fail) = %v, want compile boom", err)
	}

	// 6. swiftc succeeds without producing -o binary -> os.Chmod fails.
	noopSwiftc := writeFakeSwiftc("noop-swiftc", "exit 0\n")
	if _, err := compileAppleFMHelper(context.Background(), noopSwiftc, "/sdk", dir, filepath.Join(dir, "dst2")); err == nil || !strings.Contains(err.Error(), "chmod apple-fm helper") {
		t.Errorf("compileAppleFMHelper(chmod fail) = %v, want chmod error", err)
	}

	// 7. swiftc creates binary, but os.Rename fails (dstPath inside nonexistent dir).
	okSwiftc := writeFakeSwiftc("ok-swiftc", `
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    shift
    printf '#!/bin/sh\necho available\n' > "$1"
    exit 0
  fi
  shift
done
exit 1
`)
	if _, err := compileAppleFMHelper(context.Background(), okSwiftc, "/sdk", dir, filepath.Join(dir, "no-such-dir", "dst3")); err == nil || !strings.Contains(err.Error(), "install apple-fm helper") {
		t.Errorf("compileAppleFMHelper(rename fail) = %v, want install error", err)
	}

	// 8. swiftc creates a symlink at -o -> chmod and rename succeed, post-rename verifyOwnedExecutable fails.
	targetFile := filepath.Join(t.TempDir(), "real-target")
	if err := os.WriteFile(targetFile, []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	symlinkSwiftc := writeFakeSwiftc("symlink-swiftc", `
while [ $# -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    shift
    ln -s '`+targetFile+`' "$1"
    exit 0
  fi
  shift
done
exit 1
`)
	if _, err := compileAppleFMHelper(context.Background(), symlinkSwiftc, "/sdk", dir, filepath.Join(dir, "dst4")); err == nil || !strings.Contains(err.Error(), "non-symlink") {
		t.Errorf("compileAppleFMHelper(verify fail) = %v, want non-symlink error", err)
	}
}
