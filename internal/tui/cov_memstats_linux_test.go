//go:build linux

package tui

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCovMemStatsLinux(t *testing.T) {
	if got := fmtBytes(512); got != "512B" {
		t.Fatalf("fmtBytes(512) = %q", got)
	}
	if got := fmtBytes(2 << 10); got != "2K" {
		t.Fatalf("fmtBytes(2K) = %q", got)
	}
	if got := fmtBytes(3 << 20); got != "3M" {
		t.Fatalf("fmtBytes(3M) = %q", got)
	}
	if got := fmtBytes(2 << 30); got != "2.0G" {
		t.Fatalf("fmtBytes(2G) = %q", got)
	}
	if got := readSmapsRollup(-1); got != 0 {
		t.Fatalf("readSmapsRollup(-1) = %d, want 0", got)
	}
	if got := readVmRSS(-1); got != 0 {
		t.Fatalf("readVmRSS(-1) = %d, want 0", got)
	}
	if got := readPSS(-1); got != 0 {
		t.Fatalf("readPSS(-1) = %d, want 0", got)
	}
	_ = readVmRSS(os.Getpid())
	_ = collectMemStats()

	// Empty proc files hit the trailing return 0 in readSmapsRollup and readVmRSS.
	emptyPath := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(emptyPath, []byte("OtherKey: 1 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	origOpen := openProcFile
	t.Cleanup(func() { openProcFile = origOpen })
	openProcFile = func(string) (*os.File, error) { return os.Open(emptyPath) } //nolint:gosec // test temp file
	if got := readSmapsRollup(1); got != 0 {
		t.Fatalf("readSmapsRollup(empty) = %d, want 0", got)
	}
	if got := readVmRSS(1); got != 0 {
		t.Fatalf("readVmRSS(empty) = %d, want 0", got)
	}
}
