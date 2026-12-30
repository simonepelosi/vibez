package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// ── isNewer ───────────────────────────────────────────────────────────────────

func TestIsNewer(t *testing.T) {
	cases := []struct {
		latest, current string
		want            bool
	}{
		{"v0.0.10", "v0.0.9", true},  // integer, not lexicographic
		{"v0.0.9", "v0.0.9", false},  // same version
		{"v0.0.8", "v0.0.9", false},  // older
		{"v1.0.0", "v0.9.9", true},   // major bump
		{"v0.1.0", "v0.0.9", true},   // minor bump
		{"0.0.10", "0.0.9", true},    // no leading v
		{"v0.0.9", "v0.0.10", false}, // current is newer
		{"v2.0.0-rc1", "v1.0.0", false},
		{"v2.0.0\x1b[31m", "v1.0.0", false},
		{"v2.0", "v1.0.0", false},
	}
	for _, tc := range cases {
		got := isNewer(tc.latest, tc.current)
		if got != tc.want {
			t.Errorf("isNewer(%q, %q) = %v, want %v", tc.latest, tc.current, got, tc.want)
		}
	}
}

// ── verifyChecksum ────────────────────────────────────────────────────────────

func TestVerifyChecksum_Valid(t *testing.T) {
	data := []byte("fake tarball content")
	sum := sha256.Sum256(data)
	hashHex := hex.EncodeToString(sum[:])
	assetName := "vibez_linux_amd64.tar.gz"

	checksumBody := hashHex + "  " + assetName + "\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(checksumBody))
	}))
	defer srv.Close()

	tarPath := filepath.Join(t.TempDir(), assetName)
	if err := os.WriteFile(tarPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := verifyChecksum(tarPath, assetName, srv.URL); err != nil {
		t.Errorf("verifyChecksum unexpectedly failed: %v", err)
	}
}

func TestVerifyChecksum_Mismatch(t *testing.T) {
	data := []byte("tampered content")
	assetName := "vibez_linux_amd64.tar.gz"

	checksumBody := "0000000000000000000000000000000000000000000000000000000000000000  " + assetName + "\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(checksumBody))
	}))
	defer srv.Close()

	tarPath := filepath.Join(t.TempDir(), assetName)
	if err := os.WriteFile(tarPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := verifyChecksum(tarPath, assetName, srv.URL); err == nil {
		t.Error("verifyChecksum should fail on hash mismatch")
	}
}

// ── extractBinary ─────────────────────────────────────────────────────────────

func TestExtractBinary_Found(t *testing.T) {
	binaryContent := []byte("#!/bin/sh\necho vibez")
	tarPath := filepath.Join(t.TempDir(), "vibez_linux_amd64.tar.gz")

	f, err := os.Create(tarPath) //nolint:gosec // tarPath is a path inside t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "vibez",
		Typeflag: tar.TypeReg,
		Size:     int64(len(binaryContent)),
		Mode:     0o755,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(binaryContent); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "vibez")
	if err := extractBinary(tarPath, "vibez", dst); err != nil {
		t.Fatalf("extractBinary failed: %v", err)
	}
	got, err := os.ReadFile(dst) //nolint:gosec // dst is a path inside t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(binaryContent) {
		t.Errorf("extracted content = %q, want %q", got, binaryContent)
	}
}

func TestExtractBinary_NotFound(t *testing.T) {
	tarPath := filepath.Join(t.TempDir(), "empty.tar.gz")

	f, err := os.Create(tarPath) //nolint:gosec // tarPath is a path inside t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "vibez")
	if err := extractBinary(tarPath, "vibez", dst); err == nil {
		t.Error("extractBinary should error when binary not in archive")
	}
}

func TestExtractBinary_ZipFound(t *testing.T) {
	zipPath := filepath.Join(t.TempDir(), "vibez_windows_amd64.zip")
	if err := os.WriteFile(zipPath, zipOf(t, "vibez.exe", []byte("MZ vibez")), 0o600); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "vibez.exe")
	if err := extractBinary(zipPath, "vibez.exe", dst); err != nil {
		t.Fatalf("extractBinary failed: %v", err)
	}
	if got := readFile(t, dst); got != "MZ vibez" {
		t.Errorf("extracted content = %q, want %q", got, "MZ vibez")
	}
}

func TestExtractBinary_ZipNotFound(t *testing.T) {
	zipPath := filepath.Join(t.TempDir(), "vibez_windows_amd64.zip")
	if err := os.WriteFile(zipPath, zipOf(t, "vibez", []byte("not the Windows binary")), 0o600); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "vibez.exe")
	if err := extractBinary(zipPath, "vibez.exe", dst); err == nil {
		t.Error("extractBinary should error when binary not in archive")
	}
}

