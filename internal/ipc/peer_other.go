//go:build !windows && !linux && !darwin

package ipc

import (
	"errors"
	"net"
)

func verifyPeerUID(_ net.Conn) error {
	return errors.New("ipc peer credential verification is unsupported on this platform")
}
