//go:build linux

package mpris

import (
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

// isSeek distinguishes a deliberate seek from normal playback progression.

func TestIsSeek_NoPriorSample(t *testing.T) {
	// A zero lastAt means we have never sampled a position yet.
	if isSeek(true, 0, time.Time{}, 30*time.Second, time.Now()) {
		t.Error("first sample must never be treated as a seek")
	}
}

func TestIsSeek_NormalPlaybackDrift(t *testing.T) {
	base := time.Now()
	// One second of playback advances position by ~one second: not a seek.
	if isSeek(true, 10*time.Second, base, 11*time.Second, base.Add(time.Second)) {
		t.Error("normal ~1s playback advance should not be a seek")
	}
}

func TestIsSeek_ForwardSeekWhilePlaying(t *testing.T) {
	base := time.Now()
	// ~1s elapsed but position jumped +10s: a forward seek.
	if !isSeek(true, 10*time.Second, base, 21*time.Second, base.Add(time.Second)) {
		t.Error("forward seek while playing not detected")
	}
}

func TestIsSeek_BackwardSeekWhilePlaying(t *testing.T) {
	base := time.Now()
	if !isSeek(true, 60*time.Second, base, 30*time.Second, base.Add(time.Second)) {
		t.Error("backward seek while playing not detected")
	}
}

func TestIsSeek_SeekWhilePaused(t *testing.T) {
	base := time.Now()
	// Paused: position should not advance, so any jump is a seek.
	if !isSeek(false, 10*time.Second, base, 40*time.Second, base.Add(5*time.Second)) {
		t.Error("seek while paused not detected")
	}
}

func TestIsSeek_PausedNoMovement(t *testing.T) {
	base := time.Now()
	// Paused with an unchanged position, even after real time passes: not a seek.
	if isSeek(false, 10*time.Second, base, 10*time.Second, base.Add(5*time.Second)) {
		t.Error("stationary paused position should not be a seek")
	}
}

func TestIsSeek_SubThresholdJitter(t *testing.T) {
	base := time.Now()
	// A sub-threshold discrepancy (timing jitter) is not a seek.
	if isSeek(true, 10*time.Second, base, 11500*time.Millisecond, base.Add(time.Second)) {
		t.Error("sub-threshold jitter should not be a seek")
	}
}

func TestTrackObjectPath(t *testing.T) {
	tests := []struct {
		name       string
		track      *provider.Track
		wantPrefix string
	}{
		{name: "nil track uses no-track path"},
		{name: "primary ID", track: &provider.Track{ID: "12345"}, wantPrefix: "/org/vibez/track/id_"},
		{name: "catalog ID", track: &provider.Track{CatalogID: "67890"}, wantPrefix: "/org/vibez/track/catalog_"},
		{name: "ID with path separators", track: &provider.Track{ID: "i.track/1"}, wantPrefix: "/org/vibez/track/id_"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := trackObjectPath(test.track)
			if !got.IsValid() {
				t.Fatalf("trackObjectPath(%+v) produced invalid D-Bus path %q", test.track, got)
			}
			if test.track == nil {
				if got != noTrackPath {
					t.Fatalf("trackObjectPath(nil) = %q, want %q", got, noTrackPath)
				}
				return
			}
			if !strings.HasPrefix(string(got), test.wantPrefix) {
				t.Fatalf("trackObjectPath(%+v) = %q, want prefix %q", test.track, got, test.wantPrefix)
			}
			if again := trackObjectPath(test.track); again != got {
				t.Fatalf("trackObjectPath(%+v) is unstable: first %q, then %q", test.track, got, again)
			}
		})
	}
}

func TestTrackObjectPath_DistinguishesIdentitySourcesAndRawIDs(t *testing.T) {
	tracks := []*provider.Track{
		{ID: "i.track/1"},
		{ID: "i_track_1"},
		{ID: "catalog_67890"},
		{CatalogID: "67890"},
		{Title: "a", Artist: "b\x00c", Album: "d", Duration: 1},
		{Title: "a\x00b", Artist: "c", Album: "d", Duration: 1},
	}
	seen := make(map[string]*provider.Track, len(tracks))
	for _, track := range tracks {
		path := trackObjectPath(track)
		if previous, exists := seen[string(path)]; exists {
			t.Fatalf("tracks %+v and %+v share object path %q", previous, track, path)
		}
		seen[string(path)] = track
	}
}

func TestTrackObjectPath_MissingIDUsesStableTrackIdentity(t *testing.T) {
	track := &provider.Track{Title: "Partial Track", Artist: "Artist", Album: "Album", Duration: time.Minute}
	got := trackObjectPath(track)
	if !got.IsValid() {
		t.Fatalf("trackObjectPath() produced invalid D-Bus path %q", got)
	}
	if got == noTrackPath {
		t.Fatalf("trackObjectPath() = no-track path %q for a current track", got)
	}
	if again := trackObjectPath(track); again != got {
		t.Fatalf("trackObjectPath() is unstable: first %q, then %q", got, again)
	}
	other := &provider.Track{Title: "Other Partial Track", Artist: track.Artist, Album: track.Album, Duration: track.Duration}
	if otherPath := trackObjectPath(other); otherPath == got {
		t.Fatalf("distinct partial tracks share object path %q", got)
	}
}

