package views

import (
	"image/color"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/simone-vibes/vibez/internal/tui/styles"
)

func TestRenderGlowTitle_PaletteEdgeCases(t *testing.T) {
	orig := styles.GlowPalette
	t.Cleanup(func() { styles.GlowPalette = orig })

	styles.GlowPalette = nil
	if got := RenderGlowTitle("Plain", 2); got != "Plain" {
		t.Fatalf("empty palette RenderGlowTitle = %q, want %q", got, "Plain")
	}

	// More than 16 colors exercises heap allocation branch; nil entry exercises colorToRGB(nil).
	large := make([]color.Color, 18)
	for i := range large {
		if i == 0 {
			large[i] = nil
			continue
		}
		large[i] = color.RGBA{R: uint8(i * 10), G: 100, B: 200, A: 255}
	}
	styles.GlowPalette = large
	got := RenderGlowTitle("Vibez", 4)
	if ansi.Strip(got) != "Vibez" {
		t.Fatalf("large palette stripped = %q, want %q", ansi.Strip(got), "Vibez")
	}
}

func TestColorToRGB_Nil(t *testing.T) {
	r, g, b := colorToRGB(nil)
	if r != 0 || g != 0 || b != 0 {
		t.Fatalf("colorToRGB(nil) = (%d,%d,%d), want (0,0,0)", r, g, b)
	}
}

func TestRenderProgressBar_ManyStopsAndWideUnfilled(t *testing.T) {
	orig := styles.ProgressGradStops
	t.Cleanup(func() { styles.ProgressGradStops = orig })

	stops := make([]color.Color, 10)
	for i := range stops {
		stops[i] = color.RGBA{R: uint8(i * 20), G: 120, B: 240, A: 255}
	}
	styles.ProgressGradStops = stops

	got := RenderProgressBar(30*time.Second, 60*time.Second, 20)
	if !strings.ContainsRune(got, '╱') {
		t.Fatalf("expected zigzag in progress bar: %q", got)
	}

	// Width 200 unfilled => 200*3 = 600 > 512 stack buffer threshold.
	wide := RenderProgressBar(0, time.Minute, 200)
	if len(ansi.Strip(wide)) == 0 {
		t.Fatal("expected non-empty wide unfilled progress bar")
	}
}

func TestGradientRGBAt_EmptyStops(t *testing.T) {
	r, g, b := gradientRGBAt(0, 10, nil)
	if r != 0 || g != 0 || b != 0 {
		t.Fatalf("gradientRGBAt(nil) = (%d,%d,%d), want (0,0,0)", r, g, b)
	}
}
