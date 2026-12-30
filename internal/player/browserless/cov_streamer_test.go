//go:build linux || darwin || windows

package browserless

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/config"
	"github.com/simone-vibes/vibez/internal/player/browserless/cdm"
	"github.com/simone-vibes/vibez/internal/player/browserless/license"
	"github.com/simone-vibes/vibez/internal/player/browserless/mp4"
)

type covStrRT struct {
	fn func(*http.Request) (*http.Response, error)
}

func (r covStrRT) RoundTrip(req *http.Request) (*http.Response, error) { return r.fn(req) }

type covStrErrReader struct{ err error }

func (e covStrErrReader) Read([]byte) (int, error) { return 0, e.err }
func (e covStrErrReader) Close() error             { return nil }

type covStrFnReader struct {
	fn func([]byte) (int, error)
}

func (r covStrFnReader) Read(p []byte) (int, error) { return r.fn(p) }
func (r covStrFnReader) Close() error               { return nil }

type covStrChunkErrReader struct {
	first []byte
	done  bool
	err   error
}

func (r *covStrChunkErrReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		n := copy(p, r.first)
		return n, nil
	}
	return 0, r.err
}
func (r *covStrChunkErrReader) Close() error { return nil }

type covStrErrWriter struct {
	header http.Header
	err    error
}

func (w *covStrErrWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}
func (w *covStrErrWriter) Write([]byte) (int, error) { return 0, w.err }
func (w *covStrErrWriter) WriteHeader(int)           {}

type covStrCDM struct {
	mu           sync.Mutex
	setCertErr   error
	genChalErr   error
	genSID       string
	updateErr    error
	decryptErr   error
	closedSess   []string
	decryptCalls int
}

func (c *covStrCDM) SetServerCertificate([]byte) error { return c.setCertErr }
func (c *covStrCDM) GenerateChallenge([]byte) ([]byte, string, error) {
	if c.genChalErr != nil {
		return nil, "", c.genChalErr
	}
	sid := c.genSID
	if sid == "" {
		sid = "sid-1"
	}
	return []byte("chal"), sid, nil
}
func (c *covStrCDM) UpdateSession(string, []byte) error { return c.updateErr }
func (c *covStrCDM) CloseSession(sid string) error {
	c.mu.Lock()
	c.closedSess = append(c.closedSess, sid)
	c.mu.Unlock()
	return nil
}
func (c *covStrCDM) DecryptBatch(_ *cdm.DecryptScratch, _ []byte, samples []cdm.BatchSample) ([][]byte, error) {
	c.mu.Lock()
	c.decryptCalls++
	err := c.decryptErr
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out := make([][]byte, len(samples))
	for i, s := range samples {
		cp := make([]byte, len(s.Input))
		copy(cp, s.Input)
		out[i] = cp
	}
	return out, nil
}

func covStrMakeBox(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out))) //nolint:gosec // G115: small test box
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func covStrMakeFMP4Segment(withSubsamples bool) []byte {
	var senc []byte
	if withSubsamples {
		senc = make([]byte, 8+8+2+6)
		binary.BigEndian.PutUint32(senc[0:4], 0x02) // subsamples
		binary.BigEndian.PutUint32(senc[4:8], 1)
		binary.BigEndian.PutUint16(senc[16:18], 1) // 1 subsample
		binary.BigEndian.PutUint16(senc[18:20], 2) // 2 clear
		binary.BigEndian.PutUint32(senc[20:24], 2) // 2 cipher
	} else {
		senc = make([]byte, 8+8)
		binary.BigEndian.PutUint32(senc[4:8], 1)
	}
	trun := make([]byte, 12)
	binary.BigEndian.PutUint32(trun[0:4], 0x200)
	binary.BigEndian.PutUint32(trun[4:8], 1)
	binary.BigEndian.PutUint32(trun[8:12], 4)
	traf := covStrMakeBox("traf", append(covStrMakeBox("senc", senc), covStrMakeBox("trun", trun)...))
	moof := covStrMakeBox("moof", traf)
	mdat := covStrMakeBox("mdat", []byte{0x11, 0x22, 0x33, 0x44})
	return append(moof, mdat...)
}

func covStrResp(code int, body string, hdrs ...string) *http.Response {
	h := make(http.Header)
	for i := 0; i+1 < len(hdrs); i += 2 {
		h.Set(hdrs[i], hdrs[i+1])
	}
	return &http.Response{
		StatusCode:    code,
		Status:        http.StatusText(code),
		Body:          io.NopCloser(strings.NewReader(body)),
		Header:        h,
		ContentLength: int64(len(body)),
	}
}

