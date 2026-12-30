//go:build linux || darwin || windows

package browserless

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/simone-vibes/vibez/internal/audioquality"
	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/player/browserless/cdm"
	"github.com/simone-vibes/vibez/internal/player/browserless/license"
	localplayer "github.com/simone-vibes/vibez/internal/player/local"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/provider/apple"
	"github.com/simone-vibes/vibez/internal/provider/local"
)

type audioSink interface {
	PlayURI(uri string)
	SetNextURI(uri string)
	Play()
	Pause()
	Stop()
	Seek(d time.Duration)
	SetVolume(v float64)
	SetEqualizer(gains []float64)
	Position() time.Duration
	OnEOS(fn func())
	OnError(fn func(error))
	OnStreamStart(fn func(uri string))
	Destroy()
}

const (
	staleStreamAge      = 15 * time.Minute
	autoRecoverCooldown = 30 * time.Second
)

type preparedNext struct {
	idx        int
	track      provider.Track
	streamURL  string
	duration   time.Duration
	preparedAt time.Time
	failedErr  string
}

// Player implements player.Player without a web browser, using an in-process
// Widevine CDM and audio streaming pipeline.
type Player struct {
	cfg          *config.Config
	provider     *apple.AppleProvider
	cdmEngine    playerCDM
	licClient    *license.Client
	streamer     *StreamServer
	sink         audioSink
	localMatcher *local.Matcher

	// OnSessionExpired is invoked at most once per expiry cycle when Apple's
	// MZPlay endpoint rejects the user token with 401/403. Call
	// ResetSessionExpired after re-authentication succeeds.
	OnSessionExpired func()

	mu                 sync.RWMutex
	closed             bool
	sinkMu             sync.RWMutex
	sinkDestroyed      bool
	state              player.State
	bcast              player.Broadcast
	queue              []provider.Track
	idx                int
	queueGen           uint64 // bumped by each request to replace or clear the queue
	playCtx            context.CancelFunc
	playGen            uint64
	loadTimeout        time.Duration // 0 uses defaultLoadTimeout (45s)
	prefetchCtx        context.CancelFunc
	prefetchGen        uint64
	nextPrep           *preparedNext
	stagedPreps        map[string]*preparedNext // URIs handed to sink since current track started
	curStream          string                   // stream ID of the track sink is playing
	curStreamURL       string                   // base loopback stream URL for current track
	curStreamAt        time.Time                // timestamp when curStream was prepared/committed
	seekOffset         time.Duration            // start offset of the current segment after Seek
	streamErr          string                   // specific cause from onFail for curStream
	resumeTrackID      string                   // track ID eligible for timestamp-preserving resume on Play
	resumePos          time.Duration            // saved playback position across mid-stream errors
	autoRecoveredTrack string                   // track ID of last automatic mid-stream recovery
	autoRecoveredAt    time.Time                // timestamp of last automatic mid-stream recovery
	nowFn              func() time.Time         // optional clock override for tests
	equivIDs           sync.Map                 // withdrawn catalog ID -> current one (#297)
	equivIDCount       atomic.Int32             // approximate entry count capping equivIDs growth
	ended              bool                     // queue played through to the end
	shufflePlayed      map[string]bool          // track IDs already played in this shuffle pass
	shuffleCurID       string                   // track ID last marked played by shuffleNextLocked
	shuffleNextID      string                   // track ID picked to play next under shuffle
	shuffleNewPass     bool                     // shuffleNextID opens a new repeat-all pass
	sessionExpiredOnce sync.Once
	highFreqPos        bool
	doneCh             chan struct{}
	pollWakeCh         chan struct{}
	closeOnce          sync.Once
	bgWg               sync.WaitGroup
}

type playerCDM interface {
	cdmRunner
	Close() error
}

var (
	playerEnsureCDM       = EnsureCDM
	playerNewCDM          = func(path string) (playerCDM, error) { return cdm.New(path) }
	playerNewStreamServer = newStreamServerWithCDM
	playerNewAudioSink    = newAudioSink
	playerFilepathAbs     = filepath.Abs
	playerSeekTarget      = func(s *StreamServer, streamID string, pos time.Duration) (int, time.Duration, bool) {
		return s.SeekTarget(streamID, pos)
	}
	defaultPositionPollInterval  = 500 * time.Millisecond
	highFreqPositionPollInterval = 250 * time.Millisecond
)

const maxEquivIDCache = 4096

// ResetSessionExpired re-arms OnSessionExpired and drops storefront-specific
// cached equivalent catalog IDs after a successful re-login.
func (p *Player) ResetSessionExpired() {
	p.mu.Lock()
	p.sessionExpiredOnce = sync.Once{}
	p.mu.Unlock()
	p.equivIDs.Clear()
	p.equivIDCount.Store(0)
}

func (p *Player) storeEquivID(oldID, newID string) {
	if _, loaded := p.equivIDs.Load(oldID); loaded {
		p.equivIDs.Store(oldID, newID)
		return
	}
	if p.equivIDCount.Load() >= maxEquivIDCache {
		p.equivIDs.Clear()
		p.equivIDCount.Store(0)
	}
	if _, loaded := p.equivIDs.Swap(oldID, newID); !loaded {
		p.equivIDCount.Add(1)
	}
}

// SetLocalMatcher configures a local lossless file matcher for hybrid playback.
// When a queued track matches a local lossless file in the matcher's index,
// the player plays the local file instead of the AAC stream.
func (p *Player) SetLocalMatcher(m *local.Matcher) {
	p.mu.Lock()
	p.localMatcher = m
	p.mu.Unlock()
}

// prepareTrack prepares t's stream under catalogID. A library song whose
// catalog ID Apple has withdrawn (its release was re-issued under new IDs)
// fails as unavailable (#297); it is retried once under the current catalog
// song of the same length, and the mapping is remembered so later plays go
// straight there. It returns the catalog ID that was prepared.
func (p *Player) prepareTrack(ctx context.Context, prov *apple.AppleProvider, streamer *StreamServer, t provider.Track, catalogID string, prefer256k bool) (string, string, time.Duration, error) {
	return p.prepareTrackWith(ctx, prov, func(ctx context.Context, id string) (string, time.Duration, error) {
		return streamer.PrepareTrack(ctx, id, prefer256k)
	}, t, catalogID)
}

func (p *Player) prepareTrackWith(
	ctx context.Context,
	prov *apple.AppleProvider,
	prepareFn func(ctx context.Context, id string) (string, time.Duration, error),
	t provider.Track,
	catalogID string,
) (string, string, time.Duration, error) {
	if v, ok := p.equivIDs.Load(catalogID); ok {
		catalogID = v.(string)
	}
	streamURL, duration, err := prepareFn(ctx, catalogID)
	if !errors.Is(err, license.ErrTrackUnavailable) || prov == nil || ctx.Err() != nil ||
		!strings.HasPrefix(t.ID, "i.") || strings.HasPrefix(catalogID, "i.") {
		return catalogID, streamURL, duration, err
	}
	alt, lookupErr := prov.EquivalentCatalogSongID(ctx, t.ID, catalogID, t.Duration, t.ContentRating)
	if lookupErr != nil {
		return catalogID, streamURL, duration, err
	}
	altURL, altDur, altErr := prepareFn(ctx, alt)
	if altErr != nil {
		return catalogID, "", 0, altErr
	}
	p.storeEquivID(catalogID, alt)
	return alt, altURL, altDur, nil
}

// backfillEquivalent points t at the replacement catalog song id. A track
// queued by ID alone has no metadata yet, because the lookup under the
// withdrawn ID found nothing; it is fetched under the replacement instead.
func backfillEquivalent(ctx context.Context, prov *apple.AppleProvider, t provider.Track, id string) provider.Track {
	t.CatalogID = id
	if t.Title != "" || prov == nil {
		return t
	}
	if fetched, err := prov.GetCatalogTracks(ctx, []string{id}); err == nil && len(fetched) > 0 {
		meta := fetched[0]
		meta.ID = t.ID
		meta.Container = t.Container
		meta.CatalogID = id
		return meta
	}
	return t
}

