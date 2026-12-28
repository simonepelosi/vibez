package tui

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/session"
)

type restorePlayer struct {
	*mockPlayer
	queue    player.QueueSnapshot
	restored *player.QueueSnapshot
}

func (p *restorePlayer) QueueSnapshot() player.QueueSnapshot { return p.queue }
func (p *restorePlayer) RestoreQueue(q player.QueueSnapshot) error {
	p.restored = &q
	return nil
}

func twoTrackQueue() player.QueueSnapshot {
	return player.QueueSnapshot{
		Tracks:   []provider.Track{{ID: "1", Title: "One"}, {ID: "i.2", CatalogID: "2", Title: "Two"}},
		Index:    1,
		Position: time.Minute,
	}
}

// restoreModel returns a model whose config, and so its queue file, is in a
// temporary directory.
func restoreModel(t *testing.T, plyr player.Player) (m *Model, dir string) {
	t.Helper()
	cfg, err := config.Load(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.VibeBackend = "keyword"
	return New(cfg, &mockProvider{}, plyr, Options{}), cfg.SessionsDir()
}

func saveTestQueue(t *testing.T, dir string) {
	t.Helper()
	if err := session.Save(dir, twoTrackQueue()); err != nil {
		t.Fatal(err)
	}
}

func saved(dir string) bool {
	_, err := session.Load(dir)
	return !errors.Is(err, session.ErrNone)
}

func TestRestoreCommand(t *testing.T) {
	p := &restorePlayer{mockPlayer: newMockPlayer()}
	m, dir := restoreModel(t, p)
	saveTestQueue(t, dir)
	m.radio.enabled = true
	m.discovery.enabled = true

	cmd := m.restoreSavedQueue(m.executeCommand("restore")().(savedQueueMsg))
	if cmd == nil {
		t.Fatal("no restore command")
	}
	// Editing the queue before the player has copied it must not reach the player.
	m.queueTracks[0].ID = "edited"
	cmd()
	if p.restored != nil && p.restored.Tracks[0].ID != "1" {
		t.Error("the TUI and the player share the restored tracks")
	}
	if p.restored == nil || len(p.restored.Tracks) != 2 || p.restored.Index != 1 || p.restored.Position != time.Minute {
		t.Fatalf("player got %+v", p.restored)
	}
	if len(m.queueTracks) != 2 || len(m.queueIDs) != 2 || m.queueIDs[1] != "i.2" {
		t.Errorf("queue = %+v, ids %v", m.queueTracks, m.queueIDs)
	}
	if m.radio.enabled || m.discovery.enabled {
		t.Error("radio or discovery still on")
	}
	if p.playCalled || p.setQueueIDs != nil {
		t.Error("restore started playback")
	}
}

func TestRestoreCommandNothingSaved(t *testing.T) {
	p := &restorePlayer{mockPlayer: newMockPlayer()}
	m, _ := restoreModel(t, p)
	m.queueTracks = []provider.Track{{ID: "9"}}
	if cmd := m.restoreSavedQueue(m.executeCommand("restore")().(savedQueueMsg)); cmd != nil {
		t.Error("restored something")
	}
	if m.errMsg != session.ErrNone.Error() || len(m.queueTracks) != 1 {
		t.Errorf("errMsg %q, queue %v", m.errMsg, m.queueTracks)
	}
}

func TestRestoreIgnoredAfterLogout(t *testing.T) {
	p := &restorePlayer{mockPlayer: newMockPlayer()}
	m, dir := restoreModel(t, p)
	saveTestQueue(t, dir)
	msg := m.executeCommand("restore")().(savedQueueMsg)
	_ = m.executeCommand("logout")
	if cmd := m.restoreSavedQueue(msg); cmd != nil || len(m.queueTracks) != 0 {
		t.Error("queue restored after logout")
	}
	m.errMsg = ""
	if cmd := m.executeCommand("restore"); cmd != nil || m.errMsg == "" {
		t.Errorf("restore while logged out: cmd %v, message %q", cmd != nil, m.errMsg)
	}
}

func TestSaveQueue(t *testing.T) {
	p := &restorePlayer{mockPlayer: newMockPlayer(), queue: twoTrackQueue()}
	m, dir := restoreModel(t, p)
	// The player only knows this one by ID.
	p.queue.Tracks[0] = provider.Track{ID: "1", CatalogID: "1", Container: provider.Container{Kind: "album", ID: "a"}}
	m.queueTracks = []provider.Track{{ID: "1", Title: "One", Artist: "Someone"}}
	if err := m.SaveQueue(); err != nil {
		t.Fatal(err)
	}
	q, err := session.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := q.Tracks[0]; got.Title != "One" || got.Artist != "Someone" || got.Container.ID != "a" {
		t.Errorf("saved %+v", got)
	}

	// Nothing played: the saved queue stays.
	p.queue = player.QueueSnapshot{}
	if err := m.SaveQueue(); err != nil || !saved(dir) {
		t.Errorf("err %v, saved %v", err, saved(dir))
	}
}

func TestClearingQueueRemovesSavedOne(t *testing.T) {
	clearKey := func(m *Model) {
		for i, p := range m.panels {
			if p == m.queue {
				m.activePanel = i
			}
		}
		_ = m.handleNormalKey(tea.KeyPressMsg{}, "c")
	}
	for name, clearQueue := range map[string]func(*Model){
		"key":    clearKey,
		"ipc":    func(m *Model) { m.Update(QueueSyncMsg{}) },
		"logout": func(m *Model) { _ = m.executeCommand("logout") },
	} {
		p := &restorePlayer{mockPlayer: newMockPlayer(), queue: twoTrackQueue()}
		m, dir := restoreModel(t, p)
		m.queueTracks = twoTrackQueue().Tracks
		m.queueIDs = []string{"1", "i.2"}
		saveTestQueue(t, dir)
		clearQueue(m)
		if saved(dir) {
			t.Errorf("%s: saved queue still there", name)
		}
		// Quitting before the player has cleared its own queue must not save it.
		if _ = m.SaveQueue(); saved(dir) {
			t.Errorf("%s: queue saved again on quit", name)
		}
	}

	// --local and --demo share the config directory but save no queue.
	m, dir := restoreModel(t, newMockPlayer())
	saveTestQueue(t, dir)
	clearKey(m)
	if !saved(dir) {
		t.Error("clearing a local queue removed the Apple Music one")
	}
	if _ = m.executeCommand("restore"); m.errMsg == "" {
		t.Error("no message for :restore in local mode")
	}
}
