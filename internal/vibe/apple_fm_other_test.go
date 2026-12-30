//go:build !darwin

package vibe

import (
	"context"
	"errors"
	"testing"
)

func TestResolveAppleFMHelperOther(t *testing.T) {
	_, err := resolveAppleFMHelper(context.Background(), false)
	if !errors.Is(err, errAppleFMUnsupported) {
		t.Fatalf("err = %v, want errAppleFMUnsupported", err)
	}
}
