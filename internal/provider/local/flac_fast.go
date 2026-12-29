package local

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dhowden/tag"
	"github.com/simone-vibes/vibez/internal/provider"
)

// flacMetadata is a lightweight tag.Metadata implementation populated by the
// single-pass FLAC scanner without decoding or retaining embedded PICTURE bytes.
type flacMetadata struct {
	title       string
	album       string
	artist      string
	albumArtist string
	composer    string
	genre       string
	year        int
	track       int
	trackTotal  int
	disc        int
	discTotal   int
	comment     string
	lyrics      string
	isrc        string
}

var _ tag.Metadata = (*flacMetadata)(nil)

func (m *flacMetadata) Format() tag.Format     { return tag.VORBIS }
func (m *flacMetadata) FileType() tag.FileType { return tag.FLAC }
func (m *flacMetadata) Title() string          { return m.title }
func (m *flacMetadata) Album() string          { return m.album }
func (m *flacMetadata) Artist() string         { return m.artist }
func (m *flacMetadata) AlbumArtist() string    { return m.albumArtist }
func (m *flacMetadata) Composer() string       { return m.composer }
func (m *flacMetadata) Genre() string          { return m.genre }
func (m *flacMetadata) Year() int              { return m.year }
func (m *flacMetadata) Track() (int, int)      { return m.track, m.trackTotal }
func (m *flacMetadata) Disc() (int, int)       { return m.disc, m.discTotal }
func (m *flacMetadata) Picture() *tag.Picture  { return nil }
func (m *flacMetadata) Lyrics() string         { return m.lyrics }
func (m *flacMetadata) Comment() string        { return m.comment }

func (m *flacMetadata) Raw() map[string]any {
	if m.isrc == "" {
		return nil
	}
	return map[string]any{"isrc": m.isrc}
}

const (
	flacInlineVorbisMax = 32 << 10 // read small VORBIS_COMMENT blocks in one syscall
	flacMaxValueBytes   = 64 << 10 // cap single text tag entry read into memory
)

// readFLACSinglePass parses a FLAC stream's STREAMINFO duration and
// VORBIS_COMMENT metadata in a single forward pass while validating PICTURE
// block headers and seeking directly past embedded image payloads without
// reading or allocating them.
//
// Expects rs to be positioned right after the 4-byte "fLaC" magic (at offset 4).
func readFLACSinglePass(rs io.ReadSeeker, fileSize int64) (*flacMetadata, time.Duration, error) {
	meta := &flacMetadata{}
	var dur time.Duration

	curPos := int64(4)
	for range maxMetadataBlocks {
		var hdr [4]byte
		if _, err := io.ReadFull(rs, hdr[:]); err != nil {
			return nil, dur, err
		}
		curPos += 4
		last := hdr[0]&0x80 != 0
		typ := hdr[0] & 0x7F
		blockLen := int64(hdr[1])<<16 | int64(hdr[2])<<8 | int64(hdr[3])
		if blockLen < 0 || blockLen > fileSize-curPos || blockLen > maxTagBlockBytes {
			return nil, dur, errors.New("flac metadata block exceeds file or memory bounds")
		}
		blockEnd := curPos + blockLen

		switch typ {
		case 0: // STREAMINFO
			if blockLen >= 18 {
				var si [18]byte
				if _, err := io.ReadFull(rs, si[:]); err != nil {
					return nil, dur, err
				}
				v := binary.BigEndian.Uint64(si[10:18])
				sampleRate := (v >> 44) & 0xFFFFF
				totalSamples := v & 0xFFFFFFFFF
				dur = safeDuration(totalSamples, sampleRate)
			}
		case 4: // VORBIS_COMMENT
			if err := parseFLACVorbisComment(rs, curPos, blockLen, meta); err != nil {
				return nil, dur, err
			}
		case 6: // PICTURE — validate header bounds only, then seek past payload.
			if err := validatePictureBlockReader(io.LimitReader(rs, blockLen), blockLen); err != nil {
				return nil, dur, err
			}
		}

		if last {
			return meta, dur, nil
		}
		if _, err := rs.Seek(blockEnd, io.SeekStart); err != nil {
			return nil, dur, err
		}
		curPos = blockEnd
	}
	return nil, dur, errors.New("flac metadata block count exceeded")
}

var flacVorbisBufPool = sync.Pool{
	New: func() any { return new([4096]byte) },
}

