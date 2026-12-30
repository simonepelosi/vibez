//go:build linux || darwin

package cdm

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

type fakeFileInfo struct {
	name string
	mode fs.FileMode
	sys  any
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 1 }
func (f fakeFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeFileInfo) Sys() any           { return f.sys }

func TestPathCheckUnixCoverage(t *testing.T) {
	origLstat := osLstat
	origStat := osStat
	origGeteuid := osGeteuid
	origOpen := syscallOpen
	origSame := osSameFile
	t.Cleanup(func() {
		osLstat = origLstat
		osStat = origStat
		osGeteuid = origGeteuid
		syscallOpen = origOpen
		osSameFile = origSame
	})

	// Empty path, control chars, relative path, windows paths, missing file
	if IsSafeAbsPath("") {
		t.Fatal("IsSafeAbsPath('') = true")
	}
	if IsSafeAbsPath("/tmp/bad\x00.so") {
		t.Fatal("IsSafeAbsPath with NUL = true")
	}
	if IsSafeAbsPath("relative/lib.so") {
		t.Fatal("IsSafeAbsPath(relative) = true")
	}
	if isSafePlatformAbsPath(`\\evil\share\a.dll`, "windows") {
		t.Fatal("expected UNC rejected")
	}
	if isSafePlatformAbsPath("C:", "windows") {
		t.Fatal("isSafePlatformAbsPath('C:', windows) = true")
	}
	if !isSafePlatformAbsPath(`C:\Users\me\a.dll`, "windows") {
		t.Fatal("expected valid Windows path accepted")
	}
	if _, err := ValidateLibraryPath("relative/lib.so"); err == nil {
		t.Fatal("expected relative path error")
	}
	if _, err := ValidateLibraryPath("/nonexistent-vibez-cdm-xyz/lib.so"); err == nil {
		t.Fatal("expected missing file error")
	}
	if _, err := OpenRegularNoFollow("/nonexistent-vibez-cdm-xyz/lib.so"); err == nil {
		t.Fatal("expected OpenRegularNoFollow error")
	}

	// Valid file + symlink + world-writable file + sticky world-writable parent dir
	dir := t.TempDir()
	libPath := filepath.Join(dir, "lib.dylib")
	if err := os.WriteFile(libPath, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "link.dylib")
	if err := os.Symlink(libPath, linkPath); err == nil {
		if _, err := ValidateLibraryPath(linkPath); err == nil {
			t.Fatal("expected symlink rejection")
		}
	}
	wwPath := filepath.Join(dir, "ww.dylib")
	if err := os.WriteFile(wwPath, []byte("abc"), 0o600); err == nil {
		_ = os.Chmod(wwPath, 0o666) //nolint:gosec // testing rejection
		if _, err := ValidateLibraryPath(wwPath); err == nil {
			t.Fatal("expected world-writable file rejection")
		}
	}
	wwDir := filepath.Join(dir, "wwdir")
	if err := os.Mkdir(wwDir, 0o750); err == nil {
		_ = os.Chmod(wwDir, 0o777|os.ModeSticky) //nolint:gosec // testing rejection
		inWW := filepath.Join(wwDir, "in.dylib")
		if err := os.WriteFile(inWW, []byte("abc"), 0o600); err == nil {
			if _, err := ValidateLibraryPath(inWW); err == nil {
				t.Fatal("expected world-writable parent dir rejection")
			}
		}
	}
	f, err := OpenRegularNoFollow(libPath)
	if err != nil {
		t.Fatalf("OpenRegularNoFollow(valid) = %v", err)
	}
	_ = f.Close()

	// isTrustedUnixOwner: non-Stat_t sys + negative euid
	if isTrustedUnixOwner(fakeFileInfo{mode: 0o600, sys: "not-stat"}) {
		t.Fatal("expected false for non-Stat_t")
	}
	osGeteuid = func() int { return -1 }
	if isTrustedUnixOwner(fakeFileInfo{mode: 0o600, sys: &syscall.Stat_t{Uid: 1}}) {
		t.Fatal("expected false for negative euid")
	}
	osGeteuid = origGeteuid

	// File untrusted owner
	if err := validatePlatformOwnershipAndPerms(libPath, fakeFileInfo{mode: 0o600, sys: &syscall.Stat_t{Uid: 999999}}); err == nil {
		t.Fatal("expected untrusted file owner error")
	}

	goodFileInfo, err := os.Lstat(libPath)
	if err != nil {
		t.Fatal(err)
	}

	// Parent Lstat error
	osLstat = func(string) (os.FileInfo, error) { return nil, errors.New("lstat boom") }
	if err := validatePlatformOwnershipAndPerms(libPath, goodFileInfo); err == nil {
		t.Fatal("expected parent lstat error")
	}

	// Parent is symlink
	osLstat = func(string) (os.FileInfo, error) {
		return fakeFileInfo{mode: os.ModeSymlink | 0o755, sys: &syscall.Stat_t{Uid: 0}}, nil
	}
	if err := validatePlatformOwnershipAndPerms(libPath, goodFileInfo); err == nil {
		t.Fatal("expected parent symlink error")
	}

	// Parent untrusted owner
	osLstat = func(string) (os.FileInfo, error) {
		return fakeFileInfo{mode: os.ModeDir | 0o755, sys: &syscall.Stat_t{Uid: 999999}}, nil
	}
	if err := validatePlatformOwnershipAndPerms(libPath, goodFileInfo); err == nil {
		t.Fatal("expected parent untrusted owner error")
	}
	osLstat = origLstat

	// Ancestor Stat error
	osStat = func(string) (os.FileInfo, error) { return nil, errors.New("stat boom") }
	if err := validatePlatformOwnershipAndPerms(libPath, goodFileInfo); err == nil {
		t.Fatal("expected ancestor stat error")
	}

	// Ancestor non-sticky world-writable
	osStat = func(string) (os.FileInfo, error) {
		return fakeFileInfo{mode: os.ModeDir | 0o777, sys: &syscall.Stat_t{Uid: 0}}, nil
	}
	if err := validatePlatformOwnershipAndPerms(libPath, goodFileInfo); err == nil {
		t.Fatal("expected ancestor world-writable error")
	}

	// Ancestor untrusted owner
	osStat = func(string) (os.FileInfo, error) {
		return fakeFileInfo{mode: os.ModeDir | 0o755, sys: &syscall.Stat_t{Uid: 999999}}, nil
	}
	if err := validatePlatformOwnershipAndPerms(libPath, goodFileInfo); err == nil {
		t.Fatal("expected ancestor untrusted owner error")
	}
	osStat = origStat

	// openCheckedFile: syscallOpen failure + osSameFile mismatch
	syscallOpen = func(string, int, uint32) (int, error) { return -1, errors.New("open boom") }
	if err := validatePlatformOwnershipAndPerms(libPath, goodFileInfo); err == nil {
		t.Fatal("expected syscallOpen error")
	}
	syscallOpen = origOpen

	osSameFile = func(os.FileInfo, os.FileInfo) bool { return false }
	if err := validatePlatformOwnershipAndPerms(libPath, goodFileInfo); err == nil {
		t.Fatal("expected SameFile TOCTOU error")
	}
	osSameFile = origSame
}
