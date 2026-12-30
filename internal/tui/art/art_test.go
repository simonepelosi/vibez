package art

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	urlpkg "net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestRenderHalfBlocks_DimensionsAndContent(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			//nolint:gosec // x,y ∈ [0,16) so x*16 ∈ [0,240] — fits in uint8.
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(x * 16), G: uint8(y * 16), B: 128, A: 255})
		}
	}

	const cols, rows = 12, 6
	lines := RenderHalfBlocks(img, Size{Width: cols, Height: rows})
	if len(lines) != rows {
		t.Fatalf("got %d lines, want %d", len(lines), rows)
	}
	for i, ln := range lines {
		if w := lipgloss.Width(ln); w != cols {
			t.Errorf("line %d visual width = %d, want %d", i, w, cols)
		}
		// Stripped of colour, each line is exactly `cols` half-block runes.
		if stripped := ansi.Strip(ln); stripped != strings.Repeat(upperHalfBlock, cols) {
			t.Errorf("line %d stripped = %q, want %d half-blocks", i, stripped, cols)
		}
	}
}

// TestRenderHalfBlocks_TopBottomColors checks that the top pixel drives the
// foreground and the bottom pixel drives the background: a cover split red
// (top) over blue (bottom) should emit both colours in the single rendered row.
func TestRenderHalfBlocks_TopBottomColors(t *testing.T) {
	// 2px tall: row 0 red, row 1 blue → one output row.
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	for x := range 2 {
		img.SetNRGBA(x, 0, color.NRGBA{R: 255, A: 255})
		img.SetNRGBA(x, 1, color.NRGBA{B: 255, A: 255})
	}

	lines := RenderHalfBlocks(img, Size{Width: 2, Height: 1})
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1", len(lines))
	}
	// Foreground (top) red = 38;2;255;0;0, background (bottom) blue = 48;2;0;0;255.
	if !strings.Contains(lines[0], "38;2;255;0;0") {
		t.Errorf("expected red foreground in %q", lines[0])
	}
	if !strings.Contains(lines[0], "48;2;0;0;255") {
		t.Errorf("expected blue background in %q", lines[0])
	}
}

// TestRenderHalfBlocks_AreaAveragesPixels checks that downscaling averages all
// source pixels mapped to a cell rather than picking a single nearest pixel:
// a half-red/half-black region must come out mid-red, not pure red or black.
func TestRenderHalfBlocks_AreaAveragesPixels(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 4))
	// Top 2×2 region: red/black checkerboard → average R = 510/4 = 127.
	img.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})
	img.SetNRGBA(1, 0, color.NRGBA{A: 255})
	img.SetNRGBA(0, 1, color.NRGBA{A: 255})
	img.SetNRGBA(1, 1, color.NRGBA{R: 255, A: 255})
	// Bottom 2×2 region: solid blue.
	for x := range 2 {
		img.SetNRGBA(x, 2, color.NRGBA{B: 255, A: 255})
		img.SetNRGBA(x, 3, color.NRGBA{B: 255, A: 255})
	}

	lines := RenderHalfBlocks(img, Size{Width: 1, Height: 1})
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1", len(lines))
	}
	if !strings.Contains(lines[0], "38;2;127;0;0") {
		t.Errorf("expected averaged foreground 38;2;127;0;0 in %q", lines[0])
	}
	if strings.Contains(lines[0], "38;2;255;0;0") {
		t.Errorf("foreground is a single source pixel, not an average: %q", lines[0])
	}
	if !strings.Contains(lines[0], "48;2;0;0;255") {
		t.Errorf("expected solid blue background in %q", lines[0])
	}
}