func TestCovStrBasicsAndHelpers(t *testing.T) {
	origListen := streamListenLoopback
	origRand := streamRandRead
	origNewReq := streamNewRequestWithCtx
	origMaxSegs := maxHLSSegments
	t.Cleanup(func() {
		streamListenLoopback = origListen
		streamRandRead = origRand
		streamNewRequestWithCtx = origNewReq
		maxHLSSegments = origMaxSegs
	})

	// logWriter with nil & non-nil onLog
	sBare := &StreamServer{}
	_, _ = (logWriter{sBare}).Write([]byte(" ignored \n"))
	var logged string
	sBare.onLog = func(msg string) { logged = msg }
	_, _ = (logWriter{sBare}).Write([]byte(" hello \n"))
	if logged != "hello" {
		t.Fatalf("logWriter = %q", logged)
	}

	// upstreamClient: nil httpClient with licClient, then both nil -> defaultUpstreamClient
	if sBare.upstreamClient() == nil {
		t.Fatal("default upstreamClient nil")
	}
	lic := license.NewClient(&config.Config{AppleDeveloperToken: "d", AppleUserToken: "u"})
	sWithLic := &StreamServer{licClient: lic}
	if sWithLic.upstreamClient() == nil {
		t.Fatal("lic upstreamClient nil")
	}

	// NewStreamServer errors: listen error, rand error, non-nil cdmEngine
	streamListenLoopback = func(string, string) (net.Listener, error) { return nil, errors.New("bind boom") }
	if _, err := NewStreamServer(nil, lic); err == nil {
		t.Fatal("expected listen error")
	}
	streamListenLoopback = origListen

	streamRandRead = func([]byte) (int, error) { return 0, errors.New("rand boom") }
	if _, err := NewStreamServer(nil, lic); err == nil {
		t.Fatal("expected rand error")
	}
	streamRandRead = origRand

	sNonNilCDM, err := NewStreamServer(&cdm.CDM{}, lic)
	if err != nil {
		t.Fatalf("NewStreamServer with non-nil cdm err: %v", err)
	}
	_ = sNonNilCDM.Close()

	// resolveUpstreamURL errors
	if _, err := resolveUpstreamURL("https://example.com/", "://bad"); err == nil {
		t.Fatal("expected url.Parse ref error")
	}
	if _, err := resolveUpstreamURL("", "seg.m4s"); err == nil {
		t.Fatal("expected relative without base error")
	}
	if _, err := resolveUpstreamURL("://bad-base", "seg.m4s"); err == nil {
		t.Fatal("expected invalid base error")
	}

	// parseByteRangeAttr errors: bad offset, negative/overflow length without @, overflow defaultOffset
	if _, _, ok := parseByteRangeAttr("10@bad", false, 0); ok {
		t.Fatal("expected bad @ offset")
	}
	if _, _, ok := parseByteRangeAttr("0", false, 0); ok {
		t.Fatal("expected invalid 0 length")
	}
	if _, _, ok := parseByteRangeAttr("10", true, math.MaxInt64); ok {
		t.Fatal("expected defaultOffset overflow")
	}
	if l, o, ok := parseByteRangeAttr("10", false, 99); !ok || l != 10 || o != 0 {
		t.Fatalf("parseByteRangeAttr(!hasDefaultOffset) = (%d,%d,%v)", l, o, ok)
	}

	// fetchRawHead + fetchRawHeadWithClient errors
	if _, _, err := fetchRawHead(t.Context(), "ftp://bad"); err == nil {
		t.Fatal("expected invalid URL in fetchRawHead")
	}
	streamNewRequestWithCtx = func(context.Context, string, string, io.Reader) (*http.Request, error) {
		return nil, errors.New("req boom")
	}
	if _, _, err := fetchRawHeadWithClient(t.Context(), &http.Client{}, "https://example.com/a.mp3"); err == nil {
		t.Fatal("expected NewRequest error in fetchRawHeadWithClient")
	}
	streamNewRequestWithCtx = origNewReq

	errCli := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return nil, errors.New("net boom")
	}}}
	if _, _, err := fetchRawHeadWithClient(t.Context(), errCli, "https://example.com/a.mp3"); err == nil {
		t.Fatal("expected Do error in fetchRawHeadWithClient")
	}
	// 206 with malformed Content-Range total
	badCRCli := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return covStrResp(http.StatusPartialContent, "abc", "Content-Range", "bytes 0-2/notanumber"), nil
	}}}
	if _, _, err := fetchRawHeadWithClient(t.Context(), badCRCli, "https://example.com/a.mp3"); err == nil {
		t.Fatal("expected invalid size error on bad Content-Range")
	}
	// 200 with positive ContentLength + body read error
	readErrCli := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, ContentLength: 100, Body: covStrErrReader{errors.New("read boom")}}, nil
	}}}
	if _, _, err := fetchRawHeadWithClient(t.Context(), readErrCli, "https://example.com/a.mp3"); err == nil {
		t.Fatal("expected body read error")
	}
	// 404 default status
	notFoundCli := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return covStrResp(http.StatusNotFound, ""), nil
	}}}
	if _, _, err := fetchRawHeadWithClient(t.Context(), notFoundCli, "https://example.com/a.mp3"); err == nil {
		t.Fatal("expected 404 error")
	}

	// Pool helpers (rawSegPool, aacBufPool, cdmScratchPool): nil, oversized, reuse
	sPool := &StreamServer{}
	sPool.putRawSegBuf(nil)
	bigBuf := bytes.NewBuffer(make([]byte, 0, maxPooledSegBufSize+10))
	sPool.putRawSegBuf(bigBuf)
	rb := sPool.getRawSegBuf()
	sPool.putRawSegBuf(rb)
	_ = sPool.getRawSegBuf() // hit pooled item

	sPool.putAACBuf(nil)
	bigAAC := make([]byte, 0, maxPooledSegBufSize+10)
	sPool.putAACBuf(&bigAAC)
	ab := sPool.getAACBuf()
	sPool.putAACBuf(ab)
	_ = sPool.getAACBuf() // hit pooled item

	sPool.putCDMBatchScratch(nil)
	sc := sPool.getCDMBatchScratch()
	sc.batch = make([]cdm.BatchSample, 16385)
	sc.subs = make([]cdm.Subsample, 32769)
	sPool.putCDMBatchScratch(sc)
	sc2 := sPool.getCDMBatchScratch() // hit pooled item
	if sc2.batch != nil || sc2.subs != nil {
		t.Fatal("oversized scratch slices not dropped")
	}
	sPool.putCDMBatchScratch(sc2)

	// parseHLSPlaylist edge cases: blank lines, comment after BYTERANGE, EOF after BYTERANGE, maxHLSSegments on both BYTERANGE and plain URI
	maxHLSSegments = 1
	if _, err := parseHLSPlaylist([]byte("\n#EXT-X-BYTERANGE:10@0\n#EXT-X-DISCONTINUITY\nseg1.m4s\n#EXT-X-BYTERANGE:10\nseg2.m4s\n")); err == nil {
		t.Fatal("expected maxHLSSegments error on byterange")
	}
	if _, err := parseHLSPlaylist([]byte("#EXT-X-BYTERANGE:10@0\n")); err != nil {
		t.Fatalf("EOF after BYTERANGE err: %v", err)
	}
	if _, err := parseHLSPlaylist([]byte("seg1.m4s\nseg2.m4s\n")); err == nil {
		t.Fatal("expected maxHLSSegments error on plain segment")
	}
	maxHLSSegments = origMaxSegs

	// collectEvictableStreamsLocked: createdAt tiebreaker when useSeq is equal
	t1 := time.Now().Add(-5 * time.Minute)
	t2 := time.Now().Add(-2 * time.Minute)
	sEv := &StreamServer{
		streams: map[string]*trackStream{
			"a":   {createdAt: t1, useSeq: 1},
			"b":   {createdAt: t2, useSeq: 1},
			"c":   {createdAt: t2, useSeq: 1},
			"d":   {createdAt: t2, useSeq: 1},
			"old": {createdAt: time.Now().Add(-maxStreamAge - time.Minute), useSeq: 99, sessionID: "sid-old"},
		},
	}
	if ev := sEv.collectEvictableStreamsLocked(time.Now()); len(ev) != 2 {
		t.Fatalf("evicted = %d, want 2", len(ev))
	}

	// register on closed server closes CDM session + nil streams map initialization
	cdmMock := &covStrCDM{}
	sClosed := &StreamServer{closed: true, cdmEngine: cdmMock}
	if u := sClosed.register(t.Context(), "x", &trackStream{sessionID: "sid-closed"}, ".aac"); u != "" {
		t.Fatalf("register on closed returned %q", u)
	}
	if len(cdmMock.closedSess) != 1 {
		t.Fatal("expected CloseSession called on closed register")
	}
	sNilMap := &StreamServer{cdmEngine: cdmMock}
	_ = sNilMap.register(t.Context(), "ok", &trackStream{}, ".aac")
}

