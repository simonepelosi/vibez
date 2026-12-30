//go:build linux

package mpris

import (
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

type fakeMPRISConn struct {
	mu               sync.Mutex
	authErr          error
	helloErr         error
	exportErr        error
	exportTableErr   map[string]error
	requestNameReply dbus.RequestNameReply
	requestNameErr   error
	emitErr          error
	closeErr         error
	emitted          []string
	closed           int
}

func (f *fakeMPRISConn) Auth([]dbus.Auth) error { return f.authErr }
func (f *fakeMPRISConn) Hello() error           { return f.helloErr }
func (f *fakeMPRISConn) Export(any, dbus.ObjectPath, string) error {
	return f.exportErr
}
func (f *fakeMPRISConn) ExportMethodTable(_ map[string]any, _ dbus.ObjectPath, iface string) error {
	if f.exportTableErr != nil {
		return f.exportTableErr[iface]
	}
	return nil
}
func (f *fakeMPRISConn) RequestName(string, dbus.RequestNameFlags) (dbus.RequestNameReply, error) {
	return f.requestNameReply, f.requestNameErr
}
func (f *fakeMPRISConn) Emit(_ dbus.ObjectPath, name string, _ ...any) error {
	f.mu.Lock()
	f.emitted = append(f.emitted, name)
	err := f.emitErr
	f.mu.Unlock()
	return err
}
func (f *fakeMPRISConn) Close() error {
	f.mu.Lock()
	f.closed++
	err := f.closeErr
	f.mu.Unlock()
	return err
}

func TestNewServerErrorsAndSuccess(t *testing.T) {
	orig := openSessionBusPrivate
	t.Cleanup(func() { openSessionBusPrivate = orig })

	// Exercise default openSessionBusPrivate closure cleanly.
	if c, err := orig(); err == nil && c != nil {
		_ = c.Close()
	}

	ctrl := &mockController{}

	// 1. SessionBusPrivate fails
	openSessionBusPrivate = func() (mprisServerConn, error) { return nil, errors.New("dial fail") }
	if _, err := NewServer(ctrl); err == nil {
		t.Fatal("expected dial error")
	}

	// 2. Auth fails
	fc := &fakeMPRISConn{authErr: errors.New("auth fail")}
	openSessionBusPrivate = func() (mprisServerConn, error) { return fc, nil }
	if _, err := NewServer(ctrl); err == nil || fc.closed != 1 {
		t.Fatalf("expected auth error and close, err=%v closed=%d", err, fc.closed)
	}

	// 3. Hello fails
	fc = &fakeMPRISConn{helloErr: errors.New("hello fail")}
	openSessionBusPrivate = func() (mprisServerConn, error) { return fc, nil }
	if _, err := NewServer(ctrl); err == nil || fc.closed != 1 {
		t.Fatalf("expected hello error and close, err=%v closed=%d", err, fc.closed)
	}

	// 4. Export root fails
	fc = &fakeMPRISConn{exportErr: errors.New("root fail")}
	openSessionBusPrivate = func() (mprisServerConn, error) { return fc, nil }
	if _, err := NewServer(ctrl); err == nil || fc.closed != 1 {
		t.Fatalf("expected export root error and close, err=%v closed=%d", err, fc.closed)
	}

	// 5. Export player fails
	fc = &fakeMPRISConn{exportTableErr: map[string]error{mprisPlayerIface: errors.New("player fail")}}
	openSessionBusPrivate = func() (mprisServerConn, error) { return fc, nil }
	if _, err := NewServer(ctrl); err == nil || fc.closed != 1 {
		t.Fatalf("expected export player error and close, err=%v closed=%d", err, fc.closed)
	}

	// 6. Export props fails
	fc = &fakeMPRISConn{exportTableErr: map[string]error{propertiesIface: errors.New("props fail")}}
	openSessionBusPrivate = func() (mprisServerConn, error) { return fc, nil }
	if _, err := NewServer(ctrl); err == nil || fc.closed != 1 {
		t.Fatalf("expected export props error and close, err=%v closed=%d", err, fc.closed)
	}

	// 7. RequestName error
	fc = &fakeMPRISConn{requestNameErr: errors.New("req fail")}
	openSessionBusPrivate = func() (mprisServerConn, error) { return fc, nil }
	if _, err := NewServer(ctrl); err == nil || fc.closed != 1 {
		t.Fatalf("expected request name error and close, err=%v closed=%d", err, fc.closed)
	}

	// 8. RequestName already taken
	fc = &fakeMPRISConn{requestNameReply: dbus.RequestNameReplyExists}
	openSessionBusPrivate = func() (mprisServerConn, error) { return fc, nil }
	if _, err := NewServer(ctrl); err == nil || fc.closed != 1 {
		t.Fatalf("expected name taken error and close, err=%v closed=%d", err, fc.closed)
	}

	// 9. Success + Close (including double Close)
	fc = &fakeMPRISConn{requestNameReply: dbus.RequestNameReplyPrimaryOwner}
	openSessionBusPrivate = func() (mprisServerConn, error) { return fc, nil }
	srv, err := NewServer(ctrl)
	if err != nil {
		t.Fatalf("NewServer success: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if fc.closed != 1 {
		t.Fatalf("closed = %d, want 1", fc.closed)
	}
}

func TestRootAndPlayerObjMethods(t *testing.T) {
	var r rootObj
	if r.Raise() != nil || r.Quit() != nil {
		t.Fatal("rootObj methods should return nil")
	}

	ctrl := &mockController{}
	fc := &fakeMPRISConn{requestNameReply: dbus.RequestNameReplyPrimaryOwner}
	props, err := newProperties(fc, mprisObjectPath, buildPropsSpec(ctrl))
	if err != nil {
		t.Fatalf("newProperties: %v", err)
	}
	srv := &Server{conn: fc, props: props}
	pobj := &playerObj{ctrl: ctrl, srv: srv}

	_ = pobj.Next()
	_ = pobj.Previous()
	_ = pobj.Pause()
	_ = pobj.Stop()
	_ = pobj.Play()
	_ = pobj.openUri("https://example.com")

	// PlayPause when stopped -> Play
	_ = pobj.PlayPause()
	// PlayPause when Playing -> Pause
	srv.setProperty("PlaybackStatus", "Playing")
	_ = pobj.PlayPause()

	// seekRelative positive overflow clamping to MaxInt64
	srv.pos = time.Duration(math.MaxInt64) - time.Second
	srv.currentTrackDuration = 0
	_ = pobj.seekRelative(int64((5 * time.Second).Microseconds()))
	if ctrl.seekDuration != time.Duration(math.MaxInt64) {
		t.Fatalf("expected MaxInt64 clamp, got %v", ctrl.seekDuration)
	}
}

func TestPropertiesCoverage(t *testing.T) {
	ctrl := &mockController{}
	fc := &fakeMPRISConn{}
	p, err := newProperties(fc, mprisObjectPath, buildPropsSpec(ctrl))
	if err != nil {
		t.Fatalf("newProperties: %v", err)
	}

	// Get errors & success
	if _, derr := p.Get("unknown", "x"); derr != errIfaceNotFound {
		t.Fatalf("Get unknown iface = %v", derr)
	}
	if _, derr := p.Get(mprisPlayerIface, "Missing"); derr != errPropNotFound {
		t.Fatalf("Get unknown prop = %v", derr)
	}
	if v, derr := p.Get(mprisRootIface, "Identity"); derr != nil || v.Value() != "vibez" {
		t.Fatalf("Get Identity = (%v, %v)", v, derr)
	}

	// GetAll errors & success
	if _, derr := p.GetAll("unknown"); derr != errIfaceNotFound {
		t.Fatalf("GetAll unknown iface = %v", derr)
	}
	all, derr := p.GetAll(mprisRootIface)
	if derr != nil || len(all) == 0 {
		t.Fatalf("GetAll root = (%v, %v)", all, derr)
	}

	// Set errors & success
	if derr := p.Set("unknown", "x", dbus.MakeVariant("a")); derr != errIfaceNotFound {
		t.Fatalf("Set unknown iface = %v", derr)
	}
	if derr := p.Set(mprisPlayerIface, "Missing", dbus.MakeVariant("a")); derr != errPropNotFound {
		t.Fatalf("Set unknown prop = %v", derr)
	}
	if derr := p.Set(mprisRootIface, "Identity", dbus.MakeVariant("x")); derr != errReadOnly {
		t.Fatalf("Set read-only = %v", derr)
	}
	if derr := p.Set(mprisPlayerIface, "LoopStatus", dbus.MakeVariant(123)); derr != errInvalidArg {
		t.Fatalf("Set wrong sig = %v", derr)
	}
	if derr := p.Set(mprisPlayerIface, "LoopStatus", dbus.MakeVariant("Bogus")); derr == nil {
		t.Fatal("expected onSet error for invalid LoopStatus")
	}
	if derr := p.Set(mprisPlayerIface, "LoopStatus", dbus.MakeVariant("Track")); derr != nil {
		t.Fatalf("Set LoopStatus Track: %v", derr)
	}

	// get & store edge cases
	if p.get("unknown", "x") != nil || p.get(mprisPlayerIface, "Missing") != nil {
		t.Fatal("expected nil for missing get")
	}
	p.store("unknown", "x", 1)
	p.store(mprisPlayerIface, "Missing", 1)

	// emitChanged empty and nil conn
	if err := p.emitChanged(mprisPlayerIface, nil); err != nil {
		t.Fatalf("emitChanged empty: %v", err)
	}
	pNil := &properties{m: buildPropsSpec(ctrl)}
	if err := pNil.emitChanged(mprisPlayerIface, map[string]dbus.Variant{"Shuffle": dbus.MakeVariant(true)}); !errors.Is(err, dbus.ErrClosed) {
		t.Fatalf("emitChanged nil conn = %v, want ErrClosed", err)
	}
}

func TestServerFlushUpdateAndFailurePaths(t *testing.T) {
	ctrl := &mockController{}
	fc := &fakeMPRISConn{}
	props, _ := newProperties(fc, mprisObjectPath, buildPropsSpec(ctrl))
	srv := &Server{conn: fc, props: props}

	// Flush with nil pending returns cleanly.
	srv.flush()

	// Update with Track + RepeatModeOne + safe artwork URL + volume
	tr := &provider.Track{
		ID:         "t1",
		Title:      "Song",
		Artist:     "Artist",
		Album:      "Album",
		Duration:   3 * time.Minute,
		ArtworkURL: "https://example.com/art.jpg",
	}
	srv.pending = &player.State{
		Playing:     true,
		Track:       tr,
		Position:    10 * time.Second,
		RepeatMode:  player.RepeatModeOne,
		ShuffleMode: true,
		Volume:      0.5,
	}
	srv.flush()

	// Seeked only (same track & status, large jump) -> Emit Seeked
	srv.pending = &player.State{
		Playing:     true,
		Track:       tr,
		Position:    60 * time.Second,
		RepeatMode:  player.RepeatModeAll,
		ShuffleMode: true,
		Volume:      0.5,
	}
	srv.flush()

	// Seeked + status change + RepeatModeAll
	srv.pending = &player.State{
		Playing:    false,
		Track:      tr,
		Position:   120 * time.Second,
		RepeatMode: player.RepeatModeAll,
	}
	srv.flush()

	// Update with nil track
	srv.Update(player.State{Playing: false, Track: nil})
	srv.flush()

	// Seeked Emit marshal error does NOT mark unavailable
	fc.emitErr = dbus.FormatError("bad")
	srv.pending = &player.State{Playing: false, Track: nil, Position: 50 * time.Second}
	srv.flush()
	if srv.unavailable {
		t.Fatal("marshal error should not mark server unavailable")
	}

	// emitChanged marshal error does NOT mark unavailable
	if srv.emitChanged(map[string]dbus.Variant{"Shuffle": dbus.MakeVariant(true)}) {
		t.Fatal("expected emitChanged false on error")
	}
	if srv.unavailable {
		t.Fatal("marshal error on emitChanged should not mark unavailable")
	}

	// Seeked Emit transport error marks unavailable
	fc.emitErr = dbus.ErrClosed
	srv.pending = &player.State{Playing: false, Track: nil, Position: 100 * time.Second}
	srv.flush()
	if !srv.unavailable {
		t.Fatal("transport error should mark server unavailable")
	}
	// Update after unavailable is a no-op
	srv.Update(player.State{Playing: true})

	// emitChanged transport error marks unavailable on a fresh server with active timer
	fc2 := &fakeMPRISConn{emitErr: dbus.ErrClosed}
	props2, _ := newProperties(fc2, mprisObjectPath, buildPropsSpec(ctrl))
	srv2 := &Server{conn: fc2, props: props2}
	srv2.Update(player.State{Playing: true, Track: tr})
	if srv2.emitChanged(map[string]dbus.Variant{"Shuffle": dbus.MakeVariant(true)}) {
		t.Fatal("expected emitChanged false on transport error")
	}
	if !srv2.unavailable {
		t.Fatal("expected srv2 unavailable")
	}

	// Close with active debounce timer
	fc3 := &fakeMPRISConn{}
	props3, _ := newProperties(fc3, mprisObjectPath, buildPropsSpec(ctrl))
	srv3 := &Server{conn: fc3, props: props3}
	srv3.Update(player.State{Playing: true, Track: tr})
	_ = srv3.Close()
}