func TestRenderHalfBlocks_RejectsNonPositiveSize(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	cases := []Size{{Width: 0, Height: 1}, {Width: 1, Height: 0}, {Width: -1, Height: 1}, {Width: 1, Height: -1}}
	for _, tc := range cases {
		if got := RenderHalfBlocks(img, tc); len(got) != 0 {
			t.Fatalf("RenderHalfBlocks(%+v) returned %d lines, want 0", tc, len(got))
		}
	}
	if got := RenderHalfBlocks(nil, Size{Width: 1, Height: 1}); len(got) != 0 {
		t.Fatalf("RenderHalfBlocks(nil) returned %d lines, want 0", len(got))
	}
}

func TestDecode_SupportsPNGAndJPEG(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 90, G: 80, B: 70, A: 255})

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if decoded, err := Decode(&pngBuf); err != nil || decoded.Bounds().Dx() != 1 {
		t.Fatalf("Decode(PNG) = %v, %v; want image, nil", decoded, err)
	}

	var jpegBuf bytes.Buffer
	if err := jpeg.Encode(&jpegBuf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	if decoded, err := Decode(&jpegBuf); err != nil || decoded.Bounds().Dy() != 1 {
		t.Fatalf("Decode(JPEG) = %v, %v; want image, nil", decoded, err)
	}
}

func TestDecode_RejectsUnsupportedBytes(t *testing.T) {
	if _, err := Decode(strings.NewReader("not an image")); err == nil {
		t.Fatal("Decode(invalid) error = nil, want error")
	}
}

func TestFetchAndDecode_SupportsPNGDataURL(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 12, G: 34, B: 56, A: 255})

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	url := "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())

	decoded, err := FetchAndDecode(t.Context(), nil, url, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Bounds().Dx() != 1 || decoded.Bounds().Dy() != 1 {
		t.Fatalf("decoded bounds = %v, want 1x1", decoded.Bounds())
	}
}

func TestDecodeBounded_RejectsOverByteCap(t *testing.T) {
	if _, err := decodeBounded(strings.NewReader("abcdef"), 5); err == nil || !strings.Contains(err.Error(), "exceeds max bytes") {
		t.Fatalf("decodeBounded(over cap) error = %v, want exceeds max bytes", err)
	}
}

func TestDecodeBounded_RejectsOversizedDimensions(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, MaxArtworkWidth+1, 1))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeBounded(bytes.NewReader(buf.Bytes()), int64(buf.Len())); err == nil || !strings.Contains(err.Error(), "exceed max") {
		t.Fatalf("decodeBounded(oversized) error = %v, want exceed max", err)
	}
}

func TestIsUnsafeIP(t *testing.T) {
	unsafe := []string{
		"127.0.0.1", "::1", "169.254.169.254", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"fc00::1", "fe80::1", "0.0.0.0", "0.1.2.3", "100.64.0.1", "198.18.0.1", "255.255.255.255",
	}
	for _, s := range unsafe {
		if !isUnsafeIP(net.ParseIP(s)) {
			t.Errorf("isUnsafeIP(%s) = false, want true", s)
		}
	}
	if isUnsafeIP(net.ParseIP("93.184.216.34")) {
		t.Error("isUnsafeIP(93.184.216.34) = true, want false")
	}
}

func TestFetchAndDecode_RejectsPlaintextHTTPWhenStrict(t *testing.T) {
	c := NewSafeHTTPClient(time.Second)
	if _, err := fetchAndDecode(t.Context(), c, "http://is1-ssl.mzstatic.com/a.jpg", 1<<20, false); err == nil {
		t.Fatal("fetchAndDecode(allowPlainHTTP=false) allowed cleartext http:// URL")
	}
}

func TestNewSafeHTTPClient_BlocksLoopbackSSRF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewSafeHTTPClient(2 * time.Second)
	if _, err := FetchAndDecode(t.Context(), c, srv.URL+"/cover.jpg", 1<<20); err == nil {
		t.Fatal("expected NewSafeHTTPClient to block loopback connection")
	}
}

