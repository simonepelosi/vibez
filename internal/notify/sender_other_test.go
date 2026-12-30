//go:build !linux && !darwin && !windows

package notify

import (
	"context"
	"testing"
)

func TestNoopSender(t *testing.T) {
	s := newPlatformSender()
	if err := s.Send(context.Background(), Notification{Title: "t"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
