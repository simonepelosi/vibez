//go:build darwin

package notify

import (
	"context"
	"os/exec"
	"slices"
	"testing"
)

func TestDarwinSender_SendAndClose(t *testing.T) {
	sender := newPlatformSender()
	ds, ok := sender.(*darwinSender)
	if !ok {
		t.Fatalf("newPlatformSender() = %T, want *darwinSender", sender)
	}

	var gotName string
	var gotArgs []string
	origCmd := execCommandContext
	execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		gotName = name
		gotArgs = slices.Clone(args)
		return exec.CommandContext(ctx, "/usr/bin/true")
	}
	t.Cleanup(func() { execCommandContext = origCmd })

	if err := ds.Send(t.Context(), Notification{Title: "Nights", Body: "Frank Ocean — Blonde"}); err != nil {
		t.Fatalf("Send(with body): %v", err)
	}
	wantArgs := []string{"-e", macOSNotifyScript, "--", "Nights", "Frank Ocean — Blonde"}
	if gotName != "/usr/bin/osascript" || !slices.Equal(gotArgs, wantArgs) {
		t.Fatalf("exec called with (%q, %q), want (%q, %q)", gotName, gotArgs, "/usr/bin/osascript", wantArgs)
	}

	// Empty body falls back to "Now playing".
	if err := ds.Send(t.Context(), Notification{Title: "Nights"}); err != nil {
		t.Fatalf("Send(empty body): %v", err)
	}
	wantFallback := []string{"-e", macOSNotifyScript, "--", "Nights", "Now playing"}
	if !slices.Equal(gotArgs, wantFallback) {
		t.Fatalf("exec args with empty body = %q, want %q", gotArgs, wantFallback)
	}

	// Propagates command errors.
	execCommandContext = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/usr/bin/false")
	}
	if err := ds.Send(t.Context(), Notification{Title: "Nights", Body: "Frank Ocean"}); err == nil {
		t.Fatal("expected error when osascript fails, got nil")
	}

	if err := ds.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
