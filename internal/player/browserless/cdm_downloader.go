//go:build linux || darwin || windows

package browserless

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

var (
	maxManifestBytes  = 1 << 20            // 1 MiB
	maxCRXHeaderBytes = uint32(1 << 20)    // 1 MiB
	maxCRXBytes       = int64(64 << 20)    // 64 MiB
	maxCDMBytes       = int64(64 << 20)    // 64 MiB
	minCDMBytes       = int64(1024 * 1024) // 1 MiB

	cdmGOOS          = runtime.GOOS
	cdmGOARCH        = runtime.GOARCH
	cdmHTTPTransport http.RoundTripper

	osCreateTemp   = os.CreateTemp
	fileStat       = func(f *os.File) (os.FileInfo, error) { return f.Stat() }
	fileChmod      = func(f *os.File, mode os.FileMode) error { return f.Chmod(mode) }
	fileSync       = func(f *os.File) error { return f.Sync() }
	fileClose      = func(f *os.File) error { return f.Close() }
	fileCopy       = io.Copy
	fileCopyBuffer = io.CopyBuffer
)

// widevineCRXID is the decoded 16-byte Chrome extension ID for Widevine CDM
// ("oimompecagnajdejgnnjijobebaeigek").
var widevineCRXID = [16]byte{
	0xe8, 0xce, 0xcf, 0x42, 0x06, 0xd0, 0x93, 0x49,
	0x6d, 0xd9, 0x89, 0xe1, 0x41, 0x04, 0x86, 0x4a,
}

var widevineManifestURLs = []string{
	"https://raw.githubusercontent.com/mozilla-firefox/firefox/refs/heads/main/toolkit/content/gmp-sources/widevinecdm.json",
	"https://hg.mozilla.org/mozilla-central/raw-file/tip/toolkit/content/gmp-sources/widevinecdm.json",
}

type cdmPackageSpec struct {
	url      string
	sha512   string
	fileSize int64
}

// Hardcoded fallback Google CDN URLs (Widevine 4.10.3112.0) for each supported OS and architecture
// in case Mozilla's repository is unreachable or rate-limited.
var fallbackCDNs = map[string]cdmPackageSpec{
	"darwin_arm64": {
		url:      "https://edgedl.me.gvt1.com/edgedl/release2/chrome_component/ac7kldzznoqpelvhlm22cvg6iw7q_4.10.3112.0/oimompecagnajdejgnnjijobebaeigek_4.10.3112.0_mac_arm64_acwuvzzk4g3lgkvyjjsbyjwqnxoq.crx3",
		sha512:   "6f319883d2eeaabc8df1c0d682eb2b165f6bdadc22f8c5dbe5f4d5a6b22e35a4f7976eb94c4b31d2a0ab899fcb32123d15893b47138c0ddd33a395b04da05914",
		fileSize: 20423379,
	},
	"darwin_amd64": {
		url:      "https://edgedl.me.gvt1.com/edgedl/release2/chrome_component/acvkbk6uzwaavliybbd7ayuuab5a_4.10.3112.0/oimompecagnajdejgnnjijobebaeigek_4.10.3112.0_mac64_adtfufbhdjipnvjmwyq2z6yuhyaa.crx3",
		sha512:   "b16a01aed3b19ab648efc477d1c712454a39a2b5226d09a1e166e8cba4def6d6eeed5107cd80c577a4f79dec43cce6b4cd45bcc48ce026cf0f82b14b3d32ecca",
		fileSize: 22867646,
	},
	"windows_amd64": {
		url:      "https://edgedl.me.gvt1.com/edgedl/release2/chrome_component/acomjnhpjyodpde7g3m33u5nkqoa_4.10.3112.0/oimompecagnajdejgnnjijobebaeigek_4.10.3112.0_win64_a5xadnsxzavp7cn4ay5kc6gq6u.crx3",
		sha512:   "ae8624becb7619dd9602f416203c54096ae0e23c4c2574c8069e633f9682b0b9bf5bbb95e94fca6610b9581746d5ed648fd41c47d762b174bd5d632937df6689",
		fileSize: 22976546,
	},
	"linux_amd64": {
		url:      "https://edgedl.me.gvt1.com/edgedl/release2/chrome_component/acqexsh26ysyu3zxeotqtsp63idq_4.10.3112.0/oimompecagnajdejgnnjijobebaeigek_4.10.3112.0_linux64_ad7kyx4q7wx7xknykmkbonbbmnwq.crx3",
		sha512:   "4bc44f7e2010ff1dec995ab496702467ec02f45db2f4d977822be89e40043ee0dd75f3d777539ecf243617029bbe5b41a1171d293b2fa615ffeacf5cd7112f29",
		fileSize: 21970001,
	},
}

