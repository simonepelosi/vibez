//go:build darwin && !cgo

package browserless

import (
	"strings"
	"testing"
)

func TestCovDarwinSinkNoCGo(t *testing.T) {
	s, err := newAudioSink()
	if s != nil || err == nil || !strings.Contains(err.Error(), "cgo") {
		t.Fatalf("newAudioSink() = (%v, %v), want nil sink with cgo error", s, err)
	}
}
