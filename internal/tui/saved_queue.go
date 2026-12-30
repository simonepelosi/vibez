package tui

import (
	"fmt"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/session"
	"github.com/simone-vibes/vibez/internal/tui/views"
)

// savedQueueMsg carries the queue read from disk for :restore.
type savedQueueMsg struct {
	queue   player.QueueSnapshot
	err     error
	authGen uint64
}

// SaveQueue writes the queue to disk for a later :restore. Call it once the
// program has stopped. An empty queue leaves the previous one in place.
func (m *Model) SaveQueue() error {
	r, ok := m.player.(player.QueueRestorer)
	if !ok || m.loggedOut {
		return nil
	}
	// Clearing the queue empties it here first. Quitting right after can close
	// the player before it catches up, so its copy may still hold the old queue.
	if len(m.queueTracks) == 0 {
		return nil
	}
	q := r.QueueSnapshot()
	for i := range q.Tracks {
		if q.Tracks[i].Title != "" {
			continue
		}
		// The player can hold a bare ID where the TUI knows the whole track.
		id := views.PlaybackID(q.Tracks[i])
		for _, t := range m.queueTracks {
			if views.PlaybackID(t) == id {
				t.Container = q.Tracks[i].Container
				q.Tracks[i] = t
				break
			}
		}
	}
	return session.Save(m.cfg.SessionsDir(), q)
}

// loadSavedQueue handles :restore.
func (m *Model) loadSavedQueue() tea.Cmd {
	if m.loggedOut {
		m.errMsg = "logged out of Apple Music (use :login to reconnect)"
		m.errExpiry = time.Now().Add(4 * time.Second)
		return nil
	}
	if m.player == nil {
		m.errMsg = "the audio engine is still starting"
		m.errExpiry = time.Now().Add(3 * time.Second)
		return nil
	}
	if _, ok := m.player.(player.QueueRestorer); !ok {
		m.errMsg = ":restore is only available in Apple Music mode"
		m.errExpiry = time.Now().Add(4 * time.Second)
		return nil
	}
	dir, gen := m.cfg.SessionsDir(), m.authGen
	return func() tea.Msg {
		q, err := session.Load(dir)
		return savedQueueMsg{queue: q, err: err, authGen: gen}
	}
}

// restoreSavedQueue replaces the queue with the saved one, paused. Radio and
// Discovery stay off, so their tracks come back as a normal queue.
func (m *Model) restoreSavedQueue(msg savedQueueMsg) tea.Cmd {
	if m.loggedOut || msg.authGen != m.authGen {
		return nil
	}
	if msg.err != nil {
		m.appendLog("[queue] restore: " + msg.err.Error())
		m.errMsg = msg.err.Error()
		m.errExpiry = time.Now().Add(4 * time.Second)
		return nil
	}
	r, ok := m.player.(player.QueueRestorer)
	if !ok {
		return nil
	}
	m.stopDiscovery(true)
	m.stopRadio()
	q := msg.queue
	// The player reads q.Tracks in the background, so edits here need a copy.
	m.queueTracks = slices.Clone(q.Tracks)
	m.queueIDs = make([]string, len(q.Tracks))
	for i, t := range q.Tracks {
		m.queueIDs[i] = views.PlaybackID(t)
	}
	m.queueMiniOffset = 0
	m.queue.SetTracks(m.queueTracks)
	if q.Index >= 0 && q.Index < len(q.Tracks) {
		m.queue.Select(q.Index)
	}
	tracks := "tracks"
	if len(q.Tracks) == 1 {
		tracks = "track"
	}
	m.appendLog(fmt.Sprintf("[queue] restored %d %s", len(q.Tracks), tracks))
	m.errMsg = fmt.Sprintf("✓ Restored %d %s, press space to play", len(q.Tracks), tracks)
	m.errExpiry = time.Now().Add(4 * time.Second)
	return m.playerCmd(func(player.Player) error { return r.RestoreQueue(q) })
}

// forgetSavedQueue drops the saved queue when the user clears the live one.
// Players without a saved queue leave the Apple Music one alone.
func (m *Model) forgetSavedQueue() {
	if _, ok := m.player.(player.QueueRestorer); ok {
		m.removeSavedQueue()
	}
}

var removeSavedSession = session.Remove

func (m *Model) removeSavedQueue() {
	if err := removeSavedSession(m.cfg.SessionsDir()); err != nil {
		m.appendLog("[queue] " + err.Error())
	}
}