var mozillaPlatformKeys = map[string]string{
	"darwin_arm64":  "Darwin_aarch64-gcc3",
	"darwin_amd64":  "Darwin_x86_64-gcc3-u-i386-x86_64",
	"linux_amd64":   "Linux_x86_64-gcc3",
	"windows_amd64": "WINNT_x86_64-msvc",
}

func isAllowedHTTPSHost(rawURL string, allowedHosts ...string) bool {
	if rawURL == "" || strings.ContainsAny(rawURL, "\r\n\x00") {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return slices.Contains(allowedHosts, host)
}

func isAllowedCDMHost(rawURL string) bool {
	return isAllowedHTTPSHost(rawURL, "edgedl.me.gvt1.com", "www.google.com", "dl.google.com")
}

func isAllowedManifestHost(rawURL string) bool {
	return isAllowedHTTPSHost(rawURL, "raw.githubusercontent.com", "objects.githubusercontent.com", "hg.mozilla.org")
}

func parseSHA512Hex(s string) ([]byte, bool) {
	if len(s) != 128 {
		return nil, false
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 64 {
		return nil, false
	}
	return b, true
}

func isValidSHA512Hex(s string) bool {
	_, ok := parseSHA512Hex(s)
	return ok
}

// CanDownloadCDM reports whether the current OS and architecture have a known Widevine package.
func CanDownloadCDM() bool {
	key := fmt.Sprintf("%s_%s", cdmGOOS, cdmGOARCH)
	_, ok := fallbackCDNs[key]
	return ok
}

// Available reports whether the browserless engine can be used on this system.
func Available() bool {
	return FindCDM() != "" || CanDownloadCDM()
}

// resolveDownloadSpec resolves the official Google CDN download URL and SHA-512 hash for the current platform.
func resolveDownloadSpec(ctx context.Context) (cdmPackageSpec, error) {
	platformKey := fmt.Sprintf("%s_%s", cdmGOOS, cdmGOARCH)
	fallbackSpec, supported := fallbackCDNs[platformKey]
	if !supported {
		return cdmPackageSpec{}, fmt.Errorf("widevine cdm download not supported for %s/%s", cdmGOOS, cdmGOARCH)
	}

	mozKey, hasMozKey := mozillaPlatformKeys[platformKey]
	if !hasMozKey {
		return fallbackSpec, nil
	}

	client := &http.Client{
		Timeout:   8 * time.Second,
		Transport: cdmHTTPTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects fetching widevine manifest")
			}
			if !isAllowedManifestHost(req.URL.String()) {
				return fmt.Errorf("disallowed redirect target fetching widevine manifest: %s", req.URL.Hostname())
			}
			return nil
		},
	}
	for _, mURL := range widevineManifestURLs {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, mURL, nil)
		if err != nil {
			continue
		}
		resp, err := client.Do(req)
		if err != nil || resp.StatusCode != http.StatusOK {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, int64(maxManifestBytes)+1))
		_ = resp.Body.Close()
		if readErr != nil || len(body) > maxManifestBytes {
			continue
		}

		var manifest struct {
			HashFunction string `json:"hashFunction"`
			Vendors      struct {
				GMPWidevine struct {
					Platforms map[string]struct {
						FileURL   string `json:"fileUrl"`
						HashValue string `json:"hashValue"`
						FileSize  int64  `json:"filesize"`
					} `json:"platforms"`
				} `json:"gmp-widevinecdm"`
			} `json:"vendors"`
		}
		if err := json.Unmarshal(body, &manifest); err == nil {
			if p, ok := manifest.Vendors.GMPWidevine.Platforms[mozKey]; ok &&
				p.FileURL != "" &&
				isAllowedCDMHost(p.FileURL) &&
				strings.EqualFold(manifest.HashFunction, "sha512") &&
				isValidSHA512Hex(p.HashValue) &&
				p.FileSize >= 0 && p.FileSize <= maxCRXBytes {
				return cdmPackageSpec{
					url:      p.FileURL,
					sha512:   p.HashValue,
					fileSize: p.FileSize,
				}, nil
			}
		}
	}

	return fallbackSpec, nil
}

