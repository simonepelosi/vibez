//go:build windows

package browserless

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCovCDMPathsWindows(t *testing.T) {
	root := t.TempDir()
	localApp := filepath.Join(root, "Local")
	roaming := filepath.Join(root, "Roaming")
	prog := filepath.Join(root, "ProgramFiles")
	t.Setenv("LOCALAPPDATA", localApp)
	t.Setenv("APPDATA", roaming)
	t.Setenv("ProgramFiles", prog)
	t.Setenv("ProgramFiles(x86)", "relative/bad")

	dll := filepath.Join(localApp, "Google", "Chrome", "User Data", "WidevineCdm", "4.10.0", "_platform_specific", "win_x64", cdmLibName)
	if err := os.MkdirAll(filepath.Dir(dll), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dll, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := candidatePaths()
	if !slices.Contains(paths, dll) {
		t.Fatalf("candidatePaths missing %q", dll)
	}
	def := DefaultCDMPath()
	if !strings.HasSuffix(def, cdmLibName) {
		t.Fatalf("DefaultCDMPath() = %q", def)
	}

	if got := absEnvPath("ProgramFiles(x86)"); got != "" {
		t.Fatalf("absEnvPath relative = %q, want empty", got)
	}
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("USERPROFILE", root)
	if got := DefaultCDMPath(); !strings.HasSuffix(got, cdmLibName) {
		t.Fatalf("DefaultCDMPath(USERPROFILE fallback) = %q", got)
	}
	t.Setenv("USERPROFILE", "")
	_ = DefaultCDMPath()

	// Exercise findCDM skipping invalid candidates (cdm_finder.go:164).
	origCand := cdmCandidatePaths
	t.Cleanup(func() { cdmCandidatePaths = origCand })
	t.Setenv("VIBEZ_CDM_PATH", "")
	cdmCandidatePaths = func() []string {
		return []string{filepath.Join(root, "does-not-exist.dll")}
	}
	if p, _ := findCDM(nil); p != "" {
		t.Fatalf("findCDM(missing) = %q, want empty", p)
	}
}