// A zip says how large an entry unpacks to, so one past the limit is refused
// before anything is written rather than cut short into a broken binary.
func TestExtractBinary_ZipOverLimitIsRefused(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateRaw(&zip.FileHeader{
		Name:               "vibez.exe",
		Method:             zip.Store,
		CompressedSize64:   1,
		UncompressedSize64: maxBinarySize + 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte{0}); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(t.TempDir(), "vibez_windows_amd64.zip")
	if err := os.WriteFile(zipPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "vibez.exe")
	if err := extractBinary(zipPath, "vibez.exe", dst); err == nil {
		t.Error("extractBinary should refuse an entry larger than maxBinarySize")
	}
	if _, err := os.Stat(dst); err == nil {
		t.Error("extractBinary wrote an oversized entry out")
	}
}

// ── releaseAsset ──────────────────────────────────────────────────────────────

// Each platform must ask for the archive its release publishes, and look in it
// for the executable under that platform's name for it.
func TestReleaseAsset(t *testing.T) {
	cases := []struct {
		goos, goarch, archive, binary string
	}{
		{"linux", "amd64", "vibez_linux_amd64.tar.gz", "vibez"},
		{"darwin", "arm64", "vibez_darwin_arm64.tar.gz", "vibez"},
		{"windows", "amd64", "vibez_windows_amd64.zip", "vibez.exe"},
	}
	for _, tc := range cases {
		archive, binary := releaseAsset(tc.goos, tc.goarch)
		if archive != tc.archive || binary != tc.binary {
			t.Errorf("releaseAsset(%q, %q) = %q, %q; want %q, %q", tc.goos, tc.goarch, archive, binary, tc.archive, tc.binary)
		}
	}
}

// ── shouldCheck / markChecked ─────────────────────────────────────────────────

func TestShouldCheck_NoStamp(t *testing.T) {
	isolateCache(t)
	if !shouldCheck() {
		t.Error("shouldCheck should return true when stamp does not exist")
	}
}

func TestShouldCheck_RecentStamp(t *testing.T) {
	isolateCache(t)
	dir := cacheDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	stamp := filepath.Join(dir, "last_update_check")
	if err := os.WriteFile(stamp, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if shouldCheck() {
		t.Error("shouldCheck should return false when stamp was just written")
	}
}

// ── update ────────────────────────────────────────────────────────────────────

// tarGz builds a gzipped tar holding one regular file.
func tarGz(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{
		Name:     name,
		Typeflag: tar.TypeReg,
		Size:     int64(len(content)),
		Mode:     0o755,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// zipOf builds a zip laid out like a Windows release, with a README ahead of
// the one file that matters.
func zipOf(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct {
		name    string
		content []byte
	}{{"README.md", []byte("# vibez\n")}, {name, content}} {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(f.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// releaseArchive packs binary the way a release publishes it for the platform
// running the test, and names the archive the same way.
func releaseArchive(t *testing.T, binary []byte) (name string, archive []byte) {
	t.Helper()
	name, binaryName := releaseAsset(runtime.GOOS, runtime.GOARCH)
	if strings.HasSuffix(name, ".zip") {
		return name, zipOf(t, binaryName, binary)
	}
	return name, tarGz(t, binaryName, binary)
}

// fakeReleases serves a releases endpoint for tag, plus the archive and
// checksums it advertises. withAsset says whether an archive for this platform
// is published at all, which is how a release that skips a platform is
// modelled.
func fakeReleases(t *testing.T, tag string, withAsset bool, binary []byte) *httptest.Server {
	t.Helper()
	assetName, archive := releaseArchive(t, binary)
	sum := sha256.Sum256(archive)

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		switch r.URL.Path {
		case "/checksums.txt":
			_, _ = w.Write([]byte(hex.EncodeToString(sum[:]) + "  " + assetName + "\n"))
		case "/asset":
			_, _ = w.Write(archive)
		default:
			assets := []ghAsset{{Name: "checksums.txt", BrowserDownloadURL: base + "/checksums.txt"}}
			if withAsset {
				assets = append(assets, ghAsset{Name: assetName, BrowserDownloadURL: base + "/asset"})
			}
			_ = json.NewEncoder(w).Encode(ghRelease{TagName: tag, Assets: assets})
		}
	}))
}

// isolateCache points the update-check stamp at a temp home so a test never
// reads or writes the real one. Windows finds its cache under LOCALAPPDATA,
// falling back to USERPROFILE; elsewhere it is under HOME.
func isolateCache(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
}

// fakeExe writes a stand-in binary and points executable() at it, so a test
// never overwrites the test binary itself.
func fakeExe(t *testing.T, mode os.FileMode) string {
	t.Helper()
	_, binaryName := releaseAsset(runtime.GOOS, runtime.GOARCH)
	path := filepath.Join(t.TempDir(), binaryName)
	if err := os.WriteFile(path, []byte("old binary"), mode); err != nil {
		t.Fatal(err)
	}
	orig := executable
	executable = func() (string, error) { return path, nil }
	t.Cleanup(func() { executable = orig })
	return path
}

// failRename makes the renames whose source matches fail, as a locked or
// vanished file would, and leaves every other rename to os.Rename.
func failRename(t *testing.T, match func(src string) bool) {
	t.Helper()
	orig := rename
	rename = func(src, dst string) error {
		if match(src) {
			return &os.LinkError{Op: "rename", Old: src, New: dst, Err: errors.New("injected failure")}
		}
		return orig(src, dst)
	}
	t.Cleanup(func() { rename = orig })
}

func isStaged(src string) bool { return strings.HasSuffix(src, ".new") }

func isAside(src string) bool { return strings.Contains(filepath.Base(src), asideInfix) }

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // path is inside t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// dirNames lists what is in dir, sorted.
func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func discard(string) {}

func TestUpdate_CurrentVersionNeedsNothing(t *testing.T) {
	isolateCache(t)
	srv := fakeReleases(t, "v1.2.3", true, []byte("new binary"))
	defer srv.Close()

	got := update(srv.URL, "v1.2.3", true, discard)
	if got.Outcome != OutcomeCurrent {
		t.Errorf("Outcome = %v, want OutcomeCurrent", got.Outcome)
	}
	if got.Exe != "" {
		t.Errorf("Exe = %q, want empty", got.Exe)
	}
}

func TestUpdate_CheckFailureKnowsNothing(t *testing.T) {
	isolateCache(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	got := update(srv.URL, "v1.0.0", true, discard)
	if got.Outcome != OutcomeFailed {
		t.Errorf("Outcome = %v, want OutcomeFailed", got.Outcome)
	}
	if got.Tag != "" {
		t.Errorf("Tag = %q, want empty: a failed check learns no version", got.Tag)
	}
	if got.Advice() != "" {
		t.Errorf("Advice = %q, want empty", got.Advice())
	}
}

func TestUpdate_DisabledStillReportsTheRelease(t *testing.T) {
	isolateCache(t)
	srv := fakeReleases(t, "v2.0.0", true, []byte("new binary"))
	defer srv.Close()

	got := update(srv.URL, "v1.0.0", false, discard)
	if got.Outcome != OutcomeDisabled {
		t.Errorf("Outcome = %v, want OutcomeDisabled", got.Outcome)
	}
	if got.Tag != "v2.0.0" {
		t.Errorf("Tag = %q, want v2.0.0", got.Tag)
	}
	if !strings.Contains(got.Advice(), "--no-update") {
		t.Errorf("Advice = %q, should say how to install it", got.Advice())
	}
}

// A platform with no published archive - linux/arm64 at the time of writing -
// must not be told to drop --no-update for a build that is not there.
func TestUpdate_MissingPlatformAssetIsManual(t *testing.T) {
	isolateCache(t)
	srv := fakeReleases(t, "v2.0.0", false, nil)
	defer srv.Close()

	for _, install := range []bool{true, false} {
		got := update(srv.URL, "v1.0.0", install, discard)
		if got.Outcome != OutcomeManual {
			t.Errorf("install=%v: Outcome = %v, want OutcomeManual", install, got.Outcome)
		}
		if got.Tag != "v2.0.0" {
			t.Errorf("install=%v: Tag = %q, want v2.0.0", install, got.Tag)
		}
	}
}

func TestUpdate_UnwritableBinaryIsManual(t *testing.T) {
	isolateCache(t)
	fakeExe(t, 0o400)
	srv := fakeReleases(t, "v2.0.0", true, []byte("new binary"))
	defer srv.Close()

	got := update(srv.URL, "v1.0.0", true, discard)
	if got.Outcome != OutcomeManual {
		t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
	}
	if !strings.Contains(got.Advice(), "reinstall") {
		t.Errorf("Advice = %q, should point at reinstalling", got.Advice())
	}
}

// The file an update replaces is always a running executable, and Linux will
// not open one for writing (ETXTBSY), so canReplace must decide without
// opening it. The test binary is the one executable known to be running here.
func TestCanReplace_RunningBinary(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !canReplace(self) {
		t.Fatalf("canReplace(%s) = false for the running test binary", self)
	}
}

func TestUpdate_InstallsOverTheRunningBinary(t *testing.T) {
	isolateCache(t)
	exe := fakeExe(t, 0o755)
	srv := fakeReleases(t, "v2.0.0", true, []byte("new binary"))
	defer srv.Close()

	got := update(srv.URL, "v1.0.0", true, discard)
	if got.Outcome != OutcomeInstalled {
		t.Fatalf("Outcome = %v, want OutcomeInstalled", got.Outcome)
	}

	// The path comes back symlink-resolved, which on macOS means /private/var
	// rather than the /var the test handed in.
	want, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	if got.Exe != want {
		t.Errorf("Exe = %q, want %q", got.Exe, want)
	}
	content, err := os.ReadFile(exe) //nolint:gosec // exe is a path inside t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "new binary" {
		t.Errorf("installed content = %q, want %q", content, "new binary")
	}
	// Neither the staged binary nor, on Windows, the one moved aside - which
	// nothing runs here - is left beside it.
	if names := dirNames(t, filepath.Dir(exe)); !slices.Equal(names, []string{filepath.Base(exe)}) {
		t.Errorf("files beside the installed binary = %v, want only %s", names, filepath.Base(exe))
	}
}

func TestUpdate_ChecksumMismatchInstallsNothing(t *testing.T) {
	isolateCache(t)
	exe := fakeExe(t, 0o755)
	assetName, archive := releaseArchive(t, []byte("new binary"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		switch r.URL.Path {
		case "/checksums.txt":
			_, _ = w.Write([]byte(strings.Repeat("0", 64) + "  " + assetName + "\n"))
		case "/asset":
			_, _ = w.Write(archive)
		default:
			_ = json.NewEncoder(w).Encode(ghRelease{TagName: "v2.0.0", Assets: []ghAsset{
				{Name: "checksums.txt", BrowserDownloadURL: base + "/checksums.txt"},
				{Name: assetName, BrowserDownloadURL: base + "/asset"},
			}})
		}
	}))
	defer srv.Close()

	got := update(srv.URL, "v1.0.0", true, discard)
	if got.Outcome != OutcomeManual {
		t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
	}
	content, err := os.ReadFile(exe) //nolint:gosec // exe is a path inside t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "old binary" {
		t.Errorf("binary was replaced despite a bad checksum: %q", content)
	}
}

// A new binary that cannot take the old one's place must leave the old one
// installed and nothing else behind, however the platform replaces it.
func TestUpdate_FailedInstallKeepsTheOldBinary(t *testing.T) {
	isolateCache(t)
	exe := fakeExe(t, 0o755)
	srv := fakeReleases(t, "v2.0.0", true, []byte("new binary"))
	defer srv.Close()
	failRename(t, isStaged)

	got := update(srv.URL, "v1.0.0", true, discard)
	if got.Outcome != OutcomeManual {
		t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
	}
	if content := readFile(t, exe); content != "old binary" {
		t.Errorf("binary after a failed install = %q, want the old one", content)
	}
	if names := dirNames(t, filepath.Dir(exe)); !slices.Equal(names, []string{filepath.Base(exe)}) {
		t.Errorf("files beside the binary = %v, want only %s", names, filepath.Base(exe))
	}
}

// ── replaceRunningExe / removeAside ───────────────────────────────────────────

// stageReplacement lays out an installed binary with an update staged beside
// it, as installBinary hands them to replaceRunningExe.
func stageReplacement(t *testing.T) (exe, staged string) {
	t.Helper()
	exe = filepath.Join(t.TempDir(), "vibez.exe")
	staged = exe + ".new"
	if err := os.WriteFile(exe, []byte("old binary"), 0o755); err != nil { //nolint:gosec // executable permissions required
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("new binary"), 0o755); err != nil { //nolint:gosec // executable permissions required
		t.Fatal(err)
	}
	return exe, staged
}

func TestReplaceRunningExe_Installs(t *testing.T) {
	exe, staged := stageReplacement(t)

	if err := replaceRunningExe(staged, exe); err != nil {
		t.Fatalf("replaceRunningExe: %v", err)
	}
	if content := readFile(t, exe); content != "new binary" {
		t.Errorf("installed content = %q, want %q", content, "new binary")
	}
	if names := dirNames(t, filepath.Dir(exe)); !slices.Equal(names, []string{"vibez.exe"}) {
		t.Errorf("files beside the binary = %v, want only vibez.exe", names)
	}
}

// When the update cannot move in, the binary moved aside for it goes back.
func TestReplaceRunningExe_RestoresTheOldBinary(t *testing.T) {
	exe, staged := stageReplacement(t)
	failRename(t, isStaged)

	if err := replaceRunningExe(staged, exe); err == nil {
		t.Fatal("replaceRunningExe reported success for an install that failed")
	}
	if content := readFile(t, exe); content != "old binary" {
		t.Errorf("binary after a failed install = %q, want the old one", content)
	}
	if names := dirNames(t, filepath.Dir(exe)); !slices.Equal(names, []string{"vibez.exe", "vibez.exe.new"}) {
		t.Errorf("files = %v, want the binary and the staged update only", names)
	}
}

// If even moving the old binary back fails, it must still be intact, and the
// error must say where it is so the user can put it back.
func TestReplaceRunningExe_ReportsWhereTheOldBinaryIs(t *testing.T) {
	exe, staged := stageReplacement(t)
	failRename(t, func(src string) bool { return isStaged(src) || isAside(src) })

	err := replaceRunningExe(staged, exe)
	if err == nil {
		t.Fatal("replaceRunningExe reported success for an install that failed")
	}
	var aside string
	for _, name := range dirNames(t, filepath.Dir(exe)) {
		if isAsideName("vibez.exe", name) {
			aside = filepath.Join(filepath.Dir(exe), name)
		}
	}
	if aside == "" {
		t.Fatal("the old binary is gone")
	}
	if content := readFile(t, aside); content != "old binary" {
		t.Errorf("old binary moved aside = %q, want it unchanged", content)
	}
	if !strings.Contains(err.Error(), aside) {
		t.Errorf("error %q does not say the old binary is at %s", err, aside)
	}
}

// Only names replaceRunningExe makes are swept, so a user's own files beside
// the binary survive.
func TestRemoveAside_TakesOnlyWhatWasMovedAside(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "vibez.exe")
	keep := []string{ // in the order ReadDir lists them
		"other.exe" + asideInfix + strings.Repeat("0", 2*asideIDBytes),
		"vibez.exe",
		"vibez.exe.new",
		"vibez.exe" + asideInfix + "0123",
		"vibez.exe.old-backup",
	}
	sweep := []string{filepath.Base(asideName(exe)), filepath.Base(asideName(exe))}
	for _, name := range slices.Concat(keep, sweep) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	removeAside(exe)
	if names := dirNames(t, dir); !slices.Equal(names, keep) {
		t.Errorf("after sweeping, files = %v, want %v", names, keep)
	}
}

// updaterHelperEnv makes a copy of this test binary sit in
// TestInstallBinary_ReplacesARunningBinary until its stdin closes.
const updaterHelperEnv = "VIBEZ_TEST_UPDATER_HELPER"

// Every self-update replaces the binary that is running, which Windows only
// allows by moving it aside. This installs over a copy of the test binary while
// that copy runs, then checks the sweep clears what was moved aside once the
// copy has exited.
func TestInstallBinary_ReplacesARunningBinary(t *testing.T) {
	if os.Getenv(updaterHelperEnv) == "run" {
		_, _ = os.Stdout.WriteString("ready\n")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self) //nolint:gosec // the running test binary
	if err != nil {
		t.Fatal(err)
	}
	_, binaryName := releaseAsset(runtime.GOOS, runtime.GOARCH)
	dir := t.TempDir()
	exe := filepath.Join(dir, binaryName)
	if err := os.WriteFile(exe, image, 0o755); err != nil { //nolint:gosec // executable permissions required
		t.Fatal(err)
	}

	running := exec.Command(exe, "-test.run=^TestInstallBinary_ReplacesARunningBinary$") //nolint:gosec // a copy of this test binary
	running.Env = append(os.Environ(), updaterHelperEnv+"=run")
	stdin, err := running.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := running.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	readyBuf := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(stdout, readyBuf); err != nil {
		_ = stdin.Close()
		_ = running.Wait()
		t.Fatalf("waiting for helper readiness: %v", err)
	}
	installErr := installBinary(exe, []byte("new binary"))
	_ = stdin.Close()
	if err := running.Wait(); err != nil {
		t.Errorf("running copy: %v", err)
	}
	if installErr != nil {
		t.Fatalf("installBinary over a running binary: %v", installErr)
	}
	if content := readFile(t, exe); content != "new binary" {
		t.Errorf("installed content = %q, want %q", content, "new binary")
	}

	// Windows can hold on to an image for a moment after its process exits.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		removeAside(exe)
		names := dirNames(t, dir)
		if slices.Equal(names, []string{binaryName}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("files beside the binary after its old copy exited = %v, want only %s", names, binaryName)
		}
	}
}

