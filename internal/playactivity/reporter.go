// Package playactivity reports plays to Apple Music so they show up in
// Recently Played, Replay and the recommendations (#298).
//
// Apple does not record a play on its own: the app that plays the song has to
// report it. MusicKit JS did this as a side effect, which is why plays made in
// the old browser engine were recorded. The browserless engine streams
// without MusicKit, so this package sends the same events itself.
//
// The endpoint and event shape are not documented for third-party apps. They
// follow what MusicKit JS v3 sends: a PLAY_START event when a song starts
// playing and a PLAY_END event, with the position reached and the reason it
// ended, when it stops, pauses or is replaced.
package playactivity

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

const (
	// endpoint is the play activity service MusicKit JS posts to.
	endpoint = "https://universal-activity-service.itunes.apple.com/play"

	clientID  = "JSCLIENT"
	eventType = "JSPLAY"

	queueSize      = 64
	requestTimeout = 10 * time.Second
	closeTimeout   = 3 * time.Second
	maxErrorBody   = 512
	// maxContainers bounds the track-to-container map. Past it the map starts
	// over, which only costs the container of songs queued long ago.
	maxContainers = 10000
	// naturalEndSlack is how close to the end of a song a stop must be to count
	// as the song finishing rather than being cut short.
	naturalEndSlack = 3 * time.Second
)

// Event types, as MusicKit JS names them.
const (
	eventPlayEnd   = 0
	eventPlayStart = 1
)

// End reasons, as MusicKit JS names them. Only the ones vibez can tell apart
// are used: a skip cannot be told from picking another song, so a song cut
// short by a new one is reported as a different item being selected rather
// than as a skip, which Apple would read as a dislike.
const (
	endOther                 = 1
	endPaused                = 3
	endDifferentItemSelected = 5
	endNaturalEndOfTrack     = 7
	endExitedApplication     = 17
)

// Container types, as MusicKit JS names them.
const (
	containerUnknown  = 0
	containerRadio    = 1
	containerPlaylist = 2
	containerAlbum    = 3
)

// Feature names. MusicKit JS reports the kind of container a play started
// from, and music_kit-integration when there is none.
const (
	featureMusicKit = "music_kit-integration"
	featureAlbum    = "album"
	featurePlaylist = "playlist"
	featureStation  = "station"
)

// Field values, as MusicKit JS names them.
const (
	sourceTypeMusicKit         = 10
	itemTypeITunesStoreContent = 1
	mediaTypeAudio             = 0
	repeatOff                  = 1
	repeatOne                  = 2
	repeatAll                  = 3
	shuffleOff                 = 1
	shuffleOn                  = 2
	autoplayOff                = 1
)

// Credentials returns the Apple developer token, the user token and the
// storefront. It is read on every send so a re-login is picked up.
type Credentials func() (devToken, userToken, storefront string)

// Reporter turns player state changes into Apple Music play activity.
type Reporter struct {
	creds  Credentials
	client *http.Client
	url    string
	logFn  func(string)

	mu         sync.Mutex
	cur        *session
	closed     bool
	containers map[string]provider.Container

	queue    chan event
	done     chan struct{}
	closeOne sync.Once
}

// session is the song currently being tracked.
type session struct {
	id         string
	track      provider.Track
	startPos   time.Duration // position the current play segment began at
	resumeAt   time.Time     // wall time the current play segment began
	playing    bool
	persistent string
	repeat     int
	shuffle    bool
	container  provider.Container
}

type event struct {
	typ       int
	at        time.Time
	track     provider.Track
	persist   string
	startPos  time.Duration
	endPos    time.Duration
	endReason int
	repeat    int
	shuffle   bool
	container provider.Container
}

// New returns a Reporter and starts its sender. Pass nil client to use a
// default one. logFn may be nil.
func New(creds Credentials, client *http.Client, logFn func(string)) *Reporter {
	if client == nil {
		client = &http.Client{
			Timeout: requestTimeout,
			// The tokens are sent in headers and body, so never follow a
			// redirect to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	r := &Reporter{
		creds:  creds,
		client: client,
		url:    endpoint,
		logFn:  logFn,
		queue:  make(chan event, queueSize),
		done:   make(chan struct{}),

		containers: map[string]provider.Container{},
	}
	go r.run()
	return r
}

func (r *Reporter) log(msg string) {
	if r.logFn != nil {
		r.logFn(msg)
	}
}

// SetContainer records the album, playlist or station the tracks with the
// given IDs were queued from, so their plays are reported under it. A zero
// Container records that they were queued on their own. Call it with the IDs
// passed to the player every time tracks are queued.
func (r *Reporter) SetContainer(ids []string, c provider.Container) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.containers)+len(ids) > maxContainers {
		r.containers = map[string]provider.Container{}
	}
	for _, id := range ids {
		if c == (provider.Container{}) {
			delete(r.containers, id)
		} else {
			r.containers[id] = c
		}
	}
}

