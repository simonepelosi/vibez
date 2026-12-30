//go:build !windows

package local

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyOpenRegularAudioUnixErrors(t *testing.T) {
	dir := t.TempDir()
	fileA := filepath.Join(dir, "a.flac")
	fileB := filepath.Join(dir, "b.flac")
	if err := os.WriteFile(fileA, []byte("fLaC"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("fLaC"), 0o600); err != nil {
		t.Fatal(err)
	}

	infoA, err := os.Lstat(fileA)
	if err != nil {
		t.Fatal(err)
	}

	if err := verifyOpenRegularAudio(filepath.Join(dir, "missing.flac"), infoA); err == nil {
		t.Fatal("expected error opening missing file")
	}

	if err := verifyOpenRegularAudio(fileB, infoA); err == nil {
		t.Fatal("expected error when opened file identity differs from expected stat")
	}
}