func localFileURI(path string) string {
	if abs, err := playerFilepathAbs(path); err == nil {
		path = abs
	}
	slashed := filepath.ToSlash(path)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

func (p *Player) withSink(fn func(audioSink)) {
	p.sinkMu.RLock()
	defer p.sinkMu.RUnlock()
	if !p.sinkDestroyed && p.sink != nil {
		fn(p.sink)
	}
}

func (p *Player) sinkPosition() (pos time.Duration, ok bool) {
	p.sinkMu.RLock()
	defer p.sinkMu.RUnlock()
	if p.sinkDestroyed || p.sink == nil {
		return 0, false
	}
	return p.sink.Position(), true
}

// New creates a ready browserless Player.
func New(cfg *config.Config, prov *apple.AppleProvider, progress ...func(string)) (*Player, error) {
	cdmPath, err := playerEnsureCDM(progress...)
	if err != nil {
		return nil, fmt.Errorf("browserless cdm: %w", err)
	}

	cdmEngine, err := playerNewCDM(cdmPath)
	if err != nil {
		return nil, fmt.Errorf("browserless init cdm: %w", err)
	}

	licClient := license.NewClient(cfg)
	streamer, err := playerNewStreamServer(cdmEngine, licClient)
	if err != nil {
		_ = cdmEngine.Close()
		return nil, fmt.Errorf("browserless stream server: %w", err)
	}

	sink, err := playerNewAudioSink()
	if err != nil {
		_ = streamer.Close()
		_ = cdmEngine.Close()
		return nil, fmt.Errorf("browserless audio sink: %w", err)
	}

	p := &Player{
		cfg:        cfg,
		provider:   prov,
		cdmEngine:  cdmEngine,
		licClient:  licClient,
		streamer:   streamer,
		sink:       sink,
		doneCh:     make(chan struct{}),
		pollWakeCh: make(chan struct{}, 1),
		state: player.State{
			Volume:  1.0,
			Bitrate: 256,
		},
	}

	p.sink.OnStreamStart(p.handleStreamStart)
	p.sink.OnEOS(p.handleSinkEOS)
	p.streamer.onFail = p.handleStreamFail
	p.streamer.onLog = func(msg string) {
		p.mu.RLock()
		closed := p.closed
		s := p.state
		p.mu.RUnlock()
		if !closed {
			p.bcast.SendLog(s, msg)
		}
	}
	p.sink.OnError(p.handleSinkError)

	p.bgWg.Go(p.pollPosition)

	return p, nil
}

func (p *Player) now() time.Time {
	if p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func (p *Player) isPreparedFreshLocked(prep *preparedNext) bool {
	return prep != nil && prep.failedErr == "" && (prep.preparedAt.IsZero() || p.now().Sub(prep.preparedAt) <= staleStreamAge)
}

func (p *Player) isCurStreamStaleLocked() bool {
	return p.curStreamURL != "" && !p.curStreamAt.IsZero() && p.now().Sub(p.curStreamAt) > staleStreamAge
}

func (p *Player) clearResumeLocked() {
	p.resumeTrackID = ""
	p.resumePos = 0
}

func (p *Player) handleSinkEOS() {
	p.mu.RLock()
	closed := p.closed
	playing := p.state.Playing
	loading := p.state.Loading
	hasURL := p.curStreamURL != ""
	streamErr := p.streamErr
	seekOff := p.seekOffset
	var dur time.Duration
	if p.state.Track != nil {
		dur = p.state.Track.Duration
	}
	p.mu.RUnlock()

	if closed || !playing || loading || !hasURL || streamErr != "" {
		return
	}
	sinkPos, ok := p.sinkPosition()
	if !ok {
		return
	}
	pos := seekOff + sinkPos
	if dur > 5*time.Second && pos < dur-5*time.Second {
		// Ignore premature EOS
		return
	}
	_ = p.Next()
}

func (p *Player) handleStreamFail(streamID string, err error) {
	if err == nil {
		return
	}
	errMsg := err.Error()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if streamID != p.curStream {
		clearNext := false
		matchedStaged := false
		if p.nextPrep != nil && streamIDFromURL(p.nextPrep.streamURL) == streamID {
			p.nextPrep.failedErr = errMsg
			p.nextPrep = nil
			clearNext = true
			matchedStaged = true
		}
		for _, prep := range p.stagedPreps {
			if prep != nil && streamIDFromURL(prep.streamURL) == streamID {
				prep.failedErr = errMsg
				matchedStaged = true
			}
		}
		s := p.state
		shouldReprefetch := matchedStaged && p.state.Playing && !p.state.Loading
		p.mu.Unlock()
		if clearNext {
			p.withSink(func(sk audioSink) { sk.SetNextURI("") })
		}
		if matchedStaged {
			p.bcast.SendLog(s, "[stream] prefetched track failed: "+errMsg)
			if shouldReprefetch {
				p.scheduleNextPrefetch()
			}
		}
		return
	}
	p.streamErr = errMsg
	p.mu.Unlock()
	p.handleActiveStreamFailure(errMsg, "[stream] ")
}

func (p *Player) handleSinkError(e error) {
	if e == nil {
		return
	}
	p.handleActiveStreamFailure(e.Error(), "[sink] ")
}

func (p *Player) handleActiveStreamFailure(errMsg, logPrefix string) {
	sinkPos, hasSinkPos := p.sinkPosition()

	p.mu.Lock()
	if p.closed || p.state.Loading || p.ended || (p.curStreamURL == "" && !p.state.Playing) {
		p.mu.Unlock()
		return
	}

	var track provider.Track
	hasTrack := false
	if p.state.Track != nil {
		track = *p.state.Track
		hasTrack = true
	} else if p.idx >= 0 && p.idx < len(p.queue) {
		track = p.queue[p.idx]
		hasTrack = true
	}

	savedPos := p.state.Position
	if hasSinkPos && sinkPos > 0 {
		if livePos := p.seekOffset + sinkPos; livePos > savedPos {
			savedPos = livePos
		}
	}
	dur := track.Duration
	if dur > 0 && savedPos > dur {
		savedPos = dur
	}

	errText := errMsg
	if p.streamErr != "" {
		errText = p.streamErr
	}
	wasPlaying := p.state.Playing
	now := p.now()
	canRecover := wasPlaying && hasTrack && p.streamer != nil &&
		(dur == 0 || savedPos < dur-2*time.Second) &&
		(p.autoRecoveredTrack != track.ID || now.Sub(p.autoRecoveredAt) > autoRecoverCooldown)

	p.curStream = ""
	p.curStreamURL = ""
	p.curStreamAt = time.Time{}
	p.streamErr = ""
	p.cancelPrefetchLocked()
	p.stagedPreps = nil
	p.state.Position = savedPos

	if canRecover {
		p.autoRecoveredTrack = track.ID
		p.autoRecoveredAt = now
		p.clearResumeLocked()
		p.state.Playing = false
		p.state.Loading = true
		s := p.state
		p.mu.Unlock()

		p.withSink(func(sk audioSink) { sk.Stop() })
		p.signalPoll()
		p.bcast.SendLog(s, fmt.Sprintf("[recover] resuming %s at %s: %s", provider.Clean(track.ID), savedPos.Round(time.Second), provider.Clean(errText)))
		p.playTrackAt(track, savedPos)
		return
	}

	p.state.Playing = false
	p.state.Loading = false
	if hasTrack && savedPos > 0 && (dur == 0 || savedPos < dur-2*time.Second) {
		p.resumeTrackID = track.ID
		p.resumePos = savedPos
	}
	s := p.state
	s.Error = errText
	p.mu.Unlock()

	p.withSink(func(sk audioSink) { sk.Stop() })
	p.signalPoll()
	p.bcast.SendLog(s, logPrefix+errText)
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

// SetHighFreqPosition switches position polling between the 250ms cadence
// (used when synced lyrics are visible) and the 500ms default cadence.
func (p *Player) SetHighFreqPosition(enabled bool) {
	p.mu.Lock()
	if p.highFreqPos == enabled {
		p.mu.Unlock()
		return
	}
	p.highFreqPos = enabled
	p.mu.Unlock()
	p.signalPoll()
}

func (p *Player) pollPosition() {
	var ticker *time.Ticker
	var tickC <-chan time.Time
	var currentInterval time.Duration
	stopTicker := func() {
		if ticker != nil {
			ticker.Stop()
			ticker = nil
			tickC = nil
			currentInterval = 0
		}
	}
	defer stopTicker()

	syncTicker := func() bool {
		p.mu.RLock()
		closed := p.closed
		active := p.state.Playing && !p.state.Loading
		wantInterval := defaultPositionPollInterval
		if p.highFreqPos {
			wantInterval = highFreqPositionPollInterval
		}
		p.mu.RUnlock()
		if closed {
			return false
		}
		if active {
			if ticker == nil {
				ticker = time.NewTicker(wantInterval)
				tickC = ticker.C
				currentInterval = wantInterval
			} else if currentInterval != wantInterval {
				ticker.Reset(wantInterval)
				currentInterval = wantInterval
			}
		} else {
			stopTicker()
		}
		return true
	}

	if !syncTicker() {
		return
	}

	for {
		select {
		case <-p.doneCh:
			return
		case <-p.pollWakeCh:
			if !syncTicker() {
				return
			}
		case <-tickC:
			p.mu.RLock()
			closed := p.closed
			active := p.state.Playing && !p.state.Loading
			p.mu.RUnlock()

			if closed {
				return
			}
			if !active {
				stopTicker()
				continue
			}
			pos, ok := p.sinkPosition()
			if !ok {
				return
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				return
			}
			p.state.Position = p.seekOffset + pos
			s := p.state
			p.mu.Unlock()
			p.bcast.Send(s)
		}
	}
}

func (p *Player) cancelPrefetchLocked() {
	p.prefetchGen++
	if p.prefetchCtx != nil {
		p.prefetchCtx()
		p.prefetchCtx = nil
	}
	p.nextPrep = nil
	if !p.closed {
		p.withSink(func(s audioSink) { s.SetNextURI("") })
	}
}

func (p *Player) nextCandidateLocked() (int, provider.Track, bool) {
	if len(p.queue) == 0 || !p.state.Playing {
		return 0, provider.Track{}, false
	}
	switch {
	case p.state.RepeatMode == player.RepeatModeOne:
		if p.idx >= 0 && p.idx < len(p.queue) {
			return p.idx, p.queue[p.idx], true
		}
	case p.state.ShuffleMode && len(p.queue) > 1:
		if nextIdx, ok := p.shuffleNextLocked(); ok {
			return nextIdx, p.queue[nextIdx], true
		}
		return 0, provider.Track{}, false
	case p.idx+1 < len(p.queue):
		return p.idx + 1, p.queue[p.idx+1], true
	case p.state.RepeatMode == player.RepeatModeAll:
		return 0, p.queue[0], true
	}
	return 0, provider.Track{}, false
}

// shuffleNextLocked returns the queue index that plays after the current
// track under shuffle: a random track not yet played in this pass. Once every
// track has played, repeat-all starts a new pass and repeat-off ends playback.
// The pick is kept until it plays, so prefetch and Next agree on it. Tracks
// are keyed by ID, which survives queue edits. A new pass only takes effect
// when playback reaches its first track, so changing repeat or the queue
// before then still sees the finished pass. Requires p.mu held for writing.
func (p *Player) shuffleNextLocked() (int, bool) {
	if p.shufflePlayed == nil {
		p.shufflePlayed = make(map[string]bool)
	}
	cur := ""
	if p.idx >= 0 && p.idx < len(p.queue) {
		cur = p.queue[p.idx].ID
	}
	if cur != p.shuffleCurID {
		p.shuffleCurID = cur
		if p.shuffleNewPass {
			clear(p.shufflePlayed)
			p.shuffleNewPass = false
			p.shuffleNextID = ""
		}
		if cur != "" {
			p.shufflePlayed[cur] = true
		}
	}
	if p.shuffleNewPass && p.state.RepeatMode != player.RepeatModeAll {
		p.shuffleNewPass = false
		p.shuffleNextID = ""
	}
	if p.shuffleNextID != "" {
		if i, ok := p.shuffleIndexLocked(p.shuffleNextID); ok && (p.shuffleNewPass || !p.shufflePlayed[p.shuffleNextID]) {
			return i, true
		}
		p.shuffleNextID = ""
		p.shuffleNewPass = false
	}
	var candidates []int
	for i, t := range p.queue {
		if !p.shufflePlayed[t.ID] {
			candidates = append(candidates, i)
		}
	}
	if len(candidates) == 0 {
		if p.state.RepeatMode != player.RepeatModeAll {
			return 0, false
		}
		// Every track has played: the next pick opens a new pass. It
		// avoids the current track, and falls back to another position
		// when every entry shares the current track's ID.
		for i, t := range p.queue {
			if t.ID != cur {
				candidates = append(candidates, i)
			}
		}
		if len(candidates) == 0 {
			for i := range p.queue {
				if i != p.idx {
					candidates = append(candidates, i)
				}
			}
		}
		if len(candidates) == 0 {
			return 0, false
		}
		p.shuffleNewPass = true
	}
	nextIdx := candidates[rand.Intn(len(candidates))] //nolint:gosec // G404: weak random is sufficient for music shuffle
	p.shuffleNextID = p.queue[nextIdx].ID
	return nextIdx, true
}

// shuffleIndexLocked returns the queue index of the track with the given ID,
// preferring one other than the current position. Requires p.mu held.
func (p *Player) shuffleIndexLocked(id string) (int, bool) {
	found := -1
	for i, t := range p.queue {
		if t.ID != id {
			continue
		}
		if i != p.idx {
			return i, true
		}
		found = i
	}
	return found, found >= 0
}

// resetShuffleLocked starts a new shuffle pass. Requires p.mu held for writing.
func (p *Player) resetShuffleLocked() {
	clear(p.shufflePlayed)
	p.shuffleCurID = ""
	p.shuffleNextID = ""
	p.shuffleNewPass = false
}

func (p *Player) handleStreamStart(uri string) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	var prep *preparedNext
	if uri != "" && p.stagedPreps != nil {
		prep = p.stagedPreps[uri]
	}
	if prep == nil {
		prep = p.nextPrep
	}
	if prep == nil {
		p.mu.Unlock()
		return
	}
	p.playGen++
	if p.playCtx != nil {
		p.playCtx()
		p.playCtx = nil
	}
	p.cancelPrefetchLocked()
	p.stagedPreps = nil

	if prep.failedErr != "" || !p.isPreparedFreshLocked(prep) {
		reason := "stale"
		if prep.failedErr != "" {
			reason = prep.failedErr
		}
		p.curStream = ""
		p.curStreamURL = ""
		p.curStreamAt = time.Time{}
		p.clearResumeLocked()
		p.state.Playing = false
		p.state.Loading = true
		track := prep.track
		idx := prep.idx
		if idx >= 0 && idx < len(p.queue) && p.queue[idx].ID == track.ID {
			p.idx = idx
		}
		s := p.state
		p.mu.Unlock()
		p.withSink(func(sk audioSink) { sk.Stop() })
		p.bcast.SendLog(s, "[recover] restarting prefetched track: "+provider.Clean(reason))
		p.playTrack(track)
		return
	}

	idx := prep.idx
	if idx < 0 || idx >= len(p.queue) || p.queue[idx].ID != prep.track.ID {
		found := -1
		for i, qt := range p.queue {
			if qt.ID == prep.track.ID {
				found = i
				break
			}
		}
		if found >= 0 {
			idx = found
		} else {
			// The track playbin already committed to was removed from the queue
			// after about-to-finish. Keep p.idx at prep.idx-1 so the following
			// prefetch/advance targets the item now sitting at prep.idx.
			idx = max(-1, min(prep.idx-1, len(p.queue)-1))
		}
	}
	p.idx = idx
	tCopy := prep.track
	if prep.duration > 0 && tCopy.Duration == 0 {
		tCopy.Duration = prep.duration
	}
	p.state.Track = &tCopy
	p.state.Loading = false
	p.state.PlayID++
	p.state.Playing = true
	p.state.Position = 0
	p.state.Error = ""
	p.streamErr = ""
	p.clearResumeLocked()
	p.autoRecoveredTrack = ""
	p.autoRecoveredAt = time.Time{}
	p.seekOffset = 0
	p.ended = false
	p.curStream = streamIDFromURL(prep.streamURL)
	p.curStreamURL = prep.streamURL
	if prep.preparedAt.IsZero() {
		p.curStreamAt = p.now()
	} else {
		p.curStreamAt = prep.preparedAt
	}
	s := p.state
	p.mu.Unlock()
	p.signalPoll()
	p.bcast.Send(s)
	p.logHybridTrack(s, tCopy)
	p.scheduleNextPrefetch()
}

func (p *Player) logHybridTrack(s player.State, t provider.Track) {
	if t.LocalPath == "" {
		return
	}
	format := t.LocalFormat
	if format == "" {
		format = local.LosslessFormatLabel(t.LocalPath)
	}
	p.bcast.SendLog(s, fmt.Sprintf("[hybrid] playing local %s: %s", format, filepath.Base(t.LocalPath)))
}

func (p *Player) scheduleNextPrefetch() {
	p.mu.Lock()
	p.cancelPrefetchLocked()
	if p.closed || (p.streamer == nil && p.localMatcher == nil) {
		p.mu.Unlock()
		return
	}
	nextIdx, nextTrack, ok := p.nextCandidateLocked()
	if !ok {
		p.mu.Unlock()
		return
	}
	//nolint:gosec // G118: cancel is stored in p.prefetchCtx and called on track change, Stop, ClearQueue, or Close
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	p.prefetchCtx = cancel
	gen := p.prefetchGen
	prefer256k := p.state.Bitrate >= 256
	streamer := p.streamer
	prov := p.provider
	matcher := p.localMatcher
	p.bgWg.Add(1)
	p.mu.Unlock()
	go func() {
		defer p.bgWg.Done()
		catalogID := nextTrack.CatalogID
		if catalogID == "" {
			catalogID = nextTrack.ID
		}
		if strings.HasPrefix(catalogID, "i.") && prov != nil {
			if resolved, err := prov.ResolveCatalogSongID(ctx, catalogID); err == nil && resolved != "" {
				catalogID = resolved
				nextTrack.CatalogID = resolved
			}
		}
		if nextTrack.Title == "" && prov != nil && catalogID != "" && !strings.HasPrefix(catalogID, "i.") {
			if fetched, err := prov.GetCatalogTracks(ctx, []string{catalogID}); err == nil && len(fetched) > 0 {
				meta := fetched[0]
				meta.ID = nextTrack.ID
				meta.Container = nextTrack.Container
				meta.CatalogID = catalogID
				nextTrack = meta
			}
		}
		if matcher != nil {
			match, matched := matcher.Match(nextTrack)
			if !matched && nextTrack.ISRC == "" && prov != nil && catalogID != "" && !strings.HasPrefix(catalogID, "i.") {
				if fetched, err := prov.GetCatalogTracks(ctx, []string{catalogID}); err == nil && len(fetched) > 0 && fetched[0].ISRC != "" {
					nextTrack.ISRC = fetched[0].ISRC
					match, matched = matcher.Match(nextTrack)
				}
			}
			if matched {
				if cleanPath, err := localplayer.VerifyRegularAudioPath(match.Path); err == nil {
					nextTrack.LocalPath = cleanPath
					nextTrack.LocalFormat = match.Format
					localURI := localFileURI(cleanPath)
					p.mu.Lock()
					if p.closed || p.prefetchGen != gen || ctx.Err() != nil {
						p.mu.Unlock()
						return
					}
					if nextIdx >= 0 && nextIdx < len(p.queue) && p.queue[nextIdx].ID == nextTrack.ID {
						p.queue[nextIdx].LocalPath = cleanPath
						p.queue[nextIdx].LocalFormat = match.Format
					}
					prep := &preparedNext{
						idx:        nextIdx,
						track:      nextTrack,
						streamURL:  localURI,
						duration:   nextTrack.Duration,
						preparedAt: p.now(),
					}
					p.nextPrep = prep
					if p.stagedPreps == nil {
						p.stagedPreps = make(map[string]*preparedNext)
					}
					p.stagedPreps[localURI] = prep
					p.mu.Unlock()
					p.withSink(func(s audioSink) { s.SetNextURI(localURI) })
					return
				}
			}
		}
		if streamer == nil {
			return
		}
		preparedID, streamURL, duration, err := p.prepareTrack(ctx, prov, streamer, nextTrack, catalogID, prefer256k)
		if err != nil || ctx.Err() != nil {
			return
		}
		if preparedID != catalogID {
			nextTrack = backfillEquivalent(ctx, prov, nextTrack, preparedID)
		}
		p.mu.Lock()
		if p.closed || p.prefetchGen != gen || ctx.Err() != nil {
			p.mu.Unlock()
			return
		}
		prep := &preparedNext{
			idx:        nextIdx,
			track:      nextTrack,
			streamURL:  streamURL,
			duration:   duration,
			preparedAt: p.now(),
		}
		p.nextPrep = prep
		if p.stagedPreps == nil {
			p.stagedPreps = make(map[string]*preparedNext)
		}
		p.stagedPreps[streamURL] = prep
		p.mu.Unlock()
		p.withSink(func(s audioSink) { s.SetNextURI(streamURL) })
	}()
}

const defaultLoadTimeout = 45 * time.Second

func (p *Player) trackLoadTimeout() time.Duration {
	if p.loadTimeout > 0 {
		return p.loadTimeout
	}
	return defaultLoadTimeout
}

// afterUnavailableLocked bypasses repeat-one. Repeat-all may wrap to a
// playable song, but must never retry an ID that just failed in this chain.
func (p *Player) afterUnavailableLocked(unavailable map[string]bool) (provider.Track, bool) {
	if p.state.ShuffleMode && len(p.queue) > 1 {
		if idx, ok := p.shuffleAvailableLocked(unavailable); ok {
			p.idx = idx
			return p.queue[idx], true
		}
		// Nothing left to play: drop the pick so a later Next does not
		// reuse a failed track.
		p.shuffleNextID = ""
		p.shuffleNewPass = false
	} else {
		for step := 1; step < len(p.queue); step++ {
			idx := p.idx + step
			if idx >= len(p.queue) && p.state.RepeatMode != player.RepeatModeAll {
				break
			}
			idx %= len(p.queue)
			if !unavailable[p.queue[idx].ID] {
				p.idx = idx
				return p.queue[idx], true
			}
		}
	}
	return provider.Track{}, false
}

// shuffleAvailableLocked picks the next shuffle track that has not failed in
// this chain of skips. The failures are marked as played before every pick,
// because shuffle state can be cleared partway through the chain (shuffle
// turned on, or a new repeat-all pass), and it crosses at most one pass
// boundary, so a queue where every track fails stops. Requires p.mu held.
func (p *Player) shuffleAvailableLocked(unavailable map[string]bool) (int, bool) {
	for pass := 0; ; pass++ {
		if p.shufflePlayed == nil {
			p.shufflePlayed = make(map[string]bool)
		}
		for id := range unavailable {
			p.shufflePlayed[id] = true
		}
		idx, ok := p.shuffleNextLocked()
		if !ok {
			return 0, false
		}
		if !p.shuffleNewPass {
			return idx, true
		}
		if pass == 1 {
			return 0, false
		}
		p.resetShuffleLocked()
	}
}

func (p *Player) playTrack(t provider.Track) {
	p.playTrackAt(t, 0)
}

func (p *Player) playTrackAt(t provider.Track, resumePos time.Duration) {
	p.loadTrack(t, resumePos, nil, 0)
}

// loadTrack carries unavailable IDs only through one chain of automatic skips.
// A fresh play (including a user retry) always starts with a clean slate.
func (p *Player) loadTrack(t provider.Track, resumePos time.Duration, unavailable map[string]bool, previousGen uint64) {
	if resumePos < 0 || (t.Duration > 0 && resumePos >= t.Duration-2*time.Second) {
		resumePos = 0
	}
	p.mu.Lock()
	if unavailable != nil && p.playGen != previousGen {
		p.mu.Unlock()
		return
	}
	if p.playCtx != nil {
		p.playCtx()
		p.playCtx = nil
	}
	p.cancelPrefetchLocked()
	p.stagedPreps = nil
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.playGen++
	gen := p.playGen
	loadTimeout := p.trackLoadTimeout()
	//nolint:gosec // G118: cancel is stored in p.playCtx and called on track change, Stop, ClearQueue, or Close
	ctx, cancel := context.WithTimeout(context.Background(), loadTimeout)
	p.playCtx = cancel

	p.clearResumeLocked()
	if resumePos == 0 && p.autoRecoveredTrack != t.ID {
		p.autoRecoveredTrack = ""
		p.autoRecoveredAt = time.Time{}
	}
	p.state.Track = &t
	p.state.Loading = true
	p.state.Playing = false
	p.state.Position = resumePos
	p.state.Error = ""
	p.streamErr = ""
	p.seekOffset = resumePos
	p.ended = false
	p.curStream = ""
	p.curStreamURL = ""
	p.curStreamAt = time.Time{}
	s := p.state
	prefer256k := p.state.Bitrate >= 256
	streamer := p.streamer
	prov := p.provider
	matcher := p.localMatcher
	p.bgWg.Add(1)
	p.mu.Unlock()
	p.signalPoll()
	p.bcast.Send(s)

	go func() {
		defer p.bgWg.Done()
		catalogID := t.CatalogID
		if catalogID == "" {
			catalogID = t.ID
		}
		// If it's a library ID (starts with "i."), resolve catalog ID
		if strings.HasPrefix(catalogID, "i.") && prov != nil {
			resolved, err := prov.ResolveCatalogSongID(ctx, catalogID)
			if err == nil && resolved != "" {
				catalogID = resolved
				t.CatalogID = resolved
				p.mu.Lock()
				if !p.closed && p.playGen == gen && ctx.Err() == nil {
					tCopy := t
					p.state.Track = &tCopy
				}
				p.mu.Unlock()
			} else if !errors.Is(ctx.Err(), context.Canceled) {
				// Playback goes on with the library ID, which Apple reports
				// as unavailable; say why so the skip is diagnosable.
				reason := "no catalog ID"
				if err != nil {
					reason = err.Error()
				}
				p.mu.RLock()
				active := !p.closed && p.playGen == gen
				s := p.state
				p.mu.RUnlock()
				if active {
					p.bcast.SendLog(s, "[resolve] "+catalogID+": "+reason)
				}
			}
		}

		// Backfill full metadata (Title, Artist, Album, ArtworkURL, Duration)
		// for library-ID or placeholder tracks so MPRIS, Lyrics, Discord RPC,
		// Last.fm, and the TUI Now Playing panel have complete track info.
		backfilledCatalog := false
		if t.Title == "" && prov != nil && catalogID != "" && !strings.HasPrefix(catalogID, "i.") {
			backfilledCatalog = true
			if fetched, err := prov.GetCatalogTracks(ctx, []string{catalogID}); err == nil && len(fetched) > 0 {
				meta := fetched[0]
				meta.ID = t.ID
				meta.Container = t.Container
				meta.CatalogID = catalogID
				t = meta
				p.mu.Lock()
				if !p.closed && p.playGen == gen && ctx.Err() == nil {
					tCopy := t
					p.state.Track = &tCopy
				}
				p.mu.Unlock()
			}
		}

		if matcher != nil {
			match, matched := matcher.Match(t)
			if !matched && !backfilledCatalog && t.ISRC == "" && prov != nil && catalogID != "" && !strings.HasPrefix(catalogID, "i.") {
				if fetched, err := prov.GetCatalogTracks(ctx, []string{catalogID}); err == nil && len(fetched) > 0 && fetched[0].ISRC != "" {
					t.ISRC = fetched[0].ISRC
					match, matched = matcher.Match(t)
				}
			}
			if matched {
				if cleanPath, err := localplayer.VerifyRegularAudioPath(match.Path); err == nil {
					t.LocalPath = cleanPath
					t.LocalFormat = match.Format
					localURI := localFileURI(cleanPath)
					p.mu.Lock()
					if p.closed || p.playGen != gen || errors.Is(ctx.Err(), context.Canceled) {
						p.mu.Unlock()
						return
					}
					if p.idx >= 0 && p.idx < len(p.queue) && p.queue[p.idx].ID == t.ID {
						p.queue[p.idx].LocalPath = cleanPath
						p.queue[p.idx].LocalFormat = match.Format
					}
					p.curStream = ""
					p.curStreamURL = localURI
					p.curStreamAt = p.now()
					p.streamErr = ""
					p.seekOffset = 0
					p.ended = false
					p.state.Loading = false
					if resumePos == 0 {
						p.state.PlayID++
					}
					p.state.Playing = true
					shouldSeek := resumePos > 0 && (t.Duration == 0 || resumePos < t.Duration-2*time.Second)
					if shouldSeek {
						p.state.Position = resumePos
					} else {
						p.state.Position = 0
					}
					tCopy := t
					p.state.Track = &tCopy
					s = p.state
					p.mu.Unlock()
					p.signalPoll()
					p.withSink(func(sk audioSink) {
						sk.PlayURI(localURI)
						if shouldSeek {
							sk.Seek(resumePos)
						}
					})
					p.logHybridTrack(s, tCopy)
					p.scheduleNextPrefetch()
					return
				}
			}
		}

		if streamer == nil {
			return
		}
		staleID := catalogID
		catalogID, streamURL, duration, err := p.prepareTrack(ctx, prov, streamer, t, catalogID, prefer256k)
		if err == nil && catalogID != staleID {
			t = backfillEquivalent(ctx, prov, t, catalogID)
			p.mu.Lock()
			active := !p.closed && p.playGen == gen && ctx.Err() == nil
			if active {
				tCopy := t
				p.state.Track = &tCopy
			}
			logState := p.state
			p.mu.Unlock()
			if active {
				p.bcast.SendLog(logState, "[equivalent] "+staleID+" withdrawn, playing "+catalogID)
			}
		}
		if err != nil {
			// An explicit cancel means a newer user action (Next, Stop, Pause,
			// ClearQueue, RemoveFromQueue, Close) superseded this load and
			// already updated state. A DeadlineExceeded timeout has no superseding
			// action, so it must clear Loading and report the error.
			if errors.Is(ctx.Err(), context.Canceled) {
				return
			}
			if errors.Is(err, license.ErrUnauthorized) {
				p.mu.Lock()
				if p.closed || p.playGen != gen || errors.Is(ctx.Err(), context.Canceled) {
					p.mu.Unlock()
					return
				}
				p.state.Loading = false
				p.state.Playing = false
				if resumePos > 0 && (t.Duration == 0 || resumePos < t.Duration-2*time.Second) {
					p.resumeTrackID = t.ID
					p.resumePos = resumePos
					p.state.Position = resumePos
				}
				s := p.state
				cb := p.OnSessionExpired
				p.mu.Unlock()
				p.signalPoll()
				p.bcast.Send(s)
				if cb != nil {
					p.sessionExpiredOnce.Do(func() { go cb() })
				}
				return
			}
			if errors.Is(err, license.ErrTrackUnavailable) {
				skippedID := t.ID
				if skippedID == "" {
					skippedID = catalogID
				}
				p.mu.Lock()
				if p.closed || p.playGen != gen || errors.Is(ctx.Err(), context.Canceled) {
					p.mu.Unlock()
					return
				}
				p.state.Loading = false
				s := p.state
				s.Error = "CONTENT_RESTRICTED: " + err.Error()
				s.SkippedID = skippedID
				if unavailable == nil {
					unavailable = make(map[string]bool)
				}
				unavailable[t.ID] = true
				next, hasMore := p.afterUnavailableLocked(unavailable)
				p.ended = !hasMore
				p.mu.Unlock()
				p.signalPoll()
				p.bcast.SendLog(s, "[skip] "+skippedID+": "+err.Error())
				if hasMore {
					p.loadTrack(next, 0, unavailable, gen)
				}
				return
			}
			p.mu.Lock()
			if p.closed || p.playGen != gen || errors.Is(ctx.Err(), context.Canceled) {
				p.mu.Unlock()
				return
			}
			p.state.Loading = false
			if resumePos > 0 && (t.Duration == 0 || resumePos < t.Duration-2*time.Second) {
				p.resumeTrackID = t.ID
				p.resumePos = resumePos
				p.state.Position = resumePos
			}
			s := p.state
			s.Error = err.Error()
			p.mu.Unlock()
			p.signalPoll()
			p.bcast.SendLog(s, "[error] "+err.Error())
			return
		}

		streamID := streamIDFromURL(streamURL)
		playURI := streamURL
		seekOff := time.Duration(0)
		if resumePos > 0 && (duration == 0 || resumePos < duration-2*time.Second) {
			if startSeg, segOffset, ok := streamer.SeekTarget(streamID, resumePos); ok && startSeg > 0 {
				seekOff = segOffset
				playURI = fmt.Sprintf("%s?start_seg=%d", streamURL, startSeg)
			}
		}

		p.mu.Lock()
		if p.closed || p.playGen != gen || errors.Is(ctx.Err(), context.Canceled) {
			p.mu.Unlock()
			return
		}
		p.curStream = streamID
		p.curStreamURL = streamURL
		p.curStreamAt = p.now()
		p.streamErr = ""
		p.clearResumeLocked()
		p.seekOffset = seekOff
		p.state.Position = seekOff
		p.ended = false
		p.state.Loading = false
		if resumePos == 0 {
			p.state.PlayID++
		}
		p.state.Playing = true
		if duration > 0 && p.state.Track != nil && p.state.Track.Duration == 0 {
			tCopy := *p.state.Track
			tCopy.Duration = duration
			p.state.Track = &tCopy
		}
		s = p.state
		p.mu.Unlock()
		p.signalPoll()
		p.withSink(func(sk audioSink) { sk.PlayURI(playURI) })
		p.bcast.Send(s)
		p.scheduleNextPrefetch()
	}()
}

// ── player.Player Implementation ───────────────────────────────────────────

func (p *Player) Play() error {
	sinkPos, hasSinkPos := p.sinkPosition()

	p.mu.Lock()
	if p.closed || p.state.Loading {
		p.mu.Unlock()
		return nil
	}
	if (p.curStreamURL == "" || p.ended) && len(p.queue) > 0 {
		if p.ended || p.idx < 0 || p.idx >= len(p.queue) {
			p.idx = 0
		}
		if p.ended {
			p.resetShuffleLocked()
		}
		t := p.queue[p.idx]
		resumePos := time.Duration(0)
		if !p.ended && p.resumeTrackID == t.ID && p.resumePos > 0 {
			resumePos = p.resumePos
		}
		p.ended = false
		p.clearResumeLocked()
		p.mu.Unlock()
		p.playTrackAt(t, resumePos)
		return nil
	}
	if p.isCurStreamStaleLocked() {
		var track provider.Track
		hasTrack := false
		if p.state.Track != nil {
			track = *p.state.Track
			hasTrack = true
		} else if p.idx >= 0 && p.idx < len(p.queue) {
			track = p.queue[p.idx]
			hasTrack = true
		}
		if hasTrack {
			savedPos := p.state.Position
			if hasSinkPos && sinkPos > 0 {
				if livePos := p.seekOffset + sinkPos; livePos > savedPos {
					savedPos = livePos
				}
			}
			p.curStream = ""
			p.curStreamURL = ""
			p.curStreamAt = time.Time{}
			p.cancelPrefetchLocked()
			p.stagedPreps = nil
			p.mu.Unlock()
			p.withSink(func(sk audioSink) { sk.Stop() })
			p.playTrackAt(track, savedPos)
			return nil
		}
	}
	reprefetch := false
	if p.nextPrep != nil && !p.isPreparedFreshLocked(p.nextPrep) {
		p.cancelPrefetchLocked()
		p.stagedPreps = nil
		reprefetch = true
	}
	p.state.Playing = true
	s := p.state
	p.mu.Unlock()
	p.signalPoll()
	p.withSink(func(sk audioSink) { sk.Play() })
	p.bcast.Send(s)
	if reprefetch {
		p.scheduleNextPrefetch()
	}
	return nil
}

func (p *Player) Pause() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	if p.state.Loading {
		p.playGen++
		if p.playCtx != nil {
			p.playCtx()
			p.playCtx = nil
		}
		p.state.Loading = false
		if p.curStreamURL == "" && p.state.Track != nil && p.state.Position > 0 {
			p.resumeTrackID = p.state.Track.ID
			p.resumePos = p.state.Position
		}
	}
	p.state.Playing = false
	s := p.state
	p.mu.Unlock()
	p.signalPoll()
	p.withSink(func(sk audioSink) { sk.Pause() })
	p.bcast.Send(s)
	return nil
}

func (p *Player) Stop() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.playGen++
	if p.playCtx != nil {
		p.playCtx()
		p.playCtx = nil
	}
	p.cancelPrefetchLocked()
	p.stagedPreps = nil
	p.curStream = ""
	p.curStreamURL = ""
	p.curStreamAt = time.Time{}
	p.clearResumeLocked()
	p.autoRecoveredTrack = ""
	p.autoRecoveredAt = time.Time{}
	p.ended = false
	p.state.Playing = false
	p.state.Loading = false
	s := p.state
	p.mu.Unlock()
	p.signalPoll()
	p.withSink(func(sk audioSink) { sk.Stop() })
	p.bcast.Send(s)
	return nil
}

