//go:build windows

package cdm

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPathCheckWindows(t *testing.T) {
	origOpen := winOpenCDM
	origSame := winSameCDMFile
	t.Cleanup(func() {
		winOpenCDM = origOpen
		winSameCDMFile = origSame
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "widevinecdm.dll")
	if err := os.WriteFile(path, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePlatformOwnershipAndPerms(path, info); err != nil {
		t.Fatalf("validatePlatformOwnershipAndPerms: %v", err)
	}
	f, err := OpenRegularNoFollow(path)
	if err != nil {
		t.Fatalf("OpenRegularNoFollow: %v", err)
	}
	_ = f.Close()

	if _, err := OpenRegularNoFollow(filepath.Join(dir, "missing.dll")); err == nil {
		t.Fatal("expected error for missing file")
	}
	if err := validatePlatformOwnershipAndPerms(filepath.Join(dir, "missing.dll"), info); err == nil {
		t.Fatal("expected open error for missing file")
	}
	other := filepath.Join(dir, "other.dll")
	if err := os.WriteFile(other, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validatePlatformOwnershipAndPerms(other, info); err == nil {
		t.Fatal("expected SameFile identity mismatch error")
	}

	winOpenCDM = func(string) (*os.File, error) { return nil, errors.New("open failed") }
	if _, err := OpenRegularNoFollow(path); err == nil {
		t.Fatal("expected OpenRegularNoFollow open error")
	}
	winOpenCDM = origOpen

	winSameCDMFile = func(os.FileInfo, os.FileInfo) bool { return false }
	if _, err := OpenRegularNoFollow(path); err == nil {
		t.Fatal("expected OpenRegularNoFollow identity mismatch error")
	}
}
