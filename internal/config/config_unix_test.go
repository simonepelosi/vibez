//go:build !windows

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsurePrivatePermissions_SkipsDifferentOwner(t *testing.T) {
	origUID := currentUID
	t.Cleanup(func() { currentUID = origUID })

	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil { //nolint:gosec // intentional permissive fixture
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil { //nolint:gosec // intentional permissive fixture
		t.Fatal(err)
	}

	currentUID = func() int { return os.Getuid() + 1 }
	ensurePrivatePermissions(path)

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("permissions changed to %o for file owned by another user, want 644", info.Mode().Perm())
	}
}