func (p *Player) Next() error {
	p.mu.Lock()
	if p.closed || len(p.queue) == 0 {
		p.mu.Unlock()
		return nil
	}

	var nextIdx int
	endOfQueue := false
	switch {
	case p.state.RepeatMode == player.RepeatModeOne:
		if p.idx < 0 || p.idx >= len(p.queue) {
			p.idx = 0
		}
		nextIdx = p.idx
	case p.state.ShuffleMode && len(p.queue) > 1:
		var ok bool
		nextIdx, ok = p.shuffleNextLocked()
		endOfQueue = !ok
	case p.state.RepeatMode == player.RepeatModeOff && p.idx >= len(p.queue)-1:
		endOfQueue = true
	default:
		nextIdx = (p.idx + 1) % len(p.queue)
	}

	if endOfQueue {
		p.playGen++
		if p.playCtx != nil {
			p.playCtx()
			p.playCtx = nil
		}
		p.cancelPrefetchLocked()
		p.stagedPreps = nil
		p.ended = true
		p.curStream = ""
		p.curStreamURL = ""
		p.curStreamAt = time.Time{}
		p.clearResumeLocked()
		p.autoRecoveredTrack = ""
		p.autoRecoveredAt = time.Time{}
		p.seekOffset = 0
		p.state.Loading = false
		p.state.Playing = false
		p.state.Position = 0
		s := p.state
		p.mu.Unlock()
		p.signalPoll()
		p.withSink(func(sk audioSink) { sk.Stop() })
		p.bcast.Send(s)
		return nil
	}

	p.idx = nextIdx
	t := p.queue[p.idx]
	prep := p.nextPrep
	if prep != nil && prep.idx == nextIdx && prep.track.ID == t.ID && prep.streamURL != "" && p.isPreparedFreshLocked(prep) {
		p.playGen++
		if p.playCtx != nil {
			p.playCtx()
			p.playCtx = nil
		}
		p.cancelPrefetchLocked()
		p.stagedPreps = nil
		tCopy := prep.track
		if prep.duration > 0 && tCopy.Duration == 0 {
			tCopy.Duration = prep.duration
		}
		p.state.Track = &tCopy
		p.state.Loading = false
		p.state.PlayID++
		p.state.Playing = true
		p.state.Position = 0
		p.state.Error = ""
		p.streamErr = ""
		p.clearResumeLocked()
		p.autoRecoveredTrack = ""
		p.autoRecoveredAt = time.Time{}
		p.seekOffset = 0
		p.ended = false
		p.curStream = streamIDFromURL(prep.streamURL)
		p.curStreamURL = prep.streamURL
		if prep.preparedAt.IsZero() {
			p.curStreamAt = p.now()
		} else {
			p.curStreamAt = prep.preparedAt
		}
		s := p.state
		p.mu.Unlock()
		p.signalPoll()
		p.withSink(func(sk audioSink) { sk.PlayURI(prep.streamURL) })
		p.bcast.Send(s)
		p.scheduleNextPrefetch()
		return nil
	}
	p.clearResumeLocked()
	p.autoRecoveredTrack = ""
	p.autoRecoveredAt = time.Time{}
	p.mu.Unlock()
	p.playTrack(t)
	return nil
}

