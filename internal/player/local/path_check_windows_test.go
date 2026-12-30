//go:build windows

package local

import "testing"

func TestVerifyOpenRegularAudioWindows(t *testing.T) {
	if err := verifyOpenRegularAudio(`C:\music\song.flac`, nil); err != nil {
		t.Fatalf("verifyOpenRegularAudio: %v", err)
	}
	if isSafeAudioPathForOS("relative.flac", "linux") {
		t.Fatal("expected relative path rejected for linux targetOS")
	}
	origOS := audioPathOS
	t.Cleanup(func() { audioPathOS = origOS })
	audioPathOS = "linux"
	if _, err := VerifyRegularAudioPath("relative.flac"); err == nil {
		t.Fatal("expected relative path error when audioPathOS=linux")
	}
}
