package local

import (
	"fmt"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/provider"
)

func makeSyntheticTracks(n int) []provider.Track {
	tracks := make([]provider.Track, n)
	for i := range n {
		tracks[i] = provider.Track{
			ID:            fmt.Sprintf("local:%06d", i),
			Title:         fmt.Sprintf("Track Title %05d", i),
			Artist:        fmt.Sprintf("Artist %03d", i%200),
			Album:         fmt.Sprintf("Album %03d", i%400),
			Duration:      210 * time.Second,
			TrackNumber:   (i % 12) + 1,
			DiscNumber:    1,
			ISRC:          fmt.Sprintf("USVIB26%05d", i),
			LocalPath:     fmt.Sprintf("/music/Artist_%03d/Album_%03d/track_%05d.flac", i%200, i%400, i),
			LocalFormat:   "FLAC",
			Genres:        []string{"Electronic", "Synthwave"},
			AudioVariants: []string{"lossless"},
		}
	}
	return tracks
}

func BenchmarkMatcherIndexBuild_5000(b *testing.B) {
	tracks := makeSyntheticTracks(5000)
	b.ReportAllocs()
	for b.Loop() {
		m := newMatcherFromTracks("/music", tracks)
		if m.Count() != len(tracks) {
			b.Fatalf("count = %d, want %d", m.Count(), len(tracks))
		}
	}
}

func BenchmarkMatcherLookup_ISRC(b *testing.B) {
	tracks := makeSyntheticTracks(5000)
	m := newMatcherFromTracks("/music", tracks)
	query := tracks[2500]
	b.ReportAllocs()
	for b.Loop() {
		res, ok := m.Match(query)
		if !ok || !res.ByISRC {
			b.Fatalf("expected ISRC match, got %+v ok=%v", res, ok)
		}
	}
}

func BenchmarkMatcherLookup_Meta(b *testing.B) {
	tracks := makeSyntheticTracks(5000)
	m := newMatcherFromTracks("/music", tracks)
	query := tracks[2500]
	query.ISRC = ""
	b.ReportAllocs()
	for b.Loop() {
		res, ok := m.Match(query)
		if !ok || res.ByISRC {
			b.Fatalf("expected metadata match, got %+v ok=%v", res, ok)
		}
	}
}