func (p *Player) Previous() error {
	p.mu.Lock()
	if p.closed || len(p.queue) == 0 {
		p.mu.Unlock()
		return nil
	}

	sinkPos, _ := p.sinkPosition()
	if p.seekOffset+sinkPos > 3*time.Second {
		p.mu.Unlock()
		return p.Seek(0)
	}

	if p.idx <= 0 {
		p.idx = len(p.queue) - 1
	} else {
		p.idx--
	}

	t := p.queue[p.idx]
	p.mu.Unlock()
	p.playTrack(t)
	return nil
}

func (p *Player) Seek(position time.Duration) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	streamID := p.curStream
	streamURL := p.curStreamURL
	wasPlaying := p.state.Playing
	streamer := p.streamer
	if p.state.Track != nil && p.state.Track.Duration > 0 {
		position = min(position, p.state.Track.Duration)
	}
	position = max(position, 0)
	if streamURL == "" && !p.state.Loading && p.state.Track != nil && p.resumeTrackID == p.state.Track.ID {
		// Nothing is loaded yet, so move the point Play will resume from.
		p.resumePos = position
		p.seekOffset = position
		p.state.Position = position
		s := p.state
		p.mu.Unlock()
		p.bcast.Send(s)
		return nil
	}
	if streamID == "" || streamURL == "" || streamer == nil {
		if strings.HasPrefix(streamURL, "file://") {
			p.seekOffset = 0
			p.ended = false
			p.state.Position = position
			s := p.state
			p.mu.Unlock()
			p.withSink(func(sk audioSink) { sk.Seek(position) })
			p.bcast.Send(s)
			return nil
		}
		p.mu.Unlock()
		p.withSink(func(sk audioSink) { sk.Seek(position) })
		return nil
	}
	p.mu.Unlock()

	startSeg, segOffset, ok := playerSeekTarget(streamer, streamID, position)
	if !ok {
		return nil
	}

	p.mu.Lock()
	if p.closed || p.curStream != streamID || p.curStreamURL != streamURL {
		p.mu.Unlock()
		return nil
	}
	p.seekOffset = segOffset
	p.ended = false
	p.clearResumeLocked()
	p.state.Position = segOffset
	s := p.state
	p.mu.Unlock()

	seekURI := fmt.Sprintf("%s?start_seg=%d", streamURL, startSeg)
	p.withSink(func(sk audioSink) {
		sk.PlayURI(seekURI)
		if !wasPlaying {
			sk.Pause()
		}
	})
	p.bcast.Send(s)
	p.scheduleNextPrefetch()
	return nil
}

