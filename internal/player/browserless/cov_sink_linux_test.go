//go:build linux

package browserless

import (
	"errors"
	"testing"
)

func TestNewAudioSinkLinuxEnsureAACDecoderError(t *testing.T) {
	origEnsure := ensureLinuxAACDecoder
	t.Cleanup(func() { ensureLinuxAACDecoder = origEnsure })
	ensureLinuxAACDecoder = func() error { return errors.New("no aac decoder") }
	if _, err := newAudioSink(); err == nil {
		t.Fatal("expected EnsureAACDecoder error")
	}
}