func TestPlayerObj_SetPositionValidatesTrackAndPosition(t *testing.T) {
	current := &provider.Track{ID: "current", Duration: 10 * time.Second}
	currentPath := trackObjectPath(current)
	tests := []struct {
		name      string
		trackPath dbus.ObjectPath
		position  int64
	}{
		{name: "stale track", trackPath: trackObjectPath(&provider.Track{ID: "stale"}), position: int64((5 * time.Second).Microseconds())},
		{name: "negative position", trackPath: currentPath, position: -1},
		{name: "overflowing position", trackPath: currentPath, position: 1<<63 - 1},
		{name: "position beyond track", trackPath: currentPath, position: int64((11 * time.Second).Microseconds())},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctrl := &mockController{}
			srv := &Server{
				currentTrackPath:     currentPath,
				currentTrackDuration: current.Duration,
				hasCurrentTrack:      true,
			}
			obj := &playerObj{ctrl: ctrl, srv: srv}
			if err := obj.setPosition(test.trackPath, test.position); err != nil {
				t.Fatalf("SetPosition returned error: %v", err)
			}
			if ctrl.seekDuration != 0 {
				t.Fatalf("invalid SetPosition sought to %s", ctrl.seekDuration)
			}
		})
	}

	ctrl := &mockController{}
	srv := &Server{
		currentTrackPath:     currentPath,
		currentTrackDuration: current.Duration,
		hasCurrentTrack:      true,
	}
	obj := &playerObj{ctrl: ctrl, srv: srv}
	if err := obj.setPosition(currentPath, int64((5 * time.Second).Microseconds())); err != nil {
		t.Fatalf("SetPosition returned error: %v", err)
	}
	if ctrl.seekDuration != 5*time.Second {
		t.Fatalf("current SetPosition sought to %s, want 5s", ctrl.seekDuration)
	}
}

func TestPlayerObj_SeekRelativeOverflowAndClamp(t *testing.T) {
	tests := []struct {
		name     string
		cur      time.Duration
		dur      time.Duration
		offsetUs int64
		wantSeek bool
		wantPos  time.Duration
	}{
		{name: "excessive positive us ignored", cur: 10 * time.Second, dur: 60 * time.Second, offsetUs: 1<<63 - 1, wantSeek: false},
		{name: "excessive negative us ignored", cur: 10 * time.Second, dur: 60 * time.Second, offsetUs: -1 << 63, wantSeek: false},
		{name: "clamped to zero", cur: 5 * time.Second, dur: 60 * time.Second, offsetUs: -10_000_000, wantSeek: true, wantPos: 0},
		{name: "clamped to duration", cur: 50 * time.Second, dur: 60 * time.Second, offsetUs: 20_000_000, wantSeek: true, wantPos: 60 * time.Second},
		{name: "valid step", cur: 10 * time.Second, dur: 60 * time.Second, offsetUs: 5_000_000, wantSeek: true, wantPos: 15 * time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := &mockController{seekDuration: -1}
			srv := &Server{pos: tc.cur, currentTrackDuration: tc.dur}
			obj := &playerObj{ctrl: ctrl, srv: srv}
			if err := obj.seekRelative(tc.offsetUs); err != nil {
				t.Fatalf("seekRelative returned error: %v", err)
			}
			if !tc.wantSeek {
				if ctrl.seekDuration != -1 {
					t.Fatalf("out-of-range seekRelative sought to %s", ctrl.seekDuration)
				}
				return
			}
			if ctrl.seekDuration != tc.wantPos {
				t.Fatalf("seekRelative sought to %s, want %s", ctrl.seekDuration, tc.wantPos)
			}
		})
	}
}

func TestPropsSpec_LoopStatusAndShuffleValidation(t *testing.T) {
	ctrl := &mockController{}
	specs := buildPropsSpec(ctrl)
	playerSpecs := specs[mprisPlayerIface]

	if err := playerSpecs["LoopStatus"].onSet(dbus.MakeVariant(123)); err == nil {
		t.Error("LoopStatus wrong type succeeded, want error")
	}
	if err := playerSpecs["LoopStatus"].onSet(dbus.MakeVariant("Bad\x1b[31m\u202e")); err == nil || strings.ContainsAny(err.Error(), "\x1b\u202e") {
		t.Errorf("LoopStatus invalid value error = %v, want sanitized error", err)
	}
	if err := playerSpecs["LoopStatus"].onSet(dbus.MakeVariant("Track")); err != nil || ctrl.repeatMode != player.RepeatModeOne {
		t.Errorf("LoopStatus=Track err=%v mode=%d, want RepeatModeOne", err, ctrl.repeatMode)
	}
	if err := playerSpecs["LoopStatus"].onSet(dbus.MakeVariant("Playlist")); err != nil || ctrl.repeatMode != player.RepeatModeAll {
		t.Errorf("LoopStatus=Playlist err=%v mode=%d, want RepeatModeAll", err, ctrl.repeatMode)
	}
	if err := playerSpecs["LoopStatus"].onSet(dbus.MakeVariant("None")); err != nil || ctrl.repeatMode != player.RepeatModeOff {
		t.Errorf("LoopStatus=None err=%v mode=%d, want RepeatModeOff", err, ctrl.repeatMode)
	}

	if err := playerSpecs["Shuffle"].onSet(dbus.MakeVariant("yes")); err == nil {
		t.Error("Shuffle wrong type succeeded, want error")
	}
	if err := playerSpecs["Shuffle"].onSet(dbus.MakeVariant(true)); err != nil || !ctrl.shuffleMode {
		t.Errorf("Shuffle=true err=%v shuffle=%v, want true", err, ctrl.shuffleMode)
	}
}