func (p *Player) SetVolume(v float64) error {
	if math.IsNaN(v) {
		v = 0
	}
	v = min(max(v, 0), 1)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.state.Volume = v
	s := p.state
	p.mu.Unlock()
	p.withSink(func(sk audioSink) { sk.SetVolume(v) })
	p.bcast.Send(s)
	return nil
}

func (p *Player) SetAudioBitrate(kbps int) error {
	if err := audioquality.Validate(kbps); err != nil {
		return err
	}
	p.mu.Lock()
	p.state.Bitrate = kbps
	s := p.state
	p.mu.Unlock()
	p.bcast.Send(s)
	return nil
}

func (p *Player) resolveTracksForIDs(ctx context.Context, ids []string) []provider.Track {
	tracks := make([]provider.Track, len(ids))
	for i, id := range ids {
		tracks[i] = provider.Track{ID: id, CatalogID: id}
	}
	if p.provider == nil {
		return tracks
	}

	var catalogIDs []string
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" && !strings.HasPrefix(id, "i.") && !seen[id] {
			seen[id] = true
			catalogIDs = append(catalogIDs, id)
		}
	}
	if len(catalogIDs) == 0 {
		return tracks
	}

	byID := make(map[string]provider.Track, len(catalogIDs))
	const batchSize = 100
	for start := 0; start < len(catalogIDs); start += batchSize {
		end := min(start+batchSize, len(catalogIDs))
		fetched, err := p.provider.GetCatalogTracks(ctx, catalogIDs[start:end])
		if err != nil {
			continue
		}
		for _, t := range fetched {
			byID[t.ID] = t
		}
	}

	for i, id := range ids {
		if t, ok := byID[id]; ok {
			tracks[i] = t
		}
	}
	return tracks
}

