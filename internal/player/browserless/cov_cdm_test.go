//go:build linux || darwin || windows

package browserless

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type covRoundTripFunc func(*http.Request) (*http.Response, error)

func (f covRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type covErrReadCloser struct {
	err error
}

func (r covErrReadCloser) Read([]byte) (int, error) { return 0, r.err }
func (r covErrReadCloser) Close() error             { return nil }

type covFakeFileInfo struct {
	os.FileInfo
	size int64
}

func (fi covFakeFileInfo) Size() int64 { return fi.size }

func covBuildZip(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fh := &zip.FileHeader{
		Name:   name,
		Method: zip.Store,
	}
	w, err := zw.CreateHeader(fh)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func covBuildZipWithBadMethod(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	raw := covBuildZip(t, name, data)
	// Patch compression method in local file header (PK\x03\x04 + 8) and central dir (PK\x01\x02 + 10).
	lh := bytes.Index(raw, []byte{'P', 'K', 3, 4})
	cd := bytes.Index(raw, []byte{'P', 'K', 1, 2})
	if lh < 0 || cd < 0 {
		t.Fatal("failed to locate zip headers")
	}
	binary.LittleEndian.PutUint16(raw[lh+8:lh+10], 99)
	binary.LittleEndian.PutUint16(raw[cd+10:cd+12], 99)
	return raw
}

func covBuildZipWithBadCRC(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	raw := covBuildZip(t, name, data)
	lh := bytes.Index(raw, []byte{'P', 'K', 3, 4})
	cd := bytes.Index(raw, []byte{'P', 'K', 1, 2})
	if lh < 0 || cd < 0 {
		t.Fatal("failed to locate zip headers")
	}
	raw[lh+14] ^= 0xff
	raw[cd+16] ^= 0xff
	return raw
}

func covBuildCRX3Raw(version uint32, header, payload []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("Cr24")
	_ = binary.Write(&buf, binary.LittleEndian, version)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(header))) //nolint:gosec // test helper
	buf.Write(header)
	buf.Write(payload)
	return buf.Bytes()
}

func covBuildSignedRSACRX3(t *testing.T, zipData []byte, priv *rsa.PrivateKey, extraFields []byte) ([]byte, [16]byte) {
	t.Helper()
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("MarshalPKIXPublicKey: %v", err)
	}
	sum := sha256.Sum256(pubDER)
	var crxID [16]byte
	copy(crxID[:], sum[:16])

	signedHeaderData := appendProtoBytes(nil, 1, crxID[:])
	var lenLE [4]byte
	binary.LittleEndian.PutUint32(lenLE[:], uint32(len(signedHeaderData))) //nolint:gosec // test helper

	h := sha256.New()
	_, _ = h.Write([]byte("CRX3 SignedData\x00"))
	_, _ = h.Write(lenLE[:])
	_, _ = h.Write(signedHeaderData)
	_, _ = h.Write(zipData)
	digest := h.Sum(nil)

	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest)
	if err != nil {
		t.Fatalf("rsa.SignPKCS1v15: %v", err)
	}

	var proofBuf []byte
	proofBuf = appendProtoBytes(proofBuf, 1, pubDER)
	proofBuf = appendProtoBytes(proofBuf, 2, sig)

	var headerBuf []byte
	headerBuf = append(headerBuf, extraFields...)
	headerBuf = appendProtoBytes(headerBuf, 2, proofBuf)
	headerBuf = appendProtoBytes(headerBuf, 10000, signedHeaderData)

	return covBuildCRX3Raw(3, headerBuf, zipData), crxID
}

func covHTTPResponse(status int, body io.ReadCloser, headers map[string]string) *http.Response {
	hdr := make(http.Header)
	for k, v := range headers {
		hdr.Set(k, v)
	}
	return &http.Response{
		StatusCode: status,
		Header:     hdr,
		Body:       body,
	}
}

func covValidBinaryBytes(n int) []byte {
	if n < 4 {
		n = 4
	}
	buf := make([]byte, n)
	switch runtime.GOOS {
	case "windows":
		buf[0], buf[1] = 'M', 'Z'
	case "darwin":
		copy(buf[:4], []byte{0xcf, 0xfa, 0xed, 0xfe})
	default:
		copy(buf[:4], []byte{0x7f, 'E', 'L', 'F'})
	}
	return buf
}

func covManifestJSON(mozKey, fileURL, hashHex string, fileSize int64) []byte {
	payload := map[string]any{
		"hashFunction": "sha512",
		"vendors": map[string]any{
			"gmp-widevinecdm": map[string]any{
				"platforms": map[string]any{
					mozKey: map[string]any{
						"fileUrl":   fileURL,
						"hashValue": hashHex,
						"filesize":  fileSize,
					},
				},
			},
		},
	}
	b, _ := json.Marshal(payload)
	return b
}

