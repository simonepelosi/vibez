//go:build linux

package cmd

import (
	"strings"
	"testing"
)

func TestBrowserlessBackendLabelLinux(t *testing.T) {
	got := browserlessBackendLabel(256)
	if !strings.Contains(got, "GStreamer") || !strings.Contains(got, "256") {
		t.Fatalf("browserlessBackendLabel(256) = %q", got)
	}
}
