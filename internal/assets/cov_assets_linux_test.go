//go:build linux

package assets

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAssetsLinuxEdgeCases(t *testing.T) {
	// Default dataHome via HOME and default XDG_DATA_DIRS when unset.
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_DATA_DIRS", "")
	t.Setenv("PATH", "")

	wantHome := filepath.Join(root, ".local", "share")
	if got := dataHome(); got != wantHome {
		t.Fatalf("dataHome() = %q, want %q", got, wantHome)
	}
	dirs := dataDirs()
	if len(dirs) < 3 {
		t.Fatalf("dataDirs() = %v, want home + defaults", dirs)
	}

	// installedIcon skips non-dir entries in hicolor, missing apps dir, and non-matching files.
	hicolor := filepath.Join(root, "xdg", "icons", "hicolor")
	if err := os.MkdirAll(filepath.Join(hicolor, "noapps"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(hicolor, "48x48", "apps"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hicolor, "index.theme"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hicolor, "48x48", "apps", "other.png"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "xdg"))
	t.Setenv("XDG_DATA_DIRS", filepath.Join(root, "empty-sys"))
	if got := installedIcon(); got != "" {
		t.Fatalf("installedIcon() = %q, want empty", got)
	}

	// MkdirAll failure when XDG_DATA_HOME points to a regular file.
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", blocker)
	if got := InstallIcon(); got != "" {
		t.Fatalf("InstallIcon() with file blocker = %q, want empty", got)
	}
	InstallDesktopEntry()

	// writeAtomicFile failure when destination is a directory.
	badBase := filepath.Join(root, "dirfail")
	if err := os.MkdirAll(filepath.Join(badBase, "icons", "hicolor", "scalable", "apps", AppID+".svg"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(badBase, "applications", AppID+".desktop"), 0o750); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", badBase)
	// Note: installedIcon/installedDesktopEntry sees directory with matching name, so test writeAtomicFile failure via read-only dir.
	roBase := filepath.Join(root, "robase")
	roApps := filepath.Join(roBase, "applications")
	roIcons := filepath.Join(roBase, "icons", "hicolor", "scalable", "apps")
	if err := os.MkdirAll(roApps, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(roIcons, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roApps, 0o500); err != nil { //nolint:gosec // G302: read-only test directory
		t.Fatal(err)
	}
	if err := os.Chmod(roIcons, 0o500); err != nil { //nolint:gosec // G302: read-only test directory
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(roApps, 0o750)  //nolint:gosec // G302: restore test directory permissions
		_ = os.Chmod(roIcons, 0o750) //nolint:gosec // G302: restore test directory permissions
	})
	t.Setenv("XDG_DATA_HOME", roBase)
	_ = InstallIcon()
	InstallDesktopEntry()

	// Unset HOME and XDG_DATA_HOME -> dataHome() == "" and removeLegacy returns early.
	t.Setenv("HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	if got := dataHome(); got != "" {
		t.Fatalf("dataHome() with unset HOME = %q, want empty", got)
	}
	if got := InstallIcon(); got != "" {
		t.Fatalf("InstallIcon() with empty dataHome = %q, want empty", got)
	}
	InstallDesktopEntry()
}