// DownloadCDM downloads the official Google Widevine CRX3 package, verifies its
// SHA-512 digest and CRX3 signature, and extracts only the standalone shared
// library into destPath.
func DownloadCDM(ctx context.Context, destPath string, progress ...func(string)) (string, error) {
	if !isSafeAbsCDMPath(destPath) {
		return "", errors.New("invalid destination path for Widevine CDM")
	}

	var report func(string)
	if len(progress) > 0 && progress[0] != nil {
		report = progress[0]
	} else {
		report = func(string) {}
	}

	report("Resolving latest Widevine CDM manifest...")
	spec, err := resolveDownloadSpec(ctx)
	if err != nil {
		return "", err
	}
	wantDigest, ok := parseSHA512Hex(spec.sha512)
	if !ok {
		return "", errors.New("missing or malformed expected widevine CRX3 SHA-512 digest")
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0750); err != nil {
		return "", fmt.Errorf("creating cdm directory: %w", err)
	}

	if spec.fileSize > 0 {
		report(fmt.Sprintf("Downloading Widevine CDM (~%.0f MB)...", float64(spec.fileSize)/(1024*1024)))
	} else {
		report("Downloading Widevine CDM (~21 MB)...")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.url, nil)
	if err != nil {
		return "", err
	}

	client := &http.Client{
		Timeout:   60 * time.Second,
		Transport: cdmHTTPTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects downloading widevine cdm")
			}
			if !isAllowedCDMHost(req.URL.String()) {
				return fmt.Errorf("disallowed redirect target downloading widevine cdm: %s", req.URL.Hostname())
			}
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("downloading widevine cdm: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("downloading widevine cdm failed (HTTP %d)", resp.StatusCode)
	}

	tmpCRX, err := osCreateTemp(filepath.Dir(destPath), "widevine-*.crx3")
	if err != nil {
		return "", fmt.Errorf("creating temp file for cdm download: %w", err)
	}
	tmpCRXPath := tmpCRX.Name()
	defer func() {
		_ = tmpCRX.Close()
		_ = os.Remove(tmpCRXPath)
	}()

	hasher := sha512.New()
	written, err := fileCopy(io.MultiWriter(tmpCRX, hasher), io.LimitReader(resp.Body, maxCRXBytes+1))
	if err != nil {
		return "", fmt.Errorf("reading cdm package: %w", err)
	}
	if written > maxCRXBytes {
		return "", fmt.Errorf("downloaded CRX3 exceeds %d bytes limit", maxCRXBytes)
	}
	if spec.fileSize > 0 && written != spec.fileSize {
		return "", fmt.Errorf("downloaded CRX3 size mismatch: got %d, want %d", written, spec.fileSize)
	}
	if err := fileClose(tmpCRX); err != nil {
		return "", fmt.Errorf("closing cdm temp package: %w", err)
	}

	gotDigest := hasher.Sum(nil)
	if subtle.ConstantTimeCompare(gotDigest, wantDigest) != 1 {
		return "", fmt.Errorf("widevine CRX3 SHA-512 mismatch: got %x, want %s", gotDigest, spec.sha512)
	}
	if err := verifyCRX3FileSignature(tmpCRXPath, widevineCRXID[:]); err != nil {
		return "", fmt.Errorf("verifying CRX3 package signature: %w", err)
	}

	report(fmt.Sprintf("Extracting %s...", filepath.Base(destPath)))
	if err := extractLibraryFromCRXWithCheck(tmpCRXPath, destPath, minCDMBytes, true); err != nil {
		return "", fmt.Errorf("extracting cdm library: %w", err)
	}

	return destPath, nil
}

