//go:build !linux && !darwin

package tui

import "testing"

func TestCovCellAspectOther(t *testing.T) {
	if got := cellAspect(); got != 2.0 {
		t.Fatalf("cellAspect() = %v, want 2.0", got)
	}
}
