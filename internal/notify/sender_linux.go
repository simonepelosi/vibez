//go:build linux

package notify

import (
	"context"
	"html"
	"sync"

	"github.com/godbus/dbus/v5"
)

const (
	freedesktopNotifyDest   = "org.freedesktop.Notifications"
	freedesktopNotifyPath   = "/org/freedesktop/Notifications"
	freedesktopNotifyMethod = "org.freedesktop.Notifications.Notify"
	desktopEntryName        = "io.github.simonepelosi.vibez"
	defaultExpireTimeoutMs  = int32(4000)
)

type linuxSender struct {
	mu         sync.Mutex
	conn       *dbus.Conn
	replacesID uint32
}

func newPlatformSender() Sender {
	return &linuxSender{}
}

func (s *linuxSender) ensureConnLocked() (*dbus.Conn, error) {
	if s.conn != nil {
		return s.conn, nil
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, err
	}
	s.conn = conn
	return conn, nil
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
	// freedesktop.org notification servers interpret subset HTML markup in body.
	escapedBody := html.EscapeString(n.Body)
	hints := map[string]dbus.Variant{
		"category":      dbus.MakeVariant("x-gnome.music"),
		"desktop-entry": dbus.MakeVariant(desktopEntryName),
		"transient":     dbus.MakeVariant(true),
	}

	obj := conn.Object(freedesktopNotifyDest, freedesktopNotifyPath)
	call := obj.CallWithContext(
		ctx,
		freedesktopNotifyMethod,
		0,
		"vibez",
		s.replacesID,
		icon,
		n.Title,
		escapedBody,
		[]string{},
		hints,
		defaultExpireTimeoutMs,
	)
	if call.Err != nil {
		// Drop broken D-Bus connection so the next notification reconnects cleanly.
		_ = conn.Close()
		s.conn = nil
		s.replacesID = 0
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
	s.mu.Unlock()
	if conn != nil {
		return conn.Close()
	}
	return nil
}