func parseFLACVorbisComment(rs io.ReadSeeker, blockStart, blockLen int64, meta *flacMetadata) error {
	if blockLen < 8 || blockLen > maxTagBlockBytes {
		return errors.New("vorbis comment block out of bounds")
	}
	// Fast path: read small comment blocks in one ReadFull syscall and parse in memory.
	if blockLen <= flacInlineVorbisMax {
		var buf []byte
		if blockLen <= 4096 {
			pooled := flacVorbisBufPool.Get().(*[4096]byte)
			defer flacVorbisBufPool.Put(pooled)
			buf = pooled[:blockLen]
		} else {
			buf = make([]byte, blockLen)
		}
		if _, err := io.ReadFull(rs, buf); err != nil {
			return err
		}
		return parseVorbisCommentBytes(buf, meta)
	}
	return parseVorbisCommentStream(rs, blockStart, blockLen, meta)
}

func parseVorbisCommentBytes(buf []byte, meta *flacMetadata) error {
	if len(buf) < 8 {
		return errors.New("vorbis comment block out of bounds")
	}
	vendorLen := int64(binary.LittleEndian.Uint32(buf[0:4]))
	pos := int64(4)
	rem := int64(len(buf)) - pos
	if vendorLen < 0 || vendorLen > rem-4 || vendorLen > maxTagBlockBytes {
		return errors.New("vorbis vendor length out of bounds")
	}
	pos += vendorLen
	rem -= vendorLen

	commentsLen := binary.LittleEndian.Uint32(buf[pos : pos+4])
	pos += 4
	rem -= 4
	if commentsLen > maxVorbisComments || int64(commentsLen)*4 > rem {
		return errors.New("vorbis comment count out of bounds")
	}

	const picKey = "metadata_block_picture="
	for range commentsLen {
		if rem < 4 {
			return io.ErrUnexpectedEOF
		}
		l := int64(binary.LittleEndian.Uint32(buf[pos : pos+4]))
		pos += 4
		rem -= 4
		if l < 0 || l > rem || l > maxTagBlockBytes {
			return errors.New("vorbis comment entry length out of bounds")
		}
		entry := buf[pos : pos+l]
		pos += l
		rem -= l

		if len(entry) > len(picKey) && strings.EqualFold(string(entry[:len(picKey)]), picKey) {
			b64 := entry[len(picKey):]
			if err := validateBase64PictureBounds(bytes.NewReader(b64), int64(len(b64))); err != nil {
				return err
			}
			continue
		}
		applyVorbisCommentEntry(entry, meta)
	}
	return nil
}

func parseVorbisCommentStream(rs io.ReadSeeker, blockStart, blockLen int64, meta *flacMetadata) error {
	var lenBuf [4]byte
	if _, err := io.ReadFull(rs, lenBuf[:]); err != nil {
		return err
	}
	pos := blockStart + 4
	rem := blockLen - 4
	vendorLen := int64(binary.LittleEndian.Uint32(lenBuf[:]))
	if vendorLen < 0 || vendorLen > rem-4 || vendorLen > maxTagBlockBytes {
		return errors.New("vorbis vendor length out of bounds")
	}
	pos += vendorLen
	rem -= vendorLen
	if _, err := rs.Seek(pos, io.SeekStart); err != nil {
		return err
	}

	if _, err := io.ReadFull(rs, lenBuf[:]); err != nil {
		return err
	}
	pos += 4
	rem -= 4
	commentsLen := binary.LittleEndian.Uint32(lenBuf[:])
	if commentsLen > maxVorbisComments || int64(commentsLen)*4 > rem {
		return errors.New("vorbis comment count out of bounds")
	}

	const picKey = "metadata_block_picture="
	var scratch [512]byte
	for range commentsLen {
		if _, err := io.ReadFull(rs, lenBuf[:]); err != nil {
			return err
		}
		pos += 4
		rem -= 4
		l := int64(binary.LittleEndian.Uint32(lenBuf[:]))
		if l < 0 || l > rem || l > maxTagBlockBytes {
			return errors.New("vorbis comment entry length out of bounds")
		}
		entryEnd := pos + l
		rem -= l

		if l > int64(len(picKey)) {
			var prefix [len(picKey)]byte
			if _, err := io.ReadFull(rs, prefix[:]); err != nil {
				return err
			}
			restLen := l - int64(len(picKey))
			if strings.EqualFold(string(prefix[:]), picKey) {
				if err := validateBase64PictureBounds(io.LimitReader(rs, restLen), restLen); err != nil {
					return err
				}
				if _, err := rs.Seek(entryEnd, io.SeekStart); err != nil {
					return err
				}
				pos = entryEnd
				continue
			}
			if l <= flacMaxValueBytes {
				var entry []byte
				if l <= int64(len(scratch)) {
					entry = scratch[:l]
				} else {
					entry = make([]byte, l)
				}
				copy(entry, prefix[:])
				if _, err := io.ReadFull(rs, entry[len(prefix):]); err != nil {
					return err
				}
				applyVorbisCommentEntry(entry, meta)
				pos = entryEnd
				continue
			}
			if _, err := rs.Seek(entryEnd, io.SeekStart); err != nil {
				return err
			}
			pos = entryEnd
			continue
		}

		entry := scratch[:l]
		if _, err := io.ReadFull(rs, entry); err != nil {
			return err
		}
		applyVorbisCommentEntry(entry, meta)
		pos = entryEnd
	}
	return nil
}

