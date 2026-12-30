//go:build !linux

package tui

import "testing"

func TestCovMemStatsOther(t *testing.T) {
	if got := collectMemStats(); got != "" {
		t.Fatalf("collectMemStats() = %q", got)
	}
}