func TestCovCDMPathsAndAvailable(t *testing.T) {
	origCand := cdmCandidatePaths
	origGOOS := cdmGOOS
	origGOARCH := cdmGOARCH
	t.Cleanup(func() {
		cdmCandidatePaths = origCand
		cdmGOOS = origGOOS
		cdmGOARCH = origGOARCH
	})

	// Exercise candidatePaths glob match on darwin (and safely on other OSes).
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("VIBEZ_CDM_PATH", "")
	globTarget := filepath.Join(
		tmpHome, "Library", "Application Support", "Google", "Chrome",
		"WidevineCdm", "4.10.3112.0", "_platform_specific", "mac_arm64", "libwidevinecdm.dylib",
	)
	if err := os.MkdirAll(filepath.Dir(globTarget), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(globTarget, covValidBinaryBytes(16), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := candidatePaths()
	if runtime.GOOS == "darwin" && !slices.Contains(paths, globTarget) {
		t.Fatalf("candidatePaths() did not include glob match %q", globTarget)
	}

	if !isSafeAbsCDMPath(globTarget) {
		t.Fatalf("isSafeAbsCDMPath(%q) = false, want true", globTarget)
	}
	if isSafeAbsCDMPath("relative/lib.dylib") {
		t.Fatal("isSafeAbsCDMPath(relative) = true, want false")
	}

	// Available() false when no CDM found and platform unsupported.
	cdmCandidatePaths = func() []string { return nil }
	cdmGOOS = "plan9"
	cdmGOARCH = "amd64"
	if CanDownloadCDM() {
		t.Fatal("CanDownloadCDM(plan9/amd64) = true, want false")
	}
	if Available() {
		t.Fatal("Available(plan9/amd64, no CDM) = true, want false")
	}

	// Available() true when downloadable.
	cdmGOOS = "darwin"
	cdmGOARCH = "arm64"
	if !Available() {
		t.Fatal("Available(darwin/arm64) = false, want true")
	}
}

func TestCovCDMBinaryMagicAndValidation(t *testing.T) {
	origOpen := cdmOpenRegularNoFollow
	origCand := cdmCandidatePaths
	t.Cleanup(func() {
		cdmOpenRegularNoFollow = origOpen
		cdmCandidatePaths = origCand
	})

	// hasValidCDMBinaryMagicForOS across all OS branches.
	if hasValidCDMBinaryMagicForOS([]byte{1, 2}, "darwin") {
		t.Fatal("short header accepted")
	}
	if !hasValidCDMBinaryMagicForOS([]byte{'M', 'Z', 0, 0}, "windows") ||
		hasValidCDMBinaryMagicForOS([]byte{0, 0, 0, 0}, "windows") {
		t.Fatal("windows magic check failed")
	}
	if !hasValidCDMBinaryMagicForOS([]byte{0x7f, 'E', 'L', 'F'}, "linux") ||
		hasValidCDMBinaryMagicForOS([]byte{0, 0, 0, 0}, "linux") {
		t.Fatal("linux magic check failed")
	}
	for _, magic := range []uint32{0xfeedface, 0xcefaedfe, 0xfeedfacf, 0xcffaedfe, 0xcafebabe, 0xbebafeca} {
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], magic)
		if !hasValidCDMBinaryMagicForOS(b[:], "darwin") {
			t.Fatalf("darwin magic 0x%x rejected", magic)
		}
	}
	if hasValidCDMBinaryMagicForOS([]byte{0, 0, 0, 0}, "darwin") {
		t.Fatal("darwin zero magic accepted")
	}
	if hasValidCDMBinaryMagicForOS([]byte{0x7f, 'E', 'L', 'F'}, "freebsd") {
		t.Fatal("unknown OS magic accepted")
	}

	tmpDir := t.TempDir()
	// verifyCDMBinaryMagic: nonexistent, short (<4 bytes), valid.
	if verifyCDMBinaryMagic(filepath.Join(tmpDir, "missing")) {
		t.Fatal("verifyCDMBinaryMagic(missing) = true")
	}
	shortFile := filepath.Join(tmpDir, "short.bin")
	if err := os.WriteFile(shortFile, []byte{1, 2}, 0o600); err != nil {
		t.Fatal(err)
	}
	if verifyCDMBinaryMagic(shortFile) {
		t.Fatal("verifyCDMBinaryMagic(short) = true")
	}

	validLib := filepath.Join(tmpDir, "libwidevinecdm.dylib")
	if err := os.WriteFile(validLib, covValidBinaryBytes(120000), 0o600); err != nil {
		t.Fatal(err)
	}
	if !verifyCDMBinaryMagic(validLib) {
		t.Fatal("verifyCDMBinaryMagic(valid) = false")
	}

	// validateCDMCandidate when OpenRegularNoFollow fails after ValidateLibraryPath succeeds.
	cdmOpenRegularNoFollow = func(string) (*os.File, error) {
		return nil, errors.New("injected open failure")
	}
	if _, err := validateCDMCandidate(validLib); err == nil {
		t.Fatal("validateCDMCandidate succeeded despite open failure")
	}
	cdmOpenRegularNoFollow = origOpen

	// findCDM with valid VIBEZ_CDM_PATH.
	t.Setenv("VIBEZ_CDM_PATH", validLib)
	got, notice := findCDM(nil)
	if got != validLib || notice != "" {
		t.Fatalf("findCDM(valid env) = (%q, %q), want (%q, \"\")", got, notice, validLib)
	}

	// findCDM choosing newer of two candidates.
	t.Setenv("VIBEZ_CDM_PATH", "")
	olderLib := filepath.Join(tmpDir, "older.dylib")
	if err := os.WriteFile(olderLib, covValidBinaryBytes(120000), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-time.Hour)
	if err := os.Chtimes(olderLib, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	cdmCandidatePaths = func() []string { return []string{olderLib, validLib} }
	if got := FindCDM(); got != validLib {
		t.Fatalf("FindCDM() = %q, want newer %q", got, validLib)
	}
}

func TestCovCopyCDMFileAtomic(t *testing.T) {
	origOpen := cdmOpenRegularNoFollow
	origCreateTemp := osCreateTemp
	origChmod := fileChmod
	origCopy := fileCopy
	origSync := fileSync
	origClose := fileClose
	origMaxCDM := maxCDMBytes
	t.Cleanup(func() {
		cdmOpenRegularNoFollow = origOpen
		osCreateTemp = origCreateTemp
		fileChmod = origChmod
		fileCopy = origCopy
		fileSync = origSync
		fileClose = origClose
		maxCDMBytes = origMaxCDM
	})

	tmpDir := t.TempDir()
	srcValid := filepath.Join(tmpDir, "src.dylib")
	validContent := covValidBinaryBytes(128)
	if err := os.WriteFile(srcValid, validContent, 0o600); err != nil {
		t.Fatal(err)
	}
	srcBad := filepath.Join(tmpDir, "bad.dylib")
	if err := os.WriteFile(srcBad, []byte("BAD_MAGIC_BYTES"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(tmpDir, "dest.dylib")

	// 1. Open error.
	if err := copyCDMFileAtomic(filepath.Join(tmpDir, "nope"), dest); err == nil {
		t.Fatal("expected open error")
	}

	// 2. Bad magic error.
	if err := copyCDMFileAtomic(srcBad, dest); err == nil {
		t.Fatal("expected bad magic error")
	}

	// 3. Seek error via os.Pipe() carrying valid magic header.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = pw.Write(covValidBinaryBytes(8))
	_ = pw.Close()
	cdmOpenRegularNoFollow = func(string) (*os.File, error) { return pr, nil }
	if err := copyCDMFileAtomic(srcValid, dest); err == nil {
		t.Fatal("expected seek error on pipe")
	}
	cdmOpenRegularNoFollow = origOpen

	// 4. CreateTemp error.
	osCreateTemp = func(string, string) (*os.File, error) { return nil, errors.New("temp fail") }
	if err := copyCDMFileAtomic(srcValid, dest); err == nil {
		t.Fatal("expected CreateTemp error")
	}
	osCreateTemp = origCreateTemp

	// 5. Chmod error.
	fileChmod = func(*os.File, os.FileMode) error { return errors.New("chmod fail") }
	if err := copyCDMFileAtomic(srcValid, dest); err == nil {
		t.Fatal("expected Chmod error")
	}
	fileChmod = origChmod

	// 6. Copy error.
	fileCopy = func(io.Writer, io.Reader) (int64, error) { return 0, errors.New("copy fail") }
	if err := copyCDMFileAtomic(srcValid, dest); err == nil {
		t.Fatal("expected Copy error")
	}
	fileCopy = origCopy

	// 7. Exceeds maxCDMBytes.
	maxCDMBytes = 10
	if err := copyCDMFileAtomic(srcValid, dest); err == nil {
		t.Fatal("expected maxCDMBytes error")
	}
	maxCDMBytes = origMaxCDM

	// 8. Sync error.
	fileSync = func(*os.File) error { return errors.New("sync fail") }
	if err := copyCDMFileAtomic(srcValid, dest); err == nil {
		t.Fatal("expected Sync error")
	}
	fileSync = origSync

	// 9. Close error.
	fileClose = func(*os.File) error { return errors.New("close fail") }
	if err := copyCDMFileAtomic(srcValid, dest); err == nil {
		t.Fatal("expected Close error")
	}
	fileClose = origClose

	// 10. Rename error (dest is an existing non-empty directory).
	destDir := filepath.Join(tmpDir, "dest-dir")
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destDir, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyCDMFileAtomic(srcValid, destDir); err == nil {
		t.Fatal("expected Rename error over non-empty directory")
	}

	// 11. Happy path.
	if err := copyCDMFileAtomic(srcValid, dest); err != nil {
		t.Fatalf("copyCDMFileAtomic happy path failed: %v", err)
	}
	gotData, err := os.ReadFile(dest) //nolint:gosec // G304: test fixture in t.TempDir()
	if err != nil || !bytes.Equal(gotData, validContent) {
		t.Fatalf("copied content mismatch: err=%v len=%d", err, len(gotData))
	}
}

func TestCovEnsureCDM(t *testing.T) {
	origCand := cdmCandidatePaths
	origTransport := cdmHTTPTransport
	origCRXID := widevineCRXID
	origMinCDM := minCDMBytes
	t.Cleanup(func() {
		cdmCandidatePaths = origCand
		cdmHTTPTransport = origTransport
		widevineCRXID = origCRXID
		minCDMBytes = origMinCDM
	})

	cdmCandidatePaths = func() []string { return nil }
	t.Setenv("VIBEZ_CDM_PATH", "")

	// 1. Unsafe/empty DefaultCDMPath when HOME/env unset.
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("XDG_CACHE_HOME", "")
	if _, err := EnsureCDM(); err == nil || !strings.Contains(err.Error(), "safe user cache directory") {
		t.Fatalf("EnsureCDM(empty HOME) = %v, want safe cache dir error", err)
	}

	// 2. MkdirAll failure when cache parent path is blocked by a regular file.
	tmpBlocked := t.TempDir()
	t.Setenv("HOME", tmpBlocked)
	t.Setenv("USERPROFILE", tmpBlocked)
	t.Setenv("LOCALAPPDATA", filepath.Join(tmpBlocked, "AppData", "Local"))
	defBlocked := DefaultCDMPath()
	blockTarget := filepath.Dir(filepath.Dir(defBlocked))
	if err := os.MkdirAll(filepath.Dir(blockTarget), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blockTarget, []byte("file-not-dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureCDM(); err == nil || !strings.Contains(err.Error(), "failed to create cdm cache directory") {
		t.Fatalf("EnsureCDM(blocked mkdir) = %v, want mkdir error", err)
	}

	// 3. Legacy ~/.config/vibez/<libName> migration.
	tmpLegacy := t.TempDir()
	t.Setenv("HOME", tmpLegacy)
	t.Setenv("USERPROFILE", tmpLegacy)
	t.Setenv("LOCALAPPDATA", filepath.Join(tmpLegacy, "AppData", "Local"))
	destLegacy := DefaultCDMPath()
	legacySrc := filepath.Join(tmpLegacy, ".config", "vibez", filepath.Base(destLegacy))
	if err := os.MkdirAll(filepath.Dir(legacySrc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacySrc, covValidBinaryBytes(120000), 0o600); err != nil {
		t.Fatal(err)
	}
	gotLegacy, err := EnsureCDM()
	if err != nil || gotLegacy != destLegacy {
		t.Fatalf("EnsureCDM(legacy migration) = (%q, %v), want (%q, nil)", gotLegacy, err, destLegacy)
	}

	// 4. Auto-download failure without ignoredNotice.
	tmpFail := t.TempDir()
	t.Setenv("HOME", tmpFail)
	t.Setenv("USERPROFILE", tmpFail)
	t.Setenv("LOCALAPPDATA", filepath.Join(tmpFail, "AppData", "Local"))
	cdmHTTPTransport = covRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusInternalServerError, io.NopCloser(strings.NewReader("err")), nil), nil
	})
	if _, err := EnsureCDM(); err == nil || strings.Contains(err.Error(), "ignoring VIBEZ_CDM_PATH") {
		t.Fatalf("EnsureCDM(download fail no notice) = %v", err)
	}

	// 5. Auto-download failure WITH ignoredNotice.
	badEnv := filepath.Join(tmpFail, "bad-cdm")
	if err := os.WriteFile(badEnv, []byte("tiny"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VIBEZ_CDM_PATH", badEnv)
	if _, err := EnsureCDM(); err == nil || !strings.Contains(err.Error(), "ignoring VIBEZ_CDM_PATH") {
		t.Fatalf("EnsureCDM(download fail with notice) = %v, want ignoredNotice in error", err)
	}

	// 6. Auto-download success end-to-end via stub HTTP transport.
	t.Setenv("VIBEZ_CDM_PATH", "")
	tmpOK := t.TempDir()
	t.Setenv("HOME", tmpOK)
	t.Setenv("USERPROFILE", tmpOK)
	t.Setenv("LOCALAPPDATA", filepath.Join(tmpOK, "AppData", "Local"))
	destOK := DefaultCDMPath()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	keySum := sha256.Sum256(pubDER)
	copy(widevineCRXID[:], keySum[:16])

	minCDMBytes = 64
	zipBytes := covBuildZip(t, filepath.Base(destOK), covValidBinaryBytes(128))
	crxBytes := buildSignedCRX3ForTest(t, zipBytes, priv, nil)
	crxSum := sha512.Sum512(crxBytes)
	crxHex := hex.EncodeToString(crxSum[:])
	platKey := fmt.Sprintf("%s_%s", cdmGOOS, cdmGOARCH)
	mozKey := mozillaPlatformKeys[platKey]
	cdmURL := "https://edgedl.me.gvt1.com/test/widevine.crx3"
	manifest := covManifestJSON(mozKey, cdmURL, crxHex, int64(len(crxBytes)))

	cdmHTTPTransport = covRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == cdmURL {
			return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(crxBytes)), nil), nil
		}
		return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(manifest)), nil), nil
	})
	var msgs []string
	gotOK, err := EnsureCDM(func(m string) { msgs = append(msgs, m) })
	if err != nil || gotOK != destOK || len(msgs) == 0 {
		t.Fatalf("EnsureCDM(download ok) = (%q, %v, msgs=%v), want (%q, nil)", gotOK, err, msgs, destOK)
	}
}