// extractCDMFromCRX3 strips the CRX3 header and extracts the Widevine CDM shared
// library from the embedded ZIP archive in memory.
func extractCDMFromCRX3(crx []byte) ([]byte, error) {
	if len(crx) < 12 || string(crx[:4]) != "Cr24" {
		return nil, errors.New("invalid CRX3 magic header")
	}
	version := binary.LittleEndian.Uint32(crx[4:8])
	if version != 3 {
		return nil, fmt.Errorf("unsupported CRX version %d (want 3)", version)
	}
	hdrLen := binary.LittleEndian.Uint32(crx[8:12])
	zipStart := int64(12) + int64(hdrLen)
	if zipStart >= int64(len(crx)) {
		return nil, errors.New("truncated CRX3 header")
	}

	zipPayload := crx[zipStart:]
	zr, err := zip.NewReader(bytes.NewReader(zipPayload), int64(len(zipPayload)))
	if err != nil {
		return nil, fmt.Errorf("opening CRX3 zip payload: %w", err)
	}

	for _, f := range zr.File {
		base := filepath.Base(f.Name)
		if base == "libwidevinecdm.so" || base == "libwidevinecdm.dylib" || base == "widevinecdm.dll" {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			data, readErr := io.ReadAll(io.LimitReader(rc, maxCDMBytes+1))
			_ = rc.Close()
			if readErr != nil {
				return nil, readErr
			}
			if int64(len(data)) > maxCDMBytes {
				return nil, fmt.Errorf("extracted %s exceeds %d bytes limit", base, maxCDMBytes)
			}
			if int64(len(data)) < minCDMBytes {
				return nil, fmt.Errorf("extracted %s is unexpectedly small (%d bytes)", base, len(data))
			}
			return data, nil
		}
	}
	return nil, errors.New("widevine cdm library not found inside CRX3 archive")
}

type crxAsymmetricProof struct {
	publicKey []byte
	signature []byte
	isECDSA   bool
}

func readProtoField(b []byte) (fieldNum uint64, wireType uint8, valBytes []byte, rest []byte, err error) {
	tag, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, 0, nil, nil, errors.New("malformed protobuf tag")
	}
	b = b[n:]
	fieldNum = tag >> 3
	wireType = uint8(tag & 0x07) //nolint:gosec // G115: masked to 3 bits
	switch wireType {
	case 0: // varint
		_, vn := binary.Uvarint(b)
		if vn <= 0 {
			return 0, 0, nil, nil, errors.New("malformed protobuf varint")
		}
		return fieldNum, wireType, nil, b[vn:], nil
	case 1: // 64-bit
		if len(b) < 8 {
			return 0, 0, nil, nil, errors.New("truncated 64-bit protobuf field")
		}
		return fieldNum, wireType, b[:8], b[8:], nil
	case 2: // length-delimited
		sz, ln := binary.Uvarint(b)
		if ln <= 0 || ln > len(b) {
			return 0, 0, nil, nil, errors.New("truncated length-delimited protobuf field")
		}
		b = b[ln:]
		if sz > uint64(len(b)) { //nolint:gosec // G115: len(b) >= 0 on slice
			return 0, 0, nil, nil, errors.New("truncated length-delimited protobuf field")
		}
		end := int(sz) //nolint:gosec // G115: bounded <= len(b)
		return fieldNum, wireType, b[:end], b[end:], nil
	case 5: // 32-bit
		if len(b) < 4 {
			return 0, 0, nil, nil, errors.New("truncated 32-bit protobuf field")
		}
		return fieldNum, wireType, b[:4], b[4:], nil
	default:
		return 0, 0, nil, nil, fmt.Errorf("unsupported protobuf wire type %d", wireType)
	}
}

func parseCRXProof(msg []byte, isECDSA bool) (crxAsymmetricProof, error) {
	proof := crxAsymmetricProof{isECDSA: isECDSA}
	for len(msg) > 0 {
		num, wt, val, rest, err := readProtoField(msg)
		if err != nil {
			return proof, err
		}
		msg = rest
		if wt == 2 {
			switch num {
			case 1:
				proof.publicKey = val
			case 2:
				proof.signature = val
			}
		}
	}
	return proof, nil
}

