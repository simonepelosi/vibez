package local

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/provider"
)

type fakeDirEntry struct {
	name  string
	isDir bool
}

func (e fakeDirEntry) Name() string               { return e.name }
func (e fakeDirEntry) IsDir() bool                { return e.isDir }
func (e fakeDirEntry) Type() fs.FileMode          { return 0 }
func (e fakeDirEntry) Info() (fs.FileInfo, error) { return nil, errors.New("no info") }

type fakeCacheTempFile struct {
	name     string
	chmodErr error
	writeErr error
	syncErr  error
	closeErr error
}

func (f *fakeCacheTempFile) Name() string                { return f.name }
func (f *fakeCacheTempFile) Chmod(fs.FileMode) error     { return f.chmodErr }
func (f *fakeCacheTempFile) Write(b []byte) (int, error) { return len(b), f.writeErr }
func (f *fakeCacheTempFile) Sync() error                 { return f.syncErr }
func (f *fakeCacheTempFile) Close() error                { return f.closeErr }

func TestIsLosslessExt_Unsupported(t *testing.T) {
	if isLosslessExt(".txt") {
		t.Fatal("isLosslessExt(.txt) = true, want false")
	}
}

func TestScanDirectoryWithParser_WalkHeartbeatsPermissionsCancelAndCacheInvalidation(t *testing.T) {
	cacheDir := t.TempDir()
	origUserCacheDir := osUserCacheDir
	osUserCacheDir = func() (string, error) { return cacheDir, nil }
	t.Cleanup(func() { osUserCacheDir = origUserCacheDir })

	dir := t.TempDir()
	f1 := filepath.Join(dir, "01.flac")
	if err := os.WriteFile(f1, []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Walk heartbeat with default Heartbeat<=0 + permission errors (dir, nil, non-dir).
	walkTick := make(chan time.Time, 1)
	walkTicked := make(chan struct{})
	var tickOnce sync.Once

	origTicker := newScanTicker
	origWalk := walkDir
	newScanTicker = func(_ time.Duration) (<-chan time.Time, func()) {
		return walkTick, func() {}
	}
	walkDir = func(root string, fn fs.WalkDirFunc) error {
		// Permission errors: nil DirEntry, dir DirEntry, and non-dir DirEntry.
		if err := fn(filepath.Join(root, "denied-nil"), nil, fs.ErrPermission); !errors.Is(err, filepath.SkipDir) {
			t.Errorf("permission(nil) = %v, want SkipDir", err)
		}
		if err := fn(filepath.Join(root, "denied-dir"), fakeDirEntry{name: "d", isDir: true}, fs.ErrPermission); !errors.Is(err, filepath.SkipDir) {
			t.Errorf("permission(dir) = %v, want SkipDir", err)
		}
		if err := fn(filepath.Join(root, "denied-file"), fakeDirEntry{name: "f", isDir: false}, fs.ErrPermission); err != nil {
			t.Errorf("permission(file) = %v, want nil", err)
		}
		walkTick <- time.Now()
		<-walkTicked
		return origWalk(root, fn)
	}
	t.Cleanup(func() {
		newScanTicker = origTicker
		walkDir = origWalk
	})

	var sawWalk bool
	res, err := scanDirectoryWithParser(context.Background(), dir, true, ScanOptions{
		Heartbeat: 0, // exercises default Heartbeat in both walk and parse
		OnProgress: func(p ScanProgress) {
			if p.Phase == ScanPhaseWalk {
				sawWalk = true
				tickOnce.Do(func() { close(walkTicked) })
			}
		},
	}, func(path string) (provider.Track, error) {
		return provider.Track{ID: "local:" + path, LocalPath: path, Title: "T", LocalFormat: "FLAC"}, nil
	})
	if err != nil || len(res.tracks) != 1 || !sawWalk {
		t.Fatalf("walk heartbeat scan = (%+v, %v, sawWalk=%v)", res, err, sawWalk)
	}

	// Restore real walkDir/ticker for subsequent sub-checks.
	newScanTicker = origTicker
	walkDir = origWalk

	// 2. Previously cached file becomes unreadable after modification -> marks cacheDirty and prunes.
	if err := os.WriteFile(f1, []byte("modified-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	resUnreadable, err := scanDirectoryWithParser(context.Background(), dir, false, ScanOptions{}, func(_ string) (provider.Track, error) {
		return provider.Track{}, errors.New("corrupt")
	})
	if err != nil || resUnreadable.unreadable != 1 {
		t.Fatalf("unreadable cached file scan = (%+v, %v), want unreadable=1", resUnreadable, err)
	}

	// 3. Context cancelled mid-walk.
	ctxWalk, cancelWalk := context.WithCancel(context.Background())
	walkDir = func(root string, fn fs.WalkDirFunc) error {
		cancelWalk()
		return fn(root, fakeDirEntry{name: "root", isDir: true}, nil)
	}
	if _, err := scanDirectoryWithParser(ctxWalk, dir, false, ScanOptions{}, trackFromFile); !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-walk cancel = %v, want context.Canceled", err)
	}
	walkDir = origWalk

	// 4. Context cancelled mid-parse across multiple workers.
	dirMulti := t.TempDir()
	for i := range 12 {
		p := filepath.Join(dirMulti, fmt.Sprintf("%02d.flac", i))
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctxParse, cancelParse := context.WithCancel(context.Background())
	if _, err := scanDirectoryWithParser(ctxParse, dirMulti, true, ScanOptions{}, func(path string) (provider.Track, error) {
		cancelParse()
		return provider.Track{ID: "local:" + path, LocalPath: path}, nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-parse cancel = %v, want context.Canceled", err)
	}
}

func TestStartScanHeartbeat_EdgeCases(t *testing.T) {
	// Non-positive interval or nil tickFn returns no-op stop.
	stopNoop := startScanHeartbeat(context.Background(), 0, nil)
	stopNoop()

	// Exercise <-tickCh when ctx.Err() != nil deterministically via fake ticker.
	origTicker := newScanTicker
	t.Cleanup(func() { newScanTicker = origTicker })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for range 128 {
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		newScanTicker = func(_ time.Duration) (<-chan time.Time, func()) {
			return ch, func() {}
		}
		stop := startScanHeartbeat(ctx, time.Second, func() {
			t.Error("tickFn must not run after ctx cancellation")
		})
		stop()
	}
}

func TestSanitizeCachedTrackAndFormat(t *testing.T) {
	genres := make([]string, maxCachedGenreCount+5)
	for i := range genres {
		genres[i] = "Genre"
	}
	got := sanitizeCachedTrack("/music/fallback.flac", provider.Track{
		Title:       "",
		Genres:      genres,
		Duration:    -5 * time.Second,
		DiscNumber:  -1,
		TrackNumber: -2,
	})
	if got.Title != "fallback.flac" || len(got.Genres) != maxCachedGenreCount ||
		got.Duration != 0 || got.DiscNumber != 0 || got.TrackNumber != 0 {
		t.Fatalf("sanitizeCachedTrack = %+v", got)
	}

	dir := t.TempDir()
	alacPath := filepath.Join(dir, "x.m4a")
	if err := os.WriteFile(alacPath, buildTestMP4("alac", 0, 1000, 1000, false), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path, cached, want string
	}{
		{"/a.flac", "", "FLAC"},
		{"/a.wav", "", "WAV"},
		{"/a.aiff", "", "AIFF"},
		{"/a.aif", "", "AIFF"},
		{"/a.mp3", "", "MP3"},
		{"/a.ogg", "", "OGG"},
		{alacPath, "ALAC", "ALAC"},
		{alacPath, "M4A", "M4A"},
		{alacPath, "BOGUS", "ALAC"},
		{"/a.opus", "", "OPUS"},
	}
	for _, tc := range cases {
		if got := sanitizeCachedFormat(tc.path, tc.cached); got != tc.want {
			t.Errorf("sanitizeCachedFormat(%q, %q) = %q, want %q", tc.path, tc.cached, got, tc.want)
		}
	}
}

func TestScanCachePath_IsSafeCacheNode_LoadAndSaveErrors(t *testing.T) {
	origUserCacheDir := osUserCacheDir
	t.Cleanup(func() { osUserCacheDir = origUserCacheDir })

	// scanCachePath error & relative cache root.
	osUserCacheDir = func() (string, error) { return "", errors.New("no cache dir") }
	if got := scanCachePath("/music"); got != "" {
		t.Fatalf("scanCachePath(err) = %q, want empty", got)
	}
	osUserCacheDir = func() (string, error) { return "relative/cache", nil }
	if got := scanCachePath("/music"); got != "" {
		t.Fatalf("scanCachePath(relative) = %q, want empty", got)
	}

	// World-writable non-sticky cache root (works on Windows via scanGOOS/scanFilePerm seams).
	origScanGOOS := scanGOOS
	origScanPerm := scanFilePerm
	t.Cleanup(func() {
		scanGOOS = origScanGOOS
		scanFilePerm = origScanPerm
	})
	wwDir := t.TempDir()
	scanGOOS = "linux"
	scanFilePerm = func(fs.FileInfo) fs.FileMode { return 0o777 }
	osUserCacheDir = func() (string, error) { return wwDir, nil }
	if got := scanCachePath("/music"); got != "" {
		t.Fatalf("scanCachePath(world-writable) = %q, want empty", got)
	}
	scanGOOS = origScanGOOS
	scanFilePerm = origScanPerm
	osUserCacheDir = origUserCacheDir

	// isSafeCacheNode edge cases.
	dir := t.TempDir()
	regFile := filepath.Join(dir, "file.json")
	if err := os.WriteFile(regFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if isSafeCacheNode("", true) || isSafeCacheNode("relative/path", false) {
		t.Fatal("empty/relative path must be rejected")
	}
	if isSafeCacheNode(regFile, true) {
		t.Fatal("regular file must fail wantDir=true")
	}
	if isSafeCacheNode(dir, false) {
		t.Fatal("directory must fail wantDir=false")
	}

	// loadScanCache edge cases:
	// 1. openRegularAudioFile error after isSafeCacheNode passed.
	origOpen := osOpen
	t.Cleanup(func() { osOpen = origOpen })
	osOpen = func(_ string) (*os.File, error) { return nil, errors.New("open failed") }
	if got := loadScanCache(regFile, dir); got != nil {
		t.Fatalf("loadScanCache(open fail) = %v, want nil", got)
	}
	// 2. TOCTOU flip to world-writable between isSafeCacheNode and f.Stat in loadScanCache.
	toctouFile := filepath.Join(dir, "toctou.json")
	if err := os.WriteFile(toctouFile, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	osOpen = func(name string) (*os.File, error) {
		f, err := origOpen(name)
		if err == nil {
			scanGOOS = "linux"
			scanFilePerm = func(fs.FileInfo) fs.FileMode { return 0o666 }
		}
		return f, err
	}
	if got := loadScanCache(toctouFile, dir); got != nil {
		t.Fatalf("loadScanCache(TOCTOU world-writable) = %v, want nil", got)
	}
	scanGOOS = origScanGOOS
	scanFilePerm = origScanPerm
	osOpen = origOpen

	// 3. Empty file (len(b) == 0).
	emptyCache := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(emptyCache, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadScanCache(emptyCache, dir); got != nil {
		t.Fatalf("loadScanCache(empty) = %v, want nil", got)
	}
	// 4. Invalid JSON / bad version.
	badJSON := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badJSON, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := loadScanCache(badJSON, dir); got != nil {
		t.Fatalf("loadScanCache(bad json) = %v, want nil", got)
	}

	// saveScanCache error cases:
	// 1. Empty / relative path.
	saveScanCache("", dir, nil)
	saveScanCache("relative/cache.json", dir, nil)

	// 2. MkdirAll error (parent traverses regular file).
	saveScanCache(filepath.Join(regFile, "sub", "cache.json"), dir, nil)

	// 3. Unsafe parent directory (world-writable).
	unsafeParent := filepath.Join(dir, "ww-parent")
	if err := os.Mkdir(unsafeParent, 0o700); err != nil {
		t.Fatal(err)
	}
	scanGOOS = "linux"
	scanFilePerm = func(fs.FileInfo) fs.FileMode { return 0o777 }
	saveScanCache(filepath.Join(unsafeParent, "cache.json"), dir, nil)
	scanGOOS = origScanGOOS
	scanFilePerm = origScanPerm

	// Exercise AIFF readFileInfo branch and trackFromFile open error on all platforms (including Windows).
	aiffPath := filepath.Join(dir, "short.aiff")
	if err := os.WriteFile(aiffPath, []byte("FORM"), 0o600); err != nil {
		t.Fatal(err)
	}
	if af, err := os.Open(aiffPath); err == nil { //nolint:gosec // test temp file
		_, fmtBadge := readFileInfo(af, aiffPath)
		_ = af.Close()
		if fmtBadge != "AIFF" {
			t.Fatalf("readFileInfo(.aiff) badge = %q, want AIFF", fmtBadge)
		}
	}
	if _, err := trackFromFile(filepath.Join(dir, "missing.mp3")); err == nil {
		t.Fatal("expected trackFromFile error for missing file")
	}

	validOut := filepath.Join(dir, "sub", "cache.json")

	// 4. jsonMarshal error.
	origMarshal := jsonMarshal
	jsonMarshal = func(any) ([]byte, error) { return nil, errors.New("marshal fail") }
	t.Cleanup(func() { jsonMarshal = origMarshal })
	saveScanCache(validOut, dir, nil)
	jsonMarshal = origMarshal

	// 5. createCacheTempFile error, plus Chmod/Write/Sync/Close errors.
	origCreateTemp := createCacheTempFile
	t.Cleanup(func() { createCacheTempFile = origCreateTemp })

	createCacheTempFile = func(_, _ string) (cacheTempFile, error) {
		return nil, errors.New("create temp fail")
	}
	saveScanCache(validOut, dir, nil)

	for _, fake := range []*fakeCacheTempFile{
		{name: filepath.Join(dir, "t1"), chmodErr: errors.New("chmod")},
		{name: filepath.Join(dir, "t2"), writeErr: errors.New("write")},
		{name: filepath.Join(dir, "t3"), syncErr: errors.New("sync")},
		{name: filepath.Join(dir, "t4"), closeErr: errors.New("close")},
	} {
		createCacheTempFile = func(_, _ string) (cacheTempFile, error) { return fake, nil }
		saveScanCache(validOut, dir, nil)
	}
	createCacheTempFile = origCreateTemp
}
