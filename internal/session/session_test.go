package session

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

// only returns the single session file in dir.
func only(t *testing.T, dir string) string {
	t.Helper()
	got, err := files(dir)
	if err != nil || len(got) != 1 {
		t.Fatalf("session files %v (err %v), want one", got, err)
	}
	return got[0]
}

func TestSaveKeepsOnlyTheNewest(t *testing.T) {
	dir := t.TempDir()
	var last string
	for _, id := range []string{"1", "2"} {
		if err := Save(dir, player.QueueSnapshot{Tracks: []provider.Track{{ID: id}}}); err != nil {
			t.Fatal(err)
		}
		if name := only(t, dir); name == last {
			t.Errorf("file name %s reused", name)
		} else {
			last = name
		}
	}
	if q, err := Load(dir); err != nil || q.Tracks[0].ID != "2" {
		t.Errorf("Load = %+v, %v; want track 2", q, err)
	}
}

func TestLoadPicksTheNewest(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for id, at := range map[string]time.Time{"old": now.Add(-time.Hour), "new": now, "older": now.Add(-48 * time.Hour)} {
		data := []byte(`{"entries":[{"track":{"ID":"` + id + `"}}]}`)
		if err := os.WriteFile(filepath.Join(dir, newName(at)), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if q, err := Load(dir); err != nil || q.Tracks[0].ID != "new" {
		t.Errorf("Load = %+v, %v; want the newest", q, err)
	}
}

func TestSaveLoadRemove(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vibez", "sessions")
	want := player.QueueSnapshot{
		Tracks: []provider.Track{
			{ID: "1", Title: "One", Duration: 3 * time.Minute, Container: provider.Container{Kind: "album", ID: "a1"}},
			{ID: "i.2", CatalogID: "2", Title: "Two", Genres: []string{"Rock"}},
		},
		Index:       1,
		Position:    83 * time.Second,
		RepeatMode:  player.RepeatModeAll,
		ShuffleMode: true,
	}
	if err := Save(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, want %+v", got, want)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(only(t, dir))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("mode = %o, want 600", perm)
		}
	}

	// A session that played nothing keeps the saved queue.
	if err := Save(dir, player.QueueSnapshot{}); err != nil {
		t.Fatal(err)
	}
	if got, err = Load(dir); err != nil || len(got.Tracks) != 2 {
		t.Errorf("after empty Save: %d tracks, err %v; want 2, nil", len(got.Tracks), err)
	}

	for range 2 { // removing a missing file is fine
		if err := Remove(dir); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Load(dir); !errors.Is(err, ErrNone) {
		t.Errorf("Load after Remove = %v, want ErrNone", err)
	}
	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 0 {
		t.Errorf("leftover files %v (err %v)", left, err)
	}
}

func TestSaveDropsLocalFile(t *testing.T) {
	dir := t.TempDir()
	q := player.QueueSnapshot{Tracks: []provider.Track{{ID: "1", LocalPath: "/music/a.flac", LocalFormat: "FLAC"}}}
	if err := Save(dir, q); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tracks[0].LocalPath != "" || got.Tracks[0].LocalFormat != "" {
		t.Errorf("local file saved: %+v", got.Tracks[0])
	}
	if q.Tracks[0].LocalPath == "" {
		t.Error("Save modified the caller's tracks")
	}
}

func TestLoadCorruptFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, newName(time.Now())), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || errors.Is(err, ErrNone) {
		t.Errorf("Load = %v, want a parse error", err)
	}
}