// validateBase64PictureBounds validates a base64-encoded FLAC PICTURE block
// header via streaming base64 decoding without allocating the image payload.
func validateBase64PictureBounds(r io.Reader, encodedLen int64) error {
	if encodedLen > int64(base64.StdEncoding.EncodedLen(maxTagBlockBytes)) {
		return errors.New("vorbis picture base64 exceeds memory bounds")
	}
	maxDecoded := int64(base64.StdEncoding.DecodedLen(int(encodedLen))) //nolint:gosec // G115: bounded by EncodedLen(maxTagBlockBytes)
	dec := base64.NewDecoder(base64.StdEncoding, r)
	return validatePictureBlockReader(dec, maxDecoded)
}

func applyVorbisCommentEntry(entry []byte, meta *flacMetadata) {
	eq := bytes.IndexByte(entry, '=')
	if eq <= 0 {
		return
	}
	key := entry[:eq]
	valBytes := entry[eq+1:]

	switch {
	case asciiEqualFold(key, "title"):
		meta.title = string(valBytes)
	case asciiEqualFold(key, "artist"):
		meta.artist = string(valBytes)
	case asciiEqualFold(key, "album"):
		meta.album = string(valBytes)
	case asciiEqualFold(key, "albumartist"):
		meta.albumArtist = string(valBytes)
	case asciiEqualFold(key, "composer"):
		meta.composer = string(valBytes)
	case asciiEqualFold(key, "genre"):
		meta.genre = string(valBytes)
	case asciiEqualFold(key, "comment"):
		meta.comment = string(valBytes)
	case asciiEqualFold(key, "lyrics"):
		meta.lyrics = string(valBytes)
	case asciiEqualFold(key, "date"), asciiEqualFold(key, "year"):
		if y := parseVorbisYear(valBytes); y > 0 {
			meta.year = y
		}
	case asciiEqualFold(key, "tracknumber"):
		n, tot := parseVorbisIntPair(string(valBytes))
		meta.track = n
		if tot > 0 {
			meta.trackTotal = tot
		}
	case asciiEqualFold(key, "tracktotal"), asciiEqualFold(key, "totaltracks"):
		if n, err := strconv.Atoi(strings.TrimSpace(string(valBytes))); err == nil {
			meta.trackTotal = n
		}
	case asciiEqualFold(key, "discnumber"):
		n, tot := parseVorbisIntPair(string(valBytes))
		meta.disc = n
		if tot > 0 {
			meta.discTotal = tot
		}
	case asciiEqualFold(key, "disctotal"), asciiEqualFold(key, "totaldiscs"):
		if n, err := strconv.Atoi(strings.TrimSpace(string(valBytes))); err == nil {
			meta.discTotal = n
		}
	case asciiEqualFold(key, "isrc"), asciiEqualFold(key, "tsrc"), asciiEqualFold(key, "trc"),
		asciiHasSuffixFold(key, ":isrc"):
		if code := provider.NormalizeISRC(string(valBytes)); code != "" {
			meta.isrc = code
		}
	}
}

func asciiEqualFold(b []byte, lowerTarget string) bool {
	if len(b) != len(lowerTarget) {
		return false
	}
	for i := range len(b) {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerTarget[i] {
			return false
		}
	}
	return true
}

func asciiHasSuffixFold(b []byte, lowerSuffix string) bool {
	if len(b) < len(lowerSuffix) {
		return false
	}
	return asciiEqualFold(b[len(b)-len(lowerSuffix):], lowerSuffix)
}

func parseVorbisIntPair(s string) (int, int) {
	s = strings.TrimSpace(s)
	if before, after, ok := strings.Cut(s, "/"); ok {
		a, _ := strconv.Atoi(strings.TrimSpace(before))
		b, _ := strconv.Atoi(strings.TrimSpace(after))
		return a, b
	}
	a, _ := strconv.Atoi(s)
	return a, 0
}

func parseVorbisYear(b []byte) int {
	s := strings.TrimSpace(string(b))
	if len(s) >= 4 {
		if y, err := strconv.Atoi(s[:4]); err == nil {
			return y
		}
	}
	return 0
}
