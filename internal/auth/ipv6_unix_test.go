//go:build !windows

package auth

import "syscall"

func testIPv6UnavailableErr() error {
	return syscall.EAFNOSUPPORT
}