func parseCRXSignedID(signedHeaderData []byte) ([]byte, error) {
	var crxID []byte
	msg := signedHeaderData
	for len(msg) > 0 {
		num, wt, val, rest, err := readProtoField(msg)
		if err != nil {
			return nil, err
		}
		msg = rest
		if num == 1 && wt == 2 {
			crxID = val
		}
	}
	if len(crxID) != 16 {
		return nil, fmt.Errorf("invalid CRX3 signed crx_id length: %d", len(crxID))
	}
	return crxID, nil
}

func verifyCRX3ProofSignature(digest []byte, proof crxAsymmetricProof) error {
	pubAny, err := x509.ParsePKIXPublicKey(proof.publicKey)
	if err != nil {
		return err
	}
	if proof.isECDSA {
		ecPub, ok := pubAny.(*ecdsa.PublicKey)
		if !ok {
			return errors.New("expected ECDSA public key")
		}
		if !ecdsa.VerifyASN1(ecPub, digest, proof.signature) {
			return errors.New("invalid ECDSA signature")
		}
		return nil
	}
	rsaPub, ok := pubAny.(*rsa.PublicKey)
	if !ok {
		return errors.New("expected RSA public key")
	}
	return rsa.VerifyPKCS1v15(rsaPub, crypto.SHA256, digest, proof.signature)
}

func verifyCRX3FileSignature(crxPath string, expectedCRXID []byte) error {
	f, err := os.Open(crxPath) //nolint:gosec // G304: verified temp file in user cache dir
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	stat, err := fileStat(f)
	if err != nil {
		return err
	}
	fileSize := stat.Size()
	if fileSize < 16 {
		return errors.New("crx file too small")
	}

	var prefix [12]byte
	if _, err := io.ReadFull(f, prefix[:]); err != nil {
		return err
	}
	if string(prefix[0:4]) != "Cr24" {
		return errors.New("invalid crx format: missing Cr24 magic")
	}
	if ver := binary.LittleEndian.Uint32(prefix[4:8]); ver != 3 {
		return fmt.Errorf("unsupported crx version: %d", ver)
	}
	headerLen := binary.LittleEndian.Uint32(prefix[8:12])
	if headerLen == 0 || headerLen > maxCRXHeaderBytes {
		return fmt.Errorf("invalid crx header length: %d", headerLen)
	}
	zipOffset := int64(12) + int64(headerLen)
	if zipOffset >= fileSize {
		return errors.New("truncated crx3 header")
	}

	headerBytes := make([]byte, headerLen)
	if _, err := io.ReadFull(f, headerBytes); err != nil {
		return err
	}

	var proofs []crxAsymmetricProof
	var signedHeaderData []byte
	msg := headerBytes
	for len(msg) > 0 {
		num, wt, val, rest, err := readProtoField(msg)
		if err != nil {
			return fmt.Errorf("parsing CRX3 header: %w", err)
		}
		msg = rest
		if wt != 2 {
			continue
		}
		switch num {
		case 2:
			proof, perr := parseCRXProof(val, false)
			if perr != nil {
				return perr
			}
			proofs = append(proofs, proof)
		case 3:
			proof, perr := parseCRXProof(val, true)
			if perr != nil {
				return perr
			}
			proofs = append(proofs, proof)
		case 10000:
			signedHeaderData = val
		}
	}
	if len(signedHeaderData) == 0 {
		return errors.New("CRX3 header missing signed_header_data")
	}
	crxID, err := parseCRXSignedID(signedHeaderData)
	if err != nil {
		return err
	}
	if len(expectedCRXID) > 0 && !bytes.Equal(crxID, expectedCRXID) {
		return fmt.Errorf("unexpected CRX3 ID %x", crxID)
	}

	// CRX3 signed preimage: "CRX3 SignedData\x00" + LE32(len(signedHeaderData)) + signedHeaderData + ZIP payload
	h := sha256.New()
	_, _ = h.Write([]byte("CRX3 SignedData\x00"))
	var lenLE [4]byte
	binary.LittleEndian.PutUint32(lenLE[:], uint32(len(signedHeaderData))) //nolint:gosec // G115: bounded <= maxCRXHeaderBytes
	_, _ = h.Write(lenLE[:])
	_, _ = h.Write(signedHeaderData)
	zipSize := fileSize - zipOffset
	if _, err := fileCopyBuffer(h, io.NewSectionReader(f, zipOffset, zipSize), make([]byte, 32<<10)); err != nil {
		return err
	}
	digest := h.Sum(nil)

	for _, proof := range proofs {
		if len(proof.publicKey) == 0 || len(proof.signature) == 0 {
			continue
		}
		keyDigest := sha256.Sum256(proof.publicKey)
		if !bytes.Equal(keyDigest[:16], crxID) {
			continue
		}
		if verifyCRX3ProofSignature(digest, proof) == nil {
			return nil
		}
	}
	return errors.New("no valid CRX3 publisher proof matched crx_id")
}

