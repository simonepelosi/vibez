//go:build linux

package browserless

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCovCDMPathsLinux(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	chromeLib := filepath.Join(home, ".config", "google-chrome", "WidevineCdm", "4.10.2891.0", "_platform_specific", "linux_x64", "libwidevinecdm.so")
	if err := os.MkdirAll(filepath.Dir(chromeLib), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chromeLib, []byte("ELF"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := candidatePaths()
	if !slices.Contains(paths, chromeLib) {
		t.Fatalf("candidatePaths missing %q", chromeLib)
	}
	def := DefaultCDMPath()
	if !strings.HasSuffix(def, filepath.Join(".cache", "vibez", "cdm", "libwidevinecdm.so")) {
		t.Fatalf("DefaultCDMPath() = %q", def)
	}
	t.Setenv("HOME", "")
	if got := DefaultCDMPath(); got != "" {
		t.Fatalf("DefaultCDMPath(empty HOME) = %q, want empty", got)
	}
}
