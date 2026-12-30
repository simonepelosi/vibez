package local

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/dhowden/tag"
)

func TestFLACMetadata_AllGettersAndRaw(t *testing.T) {
	m := &flacMetadata{
		title:       "T",
		album:       "Al",
		artist:      "Ar",
		albumArtist: "AA",
		composer:    "Comp",
		genre:       "Jazz",
		year:        2024,
		track:       3,
		trackTotal:  10,
		disc:        1,
		discTotal:   2,
		comment:     "Nice",
		lyrics:      "La la",
	}
	if m.Format() != tag.VORBIS || m.FileType() != tag.FLAC {
		t.Fatalf("Format/FileType = (%v, %v)", m.Format(), m.FileType())
	}
	if m.AlbumArtist() != "AA" || m.Composer() != "Comp" || m.Lyrics() != "La la" || m.Comment() != "Nice" {
		t.Fatalf("unexpected getters: %+v", m)
	}
	if m.Raw() != nil {
		t.Fatalf("Raw() with empty ISRC = %v, want nil", m.Raw())
	}
	m.isrc = "USQX91300105"
	if got := m.Raw()["isrc"]; got != "USQX91300105" {
		t.Fatalf("Raw()[isrc] = %v, want USQX91300105", got)
	}
}

func TestReadFLACSinglePass_ErrorPaths(t *testing.T) {
	// 1. Truncated block header.
	if _, _, err := readFLACSinglePass(bytes.NewReader([]byte{0x80, 0x00}), 6); err == nil {
		t.Fatal("expected error on truncated block header")
	}
	// 2. Block length exceeds fileSize - curPos.
	if _, _, err := readFLACSinglePass(bytes.NewReader([]byte{0x81, 0x00, 0x00, 0x20}), 10); err == nil {
		t.Fatal("expected error when blockLen > fileSize-curPos")
	}
	// 3. Truncated STREAMINFO payload (fileSize permits blockLen, reader runs out).
	if _, _, err := readFLACSinglePass(bytes.NewReader([]byte{0x80, 0x00, 0x00, 0x22, 1, 2, 3}), 100); err == nil {
		t.Fatal("expected error on truncated STREAMINFO read")
	}
	// 4. Seek error after non-last block.
	frs := &faultReadSeeker{
		r:          bytes.NewReader([]byte{0x01, 0x00, 0x00, 0x02, 0xAA, 0xBB, 0x81, 0x00, 0x00, 0x00}),
		failSeekAt: 1,
	}
	if _, _, err := readFLACSinglePass(frs, 100); err == nil {
		t.Fatal("expected seek error after non-last block")
	}
	// 5. Exceeding maxMetadataBlocks.
	var many bytes.Buffer
	for range maxMetadataBlocks + 1 {
		many.Write([]byte{0x01, 0x00, 0x00, 0x00})
	}
	if _, _, err := readFLACSinglePass(bytes.NewReader(many.Bytes()), int64(4+many.Len())); err == nil {
		t.Fatal("expected block count exceeded error")
	}
}

func TestParseFLACVorbisCommentAndBytes_EdgeCases(t *testing.T) {
	meta := &flacMetadata{}

	// blockLen < 8.
	if err := parseFLACVorbisComment(bytes.NewReader(nil), 0, 4, meta); err == nil {
		t.Fatal("expected error for blockLen < 8")
	}
	// blockLen > 4096 && blockLen <= flacInlineVorbisMax (allocates fresh buffer).
	bigInline := buildVorbisCommentPayload("vibez", []string{"COMMENT=" + strings.Repeat("x", 5000)})
	if err := parseFLACVorbisComment(bytes.NewReader(bigInline), 0, int64(len(bigInline)), meta); err != nil {
		t.Fatalf("parseFLACVorbisComment(5KB inline): %v", err)
	}
	if len(meta.comment) != 5000 {
		t.Fatalf("meta.comment len = %d, want 5000", len(meta.comment))
	}
	// Inline ReadFull error.
	if err := parseFLACVorbisComment(bytes.NewReader([]byte{1, 2}), 0, 16, meta); err == nil {
		t.Fatal("expected ReadFull error for short inline comment block")
	}

	// parseVorbisCommentBytes error paths.
	if err := parseVorbisCommentBytes([]byte{1, 2, 3}, meta); err == nil {
		t.Fatal("expected error for len(buf) < 8")
	}
	// commentsLen > maxVorbisComments.
	var badCount bytes.Buffer
	_ = binary.Write(&badCount, binary.LittleEndian, uint32(0))
	_ = binary.Write(&badCount, binary.LittleEndian, uint32(maxVorbisComments+1))
	if err := parseVorbisCommentBytes(badCount.Bytes(), meta); err == nil {
		t.Fatal("expected error for commentsLen > maxVorbisComments")
	}
	// rem < 4 on second comment entry (commentsLen=2, rem=10, entry1 consumes 4+4=8 -> rem=2).
	var shortSecond bytes.Buffer
	_ = binary.Write(&shortSecond, binary.LittleEndian, uint32(0)) // vendorLen=0
	_ = binary.Write(&shortSecond, binary.LittleEndian, uint32(2)) // commentsLen=2 (2*4=8 <= 10)
	_ = binary.Write(&shortSecond, binary.LittleEndian, uint32(4)) // entry1 len=4
	shortSecond.WriteString("A=B1")
	shortSecond.Write([]byte{0x00, 0x00}) // only 2 bytes left (< 4)
	if err := parseVorbisCommentBytes(shortSecond.Bytes(), meta); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("shortSecond err = %v, want io.ErrUnexpectedEOF", err)
	}
	// entry length > rem.
	var hugeEntry bytes.Buffer
	_ = binary.Write(&hugeEntry, binary.LittleEndian, uint32(0))
	_ = binary.Write(&hugeEntry, binary.LittleEndian, uint32(1))
	_ = binary.Write(&hugeEntry, binary.LittleEndian, uint32(999))
	if err := parseVorbisCommentBytes(hugeEntry.Bytes(), meta); err == nil {
		t.Fatal("expected error for entry len > rem")
	}
}

