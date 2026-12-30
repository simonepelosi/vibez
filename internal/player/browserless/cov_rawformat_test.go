package browserless

import (
	"encoding/binary"
	"slices"
	"testing"
	"time"
)

func TestCovMP3DurationVariants(t *testing.T) {
	// 1. ID3v2 header with footer flag (head[5] & 0x10 != 0) plus false sync headers before a valid frame.
	tag := make([]byte, 10+16+10)
	copy(tag, []byte{'I', 'D', '3', 4, 0, 0x10, 0, 0, 0, 16})
	// Invalid sync headers before valid frame:
	// - version == 1 (0xeb)
	// - layer != 1 (0xf9)
	// - brIdx == 0 (0x00)
	// - brIdx == 15 (0xf0)
	// - srIdx == 3 (0xbc)
	noise := []byte{
		0x00,
		0xff, 0xeb, 0xb0, 0x00,
		0xff, 0xf9, 0xb0, 0x00,
		0xff, 0xfb, 0x00, 0x00,
		0xff, 0xfb, 0xf0, 0x00,
		0xff, 0xfb, 0xbc, 0x00,
	}
	frame := mp3Frame()
	head := slices.Concat(tag, noise, frame)
	offset := int64(len(tag) + len(noise))
	size := offset + 192000/8*5
	dur, ok := mp3Duration(head, size)
	if !ok || dur != 5*time.Second {
		t.Fatalf("mp3Duration(ID3 footer + noise) = (%v, %v), want (5s, true)", dur, ok)
	}

	// 2. MPEG-1 mono (version == 3, mono == true -> side = 17) with "Info" header.
	m1Mono := make([]byte, 64)
	copy(m1Mono, []byte{0xff, 0xfb, 0xb0, 0xc0})
	x := 4 + 17
	copy(m1Mono[x:], "Info")
	binary.BigEndian.PutUint32(m1Mono[x+4:], 1)
	binary.BigEndian.PutUint32(m1Mono[x+8:], 100)
	dur, ok = mp3Duration(m1Mono, 1<<20)
	want := time.Duration(100 * 1152 * int64(time.Second) / 44100)
	if !ok || dur != want {
		t.Fatalf("mp3Duration(MPEG-1 mono Info) = (%v, %v), want (%v, true)", dur, ok, want)
	}

	// 3. MPEG-2 stereo (version == 2 -> rate=22050, samples=576, side=17) with "Xing" header.
	m2Stereo := make([]byte, 64)
	copy(m2Stereo, []byte{0xff, 0xf3, 0x90, 0x00})
	copy(m2Stereo[x:], "Xing")
	binary.BigEndian.PutUint32(m2Stereo[x+4:], 1)
	binary.BigEndian.PutUint32(m2Stereo[x+8:], 200)
	dur, ok = mp3Duration(m2Stereo, 1<<20)
	want = time.Duration(200 * 576 * int64(time.Second) / 22050)
	if !ok || dur != want {
		t.Fatalf("mp3Duration(MPEG-2 stereo Xing) = (%v, %v), want (%v, true)", dur, ok, want)
	}

	// 4. MPEG-2.5 mono (version == 0 -> rate=11025, samples=576, side=9) with "Xing" header.
	m25Mono := make([]byte, 64)
	copy(m25Mono, []byte{0xff, 0xe3, 0x90, 0xc0})
	x25 := 4 + 9
	copy(m25Mono[x25:], "Xing")
	binary.BigEndian.PutUint32(m25Mono[x25+4:], 1)
	binary.BigEndian.PutUint32(m25Mono[x25+8:], 300)
	dur, ok = mp3Duration(m25Mono, 1<<20)
	want = time.Duration(300 * 576 * int64(time.Second) / 11025)
	if !ok || dur != want {
		t.Fatalf("mp3Duration(MPEG-2.5 mono Xing) = (%v, %v), want (%v, true)", dur, ok, want)
	}

	// 5. VBRI header (at offset 4+32, frame count at v+14:v+18).
	vbri := mp3Frame()
	v := 4 + 32
	copy(vbri[v:], "VBRI")
	binary.BigEndian.PutUint32(vbri[v+14:], 500)
	dur, ok = mp3Duration(vbri, 1<<20)
	want = time.Duration(500 * 1152 * int64(time.Second) / 44100)
	if !ok || dur != want {
		t.Fatalf("mp3Duration(VBRI) = (%v, %v), want (%v, true)", dur, ok, want)
	}

	// 6. CBR with audio <= 0 (size == 0).
	dur, ok = mp3Duration(mp3Frame(), 0)
	if !ok || dur != 0 {
		t.Fatalf("mp3Duration(CBR size=0) = (%v, %v), want (0, true)", dur, ok)
	}
}

func TestCovMP3DurationRateSeams(t *testing.T) {
	origRates := mp3Rates
	t.Cleanup(func() { mp3Rates = origRates })

	// rate <= 0 guard.
	mp3Rates[0] = 0
	if dur, ok := mp3Duration(mp3Frame(), 1000); ok || dur != 0 {
		t.Fatalf("mp3Duration(rate=0) = (%v, %v), want (0, false)", dur, ok)
	}

	// Xing sec > maxDurationSec clamp.
	mp3Rates[0] = 1
	head := mp3Frame()
	copy(head[4+32:], "Xing")
	binary.BigEndian.PutUint32(head[4+36:], 1)
	binary.BigEndian.PutUint32(head[4+40:], 0xffffffff)
	const wantMax = time.Duration(100*365*24*3600) * time.Second
	if dur, ok := mp3Duration(head, 1<<20); !ok || dur != wantMax {
		t.Fatalf("mp3Duration(Xing clamp) = (%v, %v), want (%v, true)", dur, ok, wantMax)
	}
}
