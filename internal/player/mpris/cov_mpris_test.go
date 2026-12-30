package mpris

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

type fakeBusObject struct {
	callFn func(method string, flags dbus.Flags, args ...any) *dbus.Call
}

func (f *fakeBusObject) Call(method string, flags dbus.Flags, args ...any) *dbus.Call {
	return f.callFn(method, flags, args...)
}
func (f *fakeBusObject) CallWithContext(_ context.Context, method string, flags dbus.Flags, args ...any) *dbus.Call {
	return f.callFn(method, flags, args...)
}
func (f *fakeBusObject) Go(string, dbus.Flags, chan *dbus.Call, ...any) *dbus.Call {
	return &dbus.Call{}
}
func (f *fakeBusObject) GoWithContext(context.Context, string, dbus.Flags, chan *dbus.Call, ...any) *dbus.Call {
	return &dbus.Call{}
}
func (f *fakeBusObject) AddMatchSignal(string, string, ...dbus.MatchOption) *dbus.Call {
	return &dbus.Call{}
}
func (f *fakeBusObject) RemoveMatchSignal(string, string, ...dbus.MatchOption) *dbus.Call {
	return &dbus.Call{}
}
func (f *fakeBusObject) GetProperty(string) (dbus.Variant, error) { return dbus.Variant{}, nil }
func (f *fakeBusObject) StoreProperty(string, any) error          { return nil }
func (f *fakeBusObject) SetProperty(string, any) error            { return nil }
func (f *fakeBusObject) Destination() string                      { return "org.mpris.MediaPlayer2.test" }
func (f *fakeBusObject) Path() dbus.ObjectPath                    { return mprisPlayerObjectPath }

type fakeDBusConn struct {
	mu           sync.Mutex
	busObj       dbus.BusObject
	playerObj    dbus.BusObject
	addMatchErr  error
	sigCh        chan<- *dbus.Signal
	removedMatch bool
	closed       bool
}

func (c *fakeDBusConn) BusObject() dbus.BusObject                     { return c.busObj }
func (c *fakeDBusConn) Object(string, dbus.ObjectPath) dbus.BusObject { return c.playerObj }
func (c *fakeDBusConn) AddMatchSignal(...dbus.MatchOption) error      { return c.addMatchErr }
func (c *fakeDBusConn) RemoveMatchSignal(...dbus.MatchOption) error {
	c.mu.Lock()
	c.removedMatch = true
	c.mu.Unlock()
	return nil
}
func (c *fakeDBusConn) Signal(ch chan<- *dbus.Signal) {
	c.mu.Lock()
	c.sigCh = ch
	c.mu.Unlock()
}
func (c *fakeDBusConn) RemoveSignal(chan<- *dbus.Signal) {}
func (c *fakeDBusConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return nil
}

