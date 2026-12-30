package local

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/simone-vibes/vibez/internal/provider"
)

type testStringer string

func (s testStringer) String() string { return string(s) }

func TestCanonicalMusicDir_SymlinkAndDangling(t *testing.T) {
	realDir := t.TempDir()
	parent := t.TempDir()
	link := filepath.Join(parent, "music-link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	resolvedReal, _ := filepath.EvalSymlinks(realDir)
	if got := canonicalMusicDir(link); got != resolvedReal {
		t.Fatalf("canonicalMusicDir(link) = %q, want %q", got, resolvedReal)
	}

	dangling := filepath.Join(parent, "dangling")
	if err := os.Symlink(filepath.Join(parent, "does-not-exist"), dangling); err != nil {
		t.Fatalf("symlink dangling: %v", err)
	}
	if got := canonicalMusicDir(dangling); got != dangling {
		t.Fatalf("canonicalMusicDir(dangling) = %q, want %q", got, dangling)
	}
}

func TestOpenRegularAudioFile_ErrorsAndTOCTOU(t *testing.T) {
	dir := t.TempDir()
	if f, err := openRegularAudioFile(filepath.Join(dir, "missing.flac")); err == nil {
		_ = f.Close()
		t.Fatal("expected error on missing file")
	}

	f1 := filepath.Join(dir, "one.flac")
	f2 := filepath.Join(dir, "two.flac")
	if err := os.WriteFile(f1, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}

	origOpen := osOpen
	osOpen = func(_ string) (*os.File, error) {
		return origOpen(f2)
	}
	t.Cleanup(func() { osOpen = origOpen })

	if f, err := openRegularAudioFile(f1); err == nil {
		_ = f.Close()
		t.Fatal("expected TOCTOU mismatch error when opened file differs from lstat")
	}
}

func TestScanNotice_ShortPath_CapTagString_TrackFromFileGenre(t *testing.T) {
	// Empty directory notice.
	emptyDir := t.TempDir()
	pEmpty, err := New(emptyDir)
	if err != nil {
		t.Fatalf("New(empty): %v", err)
	}
	if got := pEmpty.ScanNotice(); !strings.HasSuffix(got, ": the directory is empty") {
		t.Fatalf("empty ScanNotice() = %q", got)
	}

	// Partial index + no-extension skipped + unreadable count.
	pPartial := &Provider{
		dir:        emptyDir,
		tracks:     []provider.Track{{ID: "local:a", Title: "A"}},
		skipped:    map[string]int{"": 1},
		unreadable: 1,
	}
	notice := pPartial.ScanNotice()
	if !strings.Contains(notice, "indexed 1 of 3 files") ||
		!strings.Contains(notice, "no extension") ||
		!strings.Contains(notice, "1 file could not be read") {
		t.Fatalf("partial ScanNotice() = %q", notice)
	}

	// shortPath: HOME == dir -> "~"; empty HOME -> unchanged.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if got := shortPath(home); got != "~" {
		t.Fatalf("shortPath(home) = %q, want ~", got)
	}
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	if got := shortPath("/tmp/music"); got != "/tmp/music" {
		t.Fatalf("shortPath(no home) = %q, want /tmp/music", got)
	}

	// capTagString > 512 runes.
	longStr := strings.Repeat("é", 600)
	if got := []rune(capTagString(longStr)); len(got) != 512 {
		t.Fatalf("capTagString len = %d runes, want 512", len(got))
	}

	// trackFromFile with GENRE tag.
	dir := t.TempDir()
	flacPath := filepath.Join(dir, "jazz.flac")
	vc := buildVorbisCommentPayload("vibez", []string{
		"TITLE=Blue",
		"ARTIST=Miles",
		"ALBUM=Kind of Blue",
		"GENRE=Jazz",
	})
	var flac bytes.Buffer
	flac.WriteString("fLaC")
	flac.Write(buildFLACBlock(4, true, vc))
	if err := os.WriteFile(flacPath, flac.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	tr, err := trackFromFile(flacPath)
	if err != nil {
		t.Fatalf("trackFromFile: %v", err)
	}
	if len(tr.Genres) != 1 || tr.Genres[0] != "Jazz" {
		t.Fatalf("trackFromFile Genres = %v, want [Jazz]", tr.Genres)
	}
}

func TestBoundedReadSeeker_AndSafeReadTagsAndDurationErrors(t *testing.T) {
	br := &boundedReadSeeker{rs: bytes.NewReader([]byte("abcdef")), remaining: 3}
	buf := make([]byte, 10)
	n, err := br.Read(buf)
	if err != nil || n != 3 || string(buf[:n]) != "abc" {
		t.Fatalf("bounded Read = (%d, %q, %v), want (3, abc, nil)", n, buf[:n], err)
	}
	if _, err := br.Read(buf); err == nil {
		t.Fatal("expected budget exceeded error when remaining == 0")
	}

	// Panic recovery in safeReadTagsAndDuration.
	if _, _, _, err := safeReadTagsAndDuration(&faultReadSeeker{
		r:           bytes.NewReader([]byte("12345678")),
		panicOnRead: true,
	}); err == nil || !strings.Contains(err.Error(), "tag parser panic") {
		t.Fatalf("panic recovery err = %v, want tag parser panic", err)
	}

	// SeekStart failure right after SeekEnd.
	if _, _, _, err := safeReadTagsAndDuration(&faultReadSeeker{
		r:          bytes.NewReader([]byte("12345678")),
		failSeekAt: 2,
	}); err == nil {
		t.Fatal("expected error on initial SeekStart failure")
	}

	// OggS magic followed by SeekStart failure (seek #3).
	if _, _, _, err := safeReadTagsAndDuration(&faultReadSeeker{
		r:          bytes.NewReader([]byte("OggS1234")),
		failSeekAt: 3,
	}); err == nil {
		t.Fatal("expected error on OggS SeekStart failure")
	}

	// Non-FLAC/non-Ogg magic followed by SeekStart failure (seek #3).
	if _, _, _, err := safeReadTagsAndDuration(&faultReadSeeker{
		r:          bytes.NewReader([]byte("MP3!1234")),
		failSeekAt: 3,
	}); err == nil {
		t.Fatal("expected error on non-FLAC SeekStart failure")
	}

	// ID3v2 + malformed FLAC triggers validateFLACTagBounds error inside safeReadTagsAndDuration.
	var id3BadFLAC bytes.Buffer
	id3BadFLAC.Write([]byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0})
	id3BadFLAC.WriteString("fLaC")
	id3BadFLAC.Write([]byte{0x84, 0x0F, 0xFF, 0xFF}) // oversized blockLen
	if _, _, _, err := safeReadTagsAndDuration(bytes.NewReader(id3BadFLAC.Bytes())); err == nil {
		t.Fatal("expected validateFLACTagBounds error via safeReadTagsAndDuration")
	}

	// Final SeekStart before tag.ReadFrom fails (1:SeekEnd, 2:SeekStart, 3:SeekStart(else), 4:skipID3v2 SeekStart, 5:final SeekStart).
	if _, _, _, err := safeReadTagsAndDuration(&faultReadSeeker{
		r:          bytes.NewReader([]byte("NOT_FLAC_OR_OGG_PAYLOAD")),
		failSeekAt: 5,
	}); err == nil {
		t.Fatal("expected error on final SeekStart failure")
	}
}

