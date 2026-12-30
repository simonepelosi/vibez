package styles_test

import (
	"encoding/json"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/simone-vibes/vibez/internal/tui/styles"
)

func TestLoadTheme_BuiltIn(t *testing.T) {
	for _, name := range styles.BuiltinThemeNames() {
		t.Run(name, func(t *testing.T) {
			theme, err := styles.LoadTheme(name, "/tmp")
			if err != nil {
				t.Fatalf("unexpected error for built-in %q: %v", name, err)
			}
			if theme.Primary == "" {
				t.Errorf("expected non-empty Primary for theme %q", name)
			}
		})
	}
}

func TestLoadTheme_Default(t *testing.T) {
	d := styles.DefaultTheme()
	for _, name := range []string{"", "default"} {
		theme, err := styles.LoadTheme(name, "/tmp")
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", name, err)
		}
		if theme.Primary != d.Primary {
			t.Errorf("expected default primary %q, got %q", d.Primary, theme.Primary)
		}
	}
}

func TestLoadTheme_BuiltInsHaveDistinctColors(t *testing.T) {
	def := styles.DefaultTheme()
	for _, name := range []string{"dracula", "gruvbox", "nord"} {
		theme, _ := styles.LoadTheme(name, "/tmp")
		if theme.Primary == def.Primary {
			t.Errorf("theme %q has same Primary as default; expected distinct color", name)
		}
	}
}