func TestParseVorbisCommentStream_AllBranches(t *testing.T) {
	// 1. Empty reader (vendorLen ReadFull error).
	if err := parseVorbisCommentStream(bytes.NewReader(nil), 0, 16, &flacMetadata{}); err == nil {
		t.Fatal("expected error on empty reader")
	}
	// 2. vendorLen > rem-4.
	var b bytes.Buffer
	_ = binary.Write(&b, binary.LittleEndian, uint32(100))
	if err := parseVorbisCommentStream(bytes.NewReader(b.Bytes()), 0, 16, &flacMetadata{}); err == nil {
		t.Fatal("expected error for huge vendorLen")
	}
	// 3. Seek error after vendorLen.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(2))
	b.WriteString("ab")
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	if err := parseVorbisCommentStream(&faultReadSeeker{r: bytes.NewReader(b.Bytes()), failSeekAt: 1}, 0, int64(b.Len()), &flacMetadata{}); err == nil {
		t.Fatal("expected seek error after vendor")
	}
	// 4. EOF reading commentsLen.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	if err := parseVorbisCommentStream(bytes.NewReader(b.Bytes()), 0, 16, &flacMetadata{}); err == nil {
		t.Fatal("expected EOF reading commentsLen")
	}
	// 5. commentsLen out of bounds.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(maxVorbisComments+1))
	if err := parseVorbisCommentStream(bytes.NewReader(b.Bytes()), 0, 16, &flacMetadata{}); err == nil {
		t.Fatal("expected error for commentsLen out of bounds")
	}
	// 6. EOF reading entry length.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(1))
	if err := parseVorbisCommentStream(bytes.NewReader(b.Bytes()), 0, 16, &flacMetadata{}); err == nil {
		t.Fatal("expected EOF reading entry length")
	}
	// 7. Entry length out of bounds.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(999))
	if err := parseVorbisCommentStream(bytes.NewReader(b.Bytes()), 0, 16, &flacMetadata{}); err == nil {
		t.Fatal("expected error for entry length out of bounds")
	}
	// 8. l > len(picKey), EOF reading prefix.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(40))
	b.WriteString("SHORT")
	if err := parseVorbisCommentStream(bytes.NewReader(b.Bytes()), 0, 100, &flacMetadata{}); err == nil {
		t.Fatal("expected EOF reading prefix")
	}
	// 9. METADATA_BLOCK_PICTURE with bad picture payload.
	badPic := buildPictureBlockPayload(3, "image/png", "", 0x7fffffff, []byte("x"))
	badPicComment := "METADATA_BLOCK_PICTURE=" + base64.StdEncoding.EncodeToString(badPic)
	vcBadPic := buildVorbisCommentPayload("v", []string{badPicComment})
	if err := parseVorbisCommentStream(bytes.NewReader(vcBadPic), 0, int64(len(vcBadPic)), &flacMetadata{}); err == nil {
		t.Fatal("expected bad picture error in stream")
	}
	// 10. Valid METADATA_BLOCK_PICTURE followed by seek error.
	goodPic := buildPictureBlockPayload(3, "image/png", "", 4, []byte{1, 2, 3, 4})
	goodPicComment := "METADATA_BLOCK_PICTURE=" + base64.StdEncoding.EncodeToString(goodPic)
	vcGoodPic := buildVorbisCommentPayload("v", []string{goodPicComment})
	frsPicSeek := &faultReadSeeker{r: bytes.NewReader(vcGoodPic), failSeekAt: 2} // 1: after vendor, 2: after picture
	if err := parseVorbisCommentStream(frsPicSeek, 0, int64(len(vcGoodPic)), &flacMetadata{}); err == nil {
		t.Fatal("expected seek error after picture in stream")
	}
	// 11. l > len(picKey), non-picture:
	//     - l <= len(scratch) (40 bytes)
	//     - len(scratch) < l <= flacMaxValueBytes (600 bytes)
	//     - l > flacMaxValueBytes (skipped via seek)
	medVal := strings.Repeat("a", 40)
	longVal := strings.Repeat("b", 600)
	hugeVal := strings.Repeat("c", flacMaxValueBytes+16)
	vcMixed := buildVorbisCommentPayload("v", []string{
		"ALBUM=" + medVal,
		"COMMENT=" + longVal,
		"LYRICS=" + hugeVal,
		"TITLE=Final",
	})
	meta := &flacMetadata{}
	if err := parseVorbisCommentStream(bytes.NewReader(vcMixed), 0, int64(len(vcMixed)), meta); err != nil {
		t.Fatalf("parseVorbisCommentStream(mixed): %v", err)
	}
	if meta.album != medVal || meta.comment != longVal || meta.title != "Final" || meta.lyrics != "" {
		t.Fatalf("unexpected streamed metadata: album=%d comment=%d title=%q lyrics=%d",
			len(meta.album), len(meta.comment), meta.title, len(meta.lyrics))
	}

	// 12. l <= flacMaxValueBytes non-picture truncated after prefix.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(40))
	b.WriteString("ALBUM=1234567890123456789") // 25 bytes (> len(picKey)=23, < 40)
	if err := parseVorbisCommentStream(bytes.NewReader(b.Bytes()), 0, 100, &flacMetadata{}); err == nil {
		t.Fatal("expected EOF reading remainder of entry")
	}

	// 13. l > flacMaxValueBytes seek error.
	vcHuge := buildVorbisCommentPayload("v", []string{"LYRICS=" + hugeVal})
	frsHugeSeek := &faultReadSeeker{r: bytes.NewReader(vcHuge), failSeekAt: 2}
	if err := parseVorbisCommentStream(frsHugeSeek, 0, int64(len(vcHuge)), &flacMetadata{}); err == nil {
		t.Fatal("expected seek error skipping huge entry")
	}

	// 14. l <= len(picKey) truncated entry read error.
	b.Reset()
	_ = binary.Write(&b, binary.LittleEndian, uint32(0))
	_ = binary.Write(&b, binary.LittleEndian, uint32(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(10))
	b.WriteString("TINY")
	if err := parseVorbisCommentStream(bytes.NewReader(b.Bytes()), 0, 100, &flacMetadata{}); err == nil {
		t.Fatal("expected EOF reading short entry")
	}
}