// extractLibraryFromCRX reads a Chromium CRX3 package, locates the ZIP archive
// after the header, and extracts the target library.
func extractLibraryFromCRX(crxPath, destPath string) error {
	return extractLibraryFromCRXWithCheck(crxPath, destPath, 0, false)
}

func extractLibraryFromCRXWithCheck(crxPath, destPath string, minBytes int64, checkMagic bool) error {
	f, err := os.Open(crxPath) //nolint:gosec // crxPath is created in user cache directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	stat, err := fileStat(f)
	if err != nil {
		return err
	}
	fileSize := stat.Size()
	if fileSize < 16 {
		return errors.New("crx file too small")
	}

	headerPrefix := make([]byte, 12)
	if _, err := io.ReadFull(f, headerPrefix); err != nil {
		return err
	}

	if string(headerPrefix[0:4]) != "Cr24" {
		return errors.New("invalid crx format: missing Cr24 magic")
	}

	version := binary.LittleEndian.Uint32(headerPrefix[4:8])
	if version != 3 {
		return fmt.Errorf("unsupported crx version: %d", version)
	}

	headerLen := binary.LittleEndian.Uint32(headerPrefix[8:12])
	if headerLen > maxCRXHeaderBytes {
		return fmt.Errorf("invalid crx header length: %d", headerLen)
	}
	zipOffset := int64(12) + int64(headerLen)
	if zipOffset >= fileSize {
		return errors.New("invalid crx header length")
	}

	zipSize := fileSize - zipOffset
	zipReader, err := zip.NewReader(io.NewSectionReader(f, zipOffset, zipSize), zipSize)
	if err != nil {
		return fmt.Errorf("reading crx zip content: %w", err)
	}

	targetName := filepath.Base(destPath)
	for _, zf := range zipReader.File {
		if filepath.Base(zf.Name) == targetName {
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			defer func() { _ = rc.Close() }()

			if err := os.MkdirAll(filepath.Dir(destPath), 0750); err != nil {
				return err
			}

			out, err := osCreateTemp(filepath.Dir(destPath), targetName+".tmp-*")
			if err != nil {
				return err
			}
			tmpDest := out.Name()
			cleanup := true
			defer func() {
				if cleanup {
					_ = out.Close()
					_ = os.Remove(tmpDest)
				}
			}()

			if err := fileChmod(out, 0700); err != nil {
				return err
			}

			// Bounded to 64 MiB to guard against decompression bombs
			limited := io.LimitReader(rc, maxCDMBytes+1)
			written, err := fileCopy(out, limited) //nolint:gosec
			if err != nil {
				return err
			}
			if written > maxCDMBytes {
				return fmt.Errorf("extracted %s exceeds %d bytes limit", targetName, maxCDMBytes)
			}
			if minBytes > 0 && written < minBytes {
				return fmt.Errorf("extracted %s is unexpectedly small (%d bytes)", targetName, written)
			}
			if err := fileSync(out); err != nil {
				return err
			}
			if err := fileClose(out); err != nil {
				return err
			}
			if checkMagic && !verifyCDMBinaryMagic(tmpDest) {
				return fmt.Errorf("extracted %s has invalid executable binary header", targetName)
			}
			if err := os.Rename(tmpDest, destPath); err != nil {
				return err
			}
			cleanup = false
			return nil
		}
	}

	return fmt.Errorf("%s not found in downloaded package", targetName)
}
