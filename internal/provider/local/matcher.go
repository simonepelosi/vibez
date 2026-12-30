package local

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/simone-vibes/vibez/internal/provider"
)

// FallbackDurationTolerance is the maximum duration difference allowed when
// matching a catalog track to a local lossless file via the metadata fallback.
const FallbackDurationTolerance = 2 * time.Second

// DefaultScanHeartbeat is the default interval between periodic progress
// callbacks emitted during long local directory walks and tag scans.
const DefaultScanHeartbeat = 30 * time.Second

// ScanPhase identifies which stage a local library scan is currently executing.
type ScanPhase int

const (
	// ScanPhaseWalk indicates filepath.WalkDir is traversing directories.
	ScanPhaseWalk ScanPhase = iota
	// ScanPhaseParseStart is emitted once directory walking completes and
	// incremental cache lookup determines how many files need tag parsing.
	ScanPhaseParseStart
	// ScanPhaseParse indicates tag-parsing workers are processing uncached files.
	ScanPhaseParse
)

// ScanProgress reports incremental progress during a local library scan.
type ScanProgress struct {
	Phase        ScanPhase
	Walked       int // filesystem entries visited during WalkDir
	Found        int // matching audio files discovered
	Cached       int // matching files satisfied by the metadata cache
	Parsed       int // new or modified files whose tags have been parsed
	TotalToParse int // total new or modified files requiring tag parsing
}

// ScanOptions configures progress reporting for NewMatcherWithOptions.
type ScanOptions struct {
	// Heartbeat controls how often Walk and Parse progress updates fire.
	// Non-positive values default to DefaultScanHeartbeat (30s) when OnProgress is set.
	Heartbeat time.Duration
	// OnProgress receives phase transitions and periodic progress snapshots.
	OnProgress func(ScanProgress)
}

// MatchResult describes a local lossless file matched to a streaming track.
type MatchResult struct {
	Path   string
	Format string // "FLAC", "ALAC", "WAV", or "AIFF"
	ByISRC bool
}

type metaKey struct {
	artist string
	album  string
	title  string
}

type matchEntry struct {
	localPath   string
	localFormat string
	normTitle   string
	normArtist  string
	normAlbum   string
	duration    time.Duration
	trackNumber int
	discNumber  int
	nextISRC    int32 // index into Matcher.entries for next track with same ISRC, or -1
	nextMeta    int32 // index into Matcher.entries for next track with same metaKey, or -1
}

// Matcher indexes lossless audio files in a local music directory for hybrid
// playback substitution.
type Matcher struct {
	dir     string
	entries []matchEntry
	byISRC  map[string]int32
	byMeta  map[metaKey]int32
}

// NewMatcher scans dir for playable lossless audio files (.flac, .wav, .aiff,
// .aif, and ALAC .m4a) and builds an in-memory lookup index.
func NewMatcher(dir string) (*Matcher, error) {
	return NewMatcherContext(context.Background(), dir)
}

// NewMatcherContext behaves like NewMatcher but aborts directory walking when
// ctx is cancelled.
func NewMatcherContext(ctx context.Context, dir string) (*Matcher, error) {
	return NewMatcherWithOptions(ctx, dir, ScanOptions{})
}

// NewMatcherProgress scans dir like NewMatcherContext and emits phase transitions
// plus periodic DefaultScanHeartbeat progress updates via onProgress.
func NewMatcherProgress(ctx context.Context, dir string, onProgress func(ScanProgress)) (*Matcher, error) {
	return NewMatcherWithOptions(ctx, dir, ScanOptions{
		Heartbeat:  DefaultScanHeartbeat,
		OnProgress: onProgress,
	})
}

// NewMatcherWithOptions scans dir for playable lossless audio files with the
// supplied cancellation context and progress-reporting configuration.
func NewMatcherWithOptions(ctx context.Context, dir string, opts ScanOptions) (*Matcher, error) {
	if opts.OnProgress != nil && opts.Heartbeat <= 0 {
		opts.Heartbeat = DefaultScanHeartbeat
	}
	res, err := scanDirectoryWithProgress(ctx, dir, true, opts)
	if err != nil {
		return nil, err
	}
	return newMatcherFromTracks(dir, res.tracks), nil
}

func newMatcherFromTracks(dir string, tracks []provider.Track) *Matcher {
	m := &Matcher{
		dir:     dir,
		entries: make([]matchEntry, 0, len(tracks)),
		byISRC:  make(map[string]int32, len(tracks)),
		byMeta:  make(map[metaKey]int32, len(tracks)),
	}
	for _, t := range tracks {
		m.addTrack(t)
	}
	return m
}

