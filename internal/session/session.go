// Package session keeps the last session's queue on disk for :restore.
//
// Each session has its own file in one directory, named by the time it was
// saved and a random ID. Only the newest is kept for now.
package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

// ErrNone is returned by Load when no queue has been saved.
var ErrNone = errors.New("no saved queue to restore")

// Package-level seams for testing error paths.
var (
	jsonMarshal  = json.Marshal
	osReadDir    = os.ReadDir
	osCreateTemp = os.CreateTemp
	osRename     = os.Rename
	osReadFile   = os.ReadFile
	osRemove     = os.Remove
)

// entry stores Container next to its track, whose JSON form leaves it out.
type entry struct {
	Track     provider.Track     `json:"track"`
	Container provider.Container `json:"container"`
}

type file struct {
	Entries  []entry       `json:"entries"`
	Index    int           `json:"index"`
	Position time.Duration `json:"position_ns"`
	Repeat   int           `json:"repeat"`
	Shuffle  bool          `json:"shuffle"`
}

// files returns the saved sessions in dir, oldest first.
func files(dir string) ([]string, error) {
	if dir == "" {
		return nil, nil
	}
	entries, err := osReadDir(dir) // sorted by name, so by time
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("reading saved sessions: %w", err)
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && filepath.Ext(e.Name()) == ".json" {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

// newName returns a unique file name that sorts by time.
func newName(now time.Time) string {
	var id [4]byte
	_, _ = rand.Read(id[:]) // never fails
	return now.UTC().Format("20060102T150405.000Z") + "-" + hex.EncodeToString(id[:]) + ".json"
}

// Save writes q to a new session file in dir, readable only by the user, and
// removes the older ones. An empty queue is not written, so a session that
// played nothing keeps the previous one.
func Save(dir string, q player.QueueSnapshot) error {
	if dir == "" || len(q.Tracks) == 0 {
		return nil
	}
	f := file{
		Entries:  make([]entry, len(q.Tracks)),
		Index:    q.Index,
		Position: q.Position,
		Repeat:   q.RepeatMode,
		Shuffle:  q.ShuffleMode,
	}
	for i, t := range q.Tracks {
		// Local files are matched again when the track plays.
		t.LocalPath, t.LocalFormat = "", ""
		f.Entries[i] = entry{Track: t, Container: t.Container}
	}
	data, err := jsonMarshal(f)
	if err != nil {
		return fmt.Errorf("encoding queue: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating sessions dir: %w", err)
	}
	old, err := files(dir)
	if err != nil {
		return err
	}
	// CreateTemp makes the file 0600, and the rename keeps that.
	tmp, err := osCreateTemp(dir, ".queue-*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp queue: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op once renamed
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return fmt.Errorf("writing queue: %w", err)
	}
	if err := osRename(tmp.Name(), filepath.Join(dir, newName(time.Now()))); err != nil {
		return fmt.Errorf("saving queue: %w", err)
	}
	return removeAll(old)
}

// Load reads the newest queue saved in dir, or returns ErrNone.
func Load(dir string) (player.QueueSnapshot, error) {
	saved, err := files(dir)
	if err != nil {
		return player.QueueSnapshot{}, err
	}
	if len(saved) == 0 {
		return player.QueueSnapshot{}, ErrNone
	}
	data, err := osReadFile(saved[len(saved)-1])
	if err != nil {
		return player.QueueSnapshot{}, fmt.Errorf("reading saved queue: %w", err)
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return player.QueueSnapshot{}, fmt.Errorf("parsing saved queue: %w", err)
	}
	if len(f.Entries) == 0 {
		return player.QueueSnapshot{}, ErrNone
	}
	q := player.QueueSnapshot{
		Tracks:      make([]provider.Track, len(f.Entries)),
		Index:       f.Index,
		Position:    f.Position,
		RepeatMode:  f.Repeat,
		ShuffleMode: f.Shuffle,
	}
	for i, e := range f.Entries {
		q.Tracks[i] = e.Track
		q.Tracks[i].Container = e.Container
	}
	return q, nil
}

// Remove deletes every session saved in dir.
func Remove(dir string) error {
	saved, err := files(dir)
	if err != nil {
		return err
	}
	return removeAll(saved)
}

func removeAll(paths []string) error {
	var errs []error
	for _, p := range paths {
		if err := osRemove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("removing saved queue: %w", err))
		}
	}
	return errors.Join(errs...)
}