func (p *Player) SetQueue(ids []string) error {
	return p.SetQueueFrom(ids, provider.Container{})
}

// SetQueueFrom keeps the source of each queued play with its track.
func (p *Player) SetQueueFrom(ids []string, c provider.Container) error {
	if len(ids) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	return p.LoadQueue(func() ([]provider.Track, error) {
		return p.resolveTracksForIDs(ctx, ids), nil
	}, c)
}

// LoadQueue replaces the queue with the tracks load returns. If the queue is
// replaced or cleared while load runs, that later change stands and LoadQueue
// returns player.ErrQueueChanged.
func (p *Player) LoadQueue(load func() ([]provider.Track, error), c provider.Container) error {
	gen := p.claimQueue()
	tracks, err := load()
	if err != nil {
		return err
	}
	return p.setQueueTracks(tracks, c, gen)
}

// claimQueue marks the start of a request to replace the queue. It supersedes
// any request still looking up its tracks.
func (p *Player) claimQueue() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queueGen++
	return p.queueGen
}

// currentQueueGen returns the latest claim, for requests that add to the queue.
func (p *Player) currentQueueGen() uint64 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.queueGen
}

// SetQueueTracks is SetQueueFrom for tracks whose details the caller already
// has. It makes no network request, so it is safe to call from the UI loop.
func (p *Player) SetQueueTracks(tracks []provider.Track, c provider.Container) error {
	if len(tracks) == 0 {
		return nil
	}
	return p.setQueueTracks(tracks, c, p.claimQueue())
}