func TestValidateFLACTagBounds_AllPaths(t *testing.T) {
	// Short input (< 10 bytes) -> skipID3v2 errors -> returns nil.
	if err := validateFLACTagBounds(bytes.NewReader([]byte("tiny")), 4); err != nil {
		t.Fatalf("short input err = %v, want nil", err)
	}

	id3Hdr := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, 0}

	// Truncated block header after ID3 + fLaC.
	var b bytes.Buffer
	b.Write(id3Hdr)
	b.WriteString("fLaC\x80")
	if err := validateFLACTagBounds(bytes.NewReader(b.Bytes()), int64(b.Len())); err == nil {
		t.Fatal("expected error on truncated block header")
	}

	// Valid ID3v2 + FLAC with Vorbis comment + valid Picture block.
	goodPic := buildPictureBlockPayload(3, "image/png", "", 4, []byte{1, 2, 3, 4})
	vc := buildVorbisCommentPayload("v", []string{"TITLE=Hi"})
	b.Reset()
	b.Write(id3Hdr)
	b.WriteString("fLaC")
	b.Write(buildFLACBlock(4, false, vc))
	b.Write(buildFLACBlock(6, true, goodPic))
	if err := validateFLACTagBounds(bytes.NewReader(b.Bytes()), int64(b.Len())); err != nil {
		t.Fatalf("valid ID3+FLAC err = %v", err)
	}

	// SeekCurrent error inside loop (1: skipID3v2 SeekStart, 2: SeekCurrent).
	if err := validateFLACTagBounds(&faultReadSeeker{r: bytes.NewReader(b.Bytes()), failSeekAt: 2}, int64(b.Len())); err == nil {
		t.Fatal("expected SeekCurrent error")
	}
	// Seek(curPos+blockLen) error inside loop (seek #3).
	if err := validateFLACTagBounds(&faultReadSeeker{r: bytes.NewReader(b.Bytes()), failSeekAt: 3}, int64(b.Len())); err == nil {
		t.Fatal("expected Seek(curPos+blockLen) error")
	}

	// Invalid Vorbis comment block (case 4 error).
	b.Reset()
	b.Write(id3Hdr)
	b.WriteString("fLaC")
	b.Write(buildFLACBlock(4, true, []byte{1, 2}))
	if err := validateFLACTagBounds(bytes.NewReader(b.Bytes()), int64(b.Len())); err == nil {
		t.Fatal("expected vorbis comment bounds error")
	}

	// Invalid Picture block (case 6 error).
	badPic := buildPictureBlockPayload(3, "image/png", "", 0x7fffffff, []byte{1})
	b.Reset()
	b.Write(id3Hdr)
	b.WriteString("fLaC")
	b.Write(buildFLACBlock(6, true, badPic))
	if err := validateFLACTagBounds(bytes.NewReader(b.Bytes()), int64(b.Len())); err == nil {
		t.Fatal("expected picture block bounds error")
	}

	// Exceeding maxMetadataBlocks.
	b.Reset()
	b.Write(id3Hdr)
	b.WriteString("fLaC")
	for range maxMetadataBlocks + 1 {
		b.Write([]byte{0x01, 0x00, 0x00, 0x00})
	}
	if err := validateFLACTagBounds(bytes.NewReader(b.Bytes()), int64(b.Len())); err == nil {
		t.Fatal("expected block count exceeded error")
	}
}

