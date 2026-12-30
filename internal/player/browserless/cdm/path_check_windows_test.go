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
	if _, err := ValidateLibraryPath(path); err == nil {
		t.Fatal("expected ValidateLibraryPath ownership/open error")
	}
	openCalls := 0
	winOpenCDM = func(p string) (*os.File, error) {
		openCalls++
		if openCalls == 1 {
			return origOpen(p)
		}
		return nil, errors.New("open failed on second call")
	}
	if _, err := OpenRegularNoFollow(path); err == nil {
		t.Fatal("expected OpenRegularNoFollow open error")
	}
	winOpenCDM = origOpen

	sameCalls := 0
	winSameCDMFile = func(a, b os.FileInfo) bool {
		sameCalls++
		return sameCalls == 1 && origSame(a, b)
	}
	if _, err := OpenRegularNoFollow(path); err == nil {
		t.Fatal("expected OpenRegularNoFollow identity mismatch error")
	}
	winSameCDMFile = origSame

	// Exercise shared IsSafeAbsPath / isSafePlatformAbsPath / ValidateLibraryPath branches on Windows.
	for _, bad := range []string{
		"",
		"C:\\bad\x00path",
		`\\server\share\cdm.dll`,
		"//server/share/cdm.dll",
		`\??\C:\cdm.dll`,
		"C:",
		"1:\\cdm.dll",
		"relative\\cdm.dll",
	} {
		if IsSafeAbsPath(bad) {
			t.Errorf("IsSafeAbsPath(%q) = true, want false", bad)
		}
	}
	if !isSafePlatformAbsPath("/usr/lib/cdm.so", "linux") || isSafePlatformAbsPath("rel", "linux") {
		t.Fatal("unexpected linux isSafePlatformAbsPath result")
	}
	if _, err := ValidateLibraryPath("relative\\cdm.dll"); err == nil {
		t.Fatal("expected ValidateLibraryPath invalid path error")
	}
	if _, err := ValidateLibraryPath(dir); err == nil {
		t.Fatal("expected ValidateLibraryPath non-regular directory error")
	}
}