// UpdateNow must ask even when CheckAndUpdate would have skipped the day's
// check, since the caller already knows this build cannot work.
func TestUpdateNow_IgnoresTheDailyWindow(t *testing.T) {
	isolateCache(t)
	dir := cacheDir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "last_update_check"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if shouldCheck() {
		t.Fatal("stamp was just written, so the daily window should be closed")
	}

	asked := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked = true
		_ = json.NewEncoder(w).Encode(ghRelease{TagName: "v1.0.0"})
	}))
	defer srv.Close()

	if got := update(srv.URL, "v1.0.0", false, discard); got.Outcome != OutcomeCurrent {
		t.Errorf("Outcome = %v, want OutcomeCurrent", got.Outcome)
	}
	if !asked {
		t.Error("update did not reach the server")
	}
}

func TestAdvice(t *testing.T) {
	cases := []struct {
		name string
		r    Result
		want string
	}{
		{"failed", Result{Outcome: OutcomeFailed}, ""},
		{"current", Result{Outcome: OutcomeCurrent, Tag: "v1.0.0"}, "this is already the newest release, so a newer build has to be published first"},
		{"installed", Result{Outcome: OutcomeInstalled, Tag: "v2.0.0"}, "updated to v2.0.0"},
		{"disabled", Result{Outcome: OutcomeDisabled, Tag: "v2.0.0"}, "v2.0.0 is available; restart without --no-update to install it"},
		{"manual", Result{Outcome: OutcomeManual, Tag: "v2.0.0"}, "v2.0.0 is available, but this install cannot replace itself; reinstall to update"},
	}
	for _, tc := range cases {
		if got := tc.r.Advice(); got != tc.want {
			t.Errorf("%s: Advice = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// ── asset URL and checksum policy ─────────────────────────────────────────────

// The fixtures serve assets from loopback HTTP, which the real policy refuses,
// so the tests that exercise the update flow run with it relaxed. The policy
// itself is covered by TestCheckAssetURL, which calls it directly.
func init() {
	apiURLCheck = func(string) error { return nil }
	assetURLCheck = func(string) error { return nil }
}

func TestCheckAPIURL(t *testing.T) {
	good := []string{
		"https://api.github.com/repos/simonepelosi/vibez/releases/latest",
		"https://api.github.com/repos/simonepelosi/vibez/releases/tags/v1.0.0",
	}
	bad := []string{
		"http://api.github.com/repos/simonepelosi/vibez/releases/latest",
		"https://api.github.com/repos/attacker/vibez/releases/latest",
		"https://api.github.com:8443/repos/simonepelosi/vibez/releases/latest",
		"https://user@api.github.com/repos/simonepelosi/vibez/releases/latest",
		"https://evil.example/repos/simonepelosi/vibez/releases/latest",
		"https://api.github.com/repos/simonepelosi/vibez/releases-evil/latest",
		"https://api.github.com/repos/simonepelosi/vibez/releases/../../attacker/evil/releases/latest",
		"https://api.github.com/repos/simonepelosi/vibez/releases/%2e%2e/%2e%2e/attacker/evil/releases/latest",
		"https://api.github.com/repos/simonepelosi/vibez/releases/%2e%2e/tags",
		"https://api.github.com/repos/simonepelosi/vibez/releases/..%2fattacker",
		`https://api.github.com/repos/simonepelosi/vibez/releases\..\attacker`,
	}
	for _, u := range good {
		if err := checkAPIURL(u); err != nil {
			t.Errorf("checkAPIURL(%q) = %v, want ok", u, err)
		}
	}
	for _, u := range bad {
		if err := checkAPIURL(u); err == nil {
			t.Errorf("checkAPIURL(%q) accepted, want refused", u)
		}
	}
}

func TestCheckAssetURL(t *testing.T) {
	good := []string{
		"https://github.com/simonepelosi/vibez/releases/download/v1.2.0/vibez_linux_amd64.tar.gz",
		"https://objects.githubusercontent.com/github-production-release-asset/abc",
		"https://release-assets.githubusercontent.com/x",
	}
	bad := []string{
		"http://github.com/simonepelosi/vibez/releases/download/v1/x.tar.gz",
		"https://github.com/attacker/vibez/releases/download/v1/x.tar.gz",
		"https://raw.githubusercontent.com/simonepelosi/vibez/main/x",
		"https://user@github.com/simonepelosi/vibez/releases/download/v1/x.tar.gz",
		"https://github.com:8443/simonepelosi/vibez/releases/download/v1/x.tar.gz",
		"https://evil.example/vibez.tar.gz",
		"https://github.com.evil.example/x",
		"https://githubusercontent.com.evil.example/x",
		"https://evilgithubusercontent.com/x",
		"file:///etc/passwd",
		"ftp://github.com/x",
		"https://github.com/simonepelosi/vibez/releases/download-evil/v1/x.tar.gz",
		"https://github.com/simonepelosi/vibez/releases/download/../../../attacker/evil/releases/download/v1/x.tar.gz",
		"https://github.com/simonepelosi/vibez/releases/download/%2e%2e/%2e%2e/attacker/evil/x",
		"https://github.com/simonepelosi/vibez/releases/download/v1/..%2f..%2fattacker",
		"https://objects.githubusercontent.com/a/../../b",
		`https://objects.githubusercontent.com/a\..\b`,
		"",
	}
	for _, u := range good {
		if err := checkAssetURL(u); err != nil {
			t.Errorf("checkAssetURL(%q) = %v, want ok", u, err)
		}
	}
	for _, u := range bad {
		if err := checkAssetURL(u); err == nil {
			t.Errorf("checkAssetURL(%q) accepted, want refused", u)
		}
	}
}

// A release that publishes no checksums.txt used to be installed unverified.
func TestUpdate_MissingChecksumsInstallsNothing(t *testing.T) {
	isolateCache(t)
	exe := fakeExe(t, 0o755)
	assetName, archive := releaseArchive(t, []byte("new binary"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		if r.URL.Path == "/asset" {
			_, _ = w.Write(archive)
			return
		}
		_ = json.NewEncoder(w).Encode(ghRelease{TagName: "v2.0.0", Assets: []ghAsset{
			{Name: assetName, BrowserDownloadURL: base + "/asset"},
		}})
	}))
	defer srv.Close()

	if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
		t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
	}
	if got := readFile(t, exe); got != "old binary" {
		t.Errorf("binary was replaced with no checksum to verify it: %q", got)
	}
}

// A 404 page must not be hashed, extracted or installed as if it were the
// release.
func TestUpdate_ErrorStatusDownloadInstallsNothing(t *testing.T) {
	isolateCache(t)
	exe := fakeExe(t, 0o755)
	assetName, _ := releaseArchive(t, []byte("new binary"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		switch r.URL.Path {
		case "/checksums.txt", "/asset":
			http.Error(w, "gone", http.StatusNotFound)
		default:
			_ = json.NewEncoder(w).Encode(ghRelease{TagName: "v2.0.0", Assets: []ghAsset{
				{Name: "checksums.txt", BrowserDownloadURL: base + "/checksums.txt"},
				{Name: assetName, BrowserDownloadURL: base + "/asset"},
			}})
		}
	}))
	defer srv.Close()

	if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
		t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
	}
	if got := readFile(t, exe); got != "old binary" {
		t.Errorf("binary was replaced after an error response: %q", got)
	}
}

