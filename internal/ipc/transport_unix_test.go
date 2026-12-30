//go:build !windows

package ipc

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnixTransport_DefaultEndpointAndTokenPath(t *testing.T) {
	// 1. XDG_RUNTIME_DIR set to an existing directory.
	xdg := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	ep, err := DefaultEndpoint()
	if err != nil {
		t.Fatalf("DefaultEndpoint(XDG): %v", err)
	}
	if ep != filepath.Join(xdg, "vibez", "control.sock") {
		t.Fatalf("DefaultEndpoint(XDG) = %q", ep)
	}

	// 2. XDG_RUNTIME_DIR unset -> falls back to UserCacheDir.
	t.Setenv("XDG_RUNTIME_DIR", "")
	cacheHome := t.TempDir()
	t.Setenv("HOME", cacheHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	ep, err = DefaultEndpoint()
	if err != nil {
		t.Fatalf("DefaultEndpoint(cache): %v", err)
	}
	if !strings.HasSuffix(ep, filepath.Join("vibez", "control.sock")) {
		t.Fatalf("DefaultEndpoint(cache) = %q", ep)
	}

	// 3. Neither XDG_RUNTIME_DIR nor UserCacheDir available -> os.TempDir fallback.
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	ep, err = DefaultEndpoint()
	if err != nil {
		t.Fatalf("DefaultEndpoint(temp): %v", err)
	}
	if !strings.HasPrefix(ep, os.TempDir()) || !strings.HasSuffix(ep, "control.sock") {
		t.Fatalf("DefaultEndpoint(temp) = %q", ep)
	}

	// tokenPathForEndpoint rejects relative path.
	if _, err := tokenPathForEndpoint("relative.sock"); err == nil {
		t.Fatal("expected error for relative endpoint in tokenPathForEndpoint")
	}
}

func TestUnixTransport_EnsurePrivateDir_AllErrors(t *testing.T) {
	dir := t.TempDir()

	// 1. MkdirAll fails (parent is regular file).
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(filepath.Join(blocker, "sub")); err == nil {
		t.Fatal("expected MkdirAll error")
	}

	// 2. Symlink to a real directory.
	realDir := filepath.Join(dir, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	symDir := filepath.Join(dir, "sym")
	if err := os.Symlink(realDir, symDir); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDir(symDir); err == nil {
		t.Fatal("expected symlink dir error")
	}

	origLstat := unixLstat
	origChmod := unixChmod
	origGetUID := unixGetUID
	t.Cleanup(func() {
		unixLstat = origLstat
		unixChmod = origChmod
		unixGetUID = origGetUID
	})

	// 3. unixLstat error.
	unixLstat = func(string) (os.FileInfo, error) { return nil, errors.New("lstat boom") }
	if err := ensurePrivateDir(realDir); err == nil {
		t.Fatal("expected lstat error")
	}
	unixLstat = origLstat

	// 4. UID mismatch.
	unixGetUID = func() int { return os.Getuid() + 1 }
	if err := ensurePrivateDir(realDir); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Fatalf("expected UID mismatch error, got %v", err)
	}
	unixGetUID = origGetUID

	// 5. Overly permissive directory permissions (chmod ignored).
	wideDir := filepath.Join(dir, "wide")
	if err := os.MkdirAll(wideDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wideDir, 0o750); err != nil { //nolint:gosec // G302: intentionally testing non-0700 directory rejection
		t.Fatal(err)
	}
	unixChmod = func(string, os.FileMode) error { return nil }
	if err := ensurePrivateDir(wideDir); err == nil || !strings.Contains(err.Error(), "owner-only") {
		t.Fatalf("expected owner-only perm error, got %v", err)
	}
}

func TestUnixTransport_ListenLocal_AllErrors(t *testing.T) {
	// 1. Relative endpoint.
	if _, err := listenLocal("rel.sock"); err == nil {
		t.Fatal("expected error for relative endpoint")
	}

	// 2. ensurePrivateDir fails.
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := listenLocal(filepath.Join(blocker, "c.sock")); err == nil {
		t.Fatal("expected ensurePrivateDir error")
	}

	origLstat := unixLstat
	origChmod := unixChmod
	origRemove := unixRemove
	origGetUID := unixGetUID
	t.Cleanup(func() {
		unixLstat = origLstat
		unixChmod = origChmod
		unixRemove = origRemove
		unixGetUID = origGetUID
	})

	// Helper creating a stale socket file.
	makeStaleSocket := func() string {
		t.Helper()
		ep := testEndpoint(t)
		ln, err := net.Listen("unix", ep)
		if err != nil {
			t.Fatalf("net.Listen: %v", err)
		}
		if uln, ok := ln.(*net.UnixListener); ok {
			uln.SetUnlinkOnClose(false)
		}
		_ = ln.Close()
		return ep
	}

	// 3. Existing socket owned by another user.
	stale := makeStaleSocket()
	uidCalls := 0
	unixGetUID = func() int {
		uidCalls++
		if uidCalls == 1 {
			return os.Getuid() // pass ensurePrivateDir
		}
		return os.Getuid() + 1 // fail socket UID check
	}
	if _, err := listenLocal(stale); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Fatalf("expected socket UID mismatch error, got %v", err)
	}
	unixGetUID = origGetUID

	// 4. Another server already listening.
	activeEP := testEndpoint(t)
	activeLn, err := listenLocal(activeEP)
	if err != nil {
		t.Fatalf("listenLocal(active): %v", err)
	}
	defer func() { _ = activeLn.Close() }()
	if _, err := listenLocal(activeEP); err == nil || !strings.Contains(err.Error(), "already listening") {
		t.Fatalf("expected already listening error, got %v", err)
	}

	// 5. Removing stale socket fails.
	stale2 := makeStaleSocket()
	unixRemove = func(string) error { return errors.New("remove fail") }
	if _, err := listenLocal(stale2); err == nil || !strings.Contains(err.Error(), "remove stale") {
		t.Fatalf("expected remove stale error, got %v", err)
	}
	unixRemove = origRemove

	// 6. unixLstat on endpoint returns non-ErrNotExist error.
	epErr := testEndpoint(t)
	unixLstat = func(path string) (os.FileInfo, error) {
		if path == epErr {
			return nil, errors.New("stat io error")
		}
		return origLstat(path)
	}
	if _, err := listenLocal(epErr); err == nil || !strings.Contains(err.Error(), "stat io error") {
		t.Fatalf("expected stat io error, got %v", err)
	}
	unixLstat = origLstat

	// 7. net.Listen("unix", ...) fails (socket path too long).
	longEP := filepath.Join(dir, strings.Repeat("a", 120)+".sock")
	if _, err := listenLocal(longEP); err == nil || !strings.Contains(err.Error(), "listen unix") {
		t.Fatalf("expected listen unix error, got %v", err)
	}

	// 8. Chmod socket fails -> listener closed and socket removed.
	chmodEP := testEndpoint(t)
	unixChmod = func(path string, mode os.FileMode) error {
		if path == chmodEP {
			return errors.New("chmod socket fail")
		}
		return origChmod(path, mode)
	}
	if _, err := listenLocal(chmodEP); err == nil || !strings.Contains(err.Error(), "chmod ipc socket") {
		t.Fatalf("expected chmod socket error, got %v", err)
	}
	unixChmod = origChmod
}