func TestLoadTheme_Custom(t *testing.T) {
	dir := t.TempDir()
	themesDir := filepath.Join(dir, "themes")
	if err := os.MkdirAll(themesDir, 0o700); err != nil {
		t.Fatal(err)
	}

	custom := styles.DefaultTheme()
	custom.Primary = "#ff0000"
	custom.Bear = "#00ff00"

	data, _ := json.Marshal(custom)
	if err := os.WriteFile(filepath.Join(themesDir, "mycolor.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	theme, err := styles.LoadTheme("mycolor", dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if theme.Primary != "#ff0000" {
		t.Errorf("expected Primary #ff0000, got %q", theme.Primary)
	}
	if theme.Bear != "#00ff00" {
		t.Errorf("expected Bear #00ff00, got %q", theme.Bear)
	}
}

func TestLoadTheme_InvalidColor_FallsBackToDefault(t *testing.T) {
	dir := t.TempDir()
	themesDir := filepath.Join(dir, "themes")
	_ = os.MkdirAll(themesDir, 0o700)

	raw := `{"primary": "notacolor", "secondary": "#50fa7b"}`
	_ = os.WriteFile(filepath.Join(themesDir, "bad.json"), []byte(raw), 0o600)

	theme, err := styles.LoadTheme("bad", dir)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	def := styles.DefaultTheme()
	if theme.Primary != def.Primary {
		t.Errorf("expected invalid Primary to fall back to %q, got %q", def.Primary, theme.Primary)
	}
	if theme.Secondary != "#50fa7b" {
		t.Errorf("expected valid Secondary to be kept, got %q", theme.Secondary)
	}
}

func TestLoadTheme_UnknownName_FallsBackToDefault(t *testing.T) {
	theme, err := styles.LoadTheme("nonexistent-theme", "/tmp")
	if err == nil {
		t.Error("expected error for unknown theme, got nil")
	}
	def := styles.DefaultTheme()
	if theme.Primary != def.Primary {
		t.Errorf("expected default Primary %q, got %q", def.Primary, theme.Primary)
	}
}

func TestLoadTheme_CustomGlowPalette_PartialDefault(t *testing.T) {
	dir := t.TempDir()
	themesDir := filepath.Join(dir, "themes")
	_ = os.MkdirAll(themesDir, 0o700)

	// Only first glow entry valid, rest invalid/empty.
	raw := `{"glow_palette": ["#000000","","","","","","",""]}`
	_ = os.WriteFile(filepath.Join(themesDir, "glow.json"), []byte(raw), 0o600)

	theme, _ := styles.LoadTheme("glow", dir)
	if theme.GlowPalette[0] != "#000000" {
		t.Errorf("expected GlowPalette[0] to be #000000, got %q", theme.GlowPalette[0])
	}
	def := styles.DefaultTheme()
	for i := 1; i < 8; i++ {
		if theme.GlowPalette[i] != def.GlowPalette[i] {
			t.Errorf("expected GlowPalette[%d] to fall back to default %q, got %q",
				i, def.GlowPalette[i], theme.GlowPalette[i])
		}
	}
}

func TestApply_NoPanic(t *testing.T) {
	for _, name := range styles.BuiltinThemeNames() {
		t.Run(name, func(t *testing.T) {
			theme, _ := styles.LoadTheme(name, "/tmp")
			styles.Apply(theme) // must not panic
		})
	}
	// Restore default.
	styles.Apply(styles.DefaultTheme())
}

func TestApply_ChangesColors(t *testing.T) {
	orig := styles.ColorPrimary

	styles.Apply(styles.DraculaTheme())
	if styles.ColorPrimary == orig {
		t.Error("expected ColorPrimary to change after Apply(DraculaTheme)")
	}
	if !strings.EqualFold(styles.ColorHex(styles.ColorPrimary), styles.DraculaTheme().Primary) {
		t.Errorf("expected ColorPrimary %q, got %q", styles.DraculaTheme().Primary, styles.ColorHex(styles.ColorPrimary))
	}

	// Restore.
	styles.Apply(styles.DefaultTheme())
	if styles.ColorPrimary != orig {
		t.Errorf("expected ColorPrimary restored to %q, got %q", styles.ColorHex(orig), styles.ColorHex(styles.ColorPrimary))
	}
}

func TestApply_UpdatesProgressGradStops(t *testing.T) {
	styles.Apply(styles.DraculaTheme())
	d := styles.DraculaTheme()
	if !strings.EqualFold(styles.ColorHex(styles.ProgressGradStops[0]), d.Progress) {
		t.Errorf("ProgressGradStops[0] = %q, want %q", styles.ColorHex(styles.ProgressGradStops[0]), d.Progress)
	}
	styles.Apply(styles.DefaultTheme())
}

func TestApply_UpdatesGlowPalette(t *testing.T) {
	styles.Apply(styles.NordTheme())
	n := styles.NordTheme()
	if !strings.EqualFold(styles.ColorHex(styles.GlowPalette[0]), n.GlowPalette[0]) {
		t.Errorf("GlowPalette[0] = %q, want %q", styles.ColorHex(styles.GlowPalette[0]), n.GlowPalette[0])
	}
	styles.Apply(styles.DefaultTheme())
}

func TestApplyArtworkPalette_AndClear(t *testing.T) {
	styles.Apply(styles.DefaultTheme())
	defStop0 := styles.ColorHex(styles.ProgressGradStops[0])

	styles.ApplyArtworkPalette("#090d0e", "#cde0f2", "#acc1e1", "#a5b5c4", "#8b9db7")
	if got := styles.ColorHex(styles.ProgressGradStops[0]); got != "#cde0f2" {
		t.Errorf("ProgressGradStops[0] after ApplyArtworkPalette = %q, want #cde0f2", got)
	}
	if got := styles.ColorHex(styles.ProgressGradStops[1]); got != "#acc1e1" {
		t.Errorf("ProgressGradStops[1] after ApplyArtworkPalette = %q, want #acc1e1", got)
	}
	if got := styles.ColorHex(styles.HeroBorder.GetForeground()); got == styles.ColorHex(styles.CardBorderActive.GetForeground()) {
		t.Errorf("HeroBorder foreground = %q, expected tint from artwork palette", got)
	}

	styles.ClearArtworkPalette()
	if got := styles.ColorHex(styles.ProgressGradStops[0]); got != defStop0 {
		t.Errorf("ProgressGradStops[0] after ClearArtworkPalette = %q, want %q", got, defStop0)
	}
	if got, want := styles.ColorHex(styles.HeroBorder.GetForeground()), styles.ColorHex(styles.CardBorderActive.GetForeground()); got != want {
		t.Errorf("HeroBorder after ClearArtworkPalette = %q, want %q", got, want)
	}
}

func TestApplyArtworkPalette_SkipsLowContrastAndLeavesSharedArtistUntouched(t *testing.T) {
	styles.Apply(styles.DefaultTheme())
	defPrimary := styles.ColorHex(styles.NowPlayingArtist.GetForeground())
	defStop0 := styles.ColorHex(styles.ProgressGradStops[0])

	// Pale cover palette: near-black text colors have poor contrast on dark ColorBg.
	styles.ApplyArtworkPalette("#f5f5f5", "#111214", "#18191c", "#202225", "#25272a")
	if got := styles.ColorHex(styles.ProgressGradStops[0]); got != defStop0 {
		t.Errorf("ProgressGradStops[0] with low-contrast palette = %q, want theme default %q", got, defStop0)
	}

	// High-contrast palette tints NowPlayingTrackArtist & NowPlayingTime without mutating NowPlayingArtist.
	styles.ApplyArtworkPalette("#090d0e", "#cde0f2", "#acc1e1", "", "")
	if got := styles.ColorHex(styles.NowPlayingArtist.GetForeground()); got != defPrimary {
		t.Errorf("NowPlayingArtist foreground = %q, want unchanged %q", got, defPrimary)
	}
	if got := styles.ColorHex(styles.NowPlayingTrackArtist.GetForeground()); got != "#cde0f2" {
		t.Errorf("NowPlayingTrackArtist foreground = %q, want #cde0f2", got)
	}
	if got := styles.ColorHex(styles.NowPlayingTime.GetForeground()); got != "#acc1e1" {
		t.Errorf("NowPlayingTime foreground = %q, want #acc1e1", got)
	}
	styles.ClearArtworkPalette()
}

func TestLoadTheme_RejectsPathTraversalAndSymlink(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.json")
	if err := os.WriteFile(secret, []byte(`{"primary":"#123456"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../secret", "../../etc/passwd", "a/b", `a\b`, "bad\x00name"} {
		theme, err := styles.LoadTheme(bad, dir)
		if err == nil {
			t.Errorf("LoadTheme(%q) succeeded, expected error", bad)
		}
		if theme.Primary != styles.DefaultTheme().Primary {
			t.Errorf("LoadTheme(%q) leaked primary %q", bad, theme.Primary)
		}
	}
	themesDir := filepath.Join(dir, "themes")
	_ = os.MkdirAll(themesDir, 0o700)
	link := filepath.Join(themesDir, "sym.json")
	if err := os.Symlink(secret, link); err == nil {
		if _, err := styles.LoadTheme("sym", dir); err == nil {
			t.Error("LoadTheme(sym) followed symlink, expected error")
		}
	}
}

func TestApply_NavTabsHaveDistinctColorsForAllBuiltinThemes(t *testing.T) {
	t.Cleanup(func() { styles.Apply(styles.DefaultTheme()) })
	themes := map[string]styles.Theme{
		"default": styles.DefaultTheme(),
		"dracula": styles.DraculaTheme(),
		"gruvbox": styles.GruvboxTheme(),
		"nord":    styles.NordTheme(),
	}
	for name, th := range themes {
		styles.Apply(th)
		seen := make(map[string]bool, styles.NavTabCount)
		for i := range styles.NavTabCount {
			hex := styles.ColorHex(styles.NavTabColors[i])
			if seen[hex] {
				t.Errorf("theme %s: duplicate tab color %s at tab %d", name, hex, i)
			}
			seen[hex] = true
			act, key, lbl, _, _ := styles.NavTabStyles(i)
			if act.GetBackground() == nil || key.GetForeground() == nil || lbl.GetForeground() == nil {
				t.Errorf("theme %s: missing derived tab style at index %d", name, i)
			}
		}
		keyFg := styles.ColorHex(styles.KeyName.GetForeground())
		accentFg := styles.ColorHex(styles.ColorAccent)
		mutedFg := styles.ColorHex(styles.ColorMuted)
		if keyFg == "" || keyFg == accentFg || keyFg == mutedFg {
			t.Errorf("theme %s: KeyName foreground %q should be distinct from ColorAccent %q and ColorMuted %q", name, keyFg, accentFg, mutedFg)
		}
	}
}

func TestThemeGen_IncrementsOnMutations(t *testing.T) {
	t.Cleanup(func() { styles.Apply(styles.DefaultTheme()) })

	g0 := styles.ThemeGen()
	if g0 == 0 {
		t.Fatal("ThemeGen() == 0 after init, want > 0")
	}
	styles.Apply(styles.DraculaTheme())
	g1 := styles.ThemeGen()
	if g1 <= g0 {
		t.Fatalf("ThemeGen after Apply = %d, want > %d", g1, g0)
	}
	styles.ApplyArtworkPalette("#090d0e", "#cde0f2", "#acc1e1", "#a5b5c4", "#8b9db7")
	g2 := styles.ThemeGen()
	if g2 <= g1 {
		t.Fatalf("ThemeGen after ApplyArtworkPalette = %d, want > %d", g2, g1)
	}
	styles.ClearArtworkPalette()
	g3 := styles.ThemeGen()
	if g3 <= g2 {
		t.Fatalf("ThemeGen after ClearArtworkPalette = %d, want > %d", g3, g2)
	}
}

func TestNavTabStyles_OutOfRangeFallsBackToHome(t *testing.T) {
	homeAct, homeKey, homeLbl, homeBorder, homeTitle := styles.NavTabStyles(styles.NavTabHomeIdx)
	for _, idx := range []int{-1, styles.NavTabCount, 99} {
		act, key, lbl, border, title := styles.NavTabStyles(idx)
		if styles.ColorHex(act.GetBackground()) != styles.ColorHex(homeAct.GetBackground()) ||
			styles.ColorHex(key.GetForeground()) != styles.ColorHex(homeKey.GetForeground()) ||
			styles.ColorHex(lbl.GetForeground()) != styles.ColorHex(homeLbl.GetForeground()) ||
			styles.ColorHex(border.GetForeground()) != styles.ColorHex(homeBorder.GetForeground()) ||
			styles.ColorHex(title.GetForeground()) != styles.ColorHex(homeTitle.GetForeground()) {
			t.Errorf("NavTabStyles(%d) did not match home tab styles", idx)
		}
	}
}

func TestApply_AltPoolFallbackAndWhiteForegroundOnLightTheme(t *testing.T) {
	t.Cleanup(func() { styles.Apply(styles.DefaultTheme()) })

	th := styles.DefaultTheme()
	// Light background + dark accent exercises contrastRatio(white, c) > contrastRatio(ColorBg, c)
	// and low-luminance channel (#000000) in relativeLuminance.
	th.Bg = "#f8f9fa"
	th.Primary = "#c084fc" // altPool[0]
	th.Subtle = "#34d399"  // fallbacks[2]
	th.Active = "#34d399"  // collides with tab 1 and fallbacks[2], forcing altPool scan past altPool[0]
	th.Accent = "#000000"  // dark tab color needing white foreground on light Bg
	styles.Apply(th)

	seen := make(map[string]bool, styles.NavTabCount)
	for i := range styles.NavTabCount {
		hex := styles.ColorHex(styles.NavTabColors[i])
		if seen[hex] {
			t.Errorf("duplicate nav tab color %s at index %d", hex, i)
		}
		seen[hex] = true
	}
	act, _, _, _, _ := styles.NavTabStyles(styles.NavTabAboutIdx)
	if got := styles.ColorHex(act.GetForeground()); got != "#ffffff" {
		t.Errorf("light theme dark tab foreground = %q, want #ffffff", got)
	}
}

func TestLerpColor_BoundsAndMidpoint(t *testing.T) {
	a := color.RGBA{R: 0, G: 100, B: 200, A: 255}
	b := color.RGBA{R: 200, G: 200, B: 0, A: 255}

	if got := styles.ColorHex(styles.LerpColor(a, b, 0)); got != "#0064c8" {
		t.Errorf("LerpColor(t=0) = %q, want #0064c8", got)
	}
	if got := styles.ColorHex(styles.LerpColor(a, b, -0.5)); got != "#0064c8" {
		t.Errorf("LerpColor(t=-0.5) = %q, want #0064c8", got)
	}
	if got := styles.ColorHex(styles.LerpColor(a, b, 1)); got != "#c8c800" {
		t.Errorf("LerpColor(t=1) = %q, want #c8c800", got)
	}
	if got := styles.ColorHex(styles.LerpColor(a, b, 2)); got != "#c8c800" {
		t.Errorf("LerpColor(t=2) = %q, want #c8c800", got)
	}
	if got := styles.ColorHex(styles.LerpColor(a, b, 0.5)); got != "#649664" {
		t.Errorf("LerpColor(t=0.5) = %q, want #649664", got)
	}
}

func TestLoadTheme_ValidationOversizedAndCorruptJSON(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range []string{".", "..", strings.Repeat("a", 129)} {
		theme, err := styles.LoadTheme(bad, dir)
		if err == nil {
			t.Errorf("LoadTheme(%q) succeeded, expected error", bad)
		}
		if theme.Primary != styles.DefaultTheme().Primary {
			t.Errorf("LoadTheme(%q) returned non-default theme", bad)
		}
	}

	themesDir := filepath.Join(dir, "themes")
	if err := os.MkdirAll(themesDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Oversized file (> 256 KiB).
	big := strings.Repeat(" ", 256*1024+1)
	if err := os.WriteFile(filepath.Join(themesDir, "huge.json"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := styles.LoadTheme("huge", dir); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("LoadTheme(huge) = %v, want exceeds error", err)
	}

	// Corrupt JSON.
	if err := os.WriteFile(filepath.Join(themesDir, "corrupt.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := styles.LoadTheme("corrupt", dir); err == nil || !strings.Contains(err.Error(), "parsing JSON") {
		t.Errorf("LoadTheme(corrupt) = %v, want parsing JSON error", err)
	}
}