// Count returns the number of lossless local files indexed by the matcher.
func (m *Matcher) Count() int {
	if m == nil {
		return 0
	}
	return len(m.entries)
}

var maxMatcherEntries = math.MaxInt32

func (m *Matcher) addTrack(t provider.Track) {
	if len(m.entries) >= maxMatcherEntries {
		return
	}
	normArtist := normalizeMetaField(t.Artist, "unknown artist")
	normAlbum := normalizeMetaField(t.Album, "unknown album")
	normTitle := normalizeMetaField(t.Title, "")

	idx := int32(len(m.entries)) //nolint:gosec // G115: guarded by maxMatcherEntries check above
	entry := matchEntry{
		localPath:   t.LocalPath,
		localFormat: t.LocalFormat,
		normTitle:   normTitle,
		normArtist:  normArtist,
		normAlbum:   normAlbum,
		duration:    t.Duration,
		trackNumber: t.TrackNumber,
		discNumber:  t.DiscNumber,
		nextISRC:    -1,
		nextMeta:    -1,
	}
	if code := provider.NormalizeISRC(t.ISRC); code != "" {
		if prev, ok := m.byISRC[code]; ok {
			entry.nextISRC = prev
		}
		m.byISRC[code] = idx
	}
	if normArtist != "" && normAlbum != "" && normTitle != "" {
		key := metaKey{artist: normArtist, album: normAlbum, title: normTitle}
		if prev, ok := m.byMeta[key]; ok {
			entry.nextMeta = prev
		}
		m.byMeta[key] = idx
	}
	m.entries = append(m.entries, entry)
}

// Match looks up a local lossless file for t. It checks ISRC first, falling
// back to normalized artist + album + title + track number + duration
// tolerance only when the fallback yields a single unambiguous candidate.
func (m *Matcher) Match(t provider.Track) (MatchResult, bool) {
	if m == nil || len(m.entries) == 0 {
		return MatchResult{}, false
	}

	if code := provider.NormalizeISRC(t.ISRC); code != "" {
		if head, ok := m.byISRC[code]; ok {
			if chosen, ok := m.chooseISRCCandidate(head, t); ok {
				return MatchResult{
					Path:   chosen.localPath,
					Format: entryFormat(chosen),
					ByISRC: true,
				}, true
			}
		}
	}

	key := metaKey{
		artist: normalizeMetaField(t.Artist, "unknown artist"),
		album:  normalizeMetaField(t.Album, "unknown album"),
		title:  normalizeMetaField(t.Title, ""),
	}
	if key.artist == "" || key.album == "" || key.title == "" {
		return MatchResult{}, false
	}
	if t.TrackNumber <= 0 || t.Duration <= 0 {
		return MatchResult{}, false
	}

	head, ok := m.byMeta[key]
	if !ok {
		return MatchResult{}, false
	}
	matchedIdx := int32(-1)
	matchedCount := 0
	for cur := head; cur >= 0; {
		c := &m.entries[cur]
		next := c.nextMeta
		if c.trackNumber == t.TrackNumber &&
			(t.DiscNumber <= 0 || c.discNumber <= 0 || c.discNumber == t.DiscNumber) &&
			c.duration > 0 && durationWithinTolerance(t.Duration, c.duration, FallbackDurationTolerance) {
			matchedIdx = cur
			matchedCount++
			if matchedCount > 1 {
				return MatchResult{}, false
			}
		}
		cur = next
	}
	if matchedCount != 1 {
		return MatchResult{}, false
	}
	chosen := m.entries[matchedIdx]
	return MatchResult{
		Path:   chosen.localPath,
		Format: entryFormat(chosen),
		ByISRC: false,
	}, true
}

