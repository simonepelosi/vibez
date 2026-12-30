package mp4

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

func mkBox(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out))) //nolint:gosec // G115: small test box
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func mkBox64(typ string, payload []byte) []byte {
	out := make([]byte, 16+len(payload))
	binary.BigEndian.PutUint32(out[0:4], 1)
	copy(out[4:8], typ)
	binary.BigEndian.PutUint64(out[8:16], uint64(len(out)))
	copy(out[16:], payload)
	return out
}

func mkFullBox(typ string, versionFlags uint32, rest []byte) []byte {
	p := make([]byte, 4+len(rest))
	binary.BigEndian.PutUint32(p[0:4], versionFlags)
	copy(p[4:], rest)
	return mkBox(typ, p)
}

func TestDescriptorsBoxesAndAudioConfigCoverage(t *testing.T) {
	// readDescriptorHeader edge cases
	if _, _, _, ok := readDescriptorHeader(nil, 0); ok {
		t.Fatal("expected false on empty")
	}
	if _, _, _, ok := readDescriptorHeader([]byte{0x03}, 0); ok {
		t.Fatal("expected false on truncated length")
	}
	if _, _, _, ok := readDescriptorHeader([]byte{0x03, 0x80, 0x80, 0x80, 0x80}, 0); ok {
		t.Fatal("expected false on 4 continuation bytes")
	}

	// applyAudioSpecificConfig edge cases + HE-AAC (objType=5 -> 2)
	var cfg AudioConfig
	if applyAudioSpecificConfig([]byte{0x12}, &cfg) {
		t.Fatal("expected false for <2 bytes")
	}
	// objType=0 invalid
	if applyAudioSpecificConfig([]byte{0x00, 0x00}, &cfg) {
		t.Fatal("expected false for objType=0")
	}
	// objType=5 (00101), freqIdx=4 (0100), chanCfg=2 (0010) => b1=(5<<3)|(4>>1)=0x2A, b2=((4&1)<<7)|(2<<3)=0x10
	if !applyAudioSpecificConfig([]byte{0x2A, 0x10}, &cfg) || cfg.ObjectType != 2 || cfg.FreqIndex != 4 || cfg.ChanConfig != 2 {
		t.Fatalf("HE-AAC applyAudioSpecificConfig = %+v", cfg)
	}

	// readBMFFBox edge cases
	if _, _, _, ok := readBMFFBox([]byte{0, 0, 0, 8, 'a', 'b', 'c', 'd'}, -1); ok {
		t.Fatal("expected false for negative offset")
	}
	// size32 == 0 (extends to EOF)
	if typ, hdr, end, ok := readBMFFBox([]byte{0, 0, 0, 0, 'f', 'r', 'e', 'e', 1, 2}, 0); !ok || typ != "free" || hdr != 8 || end != 10 {
		t.Fatalf("size32==0: (%q, %d, %d, %v)", typ, hdr, end, ok)
	}
	// size32 == 1 truncated (<16)
	if _, _, _, ok := readBMFFBox([]byte{0, 0, 0, 1, 'm', 'd', 'a', 't', 0, 0}, 0); ok {
		t.Fatal("expected false for truncated 64-bit box")
	}
	// size32 == 1 with size64 < 16
	bad64 := make([]byte, 16)
	binary.BigEndian.PutUint32(bad64[0:4], 1)
	copy(bad64[4:8], "mdat")
	binary.BigEndian.PutUint64(bad64[8:16], 12)
	if _, _, _, ok := readBMFFBox(bad64, 0); ok {
		t.Fatal("expected false for size64 < 16")
	}
	// valid 64-bit box
	box64 := mkBox64("mdat", []byte{1, 2, 3})
	if typ, hdr, end, ok := readBMFFBox(box64, 0); !ok || typ != "mdat" || hdr != 16 || end != 19 {
		t.Fatalf("valid 64-bit box: (%q, %d, %d, %v)", typ, hdr, end, ok)
	}
	// size32 < 8
	if _, _, _, ok := readBMFFBox([]byte{0, 0, 0, 4, 'a', 'b', 'c', 'd'}, 0); ok {
		t.Fatal("expected false for size32 < 8")
	}

	// findESDSInBoxes: maxBMFFDepth, truncated esds, nested stsd -> mp4a -> esds, enca without esds
	if findESDSInBoxes(nil, 17) != nil {
		t.Fatal("expected nil above maxBMFFDepth")
	}
	// truncated esds (<4 payload bytes)
	truncESDS := mkBox("esds", []byte{0, 0})
	if findESDSInBoxes(truncESDS, 0) != nil {
		t.Fatal("expected nil for truncated esds")
	}
	// stsd -> enca -> esds
	// Full ES_Descriptor with flags 0x80|0x40|0x20 (streamDependence + URL + OCR)
	asc := []byte{0x11, 0x90} // AAC-LC (2), freqIdx=3 (48kHz), chanCfg=2
	var esdsBody bytes.Buffer
	esdsBody.Write([]byte{0x03, 40})         // ES_Descriptor tag + len
	esdsBody.Write([]byte{0x00, 0x01, 0xE0}) // ES_ID + flags (0x80|0x40|0x20)
	esdsBody.Write([]byte{0x00, 0x02})       // dependsOn_ES_ID
	esdsBody.Write([]byte{0x02, 'a', 'b'})   // URLlen=2 + "ab"
	esdsBody.Write([]byte{0x00, 0x03})       // OCR_ES_Id
	esdsBody.Write([]byte{0x04, 17})         // DecoderConfigDescriptor
	esdsBody.Write(make([]byte, 13))         // 13-byte header
	esdsBody.Write([]byte{0x05, 0x02})       // DecSpecificInfo
	esdsBody.Write(asc)

	esdsBox := mkFullBox("esds", 0, esdsBody.Bytes())
	encaPayload := append(make([]byte, 28), esdsBox...)
	stsdPayload := append(make([]byte, 8), mkBox("enca", encaPayload)...)
	moovBox := mkBox("moov", mkBox("trak", mkBox("mdia", mkBox("minf", mkBox("stbl", mkBox("stsd", stsdPayload))))))
	parsed, err := ParseAudioConfig(moovBox)
	if err != nil || parsed.ObjectType != 2 || parsed.FreqIndex != 3 || parsed.ChanConfig != 2 {
		t.Fatalf("ParseAudioConfig(nested enca) = %+v, %v", parsed, err)
	}

	// Non-matching containers (fall-through paths returning nil)
	emptyStsd := mkBox("stsd", append(make([]byte, 8), mkBox("mp4a", make([]byte, 28))...))
	if findESDSInBoxes(mkBox("moov", emptyStsd), 0) != nil {
		t.Fatal("expected nil when no esds exists")
	}

	// Oversized esds payload (>4096 bytes) gets capped
	bigESDS := mkFullBox("esds", 0, append([]byte{0x05, 0x02, 0x11, 0x90}, make([]byte, 5000)...))
	parsedBig, err := ParseAudioConfig(bigESDS)
	if err != nil || parsedBig.FreqIndex != 3 {
		t.Fatalf("ParseAudioConfig(big esds) = %+v, %v", parsedBig, err)
	}

	// MakeADTSHeader
	hdr := MakeADTSHeader(16, DefaultAudioConfig())
	if len(hdr) != 7 || hdr[0] != 0xFF {
		t.Fatalf("MakeADTSHeader = %x", hdr)
	}

	// findChildBox malformed box
	if _, ok := findChildBox([]byte{0, 0, 0, 2, 'a', 'b', 'c', 'd'}, "traf"); ok {
		t.Fatal("expected false on malformed child box")
	}

	// putParseScratch nil + oversized slices reset to nil
	putParseScratch(nil)
	bigSC := &parseScratch{
		samplesEnc:  make([]sampleEncSlot, 0, 9000),
		sampleSizes: make([]int, 0, 9000),
		samples:     make([]EncryptedSample, 0, 9000),
		subPool:     make([]Subsample, 0, 20000),
	}
	putParseScratch(bigSC)
	if bigSC.samplesEnc != nil || bigSC.sampleSizes != nil || bigSC.samples != nil || bigSC.subPool != nil {
		t.Fatal("expected oversized scratch slices to be dropped")
	}
}