func TestEmptyDirAndEmptyEntries(t *testing.T) {
	if err := Save("", player.QueueSnapshot{Tracks: []provider.Track{{ID: "1"}}}); err != nil {
		t.Fatalf("Save empty dir = %v, want nil", err)
	}
	if _, err := Load(""); !errors.Is(err, ErrNone) {
		t.Fatalf("Load empty dir = %v, want ErrNone", err)
	}
	if err := Remove(""); err != nil {
		t.Fatalf("Remove empty dir = %v, want nil", err)
	}

	dir := t.TempDir()
	// Non-json files and subdirectories are ignored by files().
	if err := os.WriteFile(filepath.Join(dir, "ignore.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); !errors.Is(err, ErrNone) {
		t.Fatalf("Load with only non-session entries = %v, want ErrNone", err)
	}

	// Valid JSON with empty entries returns ErrNone.
	if err := os.WriteFile(filepath.Join(dir, newName(time.Now())), []byte(`{"entries":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); !errors.Is(err, ErrNone) {
		t.Fatalf("Load empty entries = %v, want ErrNone", err)
	}
}

func TestNotADirectoryErrors(t *testing.T) {
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	q := player.QueueSnapshot{Tracks: []provider.Track{{ID: "1"}}}
	if err := Save(notDir, q); err == nil || !strings.Contains(err.Error(), "creating sessions dir") {
		t.Errorf("Save(notDir) = %v, want creating sessions dir error", err)
	}

	origReadDir := osReadDir
	osReadDir = func(string) ([]os.DirEntry, error) { return nil, errors.New("not a directory") }
	t.Cleanup(func() { osReadDir = origReadDir })

	if _, err := Load(notDir); err == nil || !strings.Contains(err.Error(), "reading saved sessions") {
		t.Errorf("Load(notDir) = %v, want reading saved sessions error", err)
	}
	if err := Remove(notDir); err == nil || !strings.Contains(err.Error(), "reading saved sessions") {
		t.Errorf("Remove(notDir) = %v, want reading saved sessions error", err)
	}
}

func TestSaveErrorPaths(t *testing.T) {
	q := player.QueueSnapshot{Tracks: []provider.Track{{ID: "1"}}}

	t.Run("marshal error", func(t *testing.T) {
		wantErr := errors.New("marshal boom")
		orig := jsonMarshal
		jsonMarshal = func(any) ([]byte, error) { return nil, wantErr }
		t.Cleanup(func() { jsonMarshal = orig })

		if err := Save(t.TempDir(), q); !errors.Is(err, wantErr) {
			t.Fatalf("Save = %v, want %v", err, wantErr)
		}
	})

	t.Run("readDir error", func(t *testing.T) {
		wantErr := errors.New("readdir boom")
		orig := osReadDir
		osReadDir = func(string) ([]os.DirEntry, error) { return nil, wantErr }
		t.Cleanup(func() { osReadDir = orig })

		if err := Save(t.TempDir(), q); !errors.Is(err, wantErr) {
			t.Fatalf("Save = %v, want %v", err, wantErr)
		}
	})

	t.Run("createTemp error", func(t *testing.T) {
		wantErr := errors.New("createtemp boom")
		orig := osCreateTemp
		osCreateTemp = func(string, string) (*os.File, error) { return nil, wantErr }
		t.Cleanup(func() { osCreateTemp = orig })

		if err := Save(t.TempDir(), q); !errors.Is(err, wantErr) {
			t.Fatalf("Save = %v, want %v", err, wantErr)
		}
	})

	t.Run("write error on closed temp file", func(t *testing.T) {
		orig := osCreateTemp
		osCreateTemp = func(dir, pattern string) (*os.File, error) {
			f, err := orig(dir, pattern)
			if err != nil {
				return nil, err
			}
			if err := f.Close(); err != nil {
				return nil, err
			}
			return f, nil
		}
		t.Cleanup(func() { osCreateTemp = orig })

		if err := Save(t.TempDir(), q); err == nil || !strings.Contains(err.Error(), "writing queue") {
			t.Fatalf("Save = %v, want writing queue error", err)
		}
	})

	t.Run("rename error", func(t *testing.T) {
		wantErr := errors.New("rename boom")
		orig := osRename
		osRename = func(string, string) error { return wantErr }
		t.Cleanup(func() { osRename = orig })

		if err := Save(t.TempDir(), q); !errors.Is(err, wantErr) {
			t.Fatalf("Save = %v, want %v", err, wantErr)
		}
	})
}

func TestLoadReadFileError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, newName(time.Now())), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	wantErr := errors.New("readfile boom")
	orig := osReadFile
	osReadFile = func(string) ([]byte, error) { return nil, wantErr }
	t.Cleanup(func() { osReadFile = orig })

	if _, err := Load(dir); !errors.Is(err, wantErr) {
		t.Fatalf("Load = %v, want %v", err, wantErr)
	}
}

func TestRemoveAllErrorsAndNotExist(t *testing.T) {
	t.Run("non-notexist error is reported", func(t *testing.T) {
		wantErr := errors.New("remove boom")
		orig := osRemove
		osRemove = func(string) error { return wantErr }
		t.Cleanup(func() { osRemove = orig })

		if err := removeAll([]string{"/a", "/b"}); !errors.Is(err, wantErr) {
			t.Fatalf("removeAll = %v, want %v", err, wantErr)
		}
	})

	t.Run("ErrNotExist is ignored", func(t *testing.T) {
		orig := osRemove
		osRemove = func(string) error { return fs.ErrNotExist }
		t.Cleanup(func() { osRemove = orig })

		if err := removeAll([]string{"/missing"}); err != nil {
			t.Fatalf("removeAll(ErrNotExist) = %v, want nil", err)
		}
	})
}
