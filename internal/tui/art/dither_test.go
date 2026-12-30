package art

import (
	"image"
	"image/color"
	"math"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestSextantRuneCoversAllMasks(t *testing.T) {
	seen := map[rune]uint8{}
	for m := range uint8(64) {
		r := sextantRune(m)
		if prev, dup := seen[r]; dup {
			t.Fatalf("masks %d and %d both map to %q", prev, m, r)
		}
		seen[r] = m
	}
	// Spot-check against the Unicode names: 🬀 is SEXTANT-1, 🬻 is SEXTANT-23456.
	if got := sextantRune(0b000001); got != 0x1FB00 {
		t.Errorf("sextant-1 = %U, want U+1FB00", got)
	}
	if got := sextantRune(0b111110); got != 0x1FB3B {
		t.Errorf("sextant-23456 = %U, want U+1FB3B", got)
	}
}

func TestRenderDitheredSize(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			img.Set(x, y, color.RGBA{uint8(x * 4), uint8(y * 4), 128, 255})
		}
	}
	lines := RenderDithered(img, Size{Width: 12, Height: 5})
	if len(lines) != 5 {
		t.Fatalf("got %d lines, want 5", len(lines))
	}
	for i, l := range lines {
		if w := ansi.StringWidth(l); w != 12 {
			t.Errorf("line %d width = %d, want 12", i, w)
		}
	}
	if RenderDithered(nil, Size{Width: 4, Height: 4}) != nil {
		t.Error("nil image should render nothing")
	}
	empty := image.NewRGBA(image.Rect(0, 0, 0, 0))
	if RenderDithered(empty, Size{Width: 4, Height: 4}) != nil {
		t.Error("empty image should render nothing")
	}

	// Solid color image triggers fewer distinct colors than k (minD[far]==0)
	solid := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			solid.Set(x, y, color.RGBA{R: 50, G: 100, B: 150, A: 255})
		}
	}
	if lines := RenderDithered(solid, Size{Width: 1, Height: 1}); len(lines) != 1 {
		t.Fatalf("solid 1x1 dither len = %d, want 1", len(lines))
	}

	// Large grid triggers paletteSamples stride downsampling (len(px)/4096 > 1)
	big := make([]rgb, 9000)
	for i := range big {
		big[i] = rgb{float64(i % 256), float64((i * 3) % 256), float64((i * 7) % 256)}
	}
	if pal := palette(big, 2, 1, 8); len(pal) == 0 {
		t.Fatal("expected non-empty palette for large input")
	}

	// Empty centroid branch (cnt[j] == 0) via NaN input
	if pal := palette([]rgb{{math.NaN(), 0, 0}, {100, 0, 0}}, 2, 1, 2); len(pal) != 2 {
		t.Fatalf("unexpected palette len %d", len(pal))
	}

	// SupportsSextants both true and false
	t.Setenv("TERM_PROGRAM", "Apple_Terminal")
	if SupportsSextants() {
		t.Error("SupportsSextants() = true for Apple_Terminal")
	}
	t.Setenv("TERM_PROGRAM", "kitty")
	if !SupportsSextants() {
		t.Error("SupportsSextants() = false for kitty")
	}
}