func makeSegment(sencBody, trunBody, mdatPayload []byte, omitMoof, omitTraf, omitSenc, omitTrun, omitMdat bool) []byte {
	var trafPayload []byte
	if !omitSenc {
		trafPayload = append(trafPayload, mkBox("senc", sencBody)...)
	}
	if !omitTrun {
		trafPayload = append(trafPayload, mkBox("trun", trunBody)...)
	}
	var moofPayload []byte
	if !omitTraf {
		moofPayload = append(moofPayload, mkBox("traf", trafPayload)...)
	}
	var seg []byte
	if !omitMoof {
		seg = append(seg, mkBox("moof", moofPayload)...)
	}
	if !omitMdat {
		seg = append(seg, mkBox("mdat", mdatPayload)...)
	}
	return seg
}

func TestParseAndDecryptSegmentCoverage(t *testing.T) {
	sc := getParseScratch()
	defer putParseScratch(sc)

	// Short segment & malformed top-level box
	if _, _, err := parseSegmentSamples([]byte{1, 2, 3}, sc); err == nil {
		t.Fatal("expected short segment error")
	}
	if _, _, err := parseSegmentSamples([]byte{0, 0, 0, 4, 'm', 'o', 'o', 'f'}, sc); err == nil {
		t.Fatal("expected malformed box error")
	}
	// Missing moof, traf, senc
	if _, _, err := parseSegmentSamples(mkBox("mdat", []byte{1}), sc); err == nil {
		t.Fatal("expected missing moof error")
	}
	if _, _, err := parseSegmentSamples(makeSegment(nil, nil, nil, false, true, true, true, true), sc); err == nil {
		t.Fatal("expected missing traf error")
	}
	// Malformed box inside traf
	badTraf := mkBox("moof", mkBox("traf", []byte{0, 0, 0, 2, 's', 'e', 'n', 'c'}))
	if _, _, err := parseSegmentSamples(badTraf, sc); err == nil {
		t.Fatal("expected malformed box inside traf error")
	}
	if _, _, err := parseSegmentSamples(makeSegment(nil, nil, nil, false, false, true, true, true), sc); err == nil {
		t.Fatal("expected missing senc error")
	}
	// Truncated senc (<8 bytes)
	if _, _, err := parseSegmentSamples(makeSegment([]byte{0, 0, 0, 0}, nil, nil, false, false, false, true, true), sc); err == nil {
		t.Fatal("expected truncated senc error")
	}
	// Excessive sample count in senc
	sencBadCnt := make([]byte, 8)
	binary.BigEndian.PutUint32(sencBadCnt[4:8], 100)
	if _, _, err := parseSegmentSamples(makeSegment(sencBadCnt, nil, nil, false, false, false, true, true), sc); err == nil {
		t.Fatal("expected excessive senc sample count error")
	}

	// Invalid senc length for 1 sample (10 bytes instead of 8 or 16)
	sencBadLen := make([]byte, 8+10)
	binary.BigEndian.PutUint32(sencBadLen[4:8], 1)
	if _, _, err := parseSegmentSamples(makeSegment(sencBadLen, nil, nil, false, false, false, true, true), sc); err == nil {
		t.Fatal("expected invalid senc length error")
	}

	// 16-byte IV path (valid) + missing trun
	senc16 := make([]byte, 8+16)
	binary.BigEndian.PutUint32(senc16[4:8], 1)
	if _, _, err := parseSegmentSamples(makeSegment(senc16, nil, nil, false, false, false, true, true), sc); err == nil {
		t.Fatal("expected missing trun error")
	}

	// hasSubsamples errors:
	// 1) EOF in IVs (sampleCount=2, len=16, first sample uses 8B IV + 2B subCount=0 = 10B, second sample only has 6B left)
	sencSubEOFIV := make([]byte, 8+16)
	binary.BigEndian.PutUint32(sencSubEOFIV[0:4], 0x02) // hasSubsamples
	binary.BigEndian.PutUint32(sencSubEOFIV[4:8], 2)
	if _, _, err := parseSegmentSamples(makeSegment(sencSubEOFIV, nil, nil, false, false, false, true, true), sc); err == nil {
		t.Fatal("expected EOF in senc IVs error")
	}
	// 2) EOF in subsamples count (1 sample, exactly 8B IV, 0B left for subCount)
	sencSubEOFCnt := make([]byte, 8+8)
	binary.BigEndian.PutUint32(sencSubEOFCnt[0:4], 0x02)
	binary.BigEndian.PutUint32(sencSubEOFCnt[4:8], 1)
	if _, _, err := parseSegmentSamples(makeSegment(sencSubEOFCnt, nil, nil, false, false, false, true, true), sc); err == nil {
		t.Fatal("expected EOF in senc subsamples count error")
	}
	// 3) Invalid subsample count (> remaining/6)
	sencSubBadCnt := make([]byte, 8+10)
	binary.BigEndian.PutUint32(sencSubBadCnt[0:4], 0x02)
	binary.BigEndian.PutUint32(sencSubBadCnt[4:8], 1)
	binary.BigEndian.PutUint16(sencSubBadCnt[16:18], 5)
	if _, _, err := parseSegmentSamples(makeSegment(sencSubBadCnt, nil, nil, false, false, false, true, true), sc); err == nil {
		t.Fatal("expected invalid subsample count error")
	}
	// 4) Trailing bytes in senc with subsamples
	sencSubTrailing := make([]byte, 8+11)
	binary.BigEndian.PutUint32(sencSubTrailing[0:4], 0x02)
	binary.BigEndian.PutUint32(sencSubTrailing[4:8], 1)
	binary.BigEndian.PutUint16(sencSubTrailing[16:18], 0)
	if _, _, err := parseSegmentSamples(makeSegment(sencSubTrailing, nil, nil, false, false, false, true, true), sc); err == nil {
		t.Fatal("expected trailing bytes in senc error")
	}

	// Valid 1-sample senc (8-byte IV) for trun error tests
	senc1 := make([]byte, 8+8)
	binary.BigEndian.PutUint32(senc1[4:8], 1)

	// Truncated trun (<8 bytes)
	if _, _, err := parseSegmentSamples(makeSegment(senc1, []byte{0, 0, 0, 0}, nil, false, false, false, false, true), sc); err == nil {
		t.Fatal("expected truncated trun error")
	}
	// Sample count mismatch
	trunMismatch := make([]byte, 8)
	binary.BigEndian.PutUint32(trunMismatch[4:8], 2)
	if _, _, err := parseSegmentSamples(makeSegment(senc1, trunMismatch, nil, false, false, false, false, true), sc); err == nil {
		t.Fatal("expected sample count mismatch error")
	}
	// Truncated trun data_offset (flag 0x01)
	trunTruncOff := make([]byte, 8)
	binary.BigEndian.PutUint32(trunTruncOff[0:4], 0x01)
	binary.BigEndian.PutUint32(trunTruncOff[4:8], 1)
	if _, _, err := parseSegmentSamples(makeSegment(senc1, trunTruncOff, nil, false, false, false, false, true), sc); err == nil {
		t.Fatal("expected truncated trun data_offset error")
	}
	// Truncated trun first_sample_flags (flag 0x04)
	trunTruncFirst := make([]byte, 8)
	binary.BigEndian.PutUint32(trunTruncFirst[0:4], 0x04)
	binary.BigEndian.PutUint32(trunTruncFirst[4:8], 1)
	if _, _, err := parseSegmentSamples(makeSegment(senc1, trunTruncFirst, nil, false, false, false, false, true), sc); err == nil {
		t.Fatal("expected truncated trun first_sample_flags error")
	}
	// Truncated trun sample entries (flag 0x100|0x200|0x400|0x800 needs 16B)
	trunTruncEnt := make([]byte, 12)
	binary.BigEndian.PutUint32(trunTruncEnt[0:4], 0x04|0x100|0x200|0x400|0x800)
	binary.BigEndian.PutUint32(trunTruncEnt[4:8], 1)
	if _, _, err := parseSegmentSamples(makeSegment(senc1, trunTruncEnt, nil, false, false, false, false, true), sc); err == nil {
		t.Fatal("expected truncated trun sample entries error")
	}
	// Excessive sample size (>16 MiB)
	trunHugeSz := make([]byte, 12)
	binary.BigEndian.PutUint32(trunHugeSz[0:4], 0x200)
	binary.BigEndian.PutUint32(trunHugeSz[4:8], 1)
	binary.BigEndian.PutUint32(trunHugeSz[8:12], (16<<20)+1)
	if _, _, err := parseSegmentSamples(makeSegment(senc1, trunHugeSz, nil, false, false, false, false, true), sc); err == nil {
		t.Fatal("expected excessive sample size error")
	}
	// Missing mdat (valid trun with all optional flags: first_sample_flags + duration + flags + compTime, no size)
	trunNoSize := make([]byte, 8+4+12)
	binary.BigEndian.PutUint32(trunNoSize[0:4], 0x04|0x100|0x400|0x800)
	binary.BigEndian.PutUint32(trunNoSize[4:8], 1)
	if _, _, err := parseSegmentSamples(makeSegment(senc1, trunNoSize, nil, false, false, false, false, true), sc); err == nil {
		t.Fatal("expected missing mdat error")
	}
	// Valid segment with trunNoSize (0-byte sample) + mdat
	if samples, _, err := parseSegmentSamples(makeSegment(senc1, trunNoSize, []byte{1, 2}, false, false, false, false, false), sc); err != nil || len(samples) != 1 || len(samples[0].Data) != 0 {
		t.Fatalf("valid no-size trun: (%v, %v)", samples, err)
	}
	// Invalid dataOffset pointing outside mdat
	trunBadOff := make([]byte, 16)
	binary.BigEndian.PutUint32(trunBadOff[0:4], 0x01|0x200)
	binary.BigEndian.PutUint32(trunBadOff[4:8], 1)
	binary.BigEndian.PutUint32(trunBadOff[8:12], 99999) // way past mdat
	binary.BigEndian.PutUint32(trunBadOff[12:16], 4)
	if _, _, err := parseSegmentSamples(makeSegment(senc1, trunBadOff, []byte{1, 2, 3, 4}, false, false, false, false, false), sc); err == nil {
		t.Fatal("expected invalid dataOffset error")
	}
	// Sample exceeds mdat bounds
	trunTooBig := make([]byte, 12)
	binary.BigEndian.PutUint32(trunTooBig[0:4], 0x200)
	binary.BigEndian.PutUint32(trunTooBig[4:8], 1)
	binary.BigEndian.PutUint32(trunTooBig[8:12], 10)
	if _, _, err := parseSegmentSamples(makeSegment(senc1, trunTooBig, []byte{1, 2, 3, 4}, false, false, false, false, false), sc); err == nil {
		t.Fatal("expected sample exceeds mdat bounds error")
	}

	// Valid segment for DecryptSegment / DecryptSegmentBatch error paths
	trunOK := make([]byte, 12)
	binary.BigEndian.PutUint32(trunOK[0:4], 0x200)
	binary.BigEndian.PutUint32(trunOK[4:8], 1)
	binary.BigEndian.PutUint32(trunOK[8:12], 4)
	validSeg := makeSegment(senc1, trunOK, []byte{1, 2, 3, 4}, false, false, false, false, false)

	// DecryptSegmentInto: parse error, decrypt error, ADTS > 8184 error, preallocated dst reuse
	if _, err := DecryptSegment([]byte{1, 2}, nil, DefaultAudioConfig(), nil); err == nil {
		t.Fatal("expected DecryptSegment parse error")
	}
	if _, err := DecryptSegment(validSeg, nil, DefaultAudioConfig(), func(_, _, _ []byte, _ []Subsample) ([]byte, error) {
		return nil, errors.New("dec err")
	}); err == nil {
		t.Fatal("expected DecryptSegment decrypt error")
	}
	if _, err := DecryptSegment(validSeg, nil, DefaultAudioConfig(), func(_, _, _ []byte, _ []Subsample) ([]byte, error) {
		return make([]byte, 9000), nil
	}); err == nil {
		t.Fatal("expected DecryptSegment ADTS limit error")
	}
	dst := make([]byte, 0, 64)
	if out, err := DecryptSegmentInto(dst, validSeg, nil, DefaultAudioConfig(), func(_, _, in []byte, _ []Subsample) ([]byte, error) {
		return in, nil
	}); err != nil || len(out) != 11 {
		t.Fatalf("DecryptSegmentInto = (%d, %v)", len(out), err)
	}

	// DecryptSegmentBatchInto: parse error, batch error, count mismatch, ADTS limit error
	if _, err := DecryptSegmentBatch([]byte{1, 2}, nil, DefaultAudioConfig(), nil); err == nil {
		t.Fatal("expected DecryptSegmentBatch parse error")
	}
	if _, err := DecryptSegmentBatch(validSeg, nil, DefaultAudioConfig(), func(_ []byte, _ []EncryptedSample) ([][]byte, error) {
		return nil, errors.New("batch err")
	}); err == nil {
		t.Fatal("expected DecryptSegmentBatch decrypt error")
	}
	if _, err := DecryptSegmentBatch(validSeg, nil, DefaultAudioConfig(), func(_ []byte, _ []EncryptedSample) ([][]byte, error) {
		return nil, nil
	}); err == nil {
		t.Fatal("expected DecryptSegmentBatch count mismatch error")
	}
	if _, err := DecryptSegmentBatch(validSeg, nil, DefaultAudioConfig(), func(_ []byte, _ []EncryptedSample) ([][]byte, error) {
		return [][]byte{make([]byte, 9000)}, nil
	}); err == nil {
		t.Fatal("expected DecryptSegmentBatch ADTS limit error")
	}
}