func TestCovStrPrepareTrackAndRawPaths(t *testing.T) {
	origMaxPL := maxHLSPlaylistBytes
	origNewReq := streamNewRequestWithCtx
	origValURL := streamValidateUpstreamURL
	t.Cleanup(func() {
		maxHLSPlaylistBytes = origMaxPL
		streamNewRequestWithCtx = origNewReq
		streamValidateUpstreamURL = origValURL
	})

	cfg := &config.Config{AppleDeveloperToken: "d", AppleUserToken: "u"}
	kid := make([]byte, 16)
	kidB64 := base64.StdEncoding.EncodeToString(kid)
	goodLicB64 := base64.StdEncoding.EncodeToString([]byte("LIC"))

	var (
		playlistRespFn func() (*http.Response, error)
		certErr        bool
		licErr         bool
		libAssetURL    string
		libUploadResp  func() (*http.Response, error)
	)

	rt := covStrRT{fn: func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(req.URL.Path, "webPlayback"):
			raw, _ := io.ReadAll(req.Body)
			if strings.Contains(string(raw), "universalLibraryId") {
				if libAssetURL == "ERR" {
					return covStrResp(500, "fail"), nil
				}
				return covStrResp(200, `{"songList":[{"assets":[{"URL":"`+libAssetURL+`"}]}]}`), nil
			}
			return covStrResp(200, `{"songList":[{"songId":"123","hls-key-server-url":"https://play.itunes.apple.com/lic","widevine-cert-url":"https://play.itunes.apple.com/cert","assets":[{"flavor":"28:ctrp256","URL":"https://cdn.example.com/path/master.m3u8"}]}]}`), nil
		case strings.Contains(req.URL.Path, "cert"):
			if certErr {
				return covStrResp(500, ""), nil
			}
			return covStrResp(200, "CERT"), nil
		case strings.Contains(req.URL.Path, "lic"):
			if licErr {
				return covStrResp(500, ""), nil
			}
			return covStrResp(200, `{"status":0,"license":"`+goodLicB64+`"}`), nil
		case strings.HasSuffix(req.URL.Path, "master.m3u8"):
			return playlistRespFn()
		case strings.HasSuffix(req.URL.Path, "init.mp4"):
			return covStrResp(http.StatusPartialContent, "initdata"), nil
		case strings.HasSuffix(req.URL.Path, "upload.bin"):
			return libUploadResp()
		default:
			return covStrResp(200, string(covStrMakeFMP4Segment(true))), nil
		}
	}}

	httpCli := &http.Client{Transport: rt}
	licCli := license.NewClientWithHTTP(cfg, httpCli)
	cdmMock := &covStrCDM{}

	srv, err := NewStreamServer(nil, licCli)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()
	srv.cdmEngine = cdmMock

	// Invalid trackID
	if _, _, err := srv.PrepareTrack(t.Context(), "", true); err == nil {
		t.Fatal("expected empty trackID error")
	}

	// prepareRawTrack error paths: FetchLibraryAssetURL err, ValidateUpstreamURL err, fetchRawHead err, unsupported format
	libAssetURL = "ERR"
	if _, _, err := srv.PrepareTrack(t.Context(), "i.1", true); err == nil {
		t.Fatal("expected FetchLibraryAssetURL error")
	}
	libAssetURL = "https://cdn.example.com/upload.bin"
	streamValidateUpstreamURL = func(string) error { return errors.New("bad asset url") }
	if _, _, err := srv.PrepareTrack(t.Context(), "i.1", true); err == nil {
		t.Fatal("expected validate asset url error")
	}
	streamValidateUpstreamURL = origValURL

	libUploadResp = func() (*http.Response, error) { return covStrResp(500, ""), nil }
	if _, _, err := srv.PrepareTrack(t.Context(), "i.1", true); err == nil {
		t.Fatal("expected fetchRawHead error")
	}
	libUploadResp = func() (*http.Response, error) { return covStrResp(200, "not-an-audio-file"), nil }
	if _, _, err := srv.PrepareTrack(t.Context(), "i.1", true); err == nil {
		t.Fatal("expected unsupported upload format error")
	}
	// Non-seekable M4A upload -> exercises prepareRawTrack !format.seekable branch
	m4aHead := make([]byte, 32)
	binary.BigEndian.PutUint32(m4aHead[0:4], 24)
	copy(m4aHead[4:12], "ftypM4A ")
	libUploadResp = func() (*http.Response, error) {
		return covStrResp(http.StatusPartialContent, string(m4aHead), "Content-Range", "bytes 0-31/1000"), nil
	}
	if u, _, err := srv.PrepareTrack(t.Context(), "i.1", true); err != nil || !strings.HasSuffix(u, ".m4a") {
		t.Fatalf("PrepareTrack non-seekable M4A = (%q, %v)", u, err)
	}

	// PrepareTrack error paths:
	// 1) FetchServerCertificate error
	certErr = true
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected cert fetch error")
	}
	certErr = false

	// 2) SetServerCertificate error
	cdmMock.setCertErr = errors.New("cert set boom")
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected SetServerCertificate error")
	}
	cdmMock.setCertErr = nil

	// 3) NewRequest error for playlist
	streamNewRequestWithCtx = func(ctx context.Context, m, u string, b io.Reader) (*http.Request, error) {
		if strings.HasSuffix(u, "master.m3u8") {
			return nil, errors.New("pl req err")
		}
		return origNewReq(ctx, m, u, b)
	}
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected playlist req error")
	}
	streamNewRequestWithCtx = origNewReq

	// 4) Playlist Do error, non-200, read error, oversized, parse error
	playlistRespFn = func() (*http.Response, error) { return nil, errors.New("pl net err") }
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected playlist Do error")
	}
	playlistRespFn = func() (*http.Response, error) { return covStrResp(503, ""), nil }
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected playlist 503 error")
	}
	playlistRespFn = func() (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: covStrErrReader{errors.New("pl read err")}}, nil
	}
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected playlist read error")
	}
	maxHLSPlaylistBytes = 10
	playlistRespFn = func() (*http.Response, error) { return covStrResp(200, strings.Repeat("A", 20)), nil }
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected playlist size limit error")
	}
	maxHLSPlaylistBytes = origMaxPL

	playlistRespFn = func() (*http.Response, error) {
		return covStrResp(200, "#EXT-X-MAP:URI=\"init.mp4\",BYTERANGE=\"bad\"\n"), nil
	}
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected playlist parse error")
	}

	// 5) Missing key URI, bad key URI prefix, bad KID base64/len
	playlistRespFn = func() (*http.Response, error) { return covStrResp(200, "#EXTINF:5,\nseg0.m4s\n"), nil }
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected missing key URI error")
	}
	playlistRespFn = func() (*http.Response, error) {
		return covStrResp(200, "#EXT-X-KEY:URI=\"https://example.com/k\"\n#EXTINF:5,\nseg0.m4s\n"), nil
	}
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected unsupported key URI format error")
	}
	playlistRespFn = func() (*http.Response, error) {
		return covStrResp(200, "#EXT-X-KEY:URI=\"data:;base64,short\"\n#EXTINF:5,\nseg0.m4s\n"), nil
	}
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected invalid KID error")
	}

	// Valid playlist body
	validPL := "#EXT-X-KEY:URI=\"data:;base64," + kidB64 + "\"\n" +
		"#EXT-X-MAP:URI=\"init.mp4\",BYTERANGE=\"16@0\"\n" +
		"#EXTINF:5.0,\nseg0.m4s\n" +
		"#EXTINF:5.0,\nseg1.m4s\n"
	playlistRespFn = func() (*http.Response, error) { return covStrResp(200, validPL), nil }

	// 6) GenerateChallenge error, AcquireLicense error (closes session), UpdateSession error (closes session)
	cdmMock.genChalErr = errors.New("chal boom")
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected GenerateChallenge error")
	}
	cdmMock.genChalErr = nil

	licErr = true
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected AcquireLicense error")
	}
	licErr = false

	cdmMock.updateErr = errors.New("upd boom")
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected UpdateSession error")
	}
	cdmMock.updateErr = nil

	// 7) Validate baseURI error, invalid initURI error, invalid segment URL error
	streamValidateUpstreamURL = func(string) error { return errors.New("bad base") }
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected baseURI validate error")
	}
	streamValidateUpstreamURL = origValURL

	playlistRespFn = func() (*http.Response, error) {
		return covStrResp(200, "#EXT-X-KEY:URI=\"data:;base64,"+kidB64+"\"\n#EXT-X-MAP:URI=\"ftp://bad/init.mp4\"\n#EXTINF:5,\nseg0.m4s\n"), nil
	}
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected invalid init segment URL error")
	}
	playlistRespFn = func() (*http.Response, error) {
		return covStrResp(200, "#EXT-X-KEY:URI=\"data:;base64,"+kidB64+"\"\n#EXTINF:5,\nftp://bad/seg0.m4s\n"), nil
	}
	if _, _, err := srv.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected invalid segment URL error")
	}

	// 8) Full PrepareTrack success + live GET /stream/... decrypting 2 segments (covers lookahead prefetch, DecryptBatch with subsamples, seg0 warming!)
	playlistRespFn = func() (*http.Response, error) { return covStrResp(200, validPL), nil }
	streamURL, dur, err := srv.PrepareTrack(t.Context(), "123", true)
	if err != nil || dur != 10*time.Second || streamURL == "" {
		t.Fatalf("PrepareTrack success = (%q, %v, %v)", streamURL, dur, err)
	}
	resp, err := http.Get(streamURL) //nolint:gosec // loopback test URL
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || len(body) == 0 {
		t.Fatalf("GET stream = (%d bytes, %v)", len(body), err)
	}

	// FetchPlaybackInfo error when webPlayback fails
	srvBadLic := &StreamServer{licClient: license.NewClientWithHTTP(cfg, &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return nil, errors.New("mzplay down")
	}}})}
	if _, _, err := srvBadLic.PrepareTrack(t.Context(), "123", true); err == nil {
		t.Fatal("expected FetchPlaybackInfo error")
	}
}

