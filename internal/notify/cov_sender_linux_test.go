//go:build linux

package notify

import (
	"context"
	"errors"
	"testing"

	"github.com/godbus/dbus/v5"
)

type fakeLinuxBusObject struct {
	dbus.BusObject
	capsCall   *dbus.Call
	notifyCall *dbus.Call
	lastArgs   []any
}

func (f *fakeLinuxBusObject) CallWithContext(_ context.Context, method string, _ dbus.Flags, args ...any) *dbus.Call {
	if method == freedesktopCapabilitiesMethod {
		if f.capsCall != nil {
			return f.capsCall
		}
		return &dbus.Call{Body: []any{[]string{}}}
	}
	f.lastArgs = append([]any(nil), args...)
	if f.notifyCall != nil {
		return f.notifyCall
	}
	return &dbus.Call{Body: []any{uint32(7)}}
}

type fakeLinuxSessionConn struct {
	obj    dbus.BusObject
	closed int
}

func (f *fakeLinuxSessionConn) Object(string, dbus.ObjectPath) dbus.BusObject { return f.obj }
func (f *fakeLinuxSessionConn) Close() error                                  { f.closed++; return nil }

func TestLinuxSenderCoverage(t *testing.T) {
	orig := connectSessionBus
	t.Cleanup(func() { connectSessionBus = orig })

	// Exercise default connectSessionBus closure without closing any shared bus.
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/vibez-notify-test.sock")
	_, _ = orig()

	// Connect failure
	connectSessionBus = func() (dbusSessionConn, error) {
		return nil, errors.New("no bus")
	}
	s := newPlatformSender().(*linuxSender)
	if err := s.Send(context.Background(), Notification{Title: "T", Body: "A & B"}); err == nil {
		t.Fatal("expected connect error")
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close nil conn: %v", err)
	}

	// Success with body-markup capability and default icon
	obj := &fakeLinuxBusObject{
		capsCall:   &dbus.Call{Body: []any{[]string{"body-markup"}}},
		notifyCall: &dbus.Call{Body: []any{uint32(42)}},
	}
	conn := &fakeLinuxSessionConn{obj: obj}
	connectSessionBus = func() (dbusSessionConn, error) { return conn, nil }

	if err := s.Send(context.Background(), Notification{Title: "Song", Body: "A & B"}); err != nil {
		t.Fatalf("Send 1: %v", err)
	}
	if s.replacesID != 42 {
		t.Fatalf("replacesID = %d, want 42", s.replacesID)
	}
	if len(obj.lastArgs) < 5 || obj.lastArgs[2] != "audio-x-generic" || obj.lastArgs[4] != "A &amp; B" {
		t.Fatalf("unexpected notify args: %#v", obj.lastArgs)
	}

	// Second call reuses conn & cached caps, custom icon
	if err := s.Send(context.Background(), Notification{Title: "Song 2", Body: "C < D", IconPath: "/tmp/icon.png"}); err != nil {
		t.Fatalf("Send 2: %v", err)
	}
	if obj.lastArgs[1] != uint32(42) || obj.lastArgs[2] != "/tmp/icon.png" || obj.lastArgs[4] != "C &lt; D" {
		t.Fatalf("unexpected notify args 2: %#v", obj.lastArgs)
	}

	// Notify call error closes conn and resets state
	obj.notifyCall = &dbus.Call{Err: errors.New("broken bus")}
	if err := s.Send(context.Background(), Notification{Title: "Song 3", Body: "E"}); err == nil {
		t.Fatal("expected notify error")
	}
	if conn.closed != 1 || s.conn != nil || s.replacesID != 0 {
		t.Fatalf("expected conn closed and reset: closed=%d conn=%v replacesID=%d", conn.closed, s.conn, s.replacesID)
	}

	// Reconnect without body-markup (GetCapabilities fails), then Close active conn
	obj.capsCall = &dbus.Call{Err: errors.New("no caps")}
	obj.notifyCall = &dbus.Call{Body: []any{uint32(0)}}
	if err := s.Send(context.Background(), Notification{Title: "Song 4", Body: "A & B"}); err != nil {
		t.Fatalf("Send 4: %v", err)
	}
	if obj.lastArgs[4] != "A & B" {
		t.Fatalf("expected unescaped body, got %v", obj.lastArgs[4])
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close active conn: %v", err)
	}
	if conn.closed != 2 {
		t.Fatalf("closed = %d, want 2", conn.closed)
	}
}