// Update processes a player state. Call it for every state from Subscribe.
func (r *Reporter) Update(st player.State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}

	if st.Track == nil || reportID(*st.Track) == "" {
		r.endLocked(st, endOther)
		return
	}
	id := st.Track.ID

	if r.cur != nil && r.cur.id != id {
		r.endLocked(st, endDifferentItemSelected)
	}
	// A state that is only buffering says nothing about playing or pausing.
	if st.Loading && !st.Playing {
		return
	}
	if r.cur == nil {
		if !st.Playing {
			return
		}
		r.cur = &session{
			id:         id,
			track:      *st.Track,
			persistent: newPersistentID(),
			container:  r.containers[id],
		}
		r.startLocked(st)
		return
	}
	if st.Track.Duration > 0 && r.cur.track.Duration == 0 {
		r.cur.track.Duration = st.Track.Duration
	}
	switch {
	case st.Playing && !r.cur.playing:
		r.startLocked(st)
	case !st.Playing && r.cur.playing:
		r.stopSegmentLocked(st, endPaused, true)
	}
}

// startLocked begins a play segment and reports PLAY_START.
func (r *Reporter) startLocked(st player.State) {
	s := r.cur
	s.playing = true
	s.startPos = st.Position
	s.resumeAt = time.Now()
	s.repeat, s.shuffle = st.RepeatMode, st.ShuffleMode
	r.enqueue(event{
		typ:       eventPlayStart,
		at:        s.resumeAt,
		track:     s.track,
		persist:   s.persistent,
		startPos:  s.startPos,
		repeat:    s.repeat,
		shuffle:   s.shuffle,
		container: s.container,
	})
}

// stopSegmentLocked reports PLAY_END for the running segment. usePosition says
// whether st describes the same song, so its position can be trusted.
func (r *Reporter) stopSegmentLocked(st player.State, reason int, usePosition bool) {
	s := r.cur
	if s == nil || !s.playing {
		return
	}
	s.playing = false
	end := s.startPos + time.Since(s.resumeAt)
	if usePosition && st.Position > 0 {
		end = st.Position
	}
	if d := s.track.Duration; d > 0 {
		end = min(end, d)
		// A stop at the end of the song is the song finishing, not a pause.
		if reason == endPaused && d-end <= naturalEndSlack {
			reason = endNaturalEndOfTrack
		}
	}
	r.enqueue(event{
		typ:       eventPlayEnd,
		at:        time.Now(),
		track:     s.track,
		persist:   s.persistent,
		startPos:  s.startPos,
		endPos:    end,
		endReason: reason,
		repeat:    s.repeat,
		shuffle:   s.shuffle,
		container: s.container,
	})
}

// endLocked reports the end of the tracked song and forgets it.
func (r *Reporter) endLocked(st player.State, reason int) {
	if r.cur == nil {
		return
	}
	// Moving on from a song that played to its end is a natural end, whatever
	// replaced it.
	if d := r.cur.track.Duration; d > 0 && r.cur.playing {
		played := r.cur.startPos + time.Since(r.cur.resumeAt)
		if d-played <= naturalEndSlack {
			reason = endNaturalEndOfTrack
		}
	}
	r.stopSegmentLocked(st, reason, false)
	r.cur = nil
}

// reportID returns the ID Apple Music knows the track by, or "" if the track is
// not one it can be reported under.
func reportID(t provider.Track) string {
	if t.ID == "" {
		return ""
	}
	return t.ID
}

func (r *Reporter) enqueue(e event) {
	select {
	case r.queue <- e:
	default:
		r.log("[playactivity] queue full, dropping " + eventName(e.typ))
	}
}

func eventName(t int) string {
	if t == eventPlayStart {
		return "PLAY_START"
	}
	return "PLAY_END"
}

// Close reports the end of the song being played, with the reason that the
// application exited, and waits briefly for the queue to drain.
func (r *Reporter) Close() {
	r.closeOne.Do(func() {
		r.mu.Lock()
		r.closed = true
		if r.cur != nil {
			r.stopSegmentLocked(player.State{}, endExitedApplication, false)
			r.cur = nil
		}
		close(r.queue)
		r.mu.Unlock()
		select {
		case <-r.done:
		case <-time.After(closeTimeout):
		}
	})
}

func (r *Reporter) run() {
	defer close(r.done)
	for e := range r.queue {
		if err := r.send(e); err != nil {
			r.log("[playactivity] " + eventName(e.typ) + " failed: " + err.Error())
		} else {
			r.log("[playactivity] " + eventName(e.typ) + ": " + e.track.Artist + " — " + e.track.Title)
		}
	}
}