func buildRawOGGPage(serial uint32, flags byte, segs []byte, data []byte) []byte {
	var hdr [27]byte
	copy(hdr[0:4], "OggS")
	hdr[5] = flags
	binary.LittleEndian.PutUint32(hdr[14:18], serial)
	hdr[26] = byte(len(segs)) //nolint:gosec // test fixture
	var out bytes.Buffer
	out.Write(hdr[:])
	out.Write(segs)
	out.Write(data)
	return out.Bytes()
}

func TestValidateOGGTagsBounds_AllPaths(t *testing.T) {
	// 1. Non-comment page -> completes packet, stores buffer, then readTotal >= fileSize returns nil.
	p1 := buildRawOGGPage(1, 0, []byte{7}, []byte("\x01vorbis"))
	if err := validateOGGTagsBounds(bytes.NewReader(p1), int64(len(p1))); err != nil {
		t.Fatalf("non-comment OGG page err = %v", err)
	}
	// 2. Truncated header (< 27 bytes, fileSize > len).
	if err := validateOGGTagsBounds(bytes.NewReader([]byte("OggS")), 100); err != nil {
		t.Fatalf("truncated OGG header err = %v, want nil", err)
	}
	// 3. Malformed magic.
	if err := validateOGGTagsBounds(bytes.NewReader(make([]byte, 30)), 30); err == nil {
		t.Fatal("expected malformed ogg page header error")
	}
	// 4. Truncated segment table.
	var truncSeg [27]byte
	copy(truncSeg[0:4], "OggS")
	truncSeg[26] = 10
	if err := validateOGGTagsBounds(bytes.NewReader(truncSeg[:]), 100); err != nil {
		t.Fatalf("truncated segTable err = %v, want nil", err)
	}
	// 5. segTotal > fileSize - readTotal.
	overSeg := buildRawOGGPage(1, 0, []byte{50}, nil)
	if err := validateOGGTagsBounds(bytes.NewReader(overSeg), int64(len(overSeg))); err == nil {
		t.Fatal("expected segTotal out of bounds error")
	}
	// 6. Truncated segData (fileSize large, reader ends early) -> returns nil.
	if err := validateOGGTagsBounds(bytes.NewReader(overSeg), 1000); err != nil {
		t.Fatalf("truncated segData err = %v, want nil", err)
	}
	// 7. Unexpected continued packet (flags=0x01 without existing serial).
	contBad := buildRawOGGPage(99, 0x01, []byte{4}, []byte("abcd"))
	if err := validateOGGTagsBounds(bytes.NewReader(contBad), int64(len(contBad))); err == nil {
		t.Fatal("expected unexpected continued ogg packet error")
	}
	// 8. Valid continued packet across two pages forming a Vorbis comment.
	vc := buildVorbisCommentPayload("v", []string{"TITLE=Continued"})
	fullPkt := append([]byte("\x03vorbis"), vc...)
	// Page 1 carries 255 bytes (unterminated segment), Page 2 carries remainder with continuation flag.
	padded := make([]byte, 255)
	copy(padded, fullPkt)
	pageA := buildRawOGGPage(7, 0x00, []byte{255}, padded)
	pageB := buildRawOGGPage(7, 0x01, []byte{0}, nil)
	twoPages := slices.Concat(pageA, pageB)
	if err := validateOGGTagsBounds(bytes.NewReader(twoPages), int64(len(twoPages))); err != nil {
		t.Fatalf("valid continued packet err = %v", err)
	}
	// 9. Too many concurrent OGG streams (> 16).
	var manyStreams bytes.Buffer
	for s := uint32(1); s <= 17; s++ {
		manyStreams.Write(buildRawOGGPage(s, 0x00, []byte{1}, []byte{'x'}))
	}
	if err := validateOGGTagsBounds(bytes.NewReader(manyStreams.Bytes()), int64(manyStreams.Len())); err == nil {
		t.Fatal("expected too many concurrent ogg streams error")
	}
	// 10. OGG packet exceeding maxOGGPacketBytes seam.
	origMaxPkt := maxOGGPacketBytes
	maxOGGPacketBytes = 10
	t.Cleanup(func() { maxOGGPacketBytes = origMaxPkt })
	bigPkt := buildRawOGGPage(1, 0x00, []byte{20}, make([]byte, 20))
	if err := validateOGGTagsBounds(bytes.NewReader(bigPkt), int64(len(bigPkt))); err == nil {
		t.Fatal("expected ogg comment packet exceeds memory bounds error")
	}
	maxOGGPacketBytes = origMaxPkt

	// 11. Exceeding maxMetadataBlocks pages without comment packet -> returns nil.
	var manyPages bytes.Buffer
	tinyPage := buildRawOGGPage(1, 0x00, []byte{1}, []byte{'a'})
	for range maxMetadataBlocks + 1 {
		manyPages.Write(tinyPage)
	}
	if err := validateOGGTagsBounds(bytes.NewReader(manyPages.Bytes()), int64(manyPages.Len())); err != nil {
		t.Fatalf("maxMetadataBlocks pages err = %v, want nil", err)
	}
}

