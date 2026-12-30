//go:build windows

package openurl

import (
	"errors"
	"testing"

	"golang.org/x/sys/windows"
)

func TestOpenWindows(t *testing.T) {
	origUTF16 := utf16PtrFromString
	origShell := shellExecute
	t.Cleanup(func() {
		utf16PtrFromString = origUTF16
		shellExecute = origShell
	})

	if err := Open("javascript:alert(1)"); err == nil {
		t.Fatal("expected invalid URL error")
	}

	utf16PtrFromString = func(s string) (*uint16, error) {
		if s == "open" {
			return nil, errors.New("verb fail")
		}
		return origUTF16(s)
	}
	if err := Open("https://example.com"); err == nil {
		t.Fatal("expected verb UTF16 error")
	}

	utf16PtrFromString = func(s string) (*uint16, error) {
		if s != "open" {
			return nil, errors.New("target fail")
		}
		return origUTF16(s)
	}
	if err := Open("https://example.com"); err == nil {
		t.Fatal("expected target UTF16 error")
	}

	utf16PtrFromString = origUTF16
	var gotVerb, gotTarget string
	var gotShow int32
	shellExecute = func(_ windows.Handle, verb, file, _ *uint16, _ *uint16, showCmd int32) error {
		gotVerb = windows.UTF16PtrToString(verb)
		gotTarget = windows.UTF16PtrToString(file)
		gotShow = showCmd
		return nil
	}
	if err := Open("https://example.com/a?b=1"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if gotVerb != "open" || gotTarget != "https://example.com/a?b=1" || gotShow != windows.SW_SHOWNORMAL {
		t.Fatalf("ShellExecute got (%q, %q, %d)", gotVerb, gotTarget, gotShow)
	}

	shellExecute = func(windows.Handle, *uint16, *uint16, *uint16, *uint16, int32) error {
		return errors.New("shell fail")
	}
	if err := Open("https://example.com"); err == nil {
		t.Fatal("expected shellExecute error")
	}
}
