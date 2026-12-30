package views

import (
	"strings"
	"testing"
)

func TestIsUnsafeInputRune(t *testing.T) {
	unsafe := []rune{
		0x00, 0x07, 0x1f, 0x7f, 0x80, 0x85, 0x9f,
		0x202a, 0x202e,
		0x2066, 0x2069,
		0x200e, 0x200f, 0x061c,
		0x200b, 0xfeff, // non-printable format runes
	}
	for _, r := range unsafe {
		if !isUnsafeInputRune(r) {
			t.Errorf("isUnsafeInputRune(%U) = false, want true", r)
		}
	}

	safe := []rune{' ', 'a', 'Z', '♪', '\u200c', '\u200d'}
	for _, r := range safe {
		if isUnsafeInputRune(r) {
			t.Errorf("isUnsafeInputRune(%U) = true, want false", r)
		}
	}
}

func TestSanitizeSingleLineInput_LimitsAndUnsafeContent(t *testing.T) {
	if got := SanitizeSingleLineInput("", 10, true); got != nil {
		t.Fatalf("empty input = %q, want nil", string(got))
	}
	if got := SanitizeSingleLineInput("abc", 0, true); got != nil {
		t.Fatalf("maxRunes=0 = %q, want nil", string(got))
	}

	// Exceeding MaxPasteBytes on an ASCII rune boundary.
	longASCII := strings.Repeat("a", MaxPasteBytes+50)
	gotASCII := SanitizeSingleLineInput(longASCII, MaxPasteBytes+100, false)
	if len(gotASCII) != MaxPasteBytes {
		t.Fatalf("ASCII paste truncation len = %d, want %d", len(gotASCII), MaxPasteBytes)
	}

	// Exceeding MaxPasteBytes mid-UTF-8 rune ('é' is 2 bytes at MaxPasteBytes-1..MaxPasteBytes).
	midUTF8 := strings.Repeat("a", MaxPasteBytes-1) + "é" + "tail"
	gotUTF8 := SanitizeSingleLineInput(midUTF8, MaxPasteBytes+100, false)
	if len(gotUTF8) != MaxPasteBytes-1 {
		t.Fatalf("UTF-8 boundary truncation len = %d, want %d", len(gotUTF8), MaxPasteBytes-1)
	}

	// Invalid UTF-8 bytes (e.g. lone/truncated UTF-8 lead byte \xc3 followed by ASCII),
	// ANSI escapes, control chars, Unicode spaces, BiDi & ZWJ/ZWNJ.
	raw := "\x1b[31mhi\x1b[0m\xc3 \u00a0a\u202e\u2066\u200e\u200b\u200c\u200db\x01\x7f\u0090\n\t"
	got := string(SanitizeSingleLineInput(raw, 64, true))
	want := "hi  a\u200c\u200db"
	if got != want {
		t.Fatalf("SanitizeSingleLineInput = %q, want %q", got, want)
	}

	// Newlines collapsed between words, trailing collapsed space trimmed.
	if collapsed := string(SanitizeSingleLineInput("one\n\ntwo\r\n", 64, true)); collapsed != "one two" {
		t.Fatalf("collapsed = %q, want %q", collapsed, "one two")
	}
	if uncollapsed := string(SanitizeSingleLineInput("one\ntwo", 64, false)); uncollapsed != "onetwo" {
		t.Fatalf("uncollapsed = %q, want %q", uncollapsed, "onetwo")
	}
}