// chooseISRCCandidate selects a non-ambiguous candidate matching want's ISRC.
// When want.Duration > 0, candidates with known durations must agree within
// FallbackDurationTolerance; unknown-duration candidates (Duration <= 0) or
// missing want durations require title/artist metadata agreement and must
// resolve uniquely so corrupted or mistagged files cannot act as wildcards.
func (m *Matcher) chooseISRCCandidate(head int32, want provider.Track) (matchEntry, bool) {
	if head < 0 {
		return matchEntry{}, false
	}
	if want.Duration <= 0 {
		var allBuf [4]int32
		all := allBuf[:0]
		for cur := head; cur >= 0; cur = m.entries[cur].nextISRC {
			all = append(all, cur)
		}
		return m.selectUniqueISRCByMeta(all, want)
	}

	// Fast path: single candidate with known duration.
	if first := &m.entries[head]; first.nextISRC < 0 && first.duration > 0 {
		if durationWithinTolerance(want.Duration, first.duration, FallbackDurationTolerance) {
			return *first, true
		}
		return matchEntry{}, false
	}

	var matchedBuf [4]int32
	var unknownBuf [4]int32
	matched := matchedBuf[:0]
	unknown := unknownBuf[:0]
	wantMetaReady := false
	var wantTitle, wantArtist string
	for cur := head; cur >= 0; cur = m.entries[cur].nextISRC {
		c := &m.entries[cur]
		if c.duration <= 0 {
			if !wantMetaReady {
				wantTitle = normalizeMetaField(want.Title, "")
				wantArtist = normalizeMetaField(want.Artist, "unknown artist")
				wantMetaReady = true
			}
			if isrcMetadataCompatible(c, wantTitle, wantArtist) {
				unknown = append(unknown, cur)
			}
			continue
		}
		if durationWithinTolerance(want.Duration, c.duration, FallbackDurationTolerance) {
			matched = append(matched, cur)
		}
	}
	if len(matched) == 1 {
		return m.entries[matched[0]], true
	}
	if len(matched) > 1 {
		return m.selectUniqueISRCByMeta(matched, want)
	}
	if len(unknown) == 1 {
		return m.entries[unknown[0]], true
	}
	return matchEntry{}, false
}

func (m *Matcher) selectUniqueISRCByMeta(candIdxs []int32, want provider.Track) (matchEntry, bool) {
	wantTitle := normalizeMetaField(want.Title, "")
	wantArtist := normalizeMetaField(want.Artist, "unknown artist")
	var compatBuf [4]int32
	compatible := compatBuf[:0]
	for _, idx := range candIdxs {
		if isrcMetadataCompatible(&m.entries[idx], wantTitle, wantArtist) {
			compatible = append(compatible, idx)
		}
	}
	if len(compatible) == 1 {
		return m.entries[compatible[0]], true
	}
	if len(compatible) > 1 {
		if wantAlbum := normalizeMetaField(want.Album, "unknown album"); wantAlbum != "" {
			var albumBuf [4]int32
			albumMatched := albumBuf[:0]
			for _, idx := range compatible {
				if metaTextRelated(m.entries[idx].normAlbum, wantAlbum) {
					albumMatched = append(albumMatched, idx)
				}
			}
			if len(albumMatched) == 1 {
				return m.entries[albumMatched[0]], true
			}
		}
	}
	return matchEntry{}, false
}

func isrcMetadataCompatible(c *matchEntry, wantTitle, wantArtist string) bool {
	if wantTitle != "" && (c.normTitle == "" || !metaTextRelated(c.normTitle, wantTitle)) {
		return false
	}
	if wantArtist != "" && (c.normArtist == "" || !metaTextRelated(c.normArtist, wantArtist)) {
		return false
	}
	return true
}

func metaTextRelated(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return strings.Contains(" "+a+" ", " "+b+" ") || strings.Contains(" "+b+" ", " "+a+" ")
}

func entryFormat(e matchEntry) string {
	if e.localFormat != "" {
		return e.localFormat
	}
	return LosslessFormatLabel(e.localPath)
}

// LosslessFormatLabel returns the human-readable format badge ("FLAC", "ALAC",
// "WAV", "AIFF") for a local audio file path.
func LosslessFormatLabel(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".flac":
		return "FLAC"
	case ".m4a":
		if isLosslessM4A(path) {
			return "ALAC"
		}
		return "M4A"
	case ".wav":
		return "WAV"
	case ".aiff", ".aif":
		return "AIFF"
	default:
		return formatFromExt(path)
	}
}

func normalizeMetaField(s, placeholder string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(r)
			space = false
		} else {
			space = true
		}
	}
	out := b.String()
	if placeholder != "" && out == placeholder {
		return ""
	}
	return out
}

func durationWithinTolerance(a, b, tol time.Duration) bool {
	if tol < 0 {
		return false
	}
	if (b < 0 && a > math.MaxInt64+b) || (b > 0 && a < math.MinInt64+b) {
		return false
	}
	return absDuration(a-b) <= tol
}

func absDuration(d time.Duration) time.Duration {
	if d == math.MinInt64 {
		return math.MaxInt64
	}
	if d < 0 {
		return -d
	}
	return d
}
