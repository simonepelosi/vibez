//go:build linux

// Package local provides a Player backed by GStreamer for local audio files.
// It plays file:// URIs directly so no DRM, no WebView, no credentials needed.
package local

import (
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/simone-vibes/vibez/internal/audioquality"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/player/gst"
	"github.com/simone-vibes/vibez/internal/provider"
)

// gstEngine is the minimal GStreamer backend surface required by Player.
type gstEngine interface {
	PlayURI(string)
	Play()
	Pause()
	Stop()
	Seek(time.Duration)
	SetVolume(float64)
	SetEqualizer([]float64)
	Position() time.Duration
	Destroy()
}

// Player implements player.Player for local audio files using GStreamer.
type Player struct {
	gst        gstEngine
	mu         sync.RWMutex
	state      player.State
	bcast      player.Broadcast
	closed     bool
	q          queue
	allTracks  []provider.Track
	ended      bool
	done       chan struct{}
	pollWakeCh chan struct{}
	closeOnce  sync.Once
}

func newWithEngine(engine gstEngine) *Player {
	p := &Player{
		gst:        engine,
		state:      player.State{Volume: 1},
		q:          newQueue(),
		done:       make(chan struct{}),
		pollWakeCh: make(chan struct{}, 1),
	}
	go p.pollState()
	return p
}

type gstPlayerEngine interface {
	gstEngine
	OnEOS(func())
	OnError(func(error))
}

var (
	newGSTEngine      = func() (gstPlayerEngine, error) { return gst.New() }
	linuxPollInterval = 500 * time.Millisecond
)

// New creates a local Player backed by a GStreamer pipeline.
func New(_ func(string)) (*Player, error) {
	gstPlayer, err := newGSTEngine()
	if err != nil {
		return nil, fmt.Errorf("local player: %w", err)
	}
	p := newWithEngine(gstPlayer)
	gstPlayer.OnEOS(func() {
		_ = p.Next()
	})
	gstPlayer.OnError(func(e error) {
		p.mu.Lock()
		p.state.Error = provider.Clean(e.Error())
		s := p.state
		p.mu.Unlock()
		p.broadcast(s)
	})
	return p, nil
}

func (p *Player) signalPoll() {
	if p.pollWakeCh == nil {
		return
	}
	select {
	case p.pollWakeCh <- struct{}{}:
	default:
	}
}

func (p *Player) broadcast(s player.State) {
	p.mu.RLock()
	closed := p.closed
	p.mu.RUnlock()
	if closed {
		return
	}
	p.signalPoll()
	p.bcast.Send(s)
}

func (p *Player) currentState() player.State {
	p.mu.RLock()
	s := p.state
	p.mu.RUnlock()
	s.Position = p.gst.Position()
	return s
}

func (p *Player) playTrack(t provider.Track) {
	rawPath, ok := strings.CutPrefix(t.ID, "local:")
	if !ok || rawPath == "" {
		p.mu.Lock()
		p.state.Error = fmt.Sprintf("local player: invalid track ID %q", provider.Clean(t.ID))
		s := p.state
		p.mu.Unlock()
		p.broadcast(s)
		return
	}
	cleanPath, err := VerifyRegularAudioPath(rawPath)
	if err != nil {
		p.mu.Lock()
		p.state.Track = nil
		p.state.Playing = false
		p.state.Position = 0
		p.state.Error = provider.Clean(err.Error())
		s := p.state
		p.mu.Unlock()
		p.broadcast(s)
		return
	}
	uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(cleanPath)}).String()
	p.gst.PlayURI(uri)
	p.mu.Lock()
	p.ended = false
	p.state.Error = ""
	p.state.Track = &t
	p.state.Playing = true
	p.state.Position = 0
	s := p.state
	p.mu.Unlock()
	p.broadcast(s)
}

func (p *Player) Play() error {
	p.mu.Lock()
	if (p.ended || p.state.Track == nil) && p.q.cur >= 0 {
		if p.ended {
			p.q.restart()
		}
		p.ended = false
		t, _ := p.q.current()
		p.mu.Unlock()
		p.playTrack(t)
		return nil
	}
	p.state.Playing = true
	s := p.state
	p.mu.Unlock()
	p.gst.Play()
	p.broadcast(s)
	return nil
}