func (p *Player) setQueueTracks(tracks []provider.Track, c provider.Container, gen uint64) error {
	if len(tracks) == 0 {
		return nil
	}
	tracks = withContainer(tracks, c)

	p.mu.Lock()
	if p.queueGen != gen {
		p.mu.Unlock()
		return player.ErrQueueChanged
	}
	p.queue = tracks
	p.idx = 0
	p.resetShuffleLocked()
	t := p.queue[0]
	p.mu.Unlock()

	p.playTrack(t)
	return nil
}

// withContainer returns copies of tracks that record c as their source.
func withContainer(tracks []provider.Track, c provider.Container) []provider.Track {
	tracks = slices.Clone(tracks)
	for i := range tracks {
		tracks[i].Container = c
	}
	return tracks
}

func (p *Player) SetPlaylist(playlistID string, startIdx int) error {
	gen := p.claimQueue()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var tracks []provider.Track
	if p.provider != nil {
		fetched, err := p.provider.GetPlaylistTracks(ctx, playlistID)
		if err == nil && len(fetched) > 0 {
			tracks = fetched
			for i := range tracks {
				tracks[i].Container = provider.Container{Kind: "playlist", ID: playlistID}
			}
		}
	}

	p.mu.Lock()
	if p.queueGen != gen {
		p.mu.Unlock()
		return player.ErrQueueChanged
	}
	if len(tracks) > 0 {
		p.queue = tracks
	}
	if len(p.queue) == 0 {
		p.mu.Unlock()
		return nil
	}
	if startIdx >= 0 && startIdx < len(p.queue) {
		p.idx = startIdx
	} else {
		p.idx = 0
	}
	p.resetShuffleLocked()
	t := p.queue[p.idx]
	p.mu.Unlock()

	p.playTrack(t)
	return nil
}

func (p *Player) AppendQueue(ids []string) error {
	return p.AppendQueueFrom(ids, provider.Container{})
}

// AppendQueueFrom keeps the source of each queued play with its track.
func (p *Player) AppendQueueFrom(ids []string, c provider.Container) error {
	if len(ids) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	gen := p.currentQueueGen()
	return p.addTracks(p.resolveTracksForIDs(ctx, ids), c, gen, false)
}

// InsertNext adds the given track IDs straight after the current track. The
// place is worked out once the tracks have been looked up, so queue changes
// made in the meantime can't throw it off.
func (p *Player) InsertNext(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	gen := p.currentQueueGen()
	return p.addTracks(p.resolveTracksForIDs(ctx, ids), provider.Container{}, gen, true)
}

// AppendQueueTracks is AppendQueueFrom for tracks whose details the caller
// already has. It makes no network request, so it is safe to call from the UI
// loop.
func (p *Player) AppendQueueTracks(tracks []provider.Track, c provider.Container) error {
	return p.addTracks(tracks, c, p.currentQueueGen(), false)
}

// addTracks adds tracks after the current one if next is set, or else at the
// end, unless the queue has been replaced or cleared since gen was read. A
// queue that is empty or has ended starts playing them.
func (p *Player) addTracks(tracks []provider.Track, c provider.Container, gen uint64, next bool) error {
	if len(tracks) == 0 {
		return nil
	}
	tracks = withContainer(tracks, c)

	p.mu.Lock()
	if p.queueGen != gen {
		p.mu.Unlock()
		return player.ErrQueueChanged
	}
	wasEmpty := len(p.queue) == 0
	wasEnded := p.ended && !p.state.Playing && !p.state.Loading
	firstNewIdx := len(p.queue)
	at := len(p.queue)
	if next && !wasEmpty && !wasEnded {
		at = min(p.idx+1, at)
	}
	p.queue = slices.Insert(p.queue, at, tracks...)
	if wasEnded {
		p.idx = firstNewIdx
		p.ended = false
	}
	p.mu.Unlock()

	if wasEmpty || wasEnded {
		p.playTrack(tracks[0])
	} else {
		p.scheduleNextPrefetch()
	}
	return nil
}