func TestUpdate_UntrustedAssetHostInstallsNothing(t *testing.T) {
	isolateCache(t)
	exe := fakeExe(t, 0o755)
	assetName, archive := releaseArchive(t, []byte("new binary"))
	sum := sha256.Sum256(archive)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		switch r.URL.Path {
		case "/checksums.txt":
			_, _ = w.Write([]byte(hex.EncodeToString(sum[:]) + "  " + assetName + "\n"))
		case "/asset":
			_, _ = w.Write(archive)
		default:
			_ = json.NewEncoder(w).Encode(ghRelease{TagName: "v2.0.0", Assets: []ghAsset{
				{Name: "checksums.txt", BrowserDownloadURL: base + "/checksums.txt"},
				{Name: assetName, BrowserDownloadURL: base + "/asset"},
			}})
		}
	}))
	defer srv.Close()

	// Put the real policy back: these assets are plain-HTTP on loopback.
	orig := assetURLCheck
	assetURLCheck = checkAssetURL
	t.Cleanup(func() { assetURLCheck = orig })

	if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
		t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
	}
	if got := readFile(t, exe); got != "old binary" {
		t.Errorf("binary was installed from an untrusted host: %q", got)
	}
}

func TestUpdate_UntrustedAPIHostFails(t *testing.T) {
	isolateCache(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(ghRelease{TagName: "v2.0.0"})
	}))
	defer srv.Close()

	orig := apiURLCheck
	apiURLCheck = checkAPIURL
	t.Cleanup(func() { apiURLCheck = orig })

	if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeFailed {
		t.Errorf("Outcome = %v, want OutcomeFailed", got.Outcome)
	}
}