func TestCovResolveDownloadSpec(t *testing.T) {
	origGOOS := cdmGOOS
	origGOARCH := cdmGOARCH
	origTransport := cdmHTTPTransport
	origURLs := widevineManifestURLs
	origMaxManifest := maxManifestBytes
	origMozKeys := maps.Clone(mozillaPlatformKeys)
	t.Cleanup(func() {
		cdmGOOS = origGOOS
		cdmGOARCH = origGOARCH
		cdmHTTPTransport = origTransport
		widevineManifestURLs = origURLs
		maxManifestBytes = origMaxManifest
		clear(mozillaPlatformKeys)
		maps.Copy(mozillaPlatformKeys, origMozKeys)
	})

	ctx := context.Background()

	// 1. Unsupported OS/arch.
	cdmGOOS = "plan9"
	cdmGOARCH = "amd64"
	if _, err := resolveDownloadSpec(ctx); err == nil {
		t.Fatal("resolveDownloadSpec(plan9) = nil, want error")
	}

	// 2. Supported in fallbackCDNs but absent from mozillaPlatformKeys.
	cdmGOOS = "darwin"
	cdmGOARCH = "arm64"
	delete(mozillaPlatformKeys, "darwin_arm64")
	spec, err := resolveDownloadSpec(ctx)
	if err != nil || spec.url != fallbackCDNs["darwin_arm64"].url {
		t.Fatalf("resolveDownloadSpec(no mozKey) = (%+v, %v), want fallback", spec, err)
	}
	mozillaPlatformKeys["darwin_arm64"] = origMozKeys["darwin_arm64"]

	// 3. Invalid manifest URL -> NewRequestWithContext error -> falls back.
	widevineManifestURLs = []string{"://bad-url"}
	spec, err = resolveDownloadSpec(ctx)
	if err != nil || spec.url != fallbackCDNs["darwin_arm64"].url {
		t.Fatalf("resolveDownloadSpec(bad manifest URL) = (%+v, %v)", spec, err)
	}
	widevineManifestURLs = origURLs

	// 4. Disallowed redirect target in manifest CheckRedirect -> falls back.
	cdmHTTPTransport = covRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusFound, io.NopCloser(strings.NewReader("")), map[string]string{
			"Location": "https://evil.example.com/widevinecdm.json",
		}), nil
	})
	spec, err = resolveDownloadSpec(ctx)
	if err != nil || spec.url != fallbackCDNs["darwin_arm64"].url {
		t.Fatalf("resolveDownloadSpec(disallowed redirect) = (%+v, %v)", spec, err)
	}

	// 5. Too many allowed redirects (>= 5) in manifest CheckRedirect -> hits return nil + len(via)>=5 -> falls back.
	redirects := 0
	cdmHTTPTransport = covRoundTripFunc(func(*http.Request) (*http.Response, error) {
		redirects++
		return covHTTPResponse(http.StatusFound, io.NopCloser(strings.NewReader("")), map[string]string{
			"Location": fmt.Sprintf("https://raw.githubusercontent.com/hop-%d", redirects),
		}), nil
	})
	spec, err = resolveDownloadSpec(ctx)
	if err != nil || spec.url != fallbackCDNs["darwin_arm64"].url {
		t.Fatalf("resolveDownloadSpec(too many redirects) = (%+v, %v)", spec, err)
	}

	// 6. HTTP 503 with body, body read error, oversized manifest, invalid JSON -> all fall back.
	step := 0
	maxManifestBytes = 16
	widevineManifestURLs = []string{
		"https://raw.githubusercontent.com/case-503",
		"https://raw.githubusercontent.com/case-readerr",
		"https://raw.githubusercontent.com/case-oversize",
		"https://raw.githubusercontent.com/case-badjson",
	}
	cdmHTTPTransport = covRoundTripFunc(func(*http.Request) (*http.Response, error) {
		step++
		switch step {
		case 1:
			return covHTTPResponse(http.StatusServiceUnavailable, io.NopCloser(strings.NewReader("nope")), nil), nil
		case 2:
			return covHTTPResponse(http.StatusOK, covErrReadCloser{err: errors.New("read boom")}, nil), nil
		case 3:
			return covHTTPResponse(http.StatusOK, io.NopCloser(strings.NewReader(strings.Repeat("x", 32))), nil), nil
		default:
			return covHTTPResponse(http.StatusOK, io.NopCloser(strings.NewReader("{bad")), nil), nil
		}
	})
	spec, err = resolveDownloadSpec(ctx)
	if err != nil || spec.url != fallbackCDNs["darwin_arm64"].url {
		t.Fatalf("resolveDownloadSpec(fallback cases) = (%+v, %v)", spec, err)
	}
	maxManifestBytes = origMaxManifest
	widevineManifestURLs = origURLs

	// 7. Valid Mozilla manifest returns resolved spec.
	wantURL := "https://dl.google.com/widevine-cdm/custom.crx3"
	wantHash := strings.Repeat("a", 128)
	manifest := covManifestJSON(mozillaPlatformKeys["darwin_arm64"], wantURL, wantHash, 12345)
	cdmHTTPTransport = covRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(manifest)), nil), nil
	})
	spec, err = resolveDownloadSpec(ctx)
	if err != nil || spec.url != wantURL || spec.sha512 != wantHash || spec.fileSize != 12345 {
		t.Fatalf("resolveDownloadSpec(valid manifest) = (%+v, %v)", spec, err)
	}
}

