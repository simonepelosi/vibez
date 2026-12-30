//go:build linux

package discord

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestVerifyPeerUIDLinux(t *testing.T) {
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close(); _ = c2.Close() }()
	if err := verifyPeerUID(c1); err == nil || !strings.Contains(err.Error(), "unexpected connection type") {
		t.Fatalf("expected unexpected connection type error, got %v", err)
	}

	if err := verifyPeerUID(&net.UnixConn{}); err == nil {
		t.Fatal("expected SyscallConn error for zero-value UnixConn")
	}

	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	done := make(chan net.Conn, 1)
	go func() {
		ac, _ := ln.Accept()
		done <- ac
	}()

	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ac := <-done
	if ac != nil {
		defer func() { _ = ac.Close() }()
	}

	if err := verifyPeerUID(conn); err != nil {
		t.Fatalf("verifyPeerUID own unix socket: %v", err)
	}

	origRaw := linuxRawControl
	origGet := linuxGetsockoptUcred
	t.Cleanup(func() {
		linuxRawControl = origRaw
		linuxGetsockoptUcred = origGet
	})

	linuxRawControl = func(_ syscall.RawConn, fn func(uintptr)) error {
		fn(^uintptr(0))
		return nil
	}
	if err := verifyPeerUID(conn); err == nil || !strings.Contains(err.Error(), "invalid socket fd") {
		t.Fatalf("expected invalid socket fd error, got %v", err)
	}
	linuxRawControl = origRaw

	linuxGetsockoptUcred = func(int, int, int) (*unix.Ucred, error) {
		return nil, errors.New("ucred failed")
	}
	if err := verifyPeerUID(conn); err == nil || !strings.Contains(err.Error(), "ucred failed") {
		t.Fatalf("expected ucred failed error, got %v", err)
	}

	// Also cover dialIPCPath closing conn when verifyPeerUID fails.
	go func() {
		if ac2, aerr := ln.Accept(); aerr == nil && ac2 != nil {
			_ = ac2.Close()
		}
	}()
	if _, err := dialIPCPath(sock); err == nil {
		t.Fatal("expected dialIPCPath verifyPeerUID error")
	}

	otherUID := uint32(1)
	if os.Getuid() == 1 {
		otherUID = 2
	}
	linuxGetsockoptUcred = func(int, int, int) (*unix.Ucred, error) {
		return &unix.Ucred{Uid: otherUID}, nil
	}
	if err := verifyPeerUID(conn); err == nil || !strings.Contains(err.Error(), "UID mismatch") {
		t.Fatalf("expected UID mismatch error, got %v", err)
	}

	linuxGetsockoptUcred = func(int, int, int) (*unix.Ucred, error) {
		return nil, nil
	}
	if err := verifyPeerUID(conn); err == nil || !strings.Contains(err.Error(), "UID mismatch") {
		t.Fatalf("expected UID mismatch error for nil cred, got %v", err)
	}
	linuxGetsockoptUcred = origGet

	_ = conn.Close()
	if err := verifyPeerUID(conn); err == nil {
		t.Fatal("expected error on closed UnixConn")
	}
}
