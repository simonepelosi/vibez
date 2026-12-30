package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubTempFile struct {
	name     string
	chmodErr error
	writeErr error
	syncErr  error
	closeErr error
}

func (s *stubTempFile) Name() string            { return s.name }
func (s *stubTempFile) Chmod(os.FileMode) error { return s.chmodErr }
func (s *stubTempFile) Write(b []byte) (int, error) {
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	return len(b), nil
}
func (s *stubTempFile) Sync() error  { return s.syncErr }
func (s *stubTempFile) Close() error { return s.closeErr }

func TestConfigPath_WindowsAndErrors(t *testing.T) {
	origGOOS := runtimeGOOS
	origConfigDir := userConfigDir
	origHomeDir := userHomeDir
	t.Cleanup(func() {
		runtimeGOOS = origGOOS
		userConfigDir = origConfigDir
		userHomeDir = origHomeDir
	})

	runtimeGOOS = "windows"
	userConfigDir = func() (string, error) { return "/win/appdata", nil }
	got, err := ConfigPath("")
	if err != nil {
		t.Fatalf("ConfigPath(windows): %v", err)
	}
	want := filepath.Join("/win/appdata", "vibez", "config.json")
	if got != want {
		t.Errorf("ConfigPath(windows) = %q, want %q", got, want)
	}

	userConfigDir = func() (string, error) { return "", errors.New("no appdata") }
	if _, err := ConfigPath(""); err == nil || !strings.Contains(err.Error(), "config directory") {
		t.Fatalf("ConfigPath(windows err) = %v, want config directory error", err)
	}

	runtimeGOOS = "darwin"
	userHomeDir = func() (string, error) { return "", errors.New("no home") }
	if _, err := ConfigPath(""); err == nil || !strings.Contains(err.Error(), "home directory") {
		t.Fatalf("ConfigPath(unix err) = %v, want home directory error", err)
	}
	if _, err := Load(""); err == nil {
		t.Fatal("Load('') expected ConfigPath error, got nil")
	}
	if err := (&Config{}).Save(""); err == nil {
		t.Fatal("Save('') expected ConfigPath error, got nil")
	}
}

func TestSave_DefaultPathWhenUnsaved(t *testing.T) {
	origGOOS := runtimeGOOS
	origHomeDir := userHomeDir
	t.Cleanup(func() {
		runtimeGOOS = origGOOS
		userHomeDir = origHomeDir
	})

	home := t.TempDir()
	runtimeGOOS = "darwin"
	userHomeDir = func() (string, error) { return home, nil }

	cfg := &Config{StoreFront: "jp", AuthPort: 7777, Provider: "apple"}
	if err := cfg.Save(""); err != nil {
		t.Fatalf("Save('') default path: %v", err)
	}
	want := filepath.Join(home, ".config", "vibez", "config.json")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("default config file not created at %q: %v", want, err)
	}
}

func TestLoad_CreateDefaultSaveError(t *testing.T) {
	origCreateTemp := createTempConfig
	t.Cleanup(func() { createTempConfig = origCreateTemp })

	createTempConfig = func(_, _ string) (tempConfigFile, error) {
		return nil, errors.New("temp create boom")
	}

	path := filepath.Join(t.TempDir(), "missing", "config.json")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "creating default config") {
		t.Fatalf("Load missing with createTemp error = %v, want creating default config error", err)
	}
}

func TestSave_TempFileAndRenameErrors(t *testing.T) {
	origGOOS := runtimeGOOS
	origCreateTemp := createTempConfig
	origRename := renameConfig
	t.Cleanup(func() {
		runtimeGOOS = origGOOS
		createTempConfig = origCreateTemp
		renameConfig = origRename
	})

	dir := t.TempDir()
	target := filepath.Join(dir, "config.json")
	cfg := defaults()

	t.Run("create temp error", func(t *testing.T) {
		createTempConfig = func(_, _ string) (tempConfigFile, error) {
			return nil, errors.New("create fail")
		}
		if err := cfg.Save(target); err == nil || !strings.Contains(err.Error(), "creating temp config") {
			t.Fatalf("Save = %v, want creating temp config error", err)
		}
	})

	t.Run("chmod error", func(t *testing.T) {
		runtimeGOOS = "darwin"
		tmpPath := filepath.Join(dir, "chmod.tmp")
		createTempConfig = func(_, _ string) (tempConfigFile, error) {
			return &stubTempFile{name: tmpPath, chmodErr: errors.New("chmod fail")}, nil
		}
		if err := cfg.Save(target); err == nil || !strings.Contains(err.Error(), "chmod temp config") {
			t.Fatalf("Save = %v, want chmod temp config error", err)
		}
	})

	t.Run("write error", func(t *testing.T) {
		runtimeGOOS = "windows" // also covers skipping Chmod on Windows
		tmpPath := filepath.Join(dir, "write.tmp")
		createTempConfig = func(_, _ string) (tempConfigFile, error) {
			return &stubTempFile{name: tmpPath, writeErr: errors.New("write fail")}, nil
		}
		if err := cfg.Save(target); err == nil || !strings.Contains(err.Error(), "writing temp config") {
			t.Fatalf("Save = %v, want writing temp config error", err)
		}
	})

	t.Run("sync error", func(t *testing.T) {
		runtimeGOOS = "darwin"
		tmpPath := filepath.Join(dir, "sync.tmp")
		createTempConfig = func(_, _ string) (tempConfigFile, error) {
			return &stubTempFile{name: tmpPath, syncErr: errors.New("sync fail")}, nil
		}
		if err := cfg.Save(target); err == nil || !strings.Contains(err.Error(), "syncing temp config") {
			t.Fatalf("Save = %v, want syncing temp config error", err)
		}
	})

	t.Run("close error", func(t *testing.T) {
		runtimeGOOS = "darwin"
		tmpPath := filepath.Join(dir, "close.tmp")
		createTempConfig = func(_, _ string) (tempConfigFile, error) {
			return &stubTempFile{name: tmpPath, closeErr: errors.New("close fail")}, nil
		}
		if err := cfg.Save(target); err == nil || !strings.Contains(err.Error(), "closing temp config") {
			t.Fatalf("Save = %v, want closing temp config error", err)
		}
	})

	t.Run("rename error", func(t *testing.T) {
		runtimeGOOS = "darwin"
		tmpPath := filepath.Join(dir, "rename.tmp")
		createTempConfig = func(_, _ string) (tempConfigFile, error) {
			return &stubTempFile{name: tmpPath}, nil
		}
		renameConfig = func(_, _ string) error {
			return errors.New("rename fail")
		}
		if err := cfg.Save(target); err == nil || !strings.Contains(err.Error(), "replacing config") {
			t.Fatalf("Save = %v, want replacing config error", err)
		}
	})
}