func TestMPRISPlayer_FullCoverage(t *testing.T) {
	origConnect := connectSessionBus
	origPoll := pollInterval
	origSigPoll := signalPollInterval
	t.Cleanup(func() {
		connectSessionBus = origConnect
		pollInterval = origPoll
		signalPollInterval = origSigPoll
	})

	// 1. Default connectSessionBus error path without launching a real bus.
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent-vibez-mpris-bus")
	if _, err := New(); err == nil {
		t.Fatal("expected New() error with invalid DBUS_SESSION_BUS_ADDRESS")
	}

	// 2. findPlayer errors: ListNames error + no MPRIS players found + selectPlayer preferences.
	connErr := &fakeDBusConn{
		busObj: &fakeBusObject{callFn: func(string, dbus.Flags, ...any) *dbus.Call {
			return &dbus.Call{Err: errors.New("list failed")}
		}},
	}
	connectSessionBus = func() (dbusConn, error) { return connErr, nil }
	if _, err := New(); err == nil {
		t.Fatal("expected ListNames error")
	}

	connEmpty := &fakeDBusConn{
		busObj: &fakeBusObject{callFn: func(string, dbus.Flags, ...any) *dbus.Call {
			return &dbus.Call{Body: []any{[]string{"org.freedesktop.DBus"}}}
		}},
	}
	connectSessionBus = func() (dbusConn, error) { return connEmpty, nil }
	if _, err := New(); err == nil {
		t.Fatal("expected no MPRIS player error")
	}

	if got := selectPlayer([]string{"org.mpris.MediaPlayer2.spotify", "org.mpris.MediaPlayer2.Cider"}); got != "org.mpris.MediaPlayer2.Cider" {
		t.Fatalf("selectPlayer preferred = %q", got)
	}
	if got := selectPlayer([]string{"org.mpris.MediaPlayer2.spotify"}); got != "org.mpris.MediaPlayer2.spotify" {
		t.Fatalf("selectPlayer fallback = %q", got)
	}

	// 3. Pure helpers: sanitizeMPRISString, microsToDuration, sanitizeVolume, isSafeArtworkURL, parseMetadataMap, applyPropertiesSignal, stateChanged.
	long := strings.Repeat("a", maxMPRISMetadataRunes+20)
	if len([]rune(sanitizeMPRISString(long))) != maxMPRISMetadataRunes {
		t.Fatal("sanitizeMPRISString did not truncate")
	}
	if microsToDuration(0) != 0 || microsToDuration(-5) != 0 || microsToDuration(maxMPRISPositionMicros+1) != 0 {
		t.Fatal("microsToDuration bounds failed")
	}
	if microsToDuration(1_500_000) != 1500*time.Millisecond {
		t.Fatal("microsToDuration valid failed")
	}
	if _, ok := sanitizeVolume(math.NaN()); ok {
		t.Fatal("NaN volume accepted")
	}
	if _, ok := sanitizeVolume(-0.1); ok {
		t.Fatal("negative volume accepted")
	}
	if v, ok := sanitizeVolume(2.0); !ok || v != 1.5 {
		t.Fatalf("clamp volume = (%v, %v)", v, ok)
	}
	if isSafeArtworkURL("") || isSafeArtworkURL("http://example.com/a.jpg") {
		t.Fatal("unsafe artwork accepted")
	}
	if !isSafeArtworkURL("https://example.com/art.jpg") {
		t.Fatal("safe artwork rejected")
	}

	manyArtists := make([]string, maxMPRISArtists+5)
	for i := range manyArtists {
		manyArtists[i] = "A"
	}
	tr := parseMetadataMap(map[string]dbus.Variant{
		"xesam:title":  dbus.MakeVariant("Song"),
		"xesam:album":  dbus.MakeVariant("Album"),
		"mpris:artUrl": dbus.MakeVariant("https://example.com/cover.jpg"),
		"mpris:length": dbus.MakeVariant(int64(180_000_000)),
		"xesam:artist": dbus.MakeVariant(manyArtists),
	})
	if tr.Title != "Song" || tr.Album != "Album" || tr.ArtworkURL == "" || tr.Duration != 180*time.Second || strings.Count(tr.Artist, ",") != maxMPRISArtists-1 {
		t.Fatalf("parseMetadataMap = %+v", tr)
	}

	// applyPropertiesSignal edge cases
	base := player.State{Track: &provider.Track{Title: "Old", Artist: "OldA"}}
	if _, chg := applyPropertiesSignal(base, nil); chg {
		t.Fatal("nil sig changed")
	}
	if _, chg := applyPropertiesSignal(base, &dbus.Signal{Path: mprisPlayerObjectPath, Body: []any{"other.iface", map[string]dbus.Variant{}}}); chg {
		t.Fatal("wrong iface changed")
	}
	if _, chg := applyPropertiesSignal(base, &dbus.Signal{Path: mprisPlayerObjectPath, Body: []any{mprisInterface, map[string]dbus.Variant{}}}); chg {
		t.Fatal("empty changed map returned true")
	}
	next, chg := applyPropertiesSignal(base, &dbus.Signal{
		Path: mprisPlayerObjectPath,
		Body: []any{mprisInterface, map[string]dbus.Variant{
			"PlaybackStatus": dbus.MakeVariant("Playing"),
			"Volume":         dbus.MakeVariant(0.75),
			"Metadata":       dbus.MakeVariant(map[string]dbus.Variant{"xesam:title": dbus.MakeVariant("New"), "xesam:artist": dbus.MakeVariant([]string{"NewA"})}),
		}},
	})
	if !chg || !next.Playing || next.Volume != 0.75 || next.Track.Title != "New" {
		t.Fatalf("applyPropertiesSignal = (%+v, %v)", next, chg)
	}

	// stateChanged all branches
	if stateChanged(player.State{}, player.State{}) {
		t.Fatal("identical nil tracks changed")
	}
	if !stateChanged(player.State{}, player.State{Track: &provider.Track{Title: "A"}}) {
		t.Fatal("nil vs non-nil track should change")
	}
	if stateChanged(player.State{Track: &provider.Track{Title: "A", Artist: "B"}}, player.State{Track: &provider.Track{Title: "A", Artist: "B"}}) {
		t.Fatal("equal tracks changed")
	}

	// 4. Control methods, Seek, SetVolume, GetState (GetAll success & fallback), metadata errors.
	var mu sync.Mutex
	getAllErr := error(nil)
	propsMap := map[string]dbus.Variant{
		"PlaybackStatus": dbus.MakeVariant("Playing"),
		"Position":       dbus.MakeVariant(int64(5_000_000)),
		"Volume":         dbus.MakeVariant(0.5),
		"Metadata": dbus.MakeVariant(map[string]dbus.Variant{
			"mpris:trackid": dbus.MakeVariant(dbus.ObjectPath("/track/1")),
			"xesam:title":   dbus.MakeVariant("T1"),
			"xesam:artist":  dbus.MakeVariant([]string{"A1"}),
		}),
	}
	metaOverride := any(nil)
	metaErr := error(nil)
	statusErr := error(nil)

	playerObj := &fakeBusObject{
		callFn: func(method string, _ dbus.Flags, args ...any) *dbus.Call {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case dbusProperties + ".GetAll":
				if getAllErr != nil {
					return &dbus.Call{Err: getAllErr}
				}
				return &dbus.Call{Body: []any{propsMap}}
			case dbusProperties + ".Get":
				prop := args[1].(string)
				switch prop {
				case "PlaybackStatus":
					if statusErr != nil {
						return &dbus.Call{Err: statusErr}
					}
					return &dbus.Call{Body: []any{dbus.MakeVariant("Paused")}}
				case "Position":
					return &dbus.Call{Body: []any{dbus.MakeVariant(int64(1_000_000))}}
				case "Volume":
					return &dbus.Call{Body: []any{dbus.MakeVariant(0.8)}}
				case "Metadata":
					if metaErr != nil {
						return &dbus.Call{Err: metaErr}
					}
					if metaOverride != nil {
						return &dbus.Call{Body: []any{dbus.MakeVariant(metaOverride)}}
					}
					return &dbus.Call{Body: []any{propsMap["Metadata"]}}
				}
			}
			return &dbus.Call{}
		},
	}

	pollInterval = 5 * time.Millisecond
	signalPollInterval = 5 * time.Millisecond

	connOK := &fakeDBusConn{
		busObj: &fakeBusObject{callFn: func(string, dbus.Flags, ...any) *dbus.Call {
			return &dbus.Call{Body: []any{[]string{"org.mpris.MediaPlayer2.Cider"}}}
		}},
		playerObj: playerObj,
	}
	connectSessionBus = func() (dbusConn, error) { return connOK, nil }

	p, err := New()
	if err != nil {
		t.Fatalf("New() = %v", err)
	}

	// Subscribe + emitState (including full channel drop branch) + signal delivery + ticker delivery
	sub := p.Subscribe()
	fullSub := p.Subscribe()
	for range 6 {
		p.emitState(player.State{Playing: true})
	}
	_ = fullSub

	// Wait for signal channel registration then send a PropertiesChanged signal
	deadline := time.Now().Add(time.Second)
	for {
		connOK.mu.Lock()
		ch := connOK.sigCh
		connOK.mu.Unlock()
		if ch != nil {
			ch <- &dbus.Signal{
				Path: mprisPlayerObjectPath,
				Body: []any{mprisInterface, map[string]dbus.Variant{"Volume": dbus.MakeVariant(0.9)}},
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for Signal registration")
		}
		time.Sleep(time.Millisecond)
	}

	// Wait for at least one update on sub
	select {
	case <-sub:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for state update")
	}

	// Control methods
	if err := p.Play(); err != nil {
		t.Fatal(err)
	}
	if err := p.Pause(); err != nil {
		t.Fatal(err)
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := p.Next(); err != nil {
		t.Fatal(err)
	}
	if err := p.Previous(); err != nil {
		t.Fatal(err)
	}
	if err := p.SetQueue(nil); err == nil {
		t.Fatal("expected SetQueue unsupported error")
	}
	if err := p.Seek(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := p.SetVolume(math.NaN()); err == nil {
		t.Fatal("expected invalid volume error")
	}
	if err := p.SetVolume(0.6); err != nil {
		t.Fatal(err)
	}
	if st, err := p.GetState(); err != nil || !st.Playing {
		t.Fatalf("GetState = (%+v, %v)", st, err)
	}

	// Seek error paths: metadata error, wrong metadata type, invalid trackid
	mu.Lock()
	metaErr = errors.New("meta boom")
	mu.Unlock()
	if err := p.Seek(time.Second); err == nil {
		t.Fatal("expected metadata error in Seek")
	}
	mu.Lock()
	metaErr = nil
	metaOverride = "not-a-map"
	mu.Unlock()
	if err := p.Seek(time.Second); err == nil {
		t.Fatal("expected metadata type error in Seek")
	}
	mu.Lock()
	metaOverride = map[string]dbus.Variant{"mpris:trackid": dbus.MakeVariant("not-object-path")}
	mu.Unlock()
	if err := p.Seek(time.Second); err == nil {
		t.Fatal("expected invalid trackid error in Seek")
	}

	// GetState fallback when GetAll fails: both success & PlaybackStatus error
	mu.Lock()
	metaOverride = nil
	getAllErr = errors.New("no getall")
	mu.Unlock()
	if st, err := p.GetState(); err != nil || st.Playing {
		t.Fatalf("GetState fallback = (%+v, %v)", st, err)
	}
	mu.Lock()
	statusErr = errors.New("status boom")
	mu.Unlock()
	if _, err := p.GetState(); err == nil {
		t.Fatal("expected PlaybackStatus error")
	}
	// Let ticker hit readState error once cleanly
	time.Sleep(15 * time.Millisecond)

	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	// Subscribe after Close returns a closed channel
	closedSub := p.Subscribe()
	if _, ok := <-closedSub; ok {
		t.Fatal("Subscribe after Close returned open channel")
	}

	// 5. poll() when AddMatchSignal fails (uses pollInterval without signal subscription):
	// first tick returns readState error, second tick returns changed state and emits it!
	connNoSig := &fakeDBusConn{
		addMatchErr: errors.New("match denied"),
		playerObj:   playerObj,
	}
	p2 := &MPRISPlayer{
		conn: connNoSig,
		name: "org.mpris.MediaPlayer2.test",
		obj:  playerObj,
		done: make(chan struct{}),
	}
	sub2 := p2.Subscribe()
	donePoll := make(chan struct{})
	go func() {
		p2.poll()
		close(donePoll)
	}()
	// Wait briefly while statusErr != nil so ticker hits the error continue path.
	time.Sleep(15 * time.Millisecond)
	// Clear errors so next ticker succeeds and emits a changed state.
	mu.Lock()
	getAllErr = nil
	statusErr = nil
	mu.Unlock()
	select {
	case <-sub2:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for ticker state update")
	}
	_ = p2.Close()
	<-donePoll

	// Also cover sigCh closed (!ok) branch cleanly by closing sigCh from fakeDBusConn.
	connCloseSig := &fakeDBusConn{playerObj: playerObj}
	p3 := &MPRISPlayer{
		conn: connCloseSig,
		name: "org.mpris.MediaPlayer2.test",
		obj:  playerObj,
		done: make(chan struct{}),
	}
	donePoll3 := make(chan struct{})
	go func() {
		p3.poll()
		close(donePoll3)
	}()
	deadline = time.Now().Add(time.Second)
	for {
		connCloseSig.mu.Lock()
		ch := connCloseSig.sigCh
		connCloseSig.mu.Unlock()
		if ch != nil {
			close(ch)
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for p3 sigCh")
		}
		time.Sleep(time.Millisecond)
	}
	<-donePoll3
	_ = p3.Close()
}
