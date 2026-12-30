//go:build !windows || !cgo

package smtc

import (
	"errors"
	"testing"
)

func TestNewServer_Unavailable(t *testing.T) {
	srv, err := NewServer(newFakeController(), nil)
	if srv != nil {
		_ = srv.Close()
		t.Fatalf("NewServer returned non-nil server %v, want nil", srv)
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("NewServer error = %v, want ErrUnavailable", err)
	}
}