func TestUpdate_Ed25519SignedRelease(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	origKey := releasePubKey
	releasePubKey = hex.EncodeToString(pub)
	t.Cleanup(func() { releasePubKey = origKey })

	assetName, archive := releaseArchive(t, []byte("signed new binary"))
	sum := sha256.Sum256(archive)
	checksumBody := []byte(hex.EncodeToString(sum[:]) + "  " + assetName + "\n")
	validSig := ed25519.Sign(priv, checksumBody)

	serveRelease := func(sig []byte, includeSig bool) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			base := "http://" + r.Host
			switch r.URL.Path {
			case "/checksums.txt":
				_, _ = w.Write(checksumBody)
			case "/checksums.txt.sig":
				_, _ = w.Write(sig)
			case "/asset":
				_, _ = w.Write(archive)
			default:
				assets := []ghAsset{
					{Name: "checksums.txt", BrowserDownloadURL: base + "/checksums.txt"},
					{Name: assetName, BrowserDownloadURL: base + "/asset"},
				}
				if includeSig {
					assets = append(assets, ghAsset{Name: "checksums.txt.sig", BrowserDownloadURL: base + "/checksums.txt.sig"})
				}
				_ = json.NewEncoder(w).Encode(ghRelease{TagName: "v2.0.0", Assets: assets})
			}
		}))
	}

	t.Run("missing signature aborts install", func(t *testing.T) {
		isolateCache(t)
		exe := fakeExe(t, 0o755)
		srv := serveRelease(nil, false)
		defer srv.Close()

		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
			t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
		}
		if got := readFile(t, exe); got != "old binary" {
			t.Errorf("binary modified without signature: %q", got)
		}
	})

	t.Run("tampered signature aborts install", func(t *testing.T) {
		isolateCache(t)
		exe := fakeExe(t, 0o755)
		badSig := append([]byte(nil), validSig...)
		badSig[0] ^= 0xff
		srv := serveRelease(badSig, true)
		defer srv.Close()

		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
			t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
		}
		if got := readFile(t, exe); got != "old binary" {
			t.Errorf("binary modified with tampered signature: %q", got)
		}
	})

	t.Run("valid signature installs update", func(t *testing.T) {
		isolateCache(t)
		exe := fakeExe(t, 0o755)
		srv := serveRelease(validSig, true)
		defer srv.Close()

		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeInstalled {
			t.Errorf("Outcome = %v, want OutcomeInstalled", got.Outcome)
		}
		if got := readFile(t, exe); got != "signed new binary" {
			t.Errorf("exe = %q, want signed new binary", got)
		}
	})

	t.Run("malformed release public key aborts install", func(t *testing.T) {
		isolateCache(t)
		exe := fakeExe(t, 0o755)
		releasePubKey = "not-valid-ed25519-key"
		srv := serveRelease(validSig, true)
		defer srv.Close()

		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
			t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
		}
		if got := readFile(t, exe); got != "old binary" {
			t.Errorf("binary modified with malformed release public key: %q", got)
		}
	})
}

// ── additional coverage tests ─────────────────────────────────────────────────

type failCloseWriter struct {
	bytes.Buffer
	closeErr error
}

func (w *failCloseWriter) Close() error { return w.closeErr }

type failCloseReader struct {
	io.Reader
	closeErr error
}

func (r *failCloseReader) Close() error { return r.closeErr }

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

type fakeStagedFile struct {
	name     string
	chmodErr error
	writeErr error
	syncErr  error
	closeErr error
}

func (f *fakeStagedFile) Name() string            { return f.name }
func (f *fakeStagedFile) Chmod(os.FileMode) error { return f.chmodErr }
func (f *fakeStagedFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(p), nil
}
func (f *fakeStagedFile) Sync() error  { return f.syncErr }
func (f *fakeStagedFile) Close() error { return f.closeErr }

func TestParseReleasePubKey_Encodings(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"hex", hex.EncodeToString(pub)},
		{"base64-std", base64.StdEncoding.EncodeToString(pub)},
		{"base64-raw", base64.RawStdEncoding.EncodeToString(pub)},
	} {
		got, has, err := parseReleasePubKey(tc.raw)
		if err != nil || !has || !bytes.Equal(got, pub) {
			t.Errorf("%s: got (%x, %v, %v)", tc.name, got, has, err)
		}
	}
}

func TestParseTrustedHTTPSURL_ErrorsAndDoubleEncodedDot(t *testing.T) {
	if _, _, err := parseTrustedHTTPSURL("://bad\x7f"); err == nil {
		t.Error("expected parse error for malformed URL")
	}
	if err := checkAPIURL("https://api.github.com/repos/simonepelosi/vibez/releases/%252e%252e/tags"); err == nil {
		t.Error("expected double-encoded dot segment to be rejected")
	}
	if err := checkAPIURL("https://api.github.com/repos/simonepelosi/vibez/releases/a%2fb"); err == nil {
		t.Error("expected percent-encoded slash to be rejected")
	}
}

func TestNewClientWithCheck_Redirects(t *testing.T) {
	var hops int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/once":
			http.Redirect(w, r, "/final", http.StatusFound)
		case "/final":
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	// Single allowed redirect calls check and succeeds.
	c := newClientWithCheck(time.Second, func(string) error {
		hops++
		return nil
	})
	resp, err := c.Get(srv.URL + "/once")
	if err != nil {
		t.Fatalf("redirect failed: %v", err)
	}
	_ = resp.Body.Close()
	if hops != 1 {
		t.Errorf("hops = %d, want 1", hops)
	}

	// Redirect loop hits the 10-redirect limit.
	resp, err = c.Get(srv.URL + "/loop")
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") {
		t.Errorf("expected 10-redirect error, got %v", err)
	}
}

