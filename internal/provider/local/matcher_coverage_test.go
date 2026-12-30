package local

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/provider"
)

func TestMatcher_ProgressNilAndMaxEntries(t *testing.T) {
	dir := t.TempDir()
	var saw bool
	m, err := NewMatcherProgress(context.Background(), dir, func(ScanProgress) {
		saw = true
	})
	if err != nil {
		t.Fatalf("NewMatcherProgress: %v", err)
	}
	if !saw || m.Count() != 0 {
		t.Fatalf("saw=%v count=%d, want true/0", saw, m.Count())
	}

	// OnProgress set with Heartbeat <= 0 defaults to DefaultScanHeartbeat.
	m2, err := NewMatcherWithOptions(context.Background(), dir, ScanOptions{
		Heartbeat:  0,
		OnProgress: func(ScanProgress) {},
	})
	if err != nil || m2.Count() != 0 {
		t.Fatalf("NewMatcherWithOptions(default heartbeat): m=%v err=%v", m2, err)
	}

	// Nil receiver checks.
	var nilMatcher *Matcher
	if nilMatcher.Count() != 0 {
		t.Fatalf("nil Matcher.Count() = %d, want 0", nilMatcher.Count())
	}
	if _, ok := nilMatcher.Match(provider.Track{Title: "A"}); ok {
		t.Fatal("nil Matcher.Match returned true")
	}

	// Cap entries via maxMatcherEntries seam.
	origMax := maxMatcherEntries
	maxMatcherEntries = 1
	t.Cleanup(func() { maxMatcherEntries = origMax })

	capped := newMatcherFromTracks(dir, []provider.Track{
		{Title: "One", Artist: "A", Album: "B", LocalPath: "/a.flac"},
		{Title: "Two", Artist: "A", Album: "B", LocalPath: "/b.flac"},
	})
	if capped.Count() != 1 {
		t.Fatalf("capped.Count() = %d, want 1", capped.Count())
	}
}

func TestMatcher_ISRCFastPathDisambiguationAndHelpers(t *testing.T) {
	// Single ISRC candidate with matching want.Duration > 0 hits fast path.
	single := newMatcherFromTracks("/music", []provider.Track{
		{
			Title:       "Song",
			Artist:      "Artist",
			Album:       "Album",
			Duration:    3 * time.Minute,
			ISRC:        "USRC10000001",
			LocalPath:   "/music/song.flac",
			LocalFormat: "", // forces entryFormat -> LosslessFormatLabel
		},
	})
	res, ok := single.Match(provider.Track{
		Title:    "Song",
		Artist:   "Artist",
		Duration: 3*time.Minute + time.Second,
		ISRC:     "USRC10000001",
	})
	if !ok || !res.ByISRC || res.Format != "FLAC" {
		t.Fatalf("single ISRC fast path = (%+v, %v), want FLAC ByISRC", res, ok)
	}

	// chooseISRCCandidate with head < 0.
	if _, ok := single.chooseISRCCandidate(-1, provider.Track{}); ok {
		t.Fatal("chooseISRCCandidate(-1) returned true")
	}

	// Multiple duration-matching ISRC candidates -> selectUniqueISRCByMeta disambiguates by album.
	multi := newMatcherFromTracks("/music", []provider.Track{
		{
			Title:       "Track",
			Artist:      "Band",
			Album:       "Original LP",
			Duration:    4 * time.Minute,
			ISRC:        "USRC20000002",
			LocalPath:   "/music/lp.flac",
			LocalFormat: "FLAC",
		},
		{
			Title:       "Track",
			Artist:      "Band",
			Album:       "Greatest Hits",
			Duration:    4 * time.Minute,
			ISRC:        "USRC20000002",
			LocalPath:   "/music/hits.flac",
			LocalFormat: "FLAC",
		},
	})
	res, ok = multi.Match(provider.Track{
		Title:    "Track",
		Artist:   "Band",
		Album:    "Original LP",
		Duration: 4 * time.Minute,
		ISRC:     "USRC20000002",
	})
	if !ok || res.Path != "/music/lp.flac" || !res.ByISRC {
		t.Fatalf("album disambiguation = (%+v, %v), want /music/lp.flac", res, ok)
	}
	// Ambiguous even with album (neither matches "Other") -> false.
	if _, ok := multi.Match(provider.Track{
		Title:    "Track",
		Artist:   "Band",
		Album:    "Other Compilation",
		Duration: 4 * time.Minute,
		ISRC:     "USRC20000002",
	}); ok {
		t.Fatal("expected ambiguous album ISRC match to fail")
	}

	// isrcMetadataCompatible: title matches, artist disagrees -> false.
	if isrcMetadataCompatible(&matchEntry{normTitle: "song", normArtist: "artist a"}, "song", "artist b") {
		t.Fatal("expected artist mismatch to return false")
	}
	// metaTextRelated: empty inputs -> false.
	if metaTextRelated("", "song") || metaTextRelated("song", "") {
		t.Fatal("expected empty metaTextRelated to return false")
	}
}

func TestLosslessFormatLabelAndDurationHelpers(t *testing.T) {
	dir := t.TempDir()
	alacPath := filepath.Join(dir, "track.m4a")
	if err := os.WriteFile(alacPath, buildTestMP4("alac", 0, 1000, 1000, false), 0o600); err != nil {
		t.Fatal(err)
	}
	aacPath := filepath.Join(dir, "aac.m4a")
	if err := os.WriteFile(aacPath, buildTestMP4("mp4a", 0, 1000, 1000, false), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		path string
		want string
	}{
		{filepath.Join(dir, "a.flac"), "FLAC"},
		{alacPath, "ALAC"},
		{aacPath, "M4A"},
		{filepath.Join(dir, "a.wav"), "WAV"},
		{filepath.Join(dir, "a.aiff"), "AIFF"},
		{filepath.Join(dir, "a.aif"), "AIFF"},
		{filepath.Join(dir, "a.opus"), "OPUS"},
		{filepath.Join(dir, "noext"), "LOCAL"},
	}
	for _, tc := range cases {
		if got := LosslessFormatLabel(tc.path); got != tc.want {
			t.Errorf("LosslessFormatLabel(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}

	if durationWithinTolerance(time.Second, time.Second, -1) {
		t.Fatal("negative tolerance should return false")
	}
	if durationWithinTolerance(math.MaxInt64, -10, time.Second) {
		t.Fatal("positive overflow subtraction should return false")
	}
	if durationWithinTolerance(math.MinInt64, 10, time.Second) {
		t.Fatal("negative underflow subtraction should return false")
	}
	if got := absDuration(math.MinInt64); got != math.MaxInt64 {
		t.Fatalf("absDuration(MinInt64) = %v, want MaxInt64", got)
	}
}
