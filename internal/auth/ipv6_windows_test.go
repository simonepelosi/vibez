//go:build windows

package auth

import (
	"errors"
	"fmt"
	"testing"

	"golang.org/x/sys/windows"
)

func testIPv6UnavailableErr() error {
	return windows.WSAEAFNOSUPPORT
}

func TestIsIPv6UnavailableWindows(t *testing.T) {
	for _, err := range []error{
		windows.WSAEAFNOSUPPORT,
		windows.WSAEADDRNOTAVAIL,
		windows.WSAEPROTONOSUPPORT,
		fmt.Errorf("wrapped: %w", windows.WSAEAFNOSUPPORT),
	} {
		if !isIPv6Unavailable(err) {
			t.Errorf("isIPv6Unavailable(%v) = false, want true", err)
		}
	}
	if isIPv6Unavailable(errors.New("unrelated")) {
		t.Error("isIPv6Unavailable(unrelated) = true, want false")
	}
}
