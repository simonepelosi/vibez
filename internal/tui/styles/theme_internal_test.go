package styles

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCustomThemeFixture(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	themesDir := filepath.Join(dir, "themes")
	if err := os.MkdirAll(themesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(themesDir, name+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoadTheme_OpenError(t *testing.T) {
	dir := writeCustomThemeFixture(t, "openfail", `{"primary":"#112233"}`)
	wantErr := errors.New("open failed")
	orig := osOpen
	osOpen = func(string) (*os.File, error) { return nil, wantErr }
	t.Cleanup(func() { osOpen = orig })

	theme, err := LoadTheme("openfail", dir)
	if !errors.Is(err, wantErr) {
		t.Fatalf("LoadTheme error = %v, want %v", err, wantErr)
	}
	if theme.Primary != DefaultTheme().Primary {
		t.Errorf("theme.Primary = %q, want default %q", theme.Primary, DefaultTheme().Primary)
	}
}

func TestLoadTheme_SameFileMismatch(t *testing.T) {
	dir := writeCustomThemeFixture(t, "toctou", `{"primary":"#112233"}`)
	orig := sameFile
	sameFile = func(os.FileInfo, os.FileInfo) bool { return false }
	t.Cleanup(func() { sameFile = orig })

	theme, err := LoadTheme("toctou", dir)
	if err == nil || !strings.Contains(err.Error(), "file changed while opening") {
		t.Fatalf("LoadTheme error = %v, want file changed while opening", err)
	}
	if theme.Primary != DefaultTheme().Primary {
		t.Errorf("theme.Primary = %q, want default %q", theme.Primary, DefaultTheme().Primary)
	}
}

func TestLoadTheme_ReadError(t *testing.T) {
	dir := writeCustomThemeFixture(t, "readfail", `{"primary":"#112233"}`)
	wantErr := errors.New("read failed")
	orig := readAll
	readAll = func(io.Reader) ([]byte, error) { return nil, wantErr }
	t.Cleanup(func() { readAll = orig })

	theme, err := LoadTheme("readfail", dir)
	if !errors.Is(err, wantErr) {
		t.Fatalf("LoadTheme error = %v, want %v", err, wantErr)
	}
	if theme.Primary != DefaultTheme().Primary {
		t.Errorf("theme.Primary = %q, want default %q", theme.Primary, DefaultTheme().Primary)
	}
}
