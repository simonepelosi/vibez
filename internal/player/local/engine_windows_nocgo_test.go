//go:build windows && !cgo

package local

import "testing"

func TestOpenNativeEngineWindowsNoCGO(t *testing.T) {
	if _, err := openNativeEngine(nil); err == nil {
		t.Fatal("expected error when CGO is disabled on Windows")
	}
}