func TestUnixTransport_DialLocalAndCleanup(t *testing.T) {
	ctx := t.Context()

	// 1. Relative path.
	if _, err := dialLocal(ctx, "rel.sock"); err == nil {
		t.Fatal("expected error for relative dialLocal path")
	}

	// 2. Nonexistent endpoint.
	if _, err := dialLocal(ctx, testEndpoint(t)); err == nil {
		t.Fatal("expected error dialing nonexistent socket")
	}

	// 3. Regular file (not a socket).
	reg := testEndpoint(t)
	if err := os.WriteFile(reg, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := dialLocal(ctx, reg); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("expected not a socket error, got %v", err)
	}

	// 4. Stale socket (dial fails) + cleanupEndpoint removes it.
	stale := testEndpoint(t)
	ln, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	if uln, ok := ln.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false)
	}
	_ = ln.Close()

	if _, err := dialLocal(ctx, stale); err == nil {
		t.Fatal("expected error dialing stale socket")
	}

	origGetUID := unixGetUID
	origVerify := unixVerifyPeer
	t.Cleanup(func() {
		unixGetUID = origGetUID
		unixVerifyPeer = origVerify
	})

	// 5. Socket UID mismatch.
	unixGetUID = func() int { return os.Getuid() + 1 }
	if _, err := dialLocal(ctx, stale); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Fatalf("expected UID mismatch error in dialLocal, got %v", err)
	}
	unixGetUID = origGetUID

	// cleanupEndpoint removes stale socket and leaves regular file intact.
	cleanupEndpoint(stale)
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale socket to be removed by cleanupEndpoint, stat err=%v", err)
	}
	cleanupEndpoint(reg)
	if _, err := os.Lstat(reg); err != nil {
		t.Fatalf("cleanupEndpoint must not remove regular file: %v", err)
	}

	// 6. Peer verification fails after dial succeeds.
	liveEP := testEndpoint(t)
	liveLn, err := listenLocal(liveEP)
	if err != nil {
		t.Fatalf("listenLocal: %v", err)
	}
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		if c, acceptErr := liveLn.Accept(); acceptErr == nil {
			_ = c.Close()
		}
	}()
	defer func() {
		_ = liveLn.Close()
		<-acceptDone
	}()

	unixVerifyPeer = func(net.Conn) error { return errors.New("peer rejected") }
	if _, err := dialLocal(ctx, liveEP); err == nil || !strings.Contains(err.Error(), "peer rejected") {
		t.Fatalf("expected peer rejected error, got %v", err)
	}
}