func TestCovStrHandlersRawStreamingAndRetryPaths(t *testing.T) {
	origBackoffs := segmentRetryBackoffs
	origStall := streamStallTimeout
	origNewReq := streamNewRequestWithCtx
	t.Cleanup(func() {
		segmentRetryBackoffs = origBackoffs
		streamStallTimeout = origStall
		streamNewRequestWithCtx = origNewReq
	})
	segmentRetryBackoffs = []time.Duration{time.Millisecond}
	streamStallTimeout = 50 * time.Millisecond

	var logged []string
	var logMu sync.Mutex
	s := &StreamServer{
		authToken: "tok",
		streams:   make(map[string]*trackStream),
		onLog: func(msg string) {
			logMu.Lock()
			logged = append(logged, msg)
			logMu.Unlock()
		},
	}

	// handleStream guards: bad RemoteAddr, missing slash in path, closed server, unknown stream, t= query param, writeErr
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/stream/s1/tok.aac", nil)
	req.RemoteAddr = "not-host-port"
	rec := httptest.NewRecorder()
	s.handleStream(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad RemoteAddr status = %d", rec.Code)
	}

	reqNoSlash := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/stream/onlyid", nil)
	reqNoSlash.RemoteAddr = "127.0.0.1:9999"
	recNoSlash := httptest.NewRecorder()
	s.handleStream(recNoSlash, reqNoSlash)
	if recNoSlash.Code != http.StatusNotFound {
		t.Fatalf("missing slash status = %d", recNoSlash.Code)
	}

	s.closed = true
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/stream/s1/tok.aac", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	rec = httptest.NewRecorder()
	s.handleStream(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed status = %d", rec.Code)
	}
	s.closed = false

	// t= seek param + HEAD request + segment write error
	st := &trackStream{
		trackID:   "t1",
		raw:       true,
		rawFormat: rawFormat{ext: ".mp3", contentType: "audio/mpeg", seekable: true},
		segments: []segmentRef{
			{uri: "https://cdn.example.com/a.mp3", offset: 0, length: 4, duration: 5},
			{uri: "https://cdn.example.com/a.mp3", offset: 4, length: 4, duration: 5},
		},
	}
	s.streams["s1"] = st
	s.httpClient = &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return covStrResp(http.StatusPartialContent, "DATA"), nil
	}}}

	reqT := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/stream/s1/tok.mp3?t=6.0", nil)
	reqT.RemoteAddr = "127.0.0.1:9999"
	recT := httptest.NewRecorder()
	s.handleStream(recT, reqT)
	if recT.Code != http.StatusOK || recT.Body.String() != "DATA" {
		t.Fatalf("t=6.0 stream = (%d, %q)", recT.Code, recT.Body.String())
	}

	// Write error on segment delivery
	reqW := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/stream/s1/tok.mp3?start_seg=1", nil)
	reqW.RemoteAddr = "127.0.0.1:9999"
	s.handleStream(&covStrErrWriter{err: errors.New("client gone")}, reqW)

	// Cancelled context before segment loop + during fail() + during raw upload fail + non-raw seg1 fetch error + lookahead putAACBuf on abort
	cancelCtx, cancelFn := context.WithCancel(t.Context())
	cancelFn()
	reqCancel := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/stream/s1/tok.mp3", nil).WithContext(cancelCtx)
	reqCancel.RemoteAddr = "127.0.0.1:9999"
	s.handleStream(httptest.NewRecorder(), reqCancel)

	// Non-raw stream: seg0 succeeds, seg1 fails -> exercises lookahead error & putAACBuf
	cdmMock := &covStrCDM{}
	s.cdmEngine = cdmMock
	stEnc := &trackStream{
		trackID:  "enc1",
		kid:      make([]byte, 16),
		audioCfg: mp4.DefaultAudioConfig(),
		segments: []segmentRef{
			{uri: "https://cdn.example.com/s0.m4s", duration: 5},
			{uri: "https://cdn.example.com/s1.m4s", duration: 5},
			{uri: "https://cdn.example.com/s2.m4s", duration: 5},
		},
	}
	s.streams["enc1"] = stEnc
	s.httpClient = &http.Client{Transport: covStrRT{fn: func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "s1.m4s") {
			return covStrResp(http.StatusNotFound, ""), nil
		}
		return covStrResp(http.StatusOK, string(covStrMakeFMP4Segment(false))), nil
	}}}
	func() {
		defer func() { _ = recover() }()
		reqEnc := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/stream/enc1/tok.aac", nil)
		reqEnc.RemoteAddr = "127.0.0.1:9999"
		s.handleStream(httptest.NewRecorder(), reqEnc)
	}()

	// Non-raw stream where seg0 succeeds and write fails while seg1 lookahead is running -> exercises defer draining nextCh!
	s.httpClient = &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return covStrResp(http.StatusOK, string(covStrMakeFMP4Segment(false))), nil
	}}}
	reqDrain := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/stream/enc1/tok.aac", nil)
	reqDrain.RemoteAddr = "127.0.0.1:9999"
	s.handleStream(&covStrErrWriter{err: errors.New("write fail")}, reqDrain)

	// Non-raw stream where seg0 fetch fails while ctx gets cancelled -> hits if ctx.Err() != nil return
	ctxSeg, cancelSeg := context.WithCancel(t.Context())
	stEnc2 := &trackStream{
		trackID:  "enc2",
		kid:      make([]byte, 16),
		audioCfg: mp4.DefaultAudioConfig(),
		segments: []segmentRef{{uri: "https://cdn.example.com/s0.m4s", duration: 5}},
	}
	s.streams["enc2"] = stEnc2
	s.httpClient = &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		cancelSeg()
		return nil, errors.New("aborted")
	}}}
	reqAbort := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/stream/enc2/tok.aac", nil).WithContext(ctxSeg)
	reqAbort.RemoteAddr = "127.0.0.1:9999"
	s.handleStream(httptest.NewRecorder(), reqAbort)

	// getOrFetchSegment0: released before fetch & released during fetch
	stRel := &trackStream{released: true}
	if _, _, err := s.getOrFetchSegment0(t.Context(), s.httpClient, stRel); err == nil {
		t.Fatal("expected stream released error")
	}
	stRelMid := &trackStream{
		raw:      true,
		segments: []segmentRef{{uri: "https://cdn.example.com/seg.mp3", length: 4}},
	}
	relCli := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		stRelMid.released = true
		return covStrResp(200, "DATA"), nil
	}}}
	if _, _, err := s.getOrFetchSegment0(t.Context(), relCli, stRelMid); err == nil {
		t.Fatal("expected mid-fetch released error")
	}

	// streamRawUpload full branch coverage:
	// 1) invalid segURL
	if _, err := s.streamRawUpload(t.Context(), &http.Client{}, &trackStream{}, segmentRef{uri: "ftp://bad"}, httptest.NewRecorder(), nil); err == nil {
		t.Fatal("expected build request error")
	}
	// 2) NewRequest error
	streamNewRequestWithCtx = func(context.Context, string, string, io.Reader) (*http.Request, error) {
		return nil, errors.New("req err")
	}
	if _, err := s.streamRawUpload(t.Context(), &http.Client{Timeout: time.Second}, &trackStream{}, segmentRef{uri: "https://cdn.example.com/a.m4a", length: 4}, httptest.NewRecorder(), nil); err == nil {
		t.Fatal("expected streamRawUpload NewRequest error")
	}
	streamNewRequestWithCtx = origNewReq

	// 3) Retry cancelled during backoff timer
	ctxBackoff, cancelBackoff := context.WithCancel(t.Context())
	segmentRetryBackoffs = []time.Duration{200 * time.Millisecond}
	attempts := 0
	backoffCli := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		attempts++
		go func() {
			time.Sleep(10 * time.Millisecond)
			cancelBackoff()
		}()
		return nil, errors.New("temp net")
	}}}
	if _, err := s.streamRawUpload(ctxBackoff, backoffCli, &trackStream{}, segmentRef{uri: "https://cdn.example.com/a.m4a", length: 4}, httptest.NewRecorder(), nil); err == nil {
		t.Fatal("expected backoff cancel error")
	}
	segmentRetryBackoffs = []time.Duration{time.Millisecond}

	// 4) Do error with ctx already cancelled
	ctxDone, cancelDone := context.WithCancel(t.Context())
	cancelDone()
	if _, err := s.streamRawUpload(ctxDone, &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return nil, errors.New("ctx canceled")
	}}}, &trackStream{}, segmentRef{uri: "https://cdn.example.com/a.m4a", length: 4}, httptest.NewRecorder(), nil); err == nil {
		t.Fatal("expected ctx done error")
	}

	// 5) Retry exhaustion on 500 & non-retryable 404
	cli500 := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return covStrResp(http.StatusInternalServerError, ""), nil
	}}}
	if _, err := s.streamRawUpload(t.Context(), cli500, &trackStream{}, segmentRef{uri: "https://cdn.example.com/a.m4a", length: 4}, httptest.NewRecorder(), nil); err == nil {
		t.Fatal("expected 500 exhaustion error")
	}
	cli404 := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return covStrResp(http.StatusNotFound, ""), nil
	}}}
	if _, err := s.streamRawUpload(t.Context(), cli404, &trackStream{}, segmentRef{uri: "https://cdn.example.com/a.m4a", length: 4}, httptest.NewRecorder(), nil); err == nil {
		t.Fatal("expected 404 immediate error")
	}

	// 6) Oversized response (> maxBytes)
	cliOver := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return covStrResp(http.StatusOK, "123456"), nil
	}}}
	if _, err := s.streamRawUpload(t.Context(), cliOver, &trackStream{}, segmentRef{uri: "https://cdn.example.com/a.m4a", length: 4}, httptest.NewRecorder(), nil); err == nil {
		t.Fatal("expected oversized segment error")
	}

	// 7) Write error during streamRawUpload
	cliOK4 := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return covStrResp(http.StatusOK, "1234"), nil
	}}}
	if _, err := s.streamRawUpload(t.Context(), cliOK4, &trackStream{trackID: "raw1"}, segmentRef{uri: "https://cdn.example.com/a.m4a", length: 4}, &covStrErrWriter{err: errors.New("broken pipe")}, nil); err != nil {
		t.Fatalf("writeErr in streamRawUpload should return nil, got %v", err)
	}

	// 8) Read error at 0 bytes retries then exhausts; read error after partial write returns immediately
	cliRead0 := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: covStrErrReader{errors.New("zero read err")}}, nil
	}}}
	if _, err := s.streamRawUpload(t.Context(), cliRead0, &trackStream{}, segmentRef{uri: "https://cdn.example.com/a.m4a", length: 4}, httptest.NewRecorder(), nil); err == nil {
		t.Fatal("expected zero read err")
	}
	cliPartialRead := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: &covStrChunkErrReader{first: []byte("12"), err: errors.New("mid err")}}, nil
	}}}
	if _, err := s.streamRawUpload(t.Context(), cliPartialRead, &trackStream{}, segmentRef{uri: "https://cdn.example.com/a.m4a", length: 4}, httptest.NewRecorder(), nil); err == nil {
		t.Fatal("expected partial read err")
	}

	// 9) handleStream non-seekable raw upload error with cancelled ctx
	ctxRawC, cancelRawC := context.WithCancel(t.Context())
	stRawNS := &trackStream{
		trackID:   "m4a1",
		raw:       true,
		rawFormat: rawFormat{ext: ".m4a", contentType: "audio/mp4", seekable: false},
		segments:  []segmentRef{{uri: "https://cdn.example.com/a.m4a", length: 4}},
	}
	s.streams["m4a1"] = stRawNS
	s.httpClient = &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		cancelRawC()
		return nil, errors.New("raw aborted")
	}}}
	reqRawC := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:1/stream/m4a1/tok.m4a", nil).WithContext(ctxRawC)
	reqRawC.RemoteAddr = "127.0.0.1:9999"
	s.handleStream(httptest.NewRecorder(), reqRawC)

	// fetchAndDecryptSegmentInto: bad segURL, decrypt error, and cap reuse on sc.subs & sc.batch
	if _, _, err := s.fetchAndDecryptSegmentInto(t.Context(), cliOK4, &trackStream{}, segmentRef{uri: "ftp://bad"}, nil); err == nil {
		t.Fatal("expected bad segURL error")
	}
	cdmMock.decryptErr = errors.New("cdm decrypt fail")
	segBytes := covStrMakeFMP4Segment(true)
	cliFMP4 := &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return covStrResp(http.StatusOK, string(segBytes)), nil
	}}}
	if _, _, err := s.fetchAndDecryptSegmentInto(t.Context(), cliFMP4, stEnc, segmentRef{uri: "https://cdn.example.com/s.m4s"}, nil); err == nil {
		t.Fatal("expected decrypt error")
	}
	cdmMock.decryptErr = nil
	// Run twice to exercise both fresh allocation and pooled sc.subs / sc.batch reuse
	if _, _, err := s.fetchAndDecryptSegmentInto(t.Context(), cliFMP4, stEnc, segmentRef{uri: "https://cdn.example.com/s.m4s"}, nil); err != nil {
		t.Fatalf("first fmp4 decrypt err: %v", err)
	}
	if _, _, err := s.fetchAndDecryptSegmentInto(t.Context(), cliFMP4, stEnc, segmentRef{uri: "https://cdn.example.com/s.m4s"}, nil); err != nil {
		t.Fatalf("second fmp4 decrypt err: %v", err)
	}

	// fetchSegmentWithRetryInto edge cases: maxBytes<=0, NewRequest err, offset overflow, Do err with ctx done, read err with ctx done, retry exhaustion, and readBoundedBodyInto dstBuf==nil
	if _, _, err := fetchSegmentWithRetryInto(t.Context(), cliOK4, "https://cdn.example.com/s", 0, 4, 0, nil); err != nil {
		t.Fatalf("maxBytes=0 err: %v", err)
	}
	streamNewRequestWithCtx = func(context.Context, string, string, io.Reader) (*http.Request, error) {
		return nil, errors.New("req boom")
	}
	if _, _, err := fetchSegmentWithRetryInto(t.Context(), cliOK4, "https://cdn.example.com/s", 0, 4, 16, nil); err == nil {
		t.Fatal("expected req err")
	}
	streamNewRequestWithCtx = origNewReq

	if _, _, err := fetchSegmentWithRetryInto(t.Context(), cliOK4, "https://cdn.example.com/s", -1, 4, 16, nil); err == nil {
		t.Fatal("expected negative offset error")
	}
	if _, _, err := fetchSegmentWithRetryInto(ctxDone, &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return nil, errors.New("do boom")
	}}}, "https://cdn.example.com/s", 0, 4, 16, nil); err == nil {
		t.Fatal("expected Do err with done ctx")
	}
	ctxReadDone, cancelReadDone := context.WithCancel(t.Context())
	if _, _, err := fetchSegmentWithRetryInto(ctxReadDone, &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: covStrFnReader{fn: func([]byte) (int, error) {
			cancelReadDone()
			return 0, errors.New("read boom")
		}}}, nil
	}}}, "https://cdn.example.com/s", 0, 4, 16, nil); err == nil {
		t.Fatal("expected read err with done ctx")
	}
	// Do error with live ctx retries and succeeds on next attempt
	doTries := 0
	if data, _, err := fetchSegmentWithRetryInto(t.Context(), &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		doTries++
		if doTries == 1 {
			return nil, errors.New("transient net")
		}
		return covStrResp(200, "OKAY"), nil
	}}}, "https://cdn.example.com/s", 0, 4, 16, nil); err != nil || string(data) != "OKAY" {
		t.Fatalf("transient Do retry = (%q, %v)", data, err)
	}
	// Context cancelled while waiting in backoff timer
	ctxRetryWait, cancelRetryWait := context.WithCancel(t.Context())
	segmentRetryBackoffs = []time.Duration{200 * time.Millisecond}
	if _, _, err := fetchSegmentWithRetryInto(ctxRetryWait, &http.Client{Transport: covStrRT{fn: func(*http.Request) (*http.Response, error) {
		go func() {
			time.Sleep(10 * time.Millisecond)
			cancelRetryWait()
		}()
		return covStrResp(http.StatusInternalServerError, ""), nil
	}}}, "https://cdn.example.com/s", 0, 4, 16, nil); err == nil {
		t.Fatal("expected backoff cancel error")
	}
	segmentRetryBackoffs = []time.Duration{time.Millisecond}
	if _, _, err := fetchSegmentWithRetryInto(t.Context(), cli500, "https://cdn.example.com/s", 0, 4, 16, nil); err == nil {
		t.Fatal("expected retry exhaustion")
	}
	if _, _, err := fetchSegmentWithRetryInto(t.Context(), cliOver, "https://cdn.example.com/s", 0, 4, 4, nil); err == nil {
		t.Fatal("expected oversized segment error")
	}
	// Pool reuse determinism (ensure sync.Pool hit branches are exercised even if GC runs between other tests)
	for range 8 {
		rb := s.getRawSegBuf()
		s.putRawSegBuf(rb)
		ab := s.getAACBuf()
		s.putAACBuf(ab)
		sc := s.getCDMBatchScratch()
		s.putCDMBatchScratch(sc)
	}
	// Warming goroutine early return on already-cancelled ctx
	sWarm := &StreamServer{
		httpClient: cliOK4,
		streams:    make(map[string]*trackStream),
	}
	_ = sWarm.register(ctxDone, "w1", &trackStream{raw: true, rawFormat: rawFormat{seekable: true}, segments: []segmentRef{{uri: "https://cdn.example.com/a.mp3", length: 4}}}, ".mp3")
	sWarm.bgWg.Wait()
	_ = sWarm.Close()
}
