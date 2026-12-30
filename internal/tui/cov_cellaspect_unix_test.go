//go:build linux || darwin

package tui

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestCovCellAspectUnix(t *testing.T) {
	origIoctl := ioctlGetWinsize
	t.Cleanup(func() { ioctlGetWinsize = origIoctl })

	ioctlGetWinsize = func(int, uint) (*unix.Winsize, error) {
		return nil, errors.New("not a tty")
	}
	if got := cellAspect(); got != 2.0 {
		t.Fatalf("cellAspect(err) = %v, want 2.0", got)
	}
	ioctlGetWinsize = func(int, uint) (*unix.Winsize, error) {
		return &unix.Winsize{Row: 20, Col: 80, Xpixel: 800, Ypixel: 200}, nil
	}
	if got := cellAspect(); got != 1.5 {
		t.Fatalf("cellAspect(low) = %v, want 1.5", got)
	}
	ioctlGetWinsize = func(int, uint) (*unix.Winsize, error) {
		return &unix.Winsize{Row: 20, Col: 80, Xpixel: 800, Ypixel: 600}, nil
	}
	if got := cellAspect(); got != 2.6 {
		t.Fatalf("cellAspect(high) = %v, want 2.6", got)
	}
	ioctlGetWinsize = func(int, uint) (*unix.Winsize, error) {
		return &unix.Winsize{Row: 20, Col: 80, Xpixel: 800, Ypixel: 400}, nil
	}
	if got := cellAspect(); got != 2.0 {
		t.Fatalf("cellAspect(normal) = %v, want 2.0", got)
	}
}
