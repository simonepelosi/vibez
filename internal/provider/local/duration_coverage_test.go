package local

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type faultReadSeeker struct {
	r           *bytes.Reader
	failReadAt  int
	readCalls   int
	readErr     error
	failSeekAt  int
	seekCalls   int
	seekErr     error
	panicOnRead bool
	overrideEnd int64
}

func (f *faultReadSeeker) Read(p []byte) (int, error) {
	if f.panicOnRead {
		panic("boom in reader")
	}
	f.readCalls++
	if f.failReadAt > 0 && f.readCalls == f.failReadAt {
		if f.readErr != nil {
			return 0, f.readErr
		}
		return 0, errors.New("injected read error")
	}
	return f.r.Read(p)
}

func (f *faultReadSeeker) Seek(offset int64, whence int) (int64, error) {
	f.seekCalls++
	if f.failSeekAt > 0 && f.seekCalls == f.failSeekAt {
		if f.seekErr != nil {
			return 0, f.seekErr
		}
		return 0, errors.New("injected seek error")
	}
	if whence == io.SeekEnd && f.overrideEnd > 0 {
		return f.overrideEnd, nil
	}
	return f.r.Seek(offset, whence)
}

func buildTestMP4(codec string, mvhdVer byte, timescale uint32, duration uint64, zeroSizeMoov bool) []byte {
	box := func(typ string, body []byte) []byte {
		var b bytes.Buffer
		_ = binary.Write(&b, binary.BigEndian, uint32(8+len(body))) //nolint:gosec // small test fixture
		b.WriteString(typ)
		b.Write(body)
		return b.Bytes()
	}

	var mvhdBody []byte
	if mvhdVer == 1 {
		var buf [36]byte
		buf[0] = 1
		binary.BigEndian.PutUint32(buf[20:24], timescale)
		binary.BigEndian.PutUint64(buf[24:32], duration)
		mvhdBody = buf[:]
	} else {
		var buf [24]byte
		buf[0] = 0
		binary.BigEndian.PutUint32(buf[12:16], timescale)
		binary.BigEndian.PutUint32(buf[16:20], uint32(duration)) //nolint:gosec // small test fixture
		mvhdBody = buf[:]
	}
	mvhd := box("mvhd", mvhdBody)

	var stsdBody bytes.Buffer
	stsdBody.Write([]byte{0, 0, 0, 0})
	_ = binary.Write(&stsdBody, binary.BigEndian, uint32(1))
	stsdBody.Write(box(codec, make([]byte, 8)))
	trak := box("trak", box("mdia", box("minf", box("stbl", box("stsd", stsdBody.Bytes())))))

	var moovBody bytes.Buffer
	moovBody.Write(mvhd)
	moovBody.Write(trak)

	var file bytes.Buffer
	file.Write(box("ftyp", []byte("M4A \x00\x00\x00\x00")))
	if zeroSizeMoov {
		_ = binary.Write(&file, binary.BigEndian, uint32(0))
		file.WriteString("moov")
		file.Write(moovBody.Bytes())
	} else {
		file.Write(box("moov", moovBody.Bytes()))
	}
	return file.Bytes()
}

func TestSafeDuration_FractionalAndOverflow(t *testing.T) {
	if got := safeDuration(3, 2); got != 1500*time.Millisecond {
		t.Fatalf("safeDuration(3, 2) = %v, want 1.5s", got)
	}
	const maxSecs = uint64(math.MaxInt64 / int64(time.Second))
	// secs == maxSecs, rem/rate == 0.9s pushes dur+extra past MaxInt64.
	if got := safeDuration(maxSecs*10+9, 10); got != 0 {
		t.Fatalf("safeDuration(overflow rem) = %v, want 0", got)
	}
}