func TestCovDownloadCDM(t *testing.T) {
	origGOOS := cdmGOOS
	origGOARCH := cdmGOARCH
	origTransport := cdmHTTPTransport
	origURLs := widevineManifestURLs
	origCRXID := widevineCRXID
	origMaxCRX := maxCRXBytes
	origMinCDM := minCDMBytes
	origCreateTemp := osCreateTemp
	origCopy := fileCopy
	origClose := fileClose
	origFallbacks := maps.Clone(fallbackCDNs)
	t.Cleanup(func() {
		cdmGOOS = origGOOS
		cdmGOARCH = origGOARCH
		cdmHTTPTransport = origTransport
		widevineManifestURLs = origURLs
		widevineCRXID = origCRXID
		maxCRXBytes = origMaxCRX
		minCDMBytes = origMinCDM
		osCreateTemp = origCreateTemp
		fileCopy = origCopy
		fileClose = origClose
		clear(fallbackCDNs)
		maps.Copy(fallbackCDNs, origFallbacks)
	})

	ctx := context.Background()
	tmpDir := t.TempDir()
	destPath := filepath.Join(tmpDir, "out", "libwidevinecdm.dylib")
	platKey := fmt.Sprintf("%s_%s", cdmGOOS, cdmGOARCH)
	mozKey := mozillaPlatformKeys[platKey]
	cdmURL := "https://edgedl.me.gvt1.com/test/cdm.crx3"

	// 1. Relative/unsafe destPath.
	if _, err := DownloadCDM(ctx, "relative/lib.dylib"); err == nil {
		t.Fatal("DownloadCDM(relative) = nil, want error")
	}

	// 2. resolveDownloadSpec error (unsupported platform), no progress callback.
	cdmGOOS = "plan9"
	if _, err := DownloadCDM(ctx, destPath); err == nil {
		t.Fatal("DownloadCDM(plan9) = nil, want error")
	}
	cdmGOOS = origGOOS

	// Helper: force fallback by failing manifest requests.
	manifest404 := covRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusNotFound, io.NopCloser(strings.NewReader("")), nil), nil
	})

	// 3. Malformed expected SHA-512 in fallback spec.
	cdmHTTPTransport = manifest404
	badSpec := origFallbacks[platKey]
	badSpec.sha512 = "not-valid-sha512"
	fallbackCDNs[platKey] = badSpec
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "SHA-512") {
		t.Fatalf("DownloadCDM(bad sha512) = %v", err)
	}
	fallbackCDNs[platKey] = origFallbacks[platKey]

	// 4. os.MkdirAll failure (parent is a regular file).
	blocker := filepath.Join(tmpDir, "file-blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DownloadCDM(ctx, filepath.Join(blocker, "sub", "libwidevinecdm.dylib")); err == nil {
		t.Fatal("DownloadCDM(mkdir fail) = nil, want error")
	}

	// 5. spec.fileSize == 0 report branch + NewRequestWithContext error via bad URL in fallback.
	badURLSpec := origFallbacks[platKey]
	badURLSpec.url = "://bad-url"
	badURLSpec.fileSize = 0
	fallbackCDNs[platKey] = badURLSpec
	if _, err := DownloadCDM(ctx, destPath, func(string) {}); err == nil {
		t.Fatal("DownloadCDM(bad spec URL) = nil, want error")
	}
	fallbackCDNs[platKey] = origFallbacks[platKey]

	// Prepare valid signed CRX3 and manifest helper.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	keySum := sha256.Sum256(pubDER)
	copy(widevineCRXID[:], keySum[:16])
	minCDMBytes = 64

	goodZip := covBuildZip(t, "libwidevinecdm.dylib", covValidBinaryBytes(128))
	goodCRX := buildSignedCRX3ForTest(t, goodZip, priv, nil)
	goodSum := sha512.Sum512(goodCRX)
	goodHex := hex.EncodeToString(goodSum[:])
	goodManifest := covManifestJSON(mozKey, cdmURL, goodHex, int64(len(goodCRX)))

	serveManifestAnd := func(cdmHandler func(*http.Request) (*http.Response, error)) {
		cdmHTTPTransport = covRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.HasPrefix(req.URL.String(), "https://edgedl.me.gvt1.com/") {
				return cdmHandler(req)
			}
			return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(goodManifest)), nil), nil
		})
	}

	// 6a. Disallowed redirect downloading CDM.
	serveManifestAnd(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusFound, io.NopCloser(strings.NewReader("")), map[string]string{
			"Location": "https://evil.example.com/cdm.crx3",
		}), nil
	})
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "disallowed redirect") {
		t.Fatalf("DownloadCDM(disallowed redirect) = %v", err)
	}

	// 6b. Too many allowed redirects downloading CDM.
	hops := 0
	serveManifestAnd(func(*http.Request) (*http.Response, error) {
		hops++
		return covHTTPResponse(http.StatusFound, io.NopCloser(strings.NewReader("")), map[string]string{
			"Location": fmt.Sprintf("https://edgedl.me.gvt1.com/hop-%d.crx3", hops),
		}), nil
	})
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "too many redirects") {
		t.Fatalf("DownloadCDM(too many redirects) = %v", err)
	}

	// 7. Transport error downloading CDM.
	serveManifestAnd(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("network down")
	})
	if _, err := DownloadCDM(ctx, destPath); err == nil {
		t.Fatal("DownloadCDM(transport error) = nil, want error")
	}

	// 8. HTTP non-200 downloading CDM.
	serveManifestAnd(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusBadGateway, io.NopCloser(strings.NewReader("bad gw")), nil), nil
	})
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("DownloadCDM(HTTP 502) = %v", err)
	}

	// 9. CreateTemp error.
	serveManifestAnd(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(goodCRX)), nil), nil
	})
	osCreateTemp = func(string, string) (*os.File, error) { return nil, errors.New("no tmp") }
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "creating temp file") {
		t.Fatalf("DownloadCDM(CreateTemp fail) = %v", err)
	}
	osCreateTemp = origCreateTemp

	// 10. Body read error during io.Copy.
	serveManifestAnd(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusOK, covErrReadCloser{err: errors.New("stream reset")}, nil), nil
	})
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "reading cdm package") {
		t.Fatalf("DownloadCDM(body read error) = %v", err)
	}

	// 11. Exceeds maxCRXBytes.
	maxCRXBytes = 10
	smallManifest := covManifestJSON(mozKey, cdmURL, goodHex, 0)
	cdmHTTPTransport = covRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == cdmURL {
			return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("A"), 20))), nil), nil
		}
		return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(smallManifest)), nil), nil
	})
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("DownloadCDM(exceeds maxCRXBytes) = %v", err)
	}
	maxCRXBytes = origMaxCRX

	// 12. Size mismatch.
	serveManifestAnd(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader([]byte("short"))), nil), nil
	})
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "size mismatch") {
		t.Fatalf("DownloadCDM(size mismatch) = %v", err)
	}

	// 13. tmpCRX Close error.
	serveManifestAnd(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(goodCRX)), nil), nil
	})
	fileClose = func(*os.File) error { return errors.New("close err") }
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "closing cdm temp package") {
		t.Fatalf("DownloadCDM(close err) = %v", err)
	}
	fileClose = origClose

	// 14. SHA-512 mismatch (same length as goodCRX, flipped byte).
	wrongBytes := append([]byte(nil), goodCRX...)
	wrongBytes[len(wrongBytes)-1] ^= 0xff
	serveManifestAnd(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(wrongBytes)), nil), nil
	})
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "SHA-512 mismatch") {
		t.Fatalf("DownloadCDM(sha512 mismatch) = %v", err)
	}

	// 15. Signature verification failure (valid SHA-512 over non-CRX bytes).
	nonCRX := []byte("definitely-not-a-crx3-package-content")
	nonCRXSum := sha512.Sum512(nonCRX)
	nonCRXManifest := covManifestJSON(mozKey, cdmURL, hex.EncodeToString(nonCRXSum[:]), int64(len(nonCRX)))
	cdmHTTPTransport = covRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == cdmURL {
			return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(nonCRX)), nil), nil
		}
		return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(nonCRXManifest)), nil), nil
	})
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("DownloadCDM(sig fail) = %v", err)
	}

	// 16. Extract failure (valid SHA-512 + valid signature, but wrong file inside zip).
	otherZip := covBuildZip(t, "other.txt", []byte("nothing"))
	otherCRX := buildSignedCRX3ForTest(t, otherZip, priv, nil)
	otherSum := sha512.Sum512(otherCRX)
	otherManifest := covManifestJSON(mozKey, cdmURL, hex.EncodeToString(otherSum[:]), int64(len(otherCRX)))
	cdmHTTPTransport = covRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == cdmURL {
			return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(otherCRX)), nil), nil
		}
		return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(otherManifest)), nil), nil
	})
	if _, err := DownloadCDM(ctx, destPath); err == nil || !strings.Contains(err.Error(), "extracting cdm library") {
		t.Fatalf("DownloadCDM(extract fail) = %v", err)
	}

	// 17. Happy path (without progress callback, exercising default no-op report).
	serveManifestAnd(func(*http.Request) (*http.Response, error) {
		return covHTTPResponse(http.StatusOK, io.NopCloser(bytes.NewReader(goodCRX)), nil), nil
	})
	got, err := DownloadCDM(ctx, destPath)
	if err != nil || got != destPath {
		t.Fatalf("DownloadCDM(happy path) = (%q, %v), want (%q, nil)", got, err, destPath)
	}
}

