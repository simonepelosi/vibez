//go:build windows && !cgo

package browserless

import "testing"

func TestCovSinkWindowsNoCGO(t *testing.T) {
	if _, err := newAudioSink(); err == nil {
		t.Fatal("expected error when CGO is disabled on Windows")
	}
}
