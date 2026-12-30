//go:build darwin

package ipc

import (
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDarwinVerifyPeerUID_AllBranches(t *testing.T) {
	// 1. Non-UnixConn.
	c1, c2 := net.Pipe()
	defer func() {
		_ = c1.Close()
		_ = c2.Close()
	}()
	if err := verifyPeerUID(c1); err == nil || !strings.Contains(err.Error(), "unexpected connection type") {
		t.Fatalf("expected unexpected connection type error, got %v", err)
	}

	// 2. Uninitialized UnixConn -> SyscallConn returns error.
	if err := verifyPeerUID(&net.UnixConn{}); err == nil {
		t.Fatal("expected SyscallConn error for zero-value UnixConn")
	}

	// Create a real connected UnixConn pair for the remaining branches.
	ep := testEndpoint(t)
	ln, err := listenLocal(ep)
	if err != nil {
		t.Fatalf("listenLocal: %v", err)
	}
	defer func() { _ = ln.Close() }()

	accepted := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		accepted <- c
	}()

	clientConn, err := net.Dial("unix", ep)
	if err != nil {
		t.Fatalf("net.Dial: %v", err)
	}
	defer func() { _ = clientConn.Close() }()
	serverConn := <-accepted
	if serverConn != nil {
		defer func() { _ = serverConn.Close() }()
	}

	// 3. Valid open UnixConn succeeds.
	if err := verifyPeerUID(clientConn); err != nil {
		t.Fatalf("verifyPeerUID(valid): %v", err)
	}

	origRawControl := darwinRawControl
	origGetsockopt := darwinGetsockoptXucred
	t.Cleanup(func() {
		darwinRawControl = origRawControl
		darwinGetsockoptXucred = origGetsockopt
	})

	// 4. fd > math.MaxInt guard.
	darwinRawControl = func(_ syscall.RawConn, fn func(uintptr)) error {
		fn(^uintptr(0))
		return nil
	}
	if err := verifyPeerUID(clientConn); err == nil || !strings.Contains(err.Error(), "invalid socket fd") {
		t.Fatalf("expected invalid socket fd error, got %v", err)
	}
	darwinRawControl = origRawControl

	// 5. GetsockoptXucred returns error.
	darwinGetsockoptXucred = func(int, int, int) (*unix.Xucred, error) {
		return nil, errors.New("xucred failed")
	}
	if err := verifyPeerUID(clientConn); err == nil || !strings.Contains(err.Error(), "xucred failed") {
		t.Fatalf("expected xucred failed error, got %v", err)
	}

	// 6. UID mismatch.
	otherUID := uint32(1)
	if os.Getuid() == 1 {
		otherUID = 2
	}
	darwinGetsockoptXucred = func(int, int, int) (*unix.Xucred, error) {
		return &unix.Xucred{Uid: otherUID}, nil
	}
	if err := verifyPeerUID(clientConn); err == nil || !strings.Contains(err.Error(), "UID mismatch") {
		t.Fatalf("expected UID mismatch error, got %v", err)
	}

	// 7. Nil cred.
	darwinGetsockoptXucred = func(int, int, int) (*unix.Xucred, error) {
		return nil, nil
	}
	if err := verifyPeerUID(clientConn); err == nil || !strings.Contains(err.Error(), "UID mismatch") {
		t.Fatalf("expected UID mismatch error for nil cred, got %v", err)
	}
	darwinGetsockoptXucred = origGetsockopt

	// 8. Closed UnixConn -> raw.Control returns error.
	if err := clientConn.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := verifyPeerUID(clientConn); err == nil {
		t.Fatal("expected raw.Control error on closed UnixConn")
	}
}
