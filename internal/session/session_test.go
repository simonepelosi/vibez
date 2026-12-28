package session

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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
