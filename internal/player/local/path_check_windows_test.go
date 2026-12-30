//go:build windows

package local

import "testing"

func TestVerifyOpenRegularAudioWindows(t *testing.T) {
	if err := verifyOpenRegularAudio(`C:\music\song.flac`, nil); err != nil {
		t.Fatalf("verifyOpenRegularAudio: %v", err)
	}
}