func TestCovExtractCDMFromCRX3(t *testing.T) {
	origMaxCDM := maxCDMBytes
	origMinCDM := minCDMBytes
	t.Cleanup(func() {
		maxCDMBytes = origMaxCDM
		minCDMBytes = origMinCDM
	})

	// 1. Short / invalid magic.
	if _, err := extractCDMFromCRX3([]byte("short")); err == nil {
		t.Fatal("expected magic error")
	}

	// 2. Wrong CRX version.
	if _, err := extractCDMFromCRX3(covBuildCRX3Raw(2, []byte("h"), []byte("payload"))); err == nil {
		t.Fatal("expected version error")
	}

	// 3. Truncated header (hdrLen exceeds payload).
	var trunc bytes.Buffer
	trunc.WriteString("Cr24")
	_ = binary.Write(&trunc, binary.LittleEndian, uint32(3))
	_ = binary.Write(&trunc, binary.LittleEndian, uint32(100))
	trunc.WriteString("short")
	if _, err := extractCDMFromCRX3(trunc.Bytes()); err == nil {
		t.Fatal("expected truncated header error")
	}

	// 4. Invalid ZIP payload.
	if _, err := extractCDMFromCRX3(covBuildCRX3Raw(3, []byte("h"), []byte("not-a-zip"))); err == nil {
		t.Fatal("expected zip open error")
	}

	// 5. f.Open() error via unsupported compression method 99.
	badMethodZip := covBuildZipWithBadMethod(t, "libwidevinecdm.dylib", []byte("payload"))
	if _, err := extractCDMFromCRX3(covBuildCRX3Raw(3, []byte("h"), badMethodZip)); err == nil {
		t.Fatal("expected f.Open() error")
	}

	// 6. ReadAll error via corrupted CRC32.
	badCRCZip := covBuildZipWithBadCRC(t, "libwidevinecdm.dylib", []byte("payload-data"))
	if _, err := extractCDMFromCRX3(covBuildCRX3Raw(3, []byte("h"), badCRCZip)); err == nil {
		t.Fatal("expected checksum read error")
	}

	// 7. Exceeds maxCDMBytes.
	maxCDMBytes = 8
	bigZip := covBuildZip(t, "libwidevinecdm.so", bytes.Repeat([]byte("A"), 20))
	if _, err := extractCDMFromCRX3(covBuildCRX3Raw(3, []byte("h"), bigZip)); err == nil {
		t.Fatal("expected maxCDMBytes error")
	}
	maxCDMBytes = origMaxCDM

	// 8. Smaller than minCDMBytes.
	smallZip := covBuildZip(t, "libwidevinecdm.dylib", []byte("tiny"))
	if _, err := extractCDMFromCRX3(covBuildCRX3Raw(3, []byte("h"), smallZip)); err == nil {
		t.Fatal("expected small library error")
	}

	// 9. Library not found in archive.
	otherZip := covBuildZip(t, "README.txt", []byte("hello"))
	if _, err := extractCDMFromCRX3(covBuildCRX3Raw(3, []byte("h"), otherZip)); err == nil {
		t.Fatal("expected not-found error")
	}
}