func (p *Player) SetRepeat(mode int) error {
	p.mu.Lock()
	p.state.RepeatMode = mode
	s := p.state
	p.mu.Unlock()
	p.signalPoll()
	p.bcast.Send(s)
	p.scheduleNextPrefetch()
	return nil
}

func (p *Player) SetShuffle(on bool) error {
	p.mu.Lock()
	p.state.ShuffleMode = on
	p.resetShuffleLocked()
	s := p.state
	p.mu.Unlock()
	p.signalPoll()
	p.bcast.Send(s)
	p.scheduleNextPrefetch()
	return nil
}

func (p *Player) SetEqualizer(bands []player.EQBand) error {
	p.mu.RLock()
	closed := p.closed
	p.mu.RUnlock()
	if !closed {
		gains := make([]float64, len(bands))
		for i, b := range bands {
			if math.IsNaN(b.Gain) || math.IsInf(b.Gain, 0) {
				continue
			}
			g := b.Gain
			if g > 24 {
				g = 24
			} else if g < -24 {
				g = -24
			}
			gains[i] = g
		}
		p.withSink(func(sk audioSink) { sk.SetEqualizer(gains) })
	}
	return nil
}

func (p *Player) RemoveFromQueue(idx int) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	if idx >= 0 && idx < len(p.queue) {
		p.queue = append(p.queue[:idx], p.queue[idx+1:]...)
		switch {
		case idx == p.idx:
			p.playGen++
			if p.playCtx != nil {
				p.playCtx()
				p.playCtx = nil
			}
			p.curStream = ""
			p.curStreamURL = ""
			p.curStreamAt = time.Time{}
			p.clearResumeLocked()
			p.autoRecoveredTrack = ""
			p.autoRecoveredAt = time.Time{}
			p.seekOffset = 0
			p.state.Track = nil
			p.state.Playing = false
			p.state.Loading = false
			p.state.Position = 0
			p.withSink(func(sk audioSink) { sk.Stop() })
		case idx < p.idx:
			p.idx--
		}
		if len(p.queue) == 0 {
			p.idx = 0
		} else if p.idx >= len(p.queue) {
			p.idx = len(p.queue) - 1
		}
	}
	s := p.state
	p.mu.Unlock()
	p.signalPoll()
	p.bcast.Send(s)
	p.scheduleNextPrefetch()
	return nil
}

func (p *Player) MoveInQueue(from, to int) error {
	p.mu.Lock()
	if from >= 0 && from < len(p.queue) && to >= 0 && to < len(p.queue) {
		t := p.queue[from]
		p.queue = append(p.queue[:from], p.queue[from+1:]...)
		p.queue = append(p.queue[:to], append([]provider.Track{t}, p.queue[to:]...)...)

		switch {
		case p.idx == from:
			p.idx = to
		case from < p.idx && to >= p.idx:
			p.idx--
		case from > p.idx && to <= p.idx:
			p.idx++
		}
	}
	s := p.state
	p.mu.Unlock()
	p.signalPoll()
	p.bcast.Send(s)
	p.scheduleNextPrefetch()
	return nil
}

func (p *Player) Queue() []provider.Track {
	p.mu.RLock()
	defer p.mu.RUnlock()
	res := make([]provider.Track, len(p.queue))
	copy(res, p.queue)
	return res
}

func (p *Player) QueueIndex() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.idx
}

func (p *Player) PlayQueueIndex(idx int) error {
	p.mu.Lock()
	if idx < 0 || idx >= len(p.queue) {
		p.mu.Unlock()
		return fmt.Errorf("queue index out of bounds: %d", idx)
	}
	p.idx = idx
	t := p.queue[p.idx]
	p.mu.Unlock()
	p.playTrack(t)
	return nil
}

func (p *Player) ClearQueue() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.clearQueueLocked()
	s := p.state
	p.mu.Unlock()
	p.signalPoll()
	p.bcast.Send(s)
	return nil
}

// clearQueueLocked empties the queue, cancels any load and stops the sink.
func (p *Player) clearQueueLocked() {
	p.queueGen++
	p.playGen++
	if p.playCtx != nil {
		p.playCtx()
		p.playCtx = nil
	}
	p.cancelPrefetchLocked()
	p.stagedPreps = nil
	p.queue = nil
	p.idx = 0
	p.resetShuffleLocked()
	p.curStream = ""
	p.curStreamURL = ""
	p.curStreamAt = time.Time{}
	p.clearResumeLocked()
	p.autoRecoveredTrack = ""
	p.autoRecoveredAt = time.Time{}
	p.seekOffset = 0
	p.ended = false
	p.state.Track = nil
	p.state.Playing = false
	p.state.Loading = false
	p.state.Position = 0
	p.withSink(func(sk audioSink) { sk.Stop() })
}

// QueueSnapshot returns the queue and the place reached in it. A queue that
// played to the end is returned at its start, which is where Play resumes it.
func (p *Player) QueueSnapshot() player.QueueSnapshot {
	p.mu.RLock()
	defer p.mu.RUnlock()
	q := player.QueueSnapshot{
		Tracks:      slices.Clone(p.queue),
		RepeatMode:  p.state.RepeatMode,
		ShuffleMode: p.state.ShuffleMode,
	}
	if !p.ended {
		q.Index = p.idx
		q.Position = p.state.Position
	}
	return q
}

// RestoreQueue replaces the queue and leaves it paused at the saved position,
// for Play to load from there.
func (p *Player) RestoreQueue(q player.QueueSnapshot) error {
	if len(q.Tracks) == 0 {
		return nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	if p.state.Track != nil {
		// Subscribers never see an empty state in between, so this is what tells
		// them the old play ended when the restored track is the same one.
		p.state.PlayID++
	}
	p.clearQueueLocked()
	p.queue = slices.Clone(q.Tracks)
	if q.Index >= 0 && q.Index < len(p.queue) {
		p.idx = q.Index
	}
	t := p.queue[p.idx]
	pos := max(q.Position, 0)
	if t.Duration > 0 {
		pos = min(pos, t.Duration)
	}
	p.resumeTrackID = t.ID
	p.resumePos = pos
	p.seekOffset = pos
	p.streamErr = ""
	p.state.Track = &t
	p.state.Position = pos
	p.state.Error = ""
	switch q.RepeatMode {
	case player.RepeatModeOne, player.RepeatModeAll:
		p.state.RepeatMode = q.RepeatMode
	default:
		p.state.RepeatMode = player.RepeatModeOff
	}
	p.state.ShuffleMode = q.ShuffleMode
	s := p.state
	p.mu.Unlock()
	p.signalPoll()
	p.bcast.Send(s)
	return nil
}

func (p *Player) GetState() (*player.State, error) {
	p.mu.RLock()
	s := p.state
	p.mu.RUnlock()
	return &s, nil
}

func (p *Player) Subscribe() <-chan player.State {
	return p.bcast.Subscribe()
}

func (p *Player) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		p.playGen++
		if p.playCtx != nil {
			p.playCtx()
			p.playCtx = nil
		}
		p.cancelPrefetchLocked()
		p.stagedPreps = nil
		p.curStream = ""
		p.curStreamURL = ""
		p.state.Playing = false
		p.state.Loading = false
		if p.doneCh != nil {
			close(p.doneCh)
		}
		streamer := p.streamer
		cdmEngine := p.cdmEngine
		p.mu.Unlock()

		p.withSink(func(sk audioSink) { sk.Stop() })
		p.bgWg.Wait()
		p.bcast.Close()
		// Take the sink write lock so no concurrent public method can be
		// inside a sink call while Destroy runs, and none can enter afterwards.
		p.sinkMu.Lock()
		if p.sink != nil && !p.sinkDestroyed {
			p.sink.Destroy()
		}
		p.sinkDestroyed = true
		p.sinkMu.Unlock()
		if streamer != nil {
			_ = streamer.Close()
		}
		if cdmEngine != nil {
			_ = cdmEngine.Close()
		}
	})
	return nil
}