func (r *Reporter) send(e event) error {
	dev, user, storefront := r.creds()
	if dev == "" || user == "" {
		return errors.New("not signed in")
	}
	body, err := json.Marshal(map[string]any{
		"client_id":  clientID,
		"event_type": eventType,
		"data":       []map[string]any{buildData(e, dev, user, storefront, time.Now())},
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+dev)
	req.Header.Set("media-user-token", user)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, provider.Clean(string(raw)))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
	return nil
}

// buildData builds one play activity record the way MusicKit JS does.
func buildData(e event, dev, user, storefront string, now time.Time) map[string]any {
	_, offset := now.Zone()
	d := map[string]any{
		"developer-token":                dev,
		"user-token":                     user,
		"store-front":                    storefront,
		"event-type":                     e.typ,
		"type":                           itemTypeITunesStoreContent,
		"media-type":                     mediaTypeAudio,
		"source-type":                    sourceTypeMusicKit,
		"feature-name":                   featureName(e.container),
		"container-type":                 containerType(e.container),
		"ids":                            buildIDs(e.track),
		"persistent-id":                  e.persist,
		"media-duration-in-milliseconds": e.track.Duration.Milliseconds(),
		"start-position-in-milliseconds": e.startPos.Milliseconds(),
		"milliseconds-since-play":        now.Sub(e.at).Milliseconds(),
		"utc-offset-in-seconds":          offset,
		"sb-enabled":                     true,
		"private-enabled":                false,
		"offline":                        false,
		"internal-build":                 false,
		"user-agent":                     "vibez",
		"build-version":                  "vibez",
		"play-mode": map[string]any{
			"repeat-play-mode":  repeatMode(e.repeat),
			"shuffle-play-mode": shuffleMode(e.shuffle),
			"auto-play-mode":    autoplayOff,
		},
	}
	if ids := buildContainerIDs(e.container); len(ids) > 0 {
		d["container-ids"] = ids
	}
	if e.typ == eventPlayStart {
		d["event-reason-hint-type"] = 0
		return d
	}
	d["end-position-in-milliseconds"] = e.endPos.Milliseconds()
	d["end-reason-type"] = e.endReason
	return d
}

// buildIDs names the song by its library ("cloud") ID and catalog ID.
func buildIDs(t provider.Track) map[string]any {
	ids := map[string]any{}
	if strings.HasPrefix(t.ID, "i.") {
		ids["cloud-id"] = t.ID
		if t.CatalogID != "" && !strings.HasPrefix(t.CatalogID, "i.") {
			ids["subscription-adam-id"] = t.CatalogID
		}
		return ids
	}
	if t.CatalogID != "" {
		ids["subscription-adam-id"] = t.CatalogID
	} else {
		ids["subscription-adam-id"] = t.ID
	}
	return ids
}

// libraryID matches IDs of items in the user's library, the way MusicKit JS
// tells them from catalog IDs.
var libraryID = regexp.MustCompile(`^[ailp]\.[a-zA-Z0-9]+$`)

// personalStation matches the IDs of personal stations, such as the user's own.
var personalStation = regexp.MustCompile(`^st\.([0-9]+)$`)

func containerType(c provider.Container) int {
	if c.ID == "" {
		return containerUnknown
	}
	switch c.Kind {
	case "album":
		return containerAlbum
	case "playlist":
		return containerPlaylist
	case "station":
		return containerRadio
	default:
		return containerUnknown
	}
}

func featureName(c provider.Container) string {
	switch containerType(c) {
	case containerAlbum:
		return featureAlbum
	case containerPlaylist:
		return featurePlaylist
	case containerRadio:
		return featureStation
	default:
		return featureMusicKit
	}
}

// buildContainerIDs names the container the way MusicKit JS does: library
// albums and playlists by their library ID, catalog ones by their catalog ID.
func buildContainerIDs(c provider.Container) map[string]any {
	library := libraryID.MatchString(c.ID)
	switch containerType(c) {
	case containerAlbum:
		if library {
			return map[string]any{"cloud-album-id": c.ID}
		}
		return map[string]any{"album-adam-id": c.ID}
	case containerPlaylist:
		if library {
			return map[string]any{"universal-library-id": c.ID}
		}
		return map[string]any{"global-playlist-id": c.ID}
	case containerRadio:
		ids := map[string]any{"station-id": c.ID}
		if m := personalStation.FindStringSubmatch(c.ID); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				ids["station-personalized-id"] = n
			}
		}
		return ids
	default:
		return nil
	}
}

func repeatMode(m int) int {
	switch m {
	case player.RepeatModeOne:
		return repeatOne
	case player.RepeatModeAll:
		return repeatAll
	default:
		return repeatOff
	}
}

func shuffleMode(on bool) int {
	if on {
		return shuffleOn
	}
	return shuffleOff
}

func newPersistentID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
