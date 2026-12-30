//go:build !windows && !linux && !darwin

package ipc

import "testing"

func TestVerifyPeerUIDOther(t *testing.T) {
	if err := verifyPeerUID(nil); err == nil {
		t.Fatal("expected unsupported error")
	}
}
