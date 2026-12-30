//go:build darwin || windows

package assets

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func isolateCacheDir(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	cache := filepath.Join(root, "Library", "Caches")
	t.Setenv("HOME", root)
	t.Setenv("LocalAppData", cache)
	return cache
}

func TestInstallIcon_WritesToUserCacheDir(t *testing.T) {
	cache := isolateCacheDir(t)

	got := InstallIcon()
	want := filepath.Join(cache, "vibez", "vibez.svg")
	if got != want {
		t.Fatalf("InstallIcon() = %q, want %q", got, want)
	}
	data, err := os.ReadFile(got) //nolint:gosec // test fixture path
	if err != nil {
		t.Fatalf("ReadFile(%q): %v", got, err)
	}
	if len(Icon) == 0 || !bytes.Equal(data, Icon) {
		t.Fatal("written icon does not match embedded Icon")
	}
}

func TestInstallIcon_UserCacheDirError(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("LocalAppData", "")

	if got := InstallIcon(); got != "" {
		t.Fatalf("InstallIcon() = %q, want empty string when cache dir unavailable", got)
	}
}

func TestInstallIcon_MkdirAllError(t *testing.T) {
	cache := isolateCacheDir(t)
	if err := os.MkdirAll(cache, 0o750); err != nil {
		t.Fatalf("MkdirAll cache: %v", err)
	}
	blocker := filepath.Join(cache, "vibez")
	if err := os.WriteFile(blocker, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatalf("WriteFile blocker: %v", err)
	}

	if got := InstallIcon(); got != "" {
		t.Fatalf("InstallIcon() = %q, want empty string on MkdirAll failure", got)
	}
}

func TestInstallIcon_WriteAtomicFileError(t *testing.T) {
	cache := isolateCacheDir(t)
	dstAsDir := filepath.Join(cache, "vibez", "vibez.svg")
	if err := os.MkdirAll(dstAsDir, 0o750); err != nil {
		t.Fatalf("MkdirAll dstAsDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dstAsDir, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile keep: %v", err)
	}

	if got := InstallIcon(); got != "" {
		t.Fatalf("InstallIcon() = %q, want empty string on writeAtomicFile failure", got)
	}
}

func TestInstallDesktopEntry_DesktopNoOp(t *testing.T) {
	InstallDesktopEntry()
	if !strings.Contains(string(DesktopEntry), "\nIcon="+AppID+"\n") {
		t.Errorf("embedded desktop entry missing Icon=%s:\n%s", AppID, DesktopEntry)
	}
}