func TestValidateBase64PictureBounds_AndVorbisEntries(t *testing.T) {
	if err := validateBase64PictureBounds(bytes.NewReader(nil), maxVorbisPicBase64Bytes+1); err == nil {
		t.Fatal("expected error when encodedLen > maxVorbisPicBase64Bytes")
	}

	meta := &flacMetadata{}
	entries := []string{
		"noequals",
		"=leadingequals",
		"XY=shortkey",
		"ALBUMARTIST=Various",
		"COMPOSER=Mozart",
		"COMMENT=Remaster",
		"LYRICS=Words",
		"TRACKTOTAL=12",
		"TOTALTRACKS=14",
		"DISCTOTAL=2",
		"TOTALDISCS=3",
		"----:com.apple.iTunes:ISRC=USQX91300105",
		"DATE=bad",
		"YEAR=99",
	}
	for _, e := range entries {
		applyVorbisCommentEntry([]byte(e), meta)
	}
	if meta.albumArtist != "Various" || meta.composer != "Mozart" ||
		meta.comment != "Remaster" || meta.lyrics != "Words" ||
		meta.trackTotal != 14 || meta.discTotal != 3 ||
		meta.isrc != "USQX91300105" || meta.year != 0 {
		t.Fatalf("unexpected meta after applyVorbisCommentEntry: %+v", meta)
	}
}