func (p *Player) Pause() error {
	p.gst.Pause()
	p.mu.Lock()
	p.state.Playing = false
	s := p.state
	p.mu.Unlock()
	p.broadcast(s)
	return nil
}

func (p *Player) Stop() error {
	p.gst.Stop()
	p.mu.Lock()
	p.state.Playing = false
	s := p.state
	p.mu.Unlock()
	p.broadcast(s)
	return nil
}

func (p *Player) Next() error {
	p.mu.Lock()
	if p.q.cur < 0 {
		p.mu.Unlock()
		return nil
	}
	if !p.q.advance(true) {
		p.ended = true
		p.state.Playing = false
		p.state.Position = 0
		s := p.state
		p.mu.Unlock()
		p.gst.Stop()
		p.broadcast(s)
		return nil
	}
	t, _ := p.q.current()
	p.mu.Unlock()
	p.playTrack(t)
	return nil
}

func (p *Player) Previous() error {
	p.mu.RLock()
	empty := p.q.cur < 0
	p.mu.RUnlock()
	if empty {
		return nil
	}
	if p.gst.Position() > 3*time.Second {
		p.gst.Seek(0)
		return nil
	}
	p.mu.Lock()
	if p.q.cur < 0 {
		p.mu.Unlock()
		return nil
	}
	if p.q.cur == 0 && !p.q.shuffle {
		p.q.cur = len(p.q.entries) - 1
	} else {
		p.q.previous()
	}
	t, _ := p.q.current()
	p.mu.Unlock()
	p.playTrack(t)
	return nil
}

// Seek reports the new position itself, because pollState stops while paused.
func (p *Player) Seek(pos time.Duration) error {
	pos = max(0, pos)
	p.mu.Lock()
	loaded := p.state.Track != nil && !p.ended
	if loaded {
		p.state.Position = pos
	}
	s := p.state
	p.mu.Unlock()
	p.gst.Seek(pos)
	if loaded {
		p.broadcast(s)
	}
	return nil
}

func (p *Player) SetVolume(v float64) error {
	if math.IsNaN(v) {
		v = 0
	}
	v = min(max(v, 0), 1)
	p.gst.SetVolume(v)
	p.mu.Lock()
	p.state.Volume = v
	s := p.state
	p.mu.Unlock()
	p.broadcast(s)
	return nil
}

func (p *Player) SetAudioBitrate(kbps int) error {
	if err := audioquality.Validate(kbps); err != nil {
		return err
	}
	return player.ErrAudioBitrateSavedPreferenceOnly
}

func (p *Player) SetQueue(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	p.mu.Lock()
	tracks := tracksForIDs(p.allTracks, ids)
	if len(tracks) == 0 {
		p.mu.Unlock()
		return nil
	}
	p.q.reset(tracks)
	t := tracks[0]
	p.mu.Unlock()
	p.playTrack(t)
	return nil
}

func (p *Player) SetPlaylist(_ string, startIdx int) error {
	p.mu.Lock()
	if p.q.cur < 0 {
		p.mu.Unlock()
		return nil
	}
	if startIdx < 0 || startIdx >= len(p.q.entries) {
		startIdx = 0
	}
	p.q.startAt(startIdx)
	t, _ := p.q.current()
	p.mu.Unlock()
	p.playTrack(t)
	return nil
}

func (p *Player) AppendQueue(ids []string) error {
	p.mu.Lock()
	extra := tracksForIDs(p.allTracks, ids)
	if len(extra) == 0 {
		p.mu.Unlock()
		return nil
	}
	start := p.q.cur < 0 || (p.ended && !p.state.Playing)
	p.q.add(extra, start)
	if start {
		p.ended = false
	}
	t := extra[0]
	p.mu.Unlock()
	if start {
		p.playTrack(t)
	}
	return nil
}