func TestCheckAndUpdate_AndUpdateNow(t *testing.T) {
	// Windows path sweeps aside binaries even when noUpdate is true.
	t.Run("windows removes aside when noUpdate", func(t *testing.T) {
		isolateCache(t)
		exe := fakeExe(t, 0o755)
		aside := asideName(exe)
		if err := os.WriteFile(aside, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		origGOOS := currentGOOS
		currentGOOS = "windows"
		t.Cleanup(func() { currentGOOS = origGOOS })

		if got := CheckAndUpdate("v1.0.0", true, discard); got != "" {
			t.Errorf("CheckAndUpdate(noUpdate=true) = %q, want empty", got)
		}
		if _, err := os.Stat(aside); !os.IsNotExist(err) {
			t.Errorf("expected aside file to be removed, err=%v", err)
		}
	})

	// Skips when already checked recently.
	t.Run("skips within check interval", func(t *testing.T) {
		isolateCache(t)
		markChecked()
		if got := CheckAndUpdate("v1.0.0", false, discard); got != "" {
			t.Errorf("CheckAndUpdate within interval = %q, want empty", got)
		}
	})

	// Runs update when due and UpdateNow runs immediately.
	t.Run("runs CheckAndUpdate and UpdateNow", func(t *testing.T) {
		isolateCache(t)
		exe := fakeExe(t, 0o755)
		srv := fakeReleases(t, "v2.0.0", true, []byte("updated-bin"))
		defer srv.Close()

		origAPI := releaseAPIURL
		releaseAPIURL = srv.URL
		t.Cleanup(func() { releaseAPIURL = origAPI })

		wantExe, err := filepath.EvalSymlinks(exe)
		if err != nil {
			t.Fatal(err)
		}
		if got := CheckAndUpdate("v1.0.0", false, discard); got != wantExe {
			t.Errorf("CheckAndUpdate = %q, want %q", got, wantExe)
		}
		res := UpdateNow("v1.0.0", true, discard)
		if res.Outcome != OutcomeDisabled || res.Tag != "v2.0.0" {
			t.Errorf("UpdateNow(noUpdate=true) = %+v", res)
		}
	})
}

func TestUpdate_AdditionalErrorPaths(t *testing.T) {
	t.Run("invalid tag fails", func(t *testing.T) {
		isolateCache(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(ghRelease{TagName: "not-a-semver"})
		}))
		defer srv.Close()
		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeFailed {
			t.Errorf("Outcome = %v, want OutcomeFailed", got.Outcome)
		}
	})

	t.Run("untrusted signature asset host aborts", func(t *testing.T) {
		isolateCache(t)
		fakeExe(t, 0o755)
		assetName, _ := releaseArchive(t, []byte("new"))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			base := "http://" + r.Host
			_ = json.NewEncoder(w).Encode(ghRelease{TagName: "v2.0.0", Assets: []ghAsset{
				{Name: assetName, BrowserDownloadURL: base + "/asset"},
				{Name: "checksums.txt", BrowserDownloadURL: base + "/checksums.txt"},
				{Name: "checksums.txt.sig", BrowserDownloadURL: "http://evil.example/checksums.txt.sig"},
			}})
		}))
		defer srv.Close()

		origKey := releasePubKey
		releasePubKey = strings.Repeat("a", 64)
		t.Cleanup(func() { releasePubKey = origKey })

		origCheck := assetURLCheck
		assetURLCheck = func(u string) error {
			if strings.Contains(u, "evil.example") {
				return errors.New("untrusted sig host")
			}
			return nil
		}
		t.Cleanup(func() { assetURLCheck = origCheck })

		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
			t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
		}
	})

	t.Run("selfPath failure returns OutcomeManual", func(t *testing.T) {
		isolateCache(t)
		origExec := executable
		executable = func() (string, error) { return "", errors.New("no exe") }
		t.Cleanup(func() { executable = origExec })

		srv := fakeReleases(t, "v2.0.0", true, []byte("new"))
		defer srv.Close()
		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
			t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
		}
	})

	t.Run("mkdirTemp failure returns OutcomeManual", func(t *testing.T) {
		isolateCache(t)
		fakeExe(t, 0o755)
		origMkdir := mkdirTemp
		mkdirTemp = func(string, string) (string, error) { return "", errors.New("disk full") }
		t.Cleanup(func() { mkdirTemp = origMkdir })

		srv := fakeReleases(t, "v2.0.0", true, []byte("new"))
		defer srv.Close()
		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
			t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
		}
	})

	t.Run("corrupted archive extract failure returns OutcomeManual", func(t *testing.T) {
		isolateCache(t)
		fakeExe(t, 0o755)
		assetName, _ := releaseAsset(runtime.GOOS, runtime.GOARCH)
		badArchive := []byte("not a valid archive")
		sum := sha256.Sum256(badArchive)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			base := "http://" + r.Host
			switch r.URL.Path {
			case "/checksums.txt":
				_, _ = w.Write([]byte(hex.EncodeToString(sum[:]) + "  " + assetName + "\n"))
			case "/asset":
				_, _ = w.Write(badArchive)
			default:
				_ = json.NewEncoder(w).Encode(ghRelease{TagName: "v2.0.0", Assets: []ghAsset{
					{Name: "checksums.txt", BrowserDownloadURL: base + "/checksums.txt"},
					{Name: assetName, BrowserDownloadURL: base + "/asset"},
				}})
			}
		}))
		defer srv.Close()
		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
			t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
		}
	})

	t.Run("chmodFile failure returns OutcomeManual", func(t *testing.T) {
		isolateCache(t)
		fakeExe(t, 0o755)
		origChmod := chmodFile
		chmodFile = func(string, os.FileMode) error { return errors.New("chmod failed") }
		t.Cleanup(func() { chmodFile = origChmod })

		srv := fakeReleases(t, "v2.0.0", true, []byte("new"))
		defer srv.Close()
		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
			t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
		}
	})

	t.Run("readFileFn failure returns OutcomeManual", func(t *testing.T) {
		isolateCache(t)
		fakeExe(t, 0o755)
		origRead := readFileFn
		readFileFn = func(string) ([]byte, error) { return nil, errors.New("read failed") }
		t.Cleanup(func() { readFileFn = origRead })

		srv := fakeReleases(t, "v2.0.0", true, []byte("new"))
		defer srv.Close()
		if got := update(srv.URL, "v1.0.0", true, discard); got.Outcome != OutcomeManual {
			t.Errorf("Outcome = %v, want OutcomeManual", got.Outcome)
		}
	})
}

func TestFetchAndDownload_ErrorPaths(t *testing.T) {
	// fetchLatestRelease: bad URL, unreachable server, bad JSON.
	if _, err := fetchLatestRelease("://bad-url"); err == nil {
		t.Error("expected NewRequest error")
	}
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	if _, err := fetchLatestRelease(closed.URL); err == nil {
		t.Error("expected Do error for closed server")
	}
	badJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not-json"))
	}))
	defer badJSON.Close()
	if _, err := fetchLatestRelease(badJSON.URL); err == nil {
		t.Error("expected JSON decode error")
	}

	// downloadFile: assetURLCheck, bad URL, Do error, createFile error, close error, size limit.
	t.Run("untrusted asset URLs rejected", func(t *testing.T) {
		origCheck := assetURLCheck
		assetURLCheck = checkAssetURL
		t.Cleanup(func() { assetURLCheck = origCheck })

		if err := downloadFile("http://evil.example/a", filepath.Join(t.TempDir(), "a")); err == nil {
			t.Error("expected assetURLCheck error in downloadFile")
		}
		if _, err := fetchBounded("http://evil.example/a", 10); err == nil {
			t.Error("expected assetURLCheck error in fetchBounded")
		}
	})

	if err := downloadFile("://bad-url", filepath.Join(t.TempDir(), "a")); err == nil {
		t.Error("expected NewRequest error in downloadFile")
	}
	if err := downloadFile(closed.URL, filepath.Join(t.TempDir(), "a")); err == nil {
		t.Error("expected Do error in downloadFile")
	}

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0123456789abcdef"))
	}))
	defer okSrv.Close()

	if err := downloadFile(okSrv.URL, filepath.Join(t.TempDir(), "no-dir", "a")); err == nil {
		t.Error("expected createFile error in downloadFile")
	}

	t.Run("downloadFile close error", func(t *testing.T) {
		origCreate := createFile
		createFile = func(string) (io.WriteCloser, error) {
			return &failCloseWriter{closeErr: errors.New("close failed")}, nil
		}
		t.Cleanup(func() { createFile = origCreate })

		err := downloadFile(okSrv.URL, filepath.Join(t.TempDir(), "a"))
		if err == nil || !strings.Contains(err.Error(), "close failed") {
			t.Errorf("expected close error in downloadFile, got %v", err)
		}
	})

	t.Run("downloadFile size limit", func(t *testing.T) {
		origLimit := maxDownloadBytes
		maxDownloadBytes = 8
		t.Cleanup(func() { maxDownloadBytes = origLimit })

		err := downloadFile(okSrv.URL, filepath.Join(t.TempDir(), "a"))
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Errorf("expected size limit error in downloadFile, got %v", err)
		}
	})

	// fetchBounded: bad URL, Do error, non-200, read error, exceeds limit.
	if _, err := fetchBounded("://bad-url", 10); err == nil {
		t.Error("expected NewRequest error in fetchBounded")
	}
	if _, err := fetchBounded(closed.URL, 10); err == nil {
		t.Error("expected Do error in fetchBounded")
	}
	errStatus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer errStatus.Close()
	if _, err := fetchBounded(errStatus.URL, 10); err == nil {
		t.Error("expected non-200 error in fetchBounded")
	}
	if _, err := fetchBounded(okSrv.URL, 4); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("expected size limit error in fetchBounded, got %v", err)
	}

	truncatedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("x"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if hj, ok := w.(http.Hijacker); ok {
			conn, _, hjErr := hj.Hijack()
			if hjErr == nil {
				_ = conn.Close()
			}
		}
	}))
	defer truncatedSrv.Close()
	if _, err := fetchBounded(truncatedSrv.URL, 1024); err == nil {
		t.Error("expected read error on truncated HTTP body")
	}
}