func TestFetchAndDecode_RejectsUserinfoAndControlChars(t *testing.T) {
	c := NewSafeHTTPClient(time.Second)
	for _, bad := range []string{
		"https://user:pass@is1-ssl.mzstatic.com/a.jpg",
		"https://is1-ssl.mzstatic.com/\x00a.jpg",
		"file:///etc/passwd",
	} {
		if _, err := FetchAndDecode(t.Context(), c, bad, 1<<20); err == nil {
			t.Errorf("FetchAndDecode(%q) = nil error, want error", bad)
		}
	}
}

func FuzzDecodeBounded(f *testing.F) {
	f.Add([]byte("\x89PNG\r\n\x1a\n"))
	f.Add([]byte{0xff, 0xd8, 0xff})
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = decodeBounded(bytes.NewReader(data), 1<<20)
	})
}

func TestRenderHalfBlocks_PixelSourcesAndSubImage(t *testing.T) {
	// *image.RGBA fast path
	rgba := image.NewRGBA(image.Rect(0, 0, 2, 2))
	rgba.SetRGBA(0, 0, color.RGBA{R: 200, G: 10, B: 20, A: 255})
	rgba.SetRGBA(1, 0, color.RGBA{R: 200, G: 10, B: 20, A: 255})
	rgba.SetRGBA(0, 1, color.RGBA{R: 10, G: 200, B: 30, A: 255})
	rgba.SetRGBA(1, 1, color.RGBA{R: 10, G: 200, B: 30, A: 255})
	if lines := RenderHalfBlocks(rgba, Size{Width: 2, Height: 1}); len(lines) != 1 ||
		!strings.Contains(lines[0], "38;2;200;10;20") ||
		!strings.Contains(lines[0], "48;2;10;200;30") ||
		lipgloss.Width(lines[0]) != 2 {
		t.Fatalf("unexpected RGBA output: %#v", lines)
	}

	// Translucent *image.NRGBA matches color.NRGBA premultiplication
	nrgba := image.NewNRGBA(image.Rect(0, 0, 1, 2))
	nrgba.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 0, B: 0, A: 128})
	nrgba.SetNRGBA(0, 1, color.NRGBA{R: 0, G: 0, B: 255, A: 255})
	r16, _, _, _ := nrgba.At(0, 0).RGBA()
	wantRed := strings.Contains(RenderHalfBlocks(nrgba, Size{Width: 1, Height: 1})[0], "38;2;"+strconv.Itoa(int(r16>>8))+";0;0")
	if !wantRed {
		t.Fatalf("translucent NRGBA did not premultiply to %d", r16>>8)
	}

	// Non-zero Bounds().Min SubImage + upscaling
	sub := rgba.SubImage(image.Rect(1, 1, 2, 2))
	up := RenderHalfBlocks(sub, Size{Width: 4, Height: 2})
	if len(up) != 2 || ansi.Strip(up[0]) != "▀▀▀▀" || !strings.Contains(up[0], "38;2;10;200;30") {
		t.Fatalf("unexpected SubImage upscale output: %#v", up)
	}
}

func TestDecodeBounded_DownsamplesOversizedCoverToMaxDecodedDim(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1024, 512))
	for y := range 512 {
		for x := range 1024 {
			img.SetNRGBA(x, y, color.NRGBA{R: 120, G: 80, B: 40, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}

	decoded, err := decodeBounded(bytes.NewReader(buf.Bytes()), 10<<20)
	if err != nil {
		t.Fatalf("decodeBounded(1024x512) = %v", err)
	}
	b := decoded.Bounds()
	if b.Dx() != MaxDecodedArtworkDim || b.Dy() != MaxDecodedArtworkDim/2 {
		t.Fatalf("downsampled bounds = %dx%d, want %dx%d", b.Dx(), b.Dy(), MaxDecodedArtworkDim, MaxDecodedArtworkDim/2)
	}
	if _, ok := decoded.(*image.RGBA); !ok {
		t.Fatalf("downsampled type = %T, want *image.RGBA", decoded)
	}
}

type stubRoundTripper struct {
	fn func(*http.Request) (*http.Response, error)
}

func (s stubRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return s.fn(r)
}

type errCloseBody struct {
	io.Reader
	closeErr error
}

func (e *errCloseBody) Close() error { return e.closeErr }

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func buildPNGHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(ihdr)))
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr[:])
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte("IHDR"))
	_, _ = crc.Write(ihdr[:])
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	buf.Write(crcBuf[:])
	return buf.Bytes()
}

