//go:build darwin

package discord

import (
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestVerifyPeerUID_DarwinBranches(t *testing.T) {
	origGetCred := getsockoptXucred
	origControl := peerRawControl
	t.Cleanup(func() {
		getsockoptXucred = origGetCred
		peerRawControl = origControl
	})

	// Non-UnixConn rejected.
	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
	if err := verifyPeerUID(c1); err == nil || !strings.Contains(err.Error(), "unexpected connection type") {
		t.Fatalf("verifyPeerUID(pipe) = %v, want unexpected connection type", err)
	}

	// Zero-value UnixConn fails SyscallConn().
	if err := verifyPeerUID(&net.UnixConn{}); err == nil {
		t.Fatal("verifyPeerUID(zero UnixConn) expected SyscallConn error, got nil")
	}

	// Closed UnixConn fails raw.Control().
	l, path := listenTestIPC(t)
	go func() {
		if conn, err := l.Accept(); err == nil {
			_ = conn.Close()
		}
	}()
	uc, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatalf("DialUnix: %v", err)
	}
	_ = uc.Close()
	if err := verifyPeerUID(uc); err == nil {
		t.Fatal("verifyPeerUID(closed UnixConn) expected raw.Control error, got nil")
	}

	// Open connection for testing fd > math.MaxInt, credErr, and UID mismatch.
	l2, path2 := listenTestIPC(t)
	go func() {
		for {
			conn, err := l2.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	openConn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path2, Net: "unix"})
	if err != nil {
		t.Fatalf("DialUnix(2): %v", err)
	}
	t.Cleanup(func() { _ = openConn.Close() })

	// fd > math.MaxInt triggers invalid socket fd (and credErr != nil).
	peerRawControl = func(_ syscall.RawConn, fn func(uintptr)) error {
		fn(^uintptr(0))
		return nil
	}
	if err := verifyPeerUID(openConn); err == nil || !strings.Contains(err.Error(), "invalid socket fd") {
		t.Fatalf("verifyPeerUID(huge fd) = %v, want invalid socket fd", err)
	}
	peerRawControl = origControl

	// getsockoptXucred returns an error.
	getsockoptXucred = func(_, _, _ int) (*unix.Xucred, error) {
		return nil, errors.New("xucred boom")
	}
	if err := verifyPeerUID(openConn); err == nil || !strings.Contains(err.Error(), "xucred boom") {
		t.Fatalf("verifyPeerUID(xucred err) = %v, want xucred boom", err)
	}

	// getsockoptXucred returns a mismatched UID — also test via dialIPCPath so
	// dialIPCPath's verifyPeerUID error branch is covered.
	otherUID := uint32(1)
	if int(otherUID) == os.Getuid() {
		otherUID = 2
	}
	getsockoptXucred = func(_, _, _ int) (*unix.Xucred, error) {
		return &unix.Xucred{Uid: otherUID}, nil
	}
	if conn, err := dialIPCPath(path2); err == nil {
		_ = conn.Close()
		t.Fatal("dialIPCPath expected peer UID mismatch error, got nil")
	} else if !strings.Contains(err.Error(), "UID mismatch") {
		t.Fatalf("dialIPCPath(uid mismatch) = %v, want UID mismatch", err)
	}
}
