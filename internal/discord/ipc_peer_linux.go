//go:build linux

package discord

import (
	"fmt"
	"math"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

var (
	linuxRawControl      = func(raw syscall.RawConn, fn func(uintptr)) error { return raw.Control(fn) }
	linuxGetsockoptUcred = unix.GetsockoptUcred
)

func verifyPeerUID(conn net.Conn) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("unexpected connection type %T", conn)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var credErr error
	if err := linuxRawControl(raw, func(fd uintptr) {
		if fd > math.MaxInt {
			credErr = fmt.Errorf("invalid socket fd")
			return
		}
		cred, credErr = linuxGetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if credErr != nil {
		return credErr
	}
	uid := os.Getuid()
	if cred == nil || uid < 0 || int64(cred.Uid) != int64(uid) {
		return fmt.Errorf("discord ipc socket peer UID mismatch")
	}
	return nil
}