func TestArtCompleteCoverage(t *testing.T) {
	_ = SupportsColor()

	// CheckRedirect cases
	c := NewSafeHTTPClient(time.Second)
	mustURL := func(raw string) *urlpkg.URL {
		u, err := urlpkg.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	reqHTTPS := &http.Request{URL: mustURL("https://example.com/a.jpg")}
	reqHTTP := &http.Request{URL: mustURL("http://example.com/a.jpg")}
	reqUser := &http.Request{URL: mustURL("https://u:p@example.com/a.jpg")}
	reqFTP := &http.Request{URL: mustURL("ftp://example.com/a.jpg")}

	if err := c.CheckRedirect(reqHTTPS, make([]*http.Request, 5)); err == nil {
		t.Fatal("expected error at 5 redirects")
	}
	if err := c.CheckRedirect(reqUser, nil); err == nil {
		t.Fatal("expected error on userinfo redirect")
	}
	if err := c.CheckRedirect(reqFTP, nil); err == nil {
		t.Fatal("expected error on ftp redirect")
	}
	if err := c.CheckRedirect(reqHTTP, []*http.Request{reqHTTPS}); err == nil {
		t.Fatal("expected error on https->http downgrade")
	}
	if err := c.CheckRedirect(reqHTTPS, []*http.Request{reqHTTPS}); err != nil {
		t.Fatalf("unexpected error on valid https redirect: %v", err)
	}

	// fetchAndDecode validation & HTTP responses
	var nilCtx context.Context
	if _, err := fetchAndDecode(nilCtx, c, "https://example.com/a.jpg", 1024, false); err == nil {
		t.Fatal("expected error for nil ctx")
	}
	if _, err := fetchAndDecode(t.Context(), c, "", 1024, false); err == nil {
		t.Fatal("expected error for empty url")
	}
	if _, err := fetchAndDecode(t.Context(), c, "https://example.com/a.jpg", 0, false); err == nil {
		t.Fatal("expected error for non-positive maxBytes")
	}
	if _, err := fetchAndDecode(t.Context(), c, "https://example.com/%zz", 1024, false); err == nil {
		t.Fatal("expected error for bad URL escape")
	}
	if _, err := fetchAndDecode(t.Context(), c, "example.com/a.jpg", 1024, false); err == nil {
		t.Fatal("expected error for missing scheme")
	}
	if _, err := fetchAndDecode(t.Context(), nil, "https://example.com/a.jpg", 1024, false); err == nil {
		t.Fatal("expected error for nil client")
	}

	origNewReq := httpNewRequestWithContext
	httpNewRequestWithContext = func(context.Context, string, string, io.Reader) (*http.Request, error) {
		return nil, errors.New("req boom")
	}
	if _, err := fetchAndDecode(t.Context(), c, "https://example.com/a.jpg", 1024, false); err == nil {
		t.Fatal("expected error from httpNewRequestWithContext")
	}
	httpNewRequestWithContext = origNewReq

	var pngBuf bytes.Buffer
	img1 := image.NewRGBA(image.Rect(0, 0, 2, 2))
	_ = png.Encode(&pngBuf, img1)

	clientOK := &http.Client{Transport: stubRoundTripper{fn: func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       &errCloseBody{Reader: bytes.NewReader(pngBuf.Bytes()), closeErr: errors.New("close err")},
		}, nil
	}}}
	if _, err := fetchAndDecode(t.Context(), clientOK, "https://example.com/a.png", 1<<20, false); err != nil {
		t.Fatalf("fetchAndDecode OK failed: %v", err)
	}

	client404 := &http.Client{Transport: stubRoundTripper{fn: func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusNotFound,
			Body:       io.NopCloser(strings.NewReader("nope")),
		}, nil
	}}}
	if _, err := fetchAndDecode(t.Context(), client404, "https://example.com/a.png", 1<<20, false); err == nil {
		t.Fatal("expected error for 404")
	}

	// decodeDataURL errors
	for _, badData := range []string{
		"data:image/png",
		"data:text/plain;base64,abc",
		"data:image/png;utf8,abc",
	} {
		if _, err := decodeDataURL(badData, 1024); err == nil {
			t.Errorf("decodeDataURL(%q) = nil, want error", badData)
		}
	}

	// decodeBounded errors
	if _, err := decodeBounded(nil, 1024); err == nil {
		t.Fatal("expected error for nil reader")
	}
	if _, err := decodeBounded(strings.NewReader("x"), 0); err == nil {
		t.Fatal("expected error for non-positive maxBytes")
	}
	if _, err := decodeBounded(errReader{}, 1024); err == nil {
		t.Fatal("expected error for errReader")
	}

	// Invalid dimensions (0x0) via imageDecodeConfig seam
	origDecodeCfg := imageDecodeConfig
	imageDecodeConfig = func(io.Reader) (image.Config, string, error) {
		return image.Config{Width: 0, Height: 10}, "png", nil
	}
	if _, err := decodeBounded(bytes.NewReader(pngBuf.Bytes()), 1<<20); err == nil {
		t.Fatal("expected error for 0x10 config")
	}
	imageDecodeConfig = origDecodeCfg

	// Pixel count exceeds MaxArtworkPixels (4096*4096 > 16_000_000)
	if _, err := decodeBounded(bytes.NewReader(buildPNGHeader(4096, 4096)), 1<<20); err == nil || !strings.Contains(err.Error(), "pixels") {
		t.Fatalf("expected pixels limit error, got %v", err)
	}

	// Valid IHDR header but truncated PNG body fails image.Decode
	if _, err := decodeBounded(bytes.NewReader(buildPNGHeader(4, 4)), 1<<20); err == nil {
		t.Fatal("expected decode error for truncated PNG")
	}

	// Downsample edge cases + portrait image
	if Downsample(nil, 10) != nil {
		t.Fatal("Downsample(nil) != nil")
	}
	if Downsample(img1, 0) != img1 {
		t.Fatal("Downsample(maxDim=0) did not return input")
	}
	portrait := image.NewRGBA(image.Rect(0, 0, 128, 512))
	ds := Downsample(portrait, 256)
	if ds.Bounds().Dy() != 256 || ds.Bounds().Dx() != 64 {
		t.Fatalf("portrait Downsample bounds = %v, want 64x256", ds.Bounds())
	}

	// Empty image in RenderHalfBlocks + newPixelSource default (*image.Gray) + computeXRanges >256 + averageBox n==0
	empty := image.NewRGBA(image.Rect(0, 0, 0, 0))
	if got := RenderHalfBlocks(empty, Size{Width: 2, Height: 2}); got != nil {
		t.Fatalf("RenderHalfBlocks(empty) = %v, want nil", got)
	}
	gray := image.NewGray(image.Rect(0, 0, 4, 4))
	gray.SetGray(0, 0, color.Gray{Y: 200})
	if got := RenderHalfBlocks(gray, Size{Width: 300, Height: 1}); len(got) != 1 {
		t.Fatalf("RenderHalfBlocks(gray, 300x1) len = %d, want 1", len(got))
	}
	src := newPixelSource(gray)
	if r, g, b := src.averageBox(0, 0, 0, 0); r != 0 || g != 0 || b != 0 {
		t.Fatalf("averageBox(empty) = %d,%d,%d, want 0,0,0", r, g, b)
	}
}