func TestValidateVorbisCommentBounds_AndPictureReader_AllErrors(t *testing.T) {
	// validateVorbisCommentBounds error cases:
	if err := validateVorbisCommentBounds(bytes.NewReader(nil), 4); err == nil {
		t.Fatal("expected error for rem < 8")
	}
	if err := validateVorbisCommentBounds(bytes.NewReader(nil), 16); err == nil {
		t.Fatal("expected EOF reading vendorLen")
	}
	// EOF skipping vendor.
	var b bytes.Buffer
	_ = binary.Write(&b, binary.LittleEndian, uint32(10))
	b.WriteString("ab")
	if err := validateVorbisCommentBounds(bytes.NewReader(b.Bytes()), 20); err == nil {
		t.Fatal("expected EOF skipping vendor")
	}
	// EOF reading commentsLen.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	if err := validateVorbisCommentBounds(bytes.NewReader(b.Bytes()), 16); err == nil {
		t.Fatal("expected EOF reading commentsLen")
	}
	// commentsLen out of bounds.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(maxVorbisComments+1))
	if err := validateVorbisCommentBounds(bytes.NewReader(b.Bytes()), 16); err == nil {
		t.Fatal("expected commentsLen out of bounds error")
	}
	// EOF reading entry len.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(1))
	if err := validateVorbisCommentBounds(bytes.NewReader(b.Bytes()), 16); err == nil {
		t.Fatal("expected EOF reading entry len")
	}
	// Entry len > rem.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(999))
	if err := validateVorbisCommentBounds(bytes.NewReader(b.Bytes()), 20); err == nil {
		t.Fatal("expected entry len out of bounds")
	}
	// Short entry <= picKey with EOF during CopyN.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(10))
	b.WriteString("short")
	if err := validateVorbisCommentBounds(bytes.NewReader(b.Bytes()), 30); err == nil {
		t.Fatal("expected EOF discarding short entry")
	}
	// Long entry > picKey with EOF reading prefix.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(40))
	b.WriteString("short")
	if err := validateVorbisCommentBounds(bytes.NewReader(b.Bytes()), 60); err == nil {
		t.Fatal("expected EOF reading prefix")
	}
	// Long non-picture entry: valid AND truncated CopyN.
	longNonPic := buildVorbisCommentPayload("v", []string{"COMMENT=" + strings.Repeat("z", 40)})
	if err := validateVorbisCommentBounds(bytes.NewReader(longNonPic), int64(len(longNonPic))); err != nil {
		t.Fatalf("valid long non-picture entry err = %v", err)
	}
	if err := validateVorbisCommentBounds(bytes.NewReader(longNonPic[:len(longNonPic)-5]), int64(len(longNonPic))); err == nil {
		t.Fatal("expected EOF discarding long non-picture remainder")
	}
	// METADATA_BLOCK_PICTURE exceeding maxVorbisPicBase64Bytes seam.
	origMaxB64 := maxVorbisPicBase64Bytes
	maxVorbisPicBase64Bytes = 8
	t.Cleanup(func() { maxVorbisPicBase64Bytes = origMaxB64 })
	picComment := buildVorbisCommentPayload("v", []string{"METADATA_BLOCK_PICTURE=" + strings.Repeat("A", 16)})
	if err := validateVorbisCommentBounds(bytes.NewReader(picComment), int64(len(picComment))); err == nil {
		t.Fatal("expected picture base64 exceeds memory bounds error")
	}
	maxVorbisPicBase64Bytes = origMaxB64

	// METADATA_BLOCK_PICTURE truncated base64 body.
	if err := validateVorbisCommentBounds(bytes.NewReader(picComment[:len(picComment)-4]), int64(len(picComment))); err == nil {
		t.Fatal("expected EOF reading base64 picture body")
	}
	// METADATA_BLOCK_PICTURE invalid base64.
	badB64 := buildVorbisCommentPayload("v", []string{"METADATA_BLOCK_PICTURE=!!!not-base64!!!"})
	if err := validateVorbisCommentBounds(bytes.NewReader(badB64), int64(len(badB64))); err == nil {
		t.Fatal("expected base64 decode error")
	}

	// validatePictureBlockReader error cases:
	if err := validatePictureBlockReader(bytes.NewReader(nil), 16); err == nil {
		t.Fatal("expected error for blockRem < 32")
	}
	if err := validatePictureBlockReader(bytes.NewReader(nil), 40); err == nil {
		t.Fatal("expected EOF reading picture head")
	}
	// mimeLen out of bounds.
	var p bytes.Buffer
	_ = binary.Write(&p, binary.BigEndian, uint32(3))
	_ = binary.Write(&p, binary.BigEndian, uint32(100))
	if err := validatePictureBlockReader(bytes.NewReader(p.Bytes()), 40); err == nil {
		t.Fatal("expected mimeLen out of bounds")
	}
	// EOF skipping mime.
	p.Reset()
	_ = binary.Write(&p, binary.BigEndian, uint32(3))
	_ = binary.Write(&p, binary.BigEndian, uint32(10))
	p.WriteString("im")
	if err := validatePictureBlockReader(bytes.NewReader(p.Bytes()), 50); err == nil {
		t.Fatal("expected EOF skipping mime")
	}
	// EOF reading descHdr.
	p.Reset()
	_ = binary.Write(&p, binary.BigEndian, uint32(3))
	_ = binary.Write(&p, binary.BigEndian, uint32(0))
	if err := validatePictureBlockReader(bytes.NewReader(p.Bytes()), 40); err == nil {
		t.Fatal("expected EOF reading descHdr")
	}
	// descLen out of bounds.
	p.Reset()
	_ = binary.Write(&p, binary.BigEndian, uint32(3))
	_ = binary.Write(&p, binary.BigEndian, uint32(0))
	_ = binary.Write(&p, binary.BigEndian, uint32(100))
	if err := validatePictureBlockReader(bytes.NewReader(p.Bytes()), 40); err == nil {
		t.Fatal("expected descLen out of bounds")
	}
	// EOF skipping desc+16.
	p.Reset()
	_ = binary.Write(&p, binary.BigEndian, uint32(3))
	_ = binary.Write(&p, binary.BigEndian, uint32(0))
	_ = binary.Write(&p, binary.BigEndian, uint32(4))
	p.WriteString("desc")
	if err := validatePictureBlockReader(bytes.NewReader(p.Bytes()), 50); err == nil {
		t.Fatal("expected EOF skipping desc+16")
	}
	// EOF reading dataHdr.
	p.Reset()
	_ = binary.Write(&p, binary.BigEndian, uint32(3))
	_ = binary.Write(&p, binary.BigEndian, uint32(0))
	_ = binary.Write(&p, binary.BigEndian, uint32(0))
	p.Write(make([]byte, 16))
	if err := validatePictureBlockReader(bytes.NewReader(p.Bytes()), 40); err == nil {
		t.Fatal("expected EOF reading dataHdr")
	}
}

