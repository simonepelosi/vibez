//go:build windows

package ipc

import (
	"context"
	"net"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

type dummyNonHandleConn struct{ net.Conn }

type dummyHandleConn struct {
	net.Conn
	fd uintptr
}

func (d dummyHandleConn) Fd() uintptr { return d.fd }

func TestTransportWindowsHelpers(t *testing.T) {
	ep, err := DefaultEndpoint()
	if err != nil {
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	if !strings.HasPrefix(ep, `\\.\pipe\vibez-control-`) {
		t.Fatalf("unexpected DefaultEndpoint %q", ep)
	}

	tokPath, err := tokenPathForEndpoint(ep)
	if err != nil || !strings.HasSuffix(tokPath, ".token") {
		t.Fatalf("tokenPathForEndpoint = (%q, %v)", tokPath, err)
	}

	if _, err := listenLocal("/tmp/not-a-pipe"); err == nil {
		t.Fatal("expected error for non-pipe listenLocal endpoint")
	}
	if _, err := dialLocal(context.Background(), "/tmp/not-a-pipe"); err == nil {
		t.Fatal("expected error for non-pipe dialLocal endpoint")
	}
	if err := verifyServerPeer(nil); err != nil {
		t.Fatalf("verifyServerPeer: %v", err)
	}
	cleanupEndpoint(ep)

	if err := verifyPipePeerSID(dummyNonHandleConn{}); err == nil {
		t.Fatal("expected non-handle error")
	}
	if err := verifyPipePeerSID(dummyHandleConn{fd: 0}); err == nil {
		t.Fatal("expected zero handle error")
	}
	if err := verifyPipePeerSID(dummyHandleConn{fd: uintptr(windows.InvalidHandle)}); err == nil {
		t.Fatal("expected InvalidHandle error")
	}
}