func TestCovProtoAndProofVerification(t *testing.T) {
	// readProtoField: all wire types + error paths.
	if _, _, _, _, err := readProtoField(nil); err == nil {
		t.Fatal("expected malformed tag error on empty input")
	}
	if _, _, _, _, err := readProtoField([]byte{0x80}); err == nil {
		t.Fatal("expected malformed tag error on truncated varint")
	}

	// Wire type 0 (varint): valid and malformed.
	if fn, wt, _, rest, err := readProtoField([]byte{1 << 3, 42}); err != nil || fn != 1 || wt != 0 || len(rest) != 0 {
		t.Fatalf("readProtoField(varint) = (%d, %d, %d, %v)", fn, wt, len(rest), err)
	}
	if _, _, _, _, err := readProtoField([]byte{1 << 3, 0x80}); err == nil {
		t.Fatal("expected malformed varint error")
	}

	// Wire type 1 (64-bit): valid and truncated.
	if fn, wt, val, _, err := readProtoField([]byte{(2 << 3) | 1, 1, 2, 3, 4, 5, 6, 7, 8}); err != nil || fn != 2 || wt != 1 || len(val) != 8 {
		t.Fatalf("readProtoField(64-bit) = (%d, %d, %d, %v)", fn, wt, len(val), err)
	}
	if _, _, _, _, err := readProtoField([]byte{(2 << 3) | 1, 1, 2, 3}); err == nil {
		t.Fatal("expected truncated 64-bit error")
	}

	// Wire type 2 (length-delimited): truncated length varint and truncated body.
	if _, _, _, _, err := readProtoField([]byte{(3 << 3) | 2, 0x80}); err == nil {
		t.Fatal("expected truncated len varint error")
	}
	if _, _, _, _, err := readProtoField([]byte{(3 << 3) | 2, 10, 'a', 'b'}); err == nil {
		t.Fatal("expected truncated length-delimited body error")
	}

	// Wire type 5 (32-bit): valid and truncated.
	if fn, wt, val, _, err := readProtoField([]byte{(4 << 3) | 5, 1, 2, 3, 4}); err != nil || fn != 4 || wt != 5 || len(val) != 4 {
		t.Fatalf("readProtoField(32-bit) = (%d, %d, %d, %v)", fn, wt, len(val), err)
	}
	if _, _, _, _, err := readProtoField([]byte{(4 << 3) | 5, 1, 2}); err == nil {
		t.Fatal("expected truncated 32-bit error")
	}

	// Unsupported wire type 3.
	if _, _, _, _, err := readProtoField([]byte{(5 << 3) | 3}); err == nil {
		t.Fatal("expected unsupported wire type error")
	}

	// parseCRXProof malformed.
	if _, err := parseCRXProof([]byte{0x80}, true); err == nil {
		t.Fatal("expected parseCRXProof error")
	}

	// parseCRXSignedID malformed and wrong length.
	if _, err := parseCRXSignedID([]byte{0x80}); err == nil {
		t.Fatal("expected parseCRXSignedID proto error")
	}
	if _, err := parseCRXSignedID(appendProtoBytes(nil, 1, []byte{1, 2, 3})); err == nil {
		t.Fatal("expected parseCRXSignedID short ID error")
	}

	// verifyCRX3ProofSignature: invalid PKIX, mismatched key types, bad/good RSA & ECDSA.
	ecPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalPKIXPublicKey(&ecPriv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaDER, err := x509.MarshalPKIXPublicKey(&rsaPriv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("test-digest"))

	if err := verifyCRX3ProofSignature(digest[:], crxAsymmetricProof{publicKey: []byte("bad"), signature: []byte("s"), isECDSA: true}); err == nil {
		t.Fatal("expected ParsePKIXPublicKey error")
	}
	if err := verifyCRX3ProofSignature(digest[:], crxAsymmetricProof{publicKey: rsaDER, signature: []byte("s"), isECDSA: true}); err == nil {
		t.Fatal("expected ECDSA type mismatch error")
	}
	if err := verifyCRX3ProofSignature(digest[:], crxAsymmetricProof{publicKey: ecDER, signature: []byte("bad-ecdsa-sig"), isECDSA: true}); err == nil {
		t.Fatal("expected invalid ECDSA signature error")
	}
	if err := verifyCRX3ProofSignature(digest[:], crxAsymmetricProof{publicKey: ecDER, signature: []byte("s"), isECDSA: false}); err == nil {
		t.Fatal("expected RSA type mismatch error")
	}
	if err := verifyCRX3ProofSignature(digest[:], crxAsymmetricProof{publicKey: rsaDER, signature: []byte("bad-sig"), isECDSA: false}); err == nil {
		t.Fatal("expected invalid RSA sig error")
	}
	rsaSig, err := rsa.SignPKCS1v15(rand.Reader, rsaPriv, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyCRX3ProofSignature(digest[:], crxAsymmetricProof{publicKey: rsaDER, signature: rsaSig, isECDSA: false}); err != nil {
		t.Fatalf("verifyCRX3ProofSignature(valid RSA) = %v, want nil", err)
	}
}

func TestCovVerifyCRX3FileSignature(t *testing.T) {
	origStat := fileStat
	origCopyBuf := fileCopyBuffer
	t.Cleanup(func() {
		fileStat = origStat
		fileCopyBuffer = origCopyBuf
	})

	tmpDir := t.TempDir()
	writeTmp := func(name string, b []byte) string {
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. Missing file.
	if err := verifyCRX3FileSignature(filepath.Join(tmpDir, "missing.crx3"), nil); err == nil {
		t.Fatal("expected open error")
	}

	// 2. Stat error.
	emptyFile := writeTmp("empty.crx3", nil)
	fileStat = func(*os.File) (os.FileInfo, error) { return nil, errors.New("stat fail") }
	if err := verifyCRX3FileSignature(emptyFile, nil); err == nil {
		t.Fatal("expected stat error")
	}
	fileStat = origStat

	// 3. File too small (< 16 bytes).
	smallFile := writeTmp("small.crx3", []byte("Cr24short"))
	if err := verifyCRX3FileSignature(smallFile, nil); err == nil {
		t.Fatal("expected file too small error")
	}

	// 4. io.ReadFull(prefix) error via faked larger fileSize on empty file.
	fileStat = func(f *os.File) (os.FileInfo, error) {
		fi, err := f.Stat()
		return covFakeFileInfo{FileInfo: fi, size: 100}, err
	}
	if err := verifyCRX3FileSignature(emptyFile, nil); err == nil {
		t.Fatal("expected prefix ReadFull error")
	}
	fileStat = origStat

	// 5. Invalid magic.
	if err := verifyCRX3FileSignature(writeTmp("badmagic.crx3", bytes.Repeat([]byte("X"), 32)), nil); err == nil {
		t.Fatal("expected bad magic error")
	}

	// 6. Unsupported version.
	if err := verifyCRX3FileSignature(writeTmp("v2.crx3", covBuildCRX3Raw(2, []byte("hdr"), []byte("zipdata"))), nil); err == nil {
		t.Fatal("expected unsupported version error")
	}

	// 7. headerLen == 0 and headerLen > maxCRXHeaderBytes.
	if err := verifyCRX3FileSignature(writeTmp("h0.crx3", covBuildCRX3Raw(3, nil, []byte("zippayload1234"))), nil); err == nil {
		t.Fatal("expected headerLen == 0 error")
	}
	var hugeHdr bytes.Buffer
	hugeHdr.WriteString("Cr24")
	_ = binary.Write(&hugeHdr, binary.LittleEndian, uint32(3))
	_ = binary.Write(&hugeHdr, binary.LittleEndian, maxCRXHeaderBytes+1)
	hugeHdr.WriteString("payload1234")
	if err := verifyCRX3FileSignature(writeTmp("hhuge.crx3", hugeHdr.Bytes()), nil); err == nil {
		t.Fatal("expected headerLen > max error")
	}

	// 8. Truncated header (zipOffset >= fileSize).
	var truncHdr bytes.Buffer
	truncHdr.WriteString("Cr24")
	_ = binary.Write(&truncHdr, binary.LittleEndian, uint32(3))
	_ = binary.Write(&truncHdr, binary.LittleEndian, uint32(50))
	truncHdr.WriteString("12345678")
	if err := verifyCRX3FileSignature(writeTmp("htrunc.crx3", truncHdr.Bytes()), nil); err == nil {
		t.Fatal("expected truncated header error")
	}

	// 9. io.ReadFull(headerBytes) error via faked larger fileSize on 12-byte prefix.
	var prefixOnly bytes.Buffer
	prefixOnly.WriteString("Cr24")
	_ = binary.Write(&prefixOnly, binary.LittleEndian, uint32(3))
	_ = binary.Write(&prefixOnly, binary.LittleEndian, uint32(20))
	prefixPath := writeTmp("prefixonly.crx3", prefixOnly.Bytes())
	fileStat = func(f *os.File) (os.FileInfo, error) {
		fi, err := f.Stat()
		return covFakeFileInfo{FileInfo: fi, size: 100}, err
	}
	if err := verifyCRX3FileSignature(prefixPath, nil); err == nil {
		t.Fatal("expected headerBytes ReadFull error")
	}
	fileStat = origStat

	// 10. Malformed protobuf in headerBytes.
	if err := verifyCRX3FileSignature(writeTmp("badproto.crx3", covBuildCRX3Raw(3, []byte{0x80}, []byte("zipdata1234"))), nil); err == nil {
		t.Fatal("expected malformed header proto error")
	}

	// 11. Malformed RSA proof (field 2) and malformed ECDSA proof (field 3).
	badRSAHdr := appendProtoBytes(nil, 2, []byte{0x80})
	if err := verifyCRX3FileSignature(writeTmp("badrsa.crx3", covBuildCRX3Raw(3, badRSAHdr, []byte("zipdata1234"))), nil); err == nil {
		t.Fatal("expected malformed RSA proof error")
	}
	badECHdr := appendProtoBytes(nil, 3, []byte{0x80})
	if err := verifyCRX3FileSignature(writeTmp("badec.crx3", covBuildCRX3Raw(3, badECHdr, []byte("zipdata1234"))), nil); err == nil {
		t.Fatal("expected malformed ECDSA proof error")
	}

	// 12. Missing signed_header_data (field 10000 absent).
	noSignedHdr := []byte{1 << 3, 1}
	if err := verifyCRX3FileSignature(writeTmp("nosigned.crx3", covBuildCRX3Raw(3, noSignedHdr, []byte("zipdata1234"))), nil); err == nil {
		t.Fatal("expected missing signed_header_data error")
	}

	// 13. Invalid signed_header_data (short crx_id).
	badSignedHdr := appendProtoBytes(nil, 10000, appendProtoBytes(nil, 1, []byte{1, 2}))
	if err := verifyCRX3FileSignature(writeTmp("badsigned.crx3", covBuildCRX3Raw(3, badSignedHdr, []byte("zipdata1234"))), nil); err == nil {
		t.Fatal("expected invalid signed crx_id error")
	}

	// 14. Valid RSA-signed CRX3 with extra varint field (wt != 2), empty proof, and wrong-key proof.
	rsaPriv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	otherEC, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherDER, err := x509.MarshalPKIXPublicKey(&otherEC.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	var extra []byte
	extra = append(extra, 1<<3, 7)          // wt != 2 -> continue
	extra = appendProtoBytes(extra, 2, nil) // empty proof -> continue
	var wrongProof []byte
	wrongProof = appendProtoBytes(wrongProof, 1, otherDER)
	wrongProof = appendProtoBytes(wrongProof, 2, []byte("dummy-sig"))
	extra = appendProtoBytes(extra, 3, wrongProof) // keyDigest != crxID -> continue

	zipData := covBuildZip(t, "libwidevinecdm.dylib", covValidBinaryBytes(32))
	rsaCRX, rsaID := covBuildSignedRSACRX3(t, zipData, rsaPriv, extra)
	rsaPath := writeTmp("valid-rsa.crx3", rsaCRX)

	// 14a. fileCopyBuffer error on valid RSA file.
	fileCopyBuffer = func(io.Writer, io.Reader, []byte) (int64, error) {
		return 0, errors.New("copybuf fail")
	}
	if err := verifyCRX3FileSignature(rsaPath, rsaID[:]); err == nil {
		t.Fatal("expected CopyBuffer error")
	}
	fileCopyBuffer = origCopyBuf

	// 14b. Mismatched expectedCRXID.
	if err := verifyCRX3FileSignature(rsaPath, bytes.Repeat([]byte{0x99}, 16)); err == nil {
		t.Fatal("expected mismatched CRX3 ID error")
	}

	// 14c. Tampered payload (no proof matches digest).
	tamperedRSA := append([]byte(nil), rsaCRX...)
	tamperedRSA[len(tamperedRSA)-1] ^= 0xff
	if err := verifyCRX3FileSignature(writeTmp("tampered-rsa.crx3", tamperedRSA), rsaID[:]); err == nil {
		t.Fatal("expected no valid publisher proof error")
	}

	// 14d. Happy path RSA verification.
	if err := verifyCRX3FileSignature(rsaPath, rsaID[:]); err != nil {
		t.Fatalf("verifyCRX3FileSignature(valid RSA) = %v, want nil", err)
	}
}

func TestCovExtractLibraryFromCRXWithCheck(t *testing.T) {
	origStat := fileStat
	origCreateTemp := osCreateTemp
	origChmod := fileChmod
	origCopy := fileCopy
	origSync := fileSync
	origClose := fileClose
	origMaxCDM := maxCDMBytes
	t.Cleanup(func() {
		fileStat = origStat
		osCreateTemp = origCreateTemp
		fileChmod = origChmod
		fileCopy = origCopy
		fileSync = origSync
		fileClose = origClose
		maxCDMBytes = origMaxCDM
	})

	tmpDir := t.TempDir()
	writeTmp := func(name string, b []byte) string {
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	dest := filepath.Join(tmpDir, "out", "libwidevinecdm.dylib")

	// 1. Missing file.
	if err := extractLibraryFromCRXWithCheck(filepath.Join(tmpDir, "missing.crx3"), dest, 0, false); err == nil {
		t.Fatal("expected open error")
	}

	// 2. Stat error.
	emptyFile := writeTmp("empty.crx3", nil)
	fileStat = func(*os.File) (os.FileInfo, error) { return nil, errors.New("stat fail") }
	if err := extractLibraryFromCRXWithCheck(emptyFile, dest, 0, false); err == nil {
		t.Fatal("expected stat error")
	}
	fileStat = origStat

	// 3. File too small.
	if err := extractLibraryFromCRXWithCheck(writeTmp("tiny.crx3", []byte("Cr24")), dest, 0, false); err == nil {
		t.Fatal("expected file too small error")
	}

	// 4. io.ReadFull(headerPrefix) error.
	fileStat = func(f *os.File) (os.FileInfo, error) {
		fi, err := f.Stat()
		return covFakeFileInfo{FileInfo: fi, size: 100}, err
	}
	if err := extractLibraryFromCRXWithCheck(emptyFile, dest, 0, false); err == nil {
		t.Fatal("expected headerPrefix ReadFull error")
	}
	fileStat = origStat

	// 5. Invalid magic.
	if err := extractLibraryFromCRXWithCheck(writeTmp("badmagic.crx3", bytes.Repeat([]byte("Z"), 32)), dest, 0, false); err == nil {
		t.Fatal("expected magic error")
	}

	// 6. Wrong version.
	if err := extractLibraryFromCRXWithCheck(writeTmp("v2.crx3", covBuildCRX3Raw(2, []byte("h"), []byte("payload1234"))), dest, 0, false); err == nil {
		t.Fatal("expected version error")
	}

	// 7. zipOffset >= fileSize.
	var trunc bytes.Buffer
	trunc.WriteString("Cr24")
	_ = binary.Write(&trunc, binary.LittleEndian, uint32(3))
	_ = binary.Write(&trunc, binary.LittleEndian, uint32(50))
	trunc.WriteString("12345678")
	if err := extractLibraryFromCRXWithCheck(writeTmp("trunc.crx3", trunc.Bytes()), dest, 0, false); err == nil {
		t.Fatal("expected invalid header length error")
	}

	// 8. Invalid zip payload.
	if err := extractLibraryFromCRXWithCheck(writeTmp("badzip.crx3", covBuildCRX3Raw(3, []byte("h"), []byte("not-a-zip"))), dest, 0, false); err == nil {
		t.Fatal("expected zip reader error")
	}

	// 9. zf.Open() error via unsupported method 99.
	badMethodCRX := writeTmp("badmethod.crx3", covBuildCRX3Raw(3, []byte("h"), covBuildZipWithBadMethod(t, "libwidevinecdm.dylib", []byte("data"))))
	if err := extractLibraryFromCRXWithCheck(badMethodCRX, dest, 0, false); err == nil {
		t.Fatal("expected zf.Open error")
	}

	// 10. Valid CRX for testing destination/temp/file errors.
	validZip := covBuildZip(t, "libwidevinecdm.dylib", []byte("NOT-VALID-BINARY-MAGIC-12345"))
	validCRX := writeTmp("valid.crx3", covBuildCRX3Raw(3, []byte("h"), validZip))

	// 10a. os.MkdirAll error.
	blocker := writeTmp("blocker", []byte("x"))
	if err := extractLibraryFromCRXWithCheck(validCRX, filepath.Join(blocker, "libwidevinecdm.dylib"), 0, false); err == nil {
		t.Fatal("expected MkdirAll error")
	}

	// 10b. CreateTemp error.
	osCreateTemp = func(string, string) (*os.File, error) { return nil, errors.New("tmp fail") }
	if err := extractLibraryFromCRXWithCheck(validCRX, dest, 0, false); err == nil {
		t.Fatal("expected CreateTemp error")
	}
	osCreateTemp = origCreateTemp

	// 10c. Chmod error (also covers defer cleanup).
	fileChmod = func(*os.File, os.FileMode) error { return errors.New("chmod fail") }
	if err := extractLibraryFromCRXWithCheck(validCRX, dest, 0, false); err == nil {
		t.Fatal("expected Chmod error")
	}
	fileChmod = origChmod

	// 10d. io.Copy error via corrupted CRC32 zip entry.
	badCRCCRX := writeTmp("badcrc.crx3", covBuildCRX3Raw(3, []byte("h"), covBuildZipWithBadCRC(t, "libwidevinecdm.dylib", []byte("checksum-payload"))))
	if err := extractLibraryFromCRXWithCheck(badCRCCRX, dest, 0, false); err == nil {
		t.Fatal("expected checksum copy error")
	}

	// 10e. Exceeds maxCDMBytes.
	maxCDMBytes = 5
	if err := extractLibraryFromCRXWithCheck(validCRX, dest, 0, false); err == nil {
		t.Fatal("expected maxCDMBytes error")
	}
	maxCDMBytes = origMaxCDM

	// 10f. Smaller than minBytes.
	if err := extractLibraryFromCRXWithCheck(validCRX, dest, 1000, false); err == nil {
		t.Fatal("expected minBytes error")
	}

	// 10g. Sync error.
	fileSync = func(*os.File) error { return errors.New("sync fail") }
	if err := extractLibraryFromCRXWithCheck(validCRX, dest, 0, false); err == nil {
		t.Fatal("expected Sync error")
	}
	fileSync = origSync

	// 10h. Close error.
	fileClose = func(*os.File) error { return errors.New("close fail") }
	if err := extractLibraryFromCRXWithCheck(validCRX, dest, 0, false); err == nil {
		t.Fatal("expected Close error")
	}
	fileClose = origClose

	// 10i. Invalid binary magic with checkMagic = true.
	if err := extractLibraryFromCRXWithCheck(validCRX, dest, 0, true); err == nil || !strings.Contains(err.Error(), "binary header") {
		t.Fatalf("expected invalid binary header error, got %v", err)
	}

	// 10j. Rename error (dest is an existing non-empty directory).
	destDir := filepath.Join(tmpDir, "libwidevinecdm.dylib")
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destDir, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := extractLibraryFromCRXWithCheck(validCRX, destDir, 0, false); err == nil {
		t.Fatal("expected Rename error")
	}

	// 11. Target library not found in zip.
	otherCRX := writeTmp("other.crx3", covBuildCRX3Raw(3, []byte("h"), covBuildZip(t, "other.txt", []byte("hi"))))
	if err := extractLibraryFromCRXWithCheck(otherCRX, dest, 0, false); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not-found error, got %v", err)
	}
}