func TestExtractISRC_NormalizeRawISRC_AndProviderStubs(t *testing.T) {
	if got := extractISRC(nil); got != "" {
		t.Fatalf("extractISRC(nil) = %q, want empty", got)
	}
	if got := extractISRC(map[string]any{"artist": "X", "tsrc": []string{"bad", "GB-AYE-00-00351"}}); got != "GBAYE0000351" {
		t.Fatalf("extractISRC([]string) = %q", got)
	}
	if got := normalizeRawISRC([]string{"bad"}); got != "" {
		t.Fatalf("normalizeRawISRC(all bad []string) = %q, want empty", got)
	}
	if got := normalizeRawISRC([]byte("GBAYE0000351")); got != "GBAYE0000351" {
		t.Fatalf("normalizeRawISRC([]byte) = %q", got)
	}
	if got := normalizeRawISRC(testStringer("GBAYE0000351")); got != "GBAYE0000351" {
		t.Fatalf("normalizeRawISRC(Stringer) = %q", got)
	}
	if got := normalizeRawISRC(12345); got != "" {
		t.Fatalf("normalizeRawISRC(int) = %q, want empty", got)
	}

	ctx := context.Background()
	p := &Provider{
		tracks: []provider.Track{
			{ID: "local:1", Title: "One", Artist: "A", Album: "Alb1", Genres: []string{"", "Jazz"}},
			{ID: "local:2", Title: "Two", Artist: "B", Album: "Alb1", Genres: []string{"Jazz"}},
			{ID: "local:3", Title: "Three", Artist: "C", Album: "Alb2", Genres: []string{"Solo"}},
		},
	}

	if got, err := p.GetPlaylistTracks(ctx, "pl"); err != nil || got != nil {
		t.Fatalf("GetPlaylistTracks = (%v, %v)", got, err)
	}
	if got, err := p.GetLibraryAlbumTracks(ctx, "local-album:Alb1"); err != nil || len(got) != 2 {
		t.Fatalf("GetLibraryAlbumTracks = (%v, %v), want 2 tracks", got, err)
	}
	if got, err := p.GetCatalogPlaylistTracks(ctx, "pl"); err != nil || got != nil {
		t.Fatalf("GetCatalogPlaylistTracks = (%v, %v)", got, err)
	}
	if got, err := p.GetArtistAlbums(ctx, "a"); err != nil || got != nil {
		t.Fatalf("GetArtistAlbums = (%v, %v)", got, err)
	}
	if err := p.AddToPlaylist(ctx, "pl", "local:1"); err != nil {
		t.Fatalf("AddToPlaylist = %v", err)
	}
	if got, err := p.GetStationTracks(ctx, "st"); err != nil || got != nil {
		t.Fatalf("GetStationTracks = (%v, %v)", got, err)
	}
	groups, err := p.GetRecommendations(ctx)
	if err != nil || len(groups) != 1 || groups[0].Title != "Jazz" || len(groups[0].Items) != 2 {
		t.Fatalf("GetRecommendations = (%+v, %v), want 1 Jazz group of 2", groups, err)
	}
}
