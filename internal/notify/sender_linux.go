//go:build linux

package notify

import (
	"context"
	"html"
	"slices"
	"sync"

	"github.com/godbus/dbus/v5"
)

const (
	freedesktopNotifyDest         = "org.freedesktop.Notifications"
	freedesktopNotifyPath         = "/org/freedesktop/Notifications"
	freedesktopNotifyMethod       = "org.freedesktop.Notifications.Notify"
	freedesktopCapabilitiesMethod = "org.freedesktop.Notifications.GetCapabilities"
	desktopEntryName              = "io.github.simonepelosi.vibez"
	defaultExpireTimeoutMs        = int32(4000)
)

type dbusSessionConn interface {
	Object(dest string, path dbus.ObjectPath) dbus.BusObject
	Close() error
}

var connectSessionBus = func() (dbusSessionConn, error) {
	return dbus.ConnectSessionBus()
}

type linuxSender struct {
	mu          sync.Mutex
	conn        dbusSessionConn
	replacesID  uint32
	capsChecked bool
	bodyMarkup  bool
}

func newPlatformSender() Sender {
	return &linuxSender{}
}

func formatFreedesktopBody(body string, supportsMarkup bool) string {
	if supportsMarkup {
		return html.EscapeString(body)
	}
	return body
}

func (s *linuxSender) ensureConnLocked() (dbusSessionConn, error) {
	if s.conn != nil {
		return s.conn, nil
	}
	conn, err := connectSessionBus()
	if err != nil {
		return nil, err
	}
	s.conn = conn
	s.capsChecked = false
	s.bodyMarkup = false
	return conn, nil
}

func (s *linuxSender) supportsBodyMarkupLocked(ctx context.Context, obj dbus.BusObject) bool {
	if s.capsChecked {
		return s.bodyMarkup
	}
	s.capsChecked = true
	var caps []string
	if call := obj.CallWithContext(ctx, freedesktopCapabilitiesMethod, 0); call.Err == nil {
		if err := call.Store(&caps); err == nil {
			s.bodyMarkup = slices.Contains(caps, "body-markup")
		}
	}
	return s.bodyMarkup
}

func (s *linuxSender) Send(ctx context.Context, n Notification) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	conn, err := s.ensureConnLocked()
	if err != nil {
		return err
	}

	icon := n.IconPath
	if icon == "" {
		icon = "audio-x-generic"
	}
	obj := conn.Object(freedesktopNotifyDest, freedesktopNotifyPath)
	// Per the Desktop Notifications spec, only escape HTML entities when the
	// server advertises the "body-markup" capability; otherwise plain text
	// daemons would display literal "&amp;" entities.
	body := formatFreedesktopBody(n.Body, s.supportsBodyMarkupLocked(ctx, obj))
	hints := map[string]dbus.Variant{
		"category":      dbus.MakeVariant("x-gnome.music"),
		"desktop-entry": dbus.MakeVariant(desktopEntryName),
		"transient":     dbus.MakeVariant(true),
	}

	call := obj.CallWithContext(
		ctx,
		freedesktopNotifyMethod,
		0,
		"vibez",
		s.replacesID,
		icon,
		n.Title,
		body,
		[]string{},
		hints,
		defaultExpireTimeoutMs,
	)
	if call.Err != nil {
		// Drop broken D-Bus connection so the next notification reconnects cleanly.
		_ = conn.Close()
		s.conn = nil
		s.replacesID = 0
		s.capsChecked = false
		s.bodyMarkup = false
		return call.Err
	}
	var id uint32
	if err := call.Store(&id); err == nil && id > 0 {
		s.replacesID = id
	}
	return nil
}

func (s *linuxSender) Close() error {
	s.mu.Lock()
	conn := s.conn
	s.conn = nil
	s.capsChecked = false
	s.bodyMarkup = false
	s.mu.Unlock()
	if conn != nil {
		return conn.Close()
	}
	return nil
}