func TestVerifyChecksums_ErrorPaths(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/fail":
			w.WriteHeader(http.StatusInternalServerError)
		case mode == "missing":
			_, _ = w.Write([]byte("abc  other.tar.gz\n"))
		case mode == "badhex":
			_, _ = w.Write([]byte(strings.Repeat("z", 64) + "  asset.tar.gz\n"))
		case mode == "validhex":
			_, _ = w.Write([]byte(strings.Repeat("a", 64) + "  asset.tar.gz\n"))
		}
	}))
	defer srv.Close()

	// fetchBounded(checksumURL) fails.
	if err := verifyChecksums("any", "asset.tar.gz", srv.URL+"/fail", ""); err == nil {
		t.Error("expected checksum fetch failure")
	}

	// Signature required: empty sigURL and failing sigURL fetch.
	origKey := releasePubKey
	releasePubKey = hex.EncodeToString(pub)
	t.Cleanup(func() { releasePubKey = origKey })

	mode = "missing"
	if err := verifyChecksums("any", "asset.tar.gz", srv.URL+"/checksums", ""); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("expected missing signature error, got %v", err)
	}
	if err := verifyChecksums("any", "asset.tar.gz", srv.URL+"/checksums", srv.URL+"/fail"); err == nil || !strings.Contains(err.Error(), "fetching checksum signature") {
		t.Errorf("expected signature fetch error, got %v", err)
	}
	releasePubKey = ""

	// Asset not found in checksums.txt.
	mode = "missing"
	if err := verifyChecksums("any", "asset.tar.gz", srv.URL+"/checksums", ""); err == nil {
		t.Error("expected missing asset checksum error")
	}

	// Malformed hex in checksums.txt.
	mode = "badhex"
	if err := verifyChecksums("any", "asset.tar.gz", srv.URL+"/checksums", ""); err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Errorf("expected malformed checksum error, got %v", err)
	}

	// Missing archive file (os.Open error).
	mode = "validhex"
	if err := verifyChecksums(filepath.Join(t.TempDir(), "missing"), "asset.tar.gz", srv.URL+"/checksums", ""); err == nil {
		t.Error("expected os.Open error")
	}

	// Directory as archivePath (os.Open succeeds, io.Copy fails with EISDIR).
	if err := verifyChecksums(t.TempDir(), "asset.tar.gz", srv.URL+"/checksums", ""); err == nil {
		t.Error("expected io.Copy error when reading directory")
	}
}

