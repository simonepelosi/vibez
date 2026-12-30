package local

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestVerifyRegularAudioPath(t *testing.T) {
	dir := t.TempDir()
	regFile := filepath.Join(dir, "song.flac")
	if err := os.WriteFile(regFile, []byte("fLaC"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := VerifyRegularAudioPath(regFile)
	if err != nil {
		t.Fatalf("VerifyRegularAudioPath(regular file) unexpected error: %v", err)
	}
	if got != filepath.Clean(regFile) {
		t.Fatalf("got %q, want %q", got, filepath.Clean(regFile))
	}

	for _, bad := range []string{"", "/tmp/bad\x00.flac"} {
		if isSafeAudioPathForOS(bad, runtime.GOOS) {
			t.Errorf("isSafeAudioPathForOS(%q, %q) = true, want false", bad, runtime.GOOS)
		}
	}

	for _, badWin := range []string{
		`\\evil.example\share\song.flac`,
		`//evil.example/share/song.flac`,
		`\\.\PhysicalDrive0`,
		`\??\C:\music\song.flac`,
		`//./PhysicalDrive0`,
		`C:relative.flac`,
		`music\song.flac`,
	} {
		if isSafeAudioPathForOS(badWin, "windows") {
			t.Errorf("isSafeAudioPathForOS(%q, windows) = true, want false", badWin)
		}
	}
	if !isSafeAudioPathForOS(`C:\Music\song.flac`, "windows") {
		t.Error("isSafeAudioPathForOS rejected valid Windows drive path")
	}

	cases := []struct {
		name string
		path string
	}{
		{"empty", ""},
		{"nul byte", regFile + "\x00.wav"},
		{"relative", "song.flac"},
		{"directory", dir},
		{"missing", filepath.Join(dir, "missing.flac")},
	}
	if runtime.GOOS == "windows" {
		cases = append(cases, struct {
			name string
			path string
		}{"device namespace", `\\.\NUL`})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := VerifyRegularAudioPath(tc.path); err == nil {
				t.Fatalf("VerifyRegularAudioPath(%q) unexpectedly succeeded", tc.path)
			}
		})
	}

	if runtime.GOOS != "windows" {
		t.Run("symlink to directory", func(t *testing.T) {
			link := filepath.Join(dir, "dirlink")
			if err := os.Symlink(dir, link); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			if _, err := VerifyRegularAudioPath(link); err == nil {
				t.Fatal("VerifyRegularAudioPath(symlink to dir) unexpectedly succeeded")
			}
		})
		t.Run("symlink to regular file", func(t *testing.T) {
			link := filepath.Join(dir, "filelink.flac")
			if err := os.Symlink(regFile, link); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			if _, err := VerifyRegularAudioPath(link); err == nil {
				t.Fatal("VerifyRegularAudioPath(symlink to file) unexpectedly succeeded")
			}
		})
	}

	t.Run("windows unsafe path check", func(t *testing.T) {
		origOS := audioPathOS
		t.Cleanup(func() { audioPathOS = origOS })
		audioPathOS = "windows"
		if _, err := VerifyRegularAudioPath("/tmp/song.flac"); err == nil {
			t.Fatal("expected error for non-drive path under windows OS mode")
		}
	})

	t.Run("invalid normalized audio path", func(t *testing.T) {
		origClean := cleanAudioPath
		t.Cleanup(func() { cleanAudioPath = origClean })
		cleanAudioPath = func(string) string { return "relative.flac" }
		if _, err := VerifyRegularAudioPath(regFile); err == nil {
			t.Fatal("expected error for invalid normalized audio path")
		}
	})

	t.Run("verify open regular audio failure", func(t *testing.T) {
		origVerify := verifyOpenRegularFn
		t.Cleanup(func() { verifyOpenRegularFn = origVerify })
		wantErr := errors.New("open verification failed")
		verifyOpenRegularFn = func(string, os.FileInfo) error { return wantErr }
		if _, err := VerifyRegularAudioPath(regFile); !errors.Is(err, wantErr) {
			t.Fatalf("got error %v, want %v", err, wantErr)
		}
	})
}
