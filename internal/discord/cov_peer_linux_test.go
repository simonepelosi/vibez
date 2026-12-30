//go:build linux

package discord

import (
	"net"
	"path/filepath"
	"testing"
)

func TestVerifyPeerUIDLinux(t *testing.T) {
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close(); _ = c2.Close() }()
	if err := verifyPeerUID(c1); err == nil {
		t.Fatal("expected error for non-UnixConn")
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
	ac := <-done
	if ac != nil {
		defer func() { _ = ac.Close() }()
	}
	if err := verifyPeerUID(conn); err != nil {
		t.Fatalf("verifyPeerUID own unix socket: %v", err)
	}
	_ = conn.Close()
	if err := verifyPeerUID(conn); err == nil {
		t.Fatal("expected error on closed UnixConn")
	}
}