func TestExtractAndWriteBinary_ErrorPaths(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "vibez")

	// extractTarGzBinary: open error, gzip error, corrupt tar error, oversized header.
	if err := extractTarGzBinary(filepath.Join(t.TempDir(), "missing.tar.gz"), "vibez", dst); err == nil {
		t.Error("expected open error")
	}
	plain := filepath.Join(t.TempDir(), "plain.tar.gz")
	if err := os.WriteFile(plain, []byte("not gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGzBinary(plain, "vibez", dst); err == nil {
		t.Error("expected gzip error")
	}

	var corruptBuf bytes.Buffer
	gw := gzip.NewWriter(&corruptBuf)
	_, _ = gw.Write([]byte("not a valid tar archive header at all"))
	_ = gw.Close()
	corruptTar := filepath.Join(t.TempDir(), "corrupt.tar.gz")
	if err := os.WriteFile(corruptTar, corruptBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGzBinary(corruptTar, "vibez", dst); err == nil {
		t.Error("expected tar.Next error")
	}

	var bigTarBuf bytes.Buffer
	gw = gzip.NewWriter(&bigTarBuf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "vibez",
		Typeflag: tar.TypeReg,
		Size:     maxBinarySize + 1,
		Mode:     0o755,
	}); err != nil {
		t.Fatal(err)
	}
	_ = gw.Close()
	bigTar := filepath.Join(t.TempDir(), "big.tar.gz")
	if err := os.WriteFile(bigTar, bigTarBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := extractTarGzBinary(bigTar, "vibez", dst); err == nil || !strings.Contains(err.Error(), "over the") {
		t.Errorf("expected oversized tar entry error, got %v", err)
	}

	// extractZipBinary: open reader error, unsupported method (zf.Open error), rc.Close error.
	if err := extractZipBinary(filepath.Join(t.TempDir(), "missing.zip"), "vibez.exe", dst); err == nil {
		t.Error("expected zip.OpenReader error")
	}
	var badAlgoBuf bytes.Buffer
	zw := zip.NewWriter(&badAlgoBuf)
	rawW, err := zw.CreateRaw(&zip.FileHeader{
		Name:               "vibez.exe",
		Method:             99,
		CompressedSize64:   1,
		UncompressedSize64: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rawW.Write([]byte{0})
	_ = zw.Close()
	badAlgoZip := filepath.Join(t.TempDir(), "badalgo.zip")
	if err := os.WriteFile(badAlgoZip, badAlgoBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := extractZipBinary(badAlgoZip, "vibez.exe", dst); err == nil {
		t.Error("expected zf.Open error for unsupported compression method")
	}

	goodZip := filepath.Join(t.TempDir(), "good.zip")
	if err := os.WriteFile(goodZip, zipOf(t, "vibez.exe", []byte("MZ")), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("zip entry close error", func(t *testing.T) {
		origOpenZip := openZipEntry
		openZipEntry = func(*zip.File) (io.ReadCloser, error) {
			return &failCloseReader{Reader: strings.NewReader("MZ"), closeErr: errors.New("zip close failed")}, nil
		}
		t.Cleanup(func() { openZipEntry = origOpenZip })

		if err := extractZipBinary(goodZip, "vibez.exe", dst); err == nil || !strings.Contains(err.Error(), "zip close failed") {
			t.Errorf("expected zip rc.Close error, got %v", err)
		}
	})

	// writeBinary: createFile error, io.Copy error, close error, size limit error.
	if err := writeBinary(filepath.Join(t.TempDir(), "no-dir", "bin"), strings.NewReader("abc")); err == nil {
		t.Error("expected createFile error")
	}
	if err := writeBinary(dst, errReader{err: errors.New("stream broken")}); err == nil {
		t.Error("expected io.Copy error")
	}
	t.Run("writeBinary close error", func(t *testing.T) {
		origCreate := createFile
		createFile = func(string) (io.WriteCloser, error) {
			return &failCloseWriter{closeErr: errors.New("out close failed")}, nil
		}
		t.Cleanup(func() { createFile = origCreate })

		if err := writeBinary(dst, strings.NewReader("abc")); err == nil || !strings.Contains(err.Error(), "out close failed") {
			t.Errorf("expected writeBinary close error, got %v", err)
		}
	})

	t.Run("writeBinary size limit", func(t *testing.T) {
		origBinLimit := maxBinaryBytes
		maxBinaryBytes = 4
		t.Cleanup(func() { maxBinaryBytes = origBinLimit })

		if err := writeBinary(dst, strings.NewReader("0123456789")); err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Errorf("expected writeBinary limit error, got %v", err)
		}
	})
}

func TestCanReplace_ReadOnlyDir(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "vibez")
	if err := os.WriteFile(exe, []byte("bin"), 0o755); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}
	origCreateTemp := createTempFile
	createTempFile = func(string, string) (stagedFile, error) {
		return nil, os.ErrPermission
	}
	t.Cleanup(func() { createTempFile = origCreateTemp })

	if canReplace(exe) {
		t.Error("canReplace should return false when parent directory is not writable")
	}
}

func TestInstallBinary_ErrorsAndWindowsPath(t *testing.T) {
	if err := installBinary(filepath.Join(t.TempDir(), "no-dir", "vibez"), []byte("x")); err == nil {
		t.Error("expected createTempFile error")
	}

	dir := t.TempDir()
	exe := filepath.Join(dir, "vibez")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil { //nolint:gosec // test fixture
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		sf   *fakeStagedFile
	}{
		{"chmod", &fakeStagedFile{name: filepath.Join(dir, "s1"), chmodErr: errors.New("chmod")}},
		{"write", &fakeStagedFile{name: filepath.Join(dir, "s2"), writeErr: errors.New("write")}},
		{"sync", &fakeStagedFile{name: filepath.Join(dir, "s3"), syncErr: errors.New("sync")}},
		{"close", &fakeStagedFile{name: filepath.Join(dir, "s4"), closeErr: errors.New("close")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origCreateTemp := createTempFile
			createTempFile = func(string, string) (stagedFile, error) { return tc.sf, nil }
			t.Cleanup(func() { createTempFile = origCreateTemp })

			if err := installBinary(exe, []byte("new")); err == nil {
				t.Errorf("%s: expected error", tc.name)
			}
		})
	}

	// Windows installBinary path uses replaceRunningExe; non-Windows path uses rename.
	origGOOS := currentGOOS
	t.Cleanup(func() { currentGOOS = origGOOS })
	currentGOOS = "windows"
	if err := installBinary(exe, []byte("win-new")); err != nil {
		t.Fatalf("windows installBinary failed: %v", err)
	}
	if got := readFile(t, exe); got != "win-new" {
		t.Errorf("exe = %q, want win-new", got)
	}
	currentGOOS = "linux"
	if err := installBinary(exe, []byte("unix-new")); err != nil {
		t.Fatalf("unix installBinary failed: %v", err)
	}
	if got := readFile(t, exe); got != "unix-new" {
		t.Errorf("exe = %q, want unix-new", got)
	}
}

func TestSharingViolationRetryAndReplaceErrors(t *testing.T) {
	origGOOS := currentGOOS
	origSleep := sleepFn
	t.Cleanup(func() {
		currentGOOS = origGOOS
		sleepFn = origSleep
	})

	currentGOOS = "linux"
	if isSharingViolation(winSharingViolation) {
		t.Error("non-windows should not report sharing violation")
	}

	currentGOOS = "windows"
	sleepFn = func(time.Duration) {}

	if isSharingViolation(nil) {
		t.Error("nil error should not be sharing violation")
	}
	if !isSharingViolation(winSharingViolation) || !isSharingViolation(winLockViolation) {
		t.Error("expected windows sharing/lock errno to be detected")
	}
	if isSharingViolation(errors.New("other")) {
		t.Error("generic error should not be sharing violation")
	}

	// Transient sharing violation succeeds on 3rd attempt.
	t.Run("transient sharing violation retries and succeeds", func(t *testing.T) {
		attempts := 0
		origRename := rename
		rename = func(src, dst string) error {
			attempts++
			if attempts < 3 {
				return &os.LinkError{Op: "rename", Old: src, New: dst, Err: winSharingViolation}
			}
			return nil
		}
		t.Cleanup(func() { rename = origRename })

		if err := renameWithSharingRetry("a", "b"); err != nil || attempts != 3 {
			t.Errorf("transient retry = (%v, attempts=%d), want (nil, 3)", err, attempts)
		}
	})

	// Persistent lock violation exhausts all 20 attempts.
	t.Run("persistent lock violation exhausts retries", func(t *testing.T) {
		attempts := 0
		origRename := rename
		rename = func(src, dst string) error {
			attempts++
			return &os.LinkError{Op: "rename", Old: src, New: dst, Err: winLockViolation}
		}
		t.Cleanup(func() { rename = origRename })

		if err := renameWithSharingRetry("a", "b"); err == nil || attempts != 20 {
			t.Errorf("exhausted retry = (%v, attempts=%d), want (err, 20)", err, attempts)
		}
	})

	// replaceRunningExe fails moving running binary aside.
	exe, staged := stageReplacement(t)
	failRename(t, func(src string) bool { return src == exe })
	if err := replaceRunningExe(staged, exe); err == nil || !strings.Contains(err.Error(), "moving the running binary aside") {
		t.Errorf("expected move-aside error, got %v", err)
	}

	// removeAside on nonexistent directory is a safe no-op.
	removeAside(filepath.Join(t.TempDir(), "no-such-dir", "vibez.exe"))
}

func TestParseVersionAndCacheErrors(t *testing.T) {
	for _, bad := range []string{
		"",
		"v",
		"v" + strings.Repeat("1", 33),
		"1..2",
		"9999999999999999999999999999.0.0",
	} {
		if _, ok := parseVersion(bad); ok {
			t.Errorf("parseVersion(%q) = ok, want false", bad)
		}
	}

	// cacheDir fallback when env vars for os.UserCacheDir are unset.
	t.Run("cacheDir fallback", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("XDG_CACHE_HOME", "")
		t.Setenv("LocalAppData", "")
		t.Setenv("LOCALAPPDATA", "")
		got := cacheDir()
		if !strings.HasSuffix(got, filepath.Join(".cache", "vibez")) {
			t.Errorf("cacheDir() = %q, want suffix .cache/vibez", got)
		}
	})

	// markChecked when os.MkdirAll fails (regular file blocks cacheDir).
	t.Run("markChecked mkdir failure", func(t *testing.T) {
		isolateCache(t)
		dir := cacheDir()
		if err := os.MkdirAll(filepath.Dir(dir), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir, []byte("file-blocker"), 0o600); err != nil {
			t.Fatal(err)
		}
		markChecked()
	})

	// markChecked when os.OpenFile fails (directory exists at stamp path).
	t.Run("markChecked open failure", func(t *testing.T) {
		isolateCache(t)
		stampDir := filepath.Join(cacheDir(), "last_update_check")
		if err := os.MkdirAll(stampDir, 0o750); err != nil {
			t.Fatal(err)
		}
		markChecked()
	})
}
