//go:build !linux && !darwin && !windows

package openurl

import "testing"

func TestOpenOther(t *testing.T) {
	if err := Open("ftp://example.com"); err == nil {
		t.Fatal("expected invalid URL error")
	}
	if err := Open("https://example.com"); err == nil {
		t.Fatal("expected unsupported platform error")
	}
}