func TestPlayerObj_SeekRelativeNegativeCurUnderflow(t *testing.T) {
	ctrl := &mockController{seekDuration: -1}
	srv := &Server{
		pos:                  -time.Minute,
		currentTrackDuration: 3 * time.Minute,
	}
	obj := &playerObj{ctrl: ctrl, srv: srv}
	maxStepUs := int64(math.MaxInt64 / int64(time.Microsecond))
	if err := obj.seekRelative(-maxStepUs); err != nil {
		t.Fatalf("seekRelative returned error: %v", err)
	}
	if ctrl.seekDuration != 0 {
		t.Fatalf("seekRelative with negative pos underflowed to %s, want 0", ctrl.seekDuration)
	}
}

func TestServer_FormatErrorClassification(t *testing.T) {
	if !isMarshalOrFormatErr(dbus.FormatError("bad utf-8")) {
		t.Error("expected dbus.FormatError to be treated as marshal/format error")
	}
	if !isMarshalOrFormatErr(dbus.InvalidTypeError{}) {
		t.Error("expected dbus.InvalidTypeError to be treated as marshal/format error")
	}
	if isMarshalOrFormatErr(dbus.ErrClosed) {
		t.Error("dbus.ErrClosed must be treated as a transport failure")
	}
}

func TestServer_UpdateDoesNotStarveUnderContinuousTicks(t *testing.T) {
	srv := &Server{
		props: &properties{m: buildPropsSpec(&mockController{})},
	}
	t.Cleanup(func() {
		srv.mu.Lock()
		srv.closed = true
		if srv.debounce != nil {
			srv.debounce.Stop()
		}
		srv.mu.Unlock()
	})
	srv.Update(player.State{Playing: true, Track: &provider.Track{ID: "1"}})
	srv.mu.Lock()
	firstTimer := srv.debounce
	scheduled := srv.flushPending
	srv.mu.Unlock()
	if !scheduled || firstTimer == nil {
		t.Fatal("expected initial Update to schedule flush timer")
	}
	// Simulate bursts arriving faster than 100ms; timer must not be reset away.
	for range 5 {
		time.Sleep(5 * time.Millisecond)
		srv.Update(player.State{Playing: true, Track: &provider.Track{ID: "1"}, Position: time.Second})
	}
	srv.mu.Lock()
	sameTimer := srv.debounce == firstTimer
	srv.mu.Unlock()
	if !sameTimer {
		t.Error("Update reset active debounce timer; continuous ticks could starve flush")
	}
}

// Ordinary playback moves Position with no status, track or seek change, so the
// property has to follow without a signal being sent (#323).
func TestServer_PositionAdvancesDuringPlayback(t *testing.T) {
	track := &provider.Track{ID: "1", Duration: 3 * time.Minute}
	srv := &Server{
		props:       &properties{m: buildPropsSpec(&mockController{})},
		lastStatus:  "Playing",
		lastTrackID: string(trackObjectPath(track)),
	}
	for _, pos := range []time.Duration{time.Second, 1250 * time.Millisecond, 1500 * time.Millisecond} {
		srv.pending = &player.State{Playing: true, Track: track, Position: pos}
		srv.flush()
		if got := srv.props.get(mprisPlayerIface, "Position"); got != pos.Microseconds() {
			t.Errorf("Position = %v, want %d", got, pos.Microseconds())
		}
	}
	// There is no bus connection here, so any emitted signal would have failed
	// and marked the server unavailable.
	if srv.unavailable {
		t.Error("ordinary playback progress emitted a signal")
	}
}

func TestProperties_ConcurrentSetAndGetRaceFree(t *testing.T) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		t.Skip("D-Bus session bus unavailable")
	}
	defer conn.Close() //nolint:errcheck

	ctrl := &mockController{}
	p := &properties{
		conn: conn,
		path: mprisObjectPath,
		m:    buildPropsSpec(ctrl),
	}
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for i := range 20 {
				mode := "Track"
				if (g+i)%2 == 0 {
					mode = "Playlist"
				}
				_ = p.Set(mprisPlayerIface, "LoopStatus", dbus.MakeVariant(mode))
				_, _ = p.Get(mprisPlayerIface, "LoopStatus")
				_, _ = p.GetAll(mprisPlayerIface)
			}
		})
	}
	wg.Wait()
}