func TestFormatFromExtAndReadFileInfo(t *testing.T) {
	if got := formatFromExt("/music/song.opus"); got != "OPUS" {
		t.Fatalf("formatFromExt(.opus) = %q, want OPUS", got)
	}
	if got := formatFromExt("/music/noext"); got != "LOCAL" {
		t.Fatalf("formatFromExt(noext) = %q, want LOCAL", got)
	}

	dir := t.TempDir()
	p := filepath.Join(dir, "sample.ogg")
	var ogg bytes.Buffer
	ogg.WriteString("OggS")
	ogg.Write(make([]byte, 24))
	ogg.WriteByte(0x01)
	ogg.WriteString("vorbis")
	ogg.Write([]byte{0, 0, 0, 0})
	_ = binary.Write(&ogg, binary.LittleEndian, uint32(44100))
	ogg.Write(make([]byte, 40))
	ogg.WriteString("OggS")
	ogg.Write([]byte{0, 0})
	_ = binary.Write(&ogg, binary.LittleEndian, uint64(44100*5))
	ogg.Write(make([]byte, 16))
	if err := os.WriteFile(p, ogg.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(p) //nolint:gosec // test temp file
	if err != nil {
		t.Fatal(err)
	}
	dur, fmtName := readFileInfo(f, p)
	if dur != 5*time.Second || fmtName != "OGG" {
		t.Fatalf("readFileInfo(.ogg) = (%v, %q), want (5s, OGG)", dur, fmtName)
	}
	dur, fmtName = readFileInfo(f, filepath.Join(dir, "track.opus"))
	if dur != 0 || fmtName != "OPUS" {
		t.Fatalf("readFileInfo(.opus) = (%v, %q), want (0, OPUS)", dur, fmtName)
	}
	_ = f.Close()

	// Closed file forces f.Seek error.
	dur, fmtName = readFileInfo(f, filepath.Join(dir, "closed.flac"))
	if dur != 0 || fmtName != "FLAC" {
		t.Fatalf("readFileInfo(closed) = (%v, %q), want (0, FLAC)", dur, fmtName)
	}
}

func TestIsLosslessM4A(t *testing.T) {
	dir := t.TempDir()
	if isLosslessM4A(filepath.Join(dir, "missing.m4a")) {
		t.Fatal("missing file reported as lossless M4A")
	}
	alacPath := filepath.Join(dir, "a.m4a")
	if err := os.WriteFile(alacPath, buildTestMP4("alac", 0, 1000, 3000, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if !isLosslessM4A(alacPath) {
		t.Fatal("ALAC m4a not recognized as lossless")
	}
	aacPath := filepath.Join(dir, "b.m4a")
	if err := os.WriteFile(aacPath, buildTestMP4("mp4a", 0, 1000, 3000, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if isLosslessM4A(aacPath) {
		t.Fatal("AAC m4a falsely recognized as lossless")
	}
}

func TestSkipID3v2_WithAndWithoutFooter(t *testing.T) {
	// Without footer: size = 5 -> seeks to 15.
	var noFooter bytes.Buffer
	noFooter.Write([]byte{'I', 'D', '3', 3, 0, 0x00, 0, 0, 0, 5})
	noFooter.WriteString("12345TAIL")
	r := bytes.NewReader(noFooter.Bytes())
	if err := skipID3v2(r); err != nil {
		t.Fatalf("skipID3v2(no footer): %v", err)
	}
	rest, _ := io.ReadAll(r)
	if string(rest) != "TAIL" {
		t.Fatalf("remaining = %q, want TAIL", rest)
	}

	// With footer (flag 0x10): size = 5 + 10 -> seeks to 25.
	var withFooter bytes.Buffer
	withFooter.Write([]byte{'I', 'D', '3', 4, 0, 0x10, 0, 0, 0, 5})
	withFooter.Write(make([]byte, 15))
	withFooter.WriteString("NEXT")
	r2 := bytes.NewReader(withFooter.Bytes())
	if err := skipID3v2(r2); err != nil {
		t.Fatalf("skipID3v2(with footer): %v", err)
	}
	rest2, _ := io.ReadAll(r2)
	if string(rest2) != "NEXT" {
		t.Fatalf("remaining = %q, want NEXT", rest2)
	}
}

func TestReadFLACDuration_EdgeCases(t *testing.T) {
	// Truncated after fLaC magic (preceded by 10-byte empty ID3v2 so skipID3v2 succeeds).
	if got := readFLACDuration(bytes.NewReader([]byte("ID3\x03\x00\x00\x00\x00\x00\x00fLaC"))); got != 0 {
		t.Fatalf("truncated after magic = %v, want 0", got)
	}
	// Truncated STREAMINFO block.
	if got := readFLACDuration(bytes.NewReader([]byte("ID3\x03\x00\x00\x00\x00\x00\x00fLaC\x80\x00\x00\x22short"))); got != 0 {
		t.Fatalf("truncated STREAMINFO = %v, want 0", got)
	}
	// Valid STREAMINFO preceded by ID3v2 + padding block.
	var valid bytes.Buffer
	valid.Write([]byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0})
	valid.WriteString("fLaC")
	valid.Write([]byte{0x01, 0x00, 0x00, 0x02, 0xAA, 0xBB}) // non-last padding
	valid.Write([]byte{0x80, 0x00, 0x00, 0x22})             // last STREAMINFO
	var si [34]byte
	const sr = 44100
	packed := (uint64(sr)&0xFFFFF)<<44 | (uint64(sr*12) & 0xFFFFFFFFF)
	binary.BigEndian.PutUint64(si[10:18], packed)
	valid.Write(si[:])
	if got := readFLACDuration(bytes.NewReader(valid.Bytes())); got != 12*time.Second {
		t.Fatalf("valid FLAC duration = %v, want 12s", got)
	}

	// Non-last block where Seek fails.
	frs := &faultReadSeeker{
		r:          bytes.NewReader([]byte("fLaC\x01\x00\x00\x041234")),
		failSeekAt: 2, // 1st seek is skipID3v2 SeekStart, 2nd is SeekCurrent past padding
	}
	if got := readFLACDuration(frs); got != 0 {
		t.Fatalf("seek error = %v, want 0", got)
	}

	// Exceeding maxMetadataBlocks non-last empty padding blocks.
	var many bytes.Buffer
	many.WriteString("fLaC")
	for range maxMetadataBlocks + 2 {
		many.Write([]byte{0x01, 0x00, 0x00, 0x00})
	}
	if got := readFLACDuration(bytes.NewReader(many.Bytes())); got != 0 {
		t.Fatalf("block count exceeded = %v, want 0", got)
	}
}

func TestReadWAVDuration_EdgeCases(t *testing.T) {
	makeFmt := func(sz uint32, byteRate uint32, extra []byte) []byte {
		var b bytes.Buffer
		b.WriteString("fmt ")
		_ = binary.Write(&b, binary.LittleEndian, sz)
		var body [16]byte
		binary.LittleEndian.PutUint32(body[8:12], byteRate)
		b.Write(body[:])
		b.Write(extra)
		return b.Bytes()
	}

	// 1. Odd JUNK chunk + odd fmt chunk (sz=17 -> rem=2) + data chunk -> early return.
	var b bytes.Buffer
	b.WriteString("RIFF\x00\x00\x00\x00WAVE")
	b.WriteString("JUNK")
	_ = binary.Write(&b, binary.LittleEndian, uint32(3))
	b.Write([]byte{1, 2, 3, 0}) // 3 bytes + 1 pad byte
	b.Write(makeFmt(17, 176400, []byte{0, 0}))
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(176400*4))
	if got := readWAVDuration(bytes.NewReader(b.Bytes())); got != 4*time.Second {
		t.Fatalf("WAV odd chunks duration = %v, want 4s", got)
	}

	// 2. data chunk BEFORE fmt chunk -> computed after loop exits.
	b.Reset()
	b.WriteString("RIFF\x00\x00\x00\x00WAVE")
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(176400*2))
	b.Write(make([]byte, 176400*2))
	b.Write(makeFmt(16, 176400, nil))
	if got := readWAVDuration(bytes.NewReader(b.Bytes())); got != 2*time.Second {
		t.Fatalf("WAV data-before-fmt duration = %v, want 2s", got)
	}

	// 3. Truncated fmt chunk.
	b.Reset()
	b.WriteString("RIFF\x00\x00\x00\x00WAVEfmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	b.Write([]byte{1, 2, 3})
	if got := readWAVDuration(bytes.NewReader(b.Bytes())); got != 0 {
		t.Fatalf("truncated fmt = %v, want 0", got)
	}

	// 4. Seek error after fmt chunk with extra bytes.
	b.Reset()
	b.WriteString("RIFF\x00\x00\x00\x00WAVE")
	b.Write(makeFmt(18, 176400, []byte{0, 0}))
	frs := &faultReadSeeker{r: bytes.NewReader(b.Bytes()), failSeekAt: 1}
	if got := readWAVDuration(frs); got != 0 {
		t.Fatalf("fmt seek error = %v, want 0", got)
	}

	// 5. Seek error on non-fmt chunk.
	b.Reset()
	b.WriteString("RIFF\x00\x00\x00\x00WAVEJUNK")
	_ = binary.Write(&b, binary.LittleEndian, uint32(4))
	b.Write([]byte{1, 2, 3, 4})
	frs2 := &faultReadSeeker{r: bytes.NewReader(b.Bytes()), failSeekAt: 1}
	if got := readWAVDuration(frs2); got != 0 {
		t.Fatalf("JUNK seek error = %v, want 0", got)
	}
}

func TestReadAIFFDurationAndParseIEEE80_EdgeCases(t *testing.T) {
	// parseIEEE80: zero and negative.
	if got := parseIEEE80(make([]byte, 10)); got != 0 {
		t.Fatalf("parseIEEE80(0) = %v, want 0", got)
	}
	neg44100 := []byte{0xC0, 0x0E, 0xAC, 0x44, 0, 0, 0, 0, 0, 0}
	if got := parseIEEE80(neg44100); got != -44100 {
		t.Fatalf("parseIEEE80(-44100) = %v, want -44100", got)
	}

	// Truncated after FORM..AIFF.
	if got := readAIFFDuration(bytes.NewReader([]byte("FORM\x00\x00\x00\x10AIFF"))); got != 0 {
		t.Fatalf("truncated AIFF = %v, want 0", got)
	}

	// COMM with zero frames.
	var b bytes.Buffer
	b.WriteString("FORM\x00\x00\x00\x20AIFFCOMM")
	_ = binary.Write(&b, binary.BigEndian, uint32(18))
	_ = binary.Write(&b, binary.BigEndian, uint16(2))
	_ = binary.Write(&b, binary.BigEndian, uint32(0))
	_ = binary.Write(&b, binary.BigEndian, uint16(16))
	b.Write([]byte{0x40, 0x0E, 0xAC, 0x44, 0, 0, 0, 0, 0, 0})
	if got := readAIFFDuration(bytes.NewReader(b.Bytes())); got != 0 {
		t.Fatalf("AIFF 0 frames = %v, want 0", got)
	}

	// Non-COMM odd chunk followed by valid COMM chunk (5s @ 44100Hz).
	b.Reset()
	b.WriteString("FORM\x00\x00\x00\x40AIFCJUNK")
	_ = binary.Write(&b, binary.BigEndian, uint32(3))
	b.Write([]byte{1, 2, 3, 0})
	b.WriteString("COMM")
	_ = binary.Write(&b, binary.BigEndian, uint32(18))
	_ = binary.Write(&b, binary.BigEndian, uint16(2))
	_ = binary.Write(&b, binary.BigEndian, uint32(44100*5))
	_ = binary.Write(&b, binary.BigEndian, uint16(16))
	b.Write([]byte{0x40, 0x0E, 0xAC, 0x44, 0, 0, 0, 0, 0, 0})
	if got := readAIFFDuration(bytes.NewReader(b.Bytes())); got != 5*time.Second {
		t.Fatalf("valid AIFC duration = %v, want 5s", got)
	}

	// Seek error on non-COMM chunk.
	frs := &faultReadSeeker{r: bytes.NewReader(b.Bytes()), failSeekAt: 1}
	if got := readAIFFDuration(frs); got != 0 {
		t.Fatalf("AIFF seek error = %v, want 0", got)
	}

	// Exceeding maxMetadataBlocks non-COMM chunks.
	b.Reset()
	b.WriteString("FORM\x00\x00\x00\x40AIFF")
	for range maxMetadataBlocks + 2 {
		b.WriteString("JUNK\x00\x00\x00\x00")
	}
	if got := readAIFFDuration(bytes.NewReader(b.Bytes())); got != 0 {
		t.Fatalf("AIFF block limit = %v, want 0", got)
	}
}

func TestReadMP4InfoAndWalkBoxes_EdgeCases(t *testing.T) {
	// readMP4Info: second Seek (SeekStart) fails.
	frs := &faultReadSeeker{
		r:          bytes.NewReader(make([]byte, 32)),
		failSeekAt: 2,
	}
	if dur, codec := readMP4Info(frs); dur != 0 || codec != "" {
		t.Fatalf("readMP4Info seek error = (%v, %q), want (0, \"\")", dur, codec)
	}

	// mvhd version 1 + size=0 moov (extends to EOF).
	mp4v1 := buildTestMP4("flac", 1, 1000, 7500, true)
	dur, codec := readMP4Info(bytes.NewReader(mp4v1))
	if dur != 7500*time.Millisecond || codec != "flac" {
		t.Fatalf("readMP4Info(v1, size=0) = (%v, %q), want (7.5s, flac)", dur, codec)
	}

	// walkMP4BoxesBounded: Seek error, hdr[:8] read error, and extended size hdr[8:16] read error.
	var d time.Duration
	var c string
	walkMP4Boxes(&faultReadSeeker{r: bytes.NewReader(mp4v1), failSeekAt: 1}, 0, int64(len(mp4v1)), 0, &d, &c)
	walkMP4Boxes(&faultReadSeeker{r: bytes.NewReader(mp4v1), failReadAt: 1}, 0, int64(len(mp4v1)), 0, &d, &c)
	shortExt := []byte{0, 0, 0, 1, 'm', 'o', 'o', 'v'}
	walkMP4Boxes(bytes.NewReader(shortExt), 0, int64(len(shortExt)), 0, &d, &c)
	if d != 0 || c != "" {
		t.Fatalf("expected zero results on faulted walks, got (%v, %q)", d, c)
	}
}

func buildMP3Frame(verBits, brIdx, srIdx, chMode byte) []byte {
	b1 := byte(0xE0) | (verBits << 3) | (1 << 1) // layerBits=1 (Layer III)
	b2 := (brIdx << 4) | (srIdx << 2)
	b3 := chMode << 6
	return []byte{0xFF, b1, b2, b3}
}

func TestReadMP3Duration_AllVersionsAndEdgeCases(t *testing.T) {
	// Empty / SeekEnd error.
	if got := readMP3Duration(&faultReadSeeker{r: bytes.NewReader(nil), failSeekAt: 1}); got != 0 {
		t.Fatalf("SeekEnd error = %v, want 0", got)
	}
	// SeekStart error right after SeekEnd.
	if got := readMP3Duration(&faultReadSeeker{r: bytes.NewReader(make([]byte, 32)), failSeekAt: 2}); got != 0 {
		t.Fatalf("SeekStart error = %v, want 0", got)
	}
	// skipID3v2 error (non-empty but < 10 bytes).
	if got := readMP3Duration(bytes.NewReader([]byte("12345"))); got != 0 {
		t.Fatalf("short file = %v, want 0", got)
	}
	// SeekCurrent error after skipID3v2.
	frs := &faultReadSeeker{
		r:          bytes.NewReader(make([]byte, 32)),
		failSeekAt: 4, // 1:SeekEnd, 2:SeekStart, 3:skipID3v2 SeekStart, 4:SeekCurrent
	}
	if got := readMP3Duration(frs); got != 0 {
		t.Fatalf("SeekCurrent error = %v, want 0", got)
	}
	// ID3v2 skips to < 4 bytes left (n < 4).
	var shortAfterID3 bytes.Buffer
	shortAfterID3.Write([]byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 2})
	shortAfterID3.Write([]byte{0, 0, 0xFF, 0xFB})
	if got := readMP3Duration(bytes.NewReader(shortAfterID3.Bytes())); got != 0 {
		t.Fatalf("n < 4 after ID3 = %v, want 0", got)
	}
	// No sync word in >= 4 bytes.
	if got := readMP3Duration(bytes.NewReader([]byte("no mp3 sync bytes here at all"))); got != 0 {
		t.Fatalf("no sync = %v, want 0", got)
	}

	// Leading garbage + invalid sync header (verBits=1) + MPEG-1 stereo Xing VBR.
	var vbr bytes.Buffer
	vbr.WriteString("JUNK")
	vbr.Write([]byte{0xFF, 0xEB, 0x90, 0x00}) // verBits=1 -> invalid
	vbr.Write(buildMP3Frame(3, 9, 0, 0))      // MPEG-1, 128kbps, 44100Hz, stereo (sideInfo=32)
	vbr.Write(make([]byte, 32))
	vbr.WriteString("Xing")
	_ = binary.Write(&vbr, binary.BigEndian, uint32(0x01)) // frames flag
	_ = binary.Write(&vbr, binary.BigEndian, uint32(100))  // 100 frames * 1152 / 44100
	wantVBR := safeDuration(100*1152, 44100)
	if got := readMP3Duration(bytes.NewReader(vbr.Bytes())); got != wantVBR {
		t.Fatalf("MPEG-1 stereo Xing = %v, want %v", got, wantVBR)
	}

	// MPEG-1 mono Info VBR.
	var infoMono bytes.Buffer
	infoMono.Write(buildMP3Frame(3, 9, 0, 3)) // mono (sideInfo=17)
	infoMono.Write(make([]byte, 17))
	infoMono.WriteString("Info")
	_ = binary.Write(&infoMono, binary.BigEndian, uint32(0x01))
	_ = binary.Write(&infoMono, binary.BigEndian, uint32(50))
	wantMono := safeDuration(50*1152, 44100)
	if got := readMP3Duration(bytes.NewReader(infoMono.Bytes())); got != wantMono {
		t.Fatalf("MPEG-1 mono Info = %v, want %v", got, wantMono)
	}

	// MPEG-2 stereo & mono, MPEG-2.5 stereo & mono (CBR fallback).
	for _, tc := range []struct {
		name   string
		ver    byte
		chMode byte
	}{
		{"mpeg2-stereo", 2, 0},
		{"mpeg2-mono", 2, 3},
		{"mpeg25-stereo", 0, 0},
		{"mpeg25-mono", 0, 3},
	} {
		var cbr bytes.Buffer
		cbr.Write(buildMP3Frame(tc.ver, 8, 0, tc.chMode)) // 64kbps
		cbr.Write(make([]byte, 8000-4))                   // 8000 bytes * 8 / 64000 = 1s
		if got := readMP3Duration(bytes.NewReader(cbr.Bytes())); got != time.Second {
			t.Fatalf("%s CBR = %v, want 1s", tc.name, got)
		}
	}

	// Valid MP3 frame when fileSize <= audioStart -> returns 0 (line 450).
	var id3WithFrame bytes.Buffer
	id3WithFrame.Write([]byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 10}) // audioStart = 20
	id3WithFrame.Write(make([]byte, 10))
	id3WithFrame.Write(buildMP3Frame(3, 9, 0, 0))
	id3WithFrame.Write(make([]byte, 10))
	frsSmallEnd := &faultReadSeeker{
		r:           bytes.NewReader(id3WithFrame.Bytes()),
		overrideEnd: 15, // fileSize (15) < audioStart (20)
	}
	if got := readMP3Duration(frsSmallEnd); got != 0 {
		t.Fatalf("fileSize <= audioStart = %v, want 0", got)
	}
}

func TestReadOGGDuration_EdgeCases(t *testing.T) {
	// Too short / SeekEnd error.
	if got := readOGGDuration(bytes.NewReader([]byte("short"))); got != 0 {
		t.Fatalf("short OGG = %v, want 0", got)
	}
	// SeekStart error after SeekEnd.
	if got := readOGGDuration(&faultReadSeeker{r: bytes.NewReader(make([]byte, 128)), failSeekAt: 2}); got != 0 {
		t.Fatalf("OGG SeekStart err = %v, want 0", got)
	}
	// No vorbis header (sampleRate == 0).
	if got := readOGGDuration(bytes.NewReader(make([]byte, 128))); got != 0 {
		t.Fatalf("OGG no vorbis = %v, want 0", got)
	}

	// Build OGG with vorbis header (44100 Hz) and invalid granule (MaxUint64).
	var ogg bytes.Buffer
	ogg.WriteString("OggS")
	ogg.Write(make([]byte, 24))
	ogg.WriteByte(0x01)
	ogg.WriteString("vorbis")
	ogg.Write([]byte{0, 0, 0, 0})
	_ = binary.Write(&ogg, binary.LittleEndian, uint32(44100))
	ogg.Write(make([]byte, 40))
	ogg.WriteString("OggS")
	ogg.Write([]byte{0, 0})
	_ = binary.Write(&ogg, binary.LittleEndian, uint64(math.MaxUint64))
	ogg.Write(make([]byte, 16))

	// Tail seek error.
	if got := readOGGDuration(&faultReadSeeker{r: bytes.NewReader(ogg.Bytes()), failSeekAt: 3}); got != 0 {
		t.Fatalf("OGG tail seek err = %v, want 0", got)
	}
	// Only invalid granule -> returns 0.
	if got := readOGGDuration(bytes.NewReader(ogg.Bytes())); got != 0 {
		t.Fatalf("OGG MaxUint64 granule = %v, want 0", got)
	}
}