func (p *Player) SetRepeat(mode int) error {
	p.mu.Lock()
	p.q.repeat = mode
	p.state.RepeatMode = mode
	p.mu.Unlock()
	p.broadcast(p.currentState())
	return nil
}

func (p *Player) SetShuffle(on bool) error {
	p.mu.Lock()
	p.q.setShuffle(on)
	p.state.ShuffleMode = on
	p.mu.Unlock()
	p.broadcast(p.currentState())
	return nil
}

func (p *Player) SetEqualizer(bands []player.EQBand) error {
	if p.gst != nil {
		gains := make([]float64, len(bands))
		for i, b := range bands {
			gains[i] = b.Gain
		}
		p.gst.SetEqualizer(gains)
	}
	return nil
}

func (p *Player) RemoveFromQueue(idx int) error {
	p.mu.Lock()
	wasCurrent, succeeded, _ := p.q.remove(idx)
	if wasCurrent {
		p.state.Track = nil
		p.state.Playing = false
		p.state.Position = 0
		if !succeeded {
			p.q.restart()
		}
	}
	s := p.state
	p.mu.Unlock()
	if wasCurrent {
		p.gst.Stop()
	}
	p.broadcast(s)
	return nil
}

func (p *Player) MoveInQueue(from, to int) error {
	p.mu.Lock()
	p.q.move(from, to)
	p.mu.Unlock()
	return nil
}

func (p *Player) ClearQueue() error {
	p.gst.Stop()
	p.mu.Lock()
	p.q.clear()
	p.state.Track = nil
	p.state.Playing = false
	s := p.state
	p.mu.Unlock()
	p.broadcast(s)
	return nil
}

func (p *Player) GetState() (*player.State, error) {
	s := p.currentState()
	return &s, nil
}

// Queue returns a snapshot copy of the current local playback queue.
func (p *Player) Queue() []provider.Track {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]provider.Track, len(p.q.entries))
	for i, e := range p.q.entries {
		out[i] = e.track
	}
	return out
}

// QueueIndex returns the index of the currently active track in Queue(), or -1 when empty.
func (p *Player) QueueIndex() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.q.cur
}

func (p *Player) Subscribe() <-chan player.State {
	return p.bcast.Subscribe()
}

func (p *Player) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.mu.Unlock()
		close(p.done)
		p.bcast.Close()
		if p.gst != nil {
			p.gst.Destroy()
		}
	})
	return nil
}

// This replaces the internal queue with the given tracks. Called after
// the provider scans the music directory
func (p *Player) LoadTracks(tracks []provider.Track) {
	p.mu.Lock()
	p.allTracks = append([]provider.Track{}, tracks...)
	p.q.reset(tracks)
	p.mu.Unlock()
}

func tracksForIDs(tracks []provider.Track, ids []string) []provider.Track {
	byID := make(map[string]provider.Track, len(tracks))
	for _, t := range tracks {
		byID[t.ID] = t
	}
	out := make([]provider.Track, 0, len(ids))
	for _, id := range ids {
		if t, ok := byID[id]; ok {
			out = append(out, t)
		}
	}
	return out
}

func (p *Player) pollState() {
	var ticker *time.Ticker
	var tickC <-chan time.Time
	stopTicker := func() {
		if ticker != nil {
			ticker.Stop()
			ticker = nil
			tickC = nil
		}
	}
	defer stopTicker()

	syncTicker := func() {
		p.mu.RLock()
		playing := p.state.Playing
		p.mu.RUnlock()
		if playing {
			if ticker == nil {
				ticker = time.NewTicker(linuxPollInterval)
				tickC = ticker.C
			}
		} else {
			stopTicker()
		}
	}

	syncTicker()
	for {
		select {
		case <-p.done:
			return
		case <-p.pollWakeCh:
			syncTicker()
		case <-tickC:
			p.mu.RLock()
			playing := p.state.Playing
			p.mu.RUnlock()
			if !playing {
				stopTicker()
				continue
			}
			pos := p.gst.Position()
			p.mu.Lock()
			if p.state.Playing {
				p.state.Position = pos
			}
			s := p.state
			p.mu.Unlock()
			p.broadcast(s)
		}
	}
}
