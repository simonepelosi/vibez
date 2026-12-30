//go:build (linux || darwin || windows) && cgo

package cdm

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"unsafe"
)

func TestCDM_NativeWrappersAndAllPaths(t *testing.T) {
	origCreate := nativeCreate
	origSetCert := nativeSetServerCert
	origGen := nativeGenerateChallenge
	origFree := nativeFree
	origGoBytes := nativeGoBytes
	origGoString := nativeGoString
	origUpdate := nativeUpdate
	origCloseSess := nativeCloseSession
	origDecrypt := nativeDecrypt
	origDecryptBatch := nativeDecryptBatch
	origDestroy := nativeDestroy
	t.Cleanup(func() {
		nativeCreate = origCreate
		nativeSetServerCert = origSetCert
		nativeGenerateChallenge = origGen
		nativeFree = origFree
		nativeGoBytes = origGoBytes
		nativeGoString = origGoString
		nativeUpdate = origUpdate
		nativeCloseSession = origCloseSess
		nativeDecrypt = origDecrypt
		nativeDecryptBatch = origDecryptBatch
		nativeDestroy = origDestroy
	})

	// 1. Exercise every default native CGo wrapper safely with nil ctx / safe pointers.
	if got := origCreate("/nonexistent-vibez-cdm-path.dylib"); got != nil {
		t.Fatalf("origCreate(nonexistent) = %v, want nil", got)
	}
	if ret := origSetCert(nil, []byte{1}); ret == 0 {
		t.Fatal("origSetCert(nil) = 0, want non-zero")
	}
	if _, _, _, ret := origGen(nil, make([]byte, 16)); ret == 0 {
		t.Fatal("origGen(nil) = 0, want non-zero")
	}
	origFree(nil)
	raw := []byte("hi\x00")
	if got := origGoBytes(unsafe.Pointer(&raw[0]), 2); !bytes.Equal(got, []byte("hi")) { //nolint:gosec // G103: unit test exercising CGo helper
		t.Fatalf("origGoBytes = %q, want hi", got)
	}
	if got := origGoString(unsafe.Pointer(&raw[0])); got != "hi" { //nolint:gosec // G103: unit test exercising CGo helper
		t.Fatalf("origGoString = %q, want hi", got)
	}
	if ret := origUpdate(nil, "s1", []byte{1}); ret == 0 {
		t.Fatal("origUpdate(nil) = 0, want non-zero")
	}
	if ret := origCloseSess(nil, "s1"); ret == 0 {
		t.Fatal("origCloseSess(nil) = 0, want non-zero")
	}
	out := make([]byte, 4)
	if ret, _ := origDecrypt(nil, []byte{1}, []byte{1}, []byte{1, 2}, nil, nil, 0, out); ret == 0 {
		t.Fatal("origDecrypt(nil) = 0, want non-zero")
	}
	sz := uint32(2)
	var outSz uint32
	if ret := origDecryptBatch(nil, []byte{1}, []byte{1}, unsafe.Pointer(&sz), []byte{1, 2}, unsafe.Pointer(&sz), nil, nil, unsafe.Pointer(&outSz), 0, 1, out, unsafe.Pointer(&outSz)); ret == 0 { //nolint:gosec // G103: unit test exercising CGo helper
		t.Fatal("origDecryptBatch(nil) = 0, want non-zero")
	}
	origDestroy(nil)

	// 2. Test New with valid file path: create fails, then create succeeds.
	dir := t.TempDir()
	libPath := filepath.Join(dir, "libwidevinecdm.dylib")
	if err := os.WriteFile(libPath, []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	nativeCreate = func(string) unsafe.Pointer { return nil }
	if _, err := New(libPath); err == nil {
		t.Fatal("New with nil ctx = nil, want error")
	}

	var dummyCtx int
	fakePtr := unsafe.Pointer(&dummyCtx) //nolint:gosec // G103: synthetic opaque context handle for unit test
	nativeCreate = func(string) unsafe.Pointer { return fakePtr }
	c, err := New(libPath)
	if err != nil || c == nil {
		t.Fatalf("New(valid) = (%v, %v)", c, err)
	}

	// 3. SetServerCertificate: error, success, already-set idempotency.
	nativeSetServerCert = func(unsafe.Pointer, []byte) int { return -1 }
	if err := c.SetServerCertificate([]byte{1, 2}); err == nil {
		t.Fatal("SetServerCertificate fail = nil")
	}
	nativeSetServerCert = func(unsafe.Pointer, []byte) int { return 0 }
	if err := c.SetServerCertificate([]byte{1, 2}); err != nil {
		t.Fatalf("SetServerCertificate ok = %v", err)
	}
	if err := c.SetServerCertificate([]byte{1, 2}); err != nil {
		t.Fatalf("SetServerCertificate idempotent = %v", err)
	}

	// 4. GenerateChallenge: error, invalid output, success.
	nativeFree = func(unsafe.Pointer) {}
	nativeGenerateChallenge = func(unsafe.Pointer, []byte) (unsafe.Pointer, uint32, unsafe.Pointer, int) {
		return nil, 0, nil, -2
	}
	if _, _, err := c.GenerateChallenge(make([]byte, 16)); err == nil {
		t.Fatal("GenerateChallenge err = nil")
	}
	nativeGenerateChallenge = func(unsafe.Pointer, []byte) (unsafe.Pointer, uint32, unsafe.Pointer, int) {
		return nil, 0, nil, 0
	}
	if _, _, err := c.GenerateChallenge(make([]byte, 16)); err == nil {
		t.Fatal("GenerateChallenge invalid output = nil")
	}
	chalBytes := []byte("CHALLENGE")
	sidBytes := []byte("session-1\x00")
	nativeGenerateChallenge = func(unsafe.Pointer, []byte) (unsafe.Pointer, uint32, unsafe.Pointer, int) {
		return unsafe.Pointer(&chalBytes[0]), uint32(len(chalBytes)), unsafe.Pointer(&sidBytes[0]), 0 //nolint:gosec // G103,G115: synthetic CGo output pointers for unit test
	}
	gotChal, gotSID, err := c.GenerateChallenge(make([]byte, 16))
	if err != nil || string(gotChal) != "CHALLENGE" || gotSID != "session-1" {
		t.Fatalf("GenerateChallenge ok = (%q, %q, %v)", gotChal, gotSID, err)
	}

	// 5. UpdateSession: fail and ok.
	nativeUpdate = func(unsafe.Pointer, string, []byte) int { return -3 }
	if err := c.UpdateSession("s1", []byte{1}); err == nil {
		t.Fatal("UpdateSession fail = nil")
	}
	nativeUpdate = func(unsafe.Pointer, string, []byte) int { return 0 }
	if err := c.UpdateSession("s1", []byte{1}); err != nil {
		t.Fatalf("UpdateSession ok = %v", err)
	}

	// 6. CloseSession: fail and ok.
	nativeCloseSession = func(unsafe.Pointer, string) int { return -4 }
	if err := c.CloseSession("s1"); err == nil {
		t.Fatal("CloseSession fail = nil")
	}
	nativeCloseSession = func(unsafe.Pointer, string) int { return 0 }
	if err := c.CloseSession("s1"); err != nil {
		t.Fatalf("CloseSession ok = %v", err)
	}

	// 7. DecryptSubsamplesReuse validation + nil scratch + subsamples + errors + ok.
	huge := make([]byte, maxCDMInputBytes+1)
	if _, err := c.DecryptSubsamplesReuse(nil, []byte{1}, []byte{1}, huge, nil); err == nil {
		t.Fatal("expected input size limit error")
	}
	if _, err := c.DecryptSubsamplesReuse(nil, []byte{1}, []byte{1}, []byte{1}, make([]Subsample, maxCDMSubsamples+1)); err == nil {
		t.Fatal("expected subsample count limit error")
	}
	if _, err := c.DecryptSubsamplesReuse(nil, []byte{1}, []byte{1}, []byte{1, 2}, []Subsample{{ClearBytes: 1, CipherBytes: 5}}); err == nil {
		t.Fatal("expected subsample sum > input error")
	}

	nativeDecrypt = func(_ unsafe.Pointer, _, _, _ []byte, _, _ unsafe.Pointer, _ uint32, _ []byte) (int, uint32) {
		return -5, 0
	}
	if _, err := c.DecryptSubsamplesReuse(nil, []byte{1}, []byte{1}, []byte{1, 2, 3}, []Subsample{{ClearBytes: 1, CipherBytes: 2}}); err == nil {
		t.Fatal("expected decrypt fail error")
	}
	nativeDecrypt = func(_ unsafe.Pointer, _, _, _ []byte, _, _ unsafe.Pointer, _ uint32, _ []byte) (int, uint32) {
		return 0, 999
	}
	if _, err := c.DecryptSubsamplesReuse(nil, []byte{1}, []byte{1}, []byte{1, 2, 3}, nil); err == nil {
		t.Fatal("expected decrypt oversized outSize error")
	}
	nativeDecrypt = func(_ unsafe.Pointer, _, _, in []byte, _, _ unsafe.Pointer, _ uint32, out []byte) (int, uint32) {
		copy(out, in)
		return 0, uint32(len(in)) //nolint:gosec // G115: small test buffer
	}
	if dec, err := c.Decrypt([]byte{1}, []byte{1}, []byte("abc")); err != nil || string(dec) != "abc" {
		t.Fatalf("Decrypt ok = (%q, %v)", dec, err)
	}

	// 8. DecryptBatch validation + totalIn==0 + subsamples + errors + ok.
	if _, err := c.DecryptBatch(nil, []byte{1}, make([]BatchSample, maxCDMBatchSamples+1)); err == nil {
		t.Fatal("expected excessive batch sample count error")
	}
	if _, err := c.DecryptBatch(nil, []byte{1}, []BatchSample{{IV: []byte{1}, Input: huge}}); err == nil {
		t.Fatal("expected batch sample input limit error")
	}
	if _, err := c.DecryptBatch(nil, []byte{1}, []BatchSample{{IV: []byte{1}, Input: []byte{1}, Subsamples: make([]Subsample, maxCDMSubsamples+1)}}); err == nil {
		t.Fatal("expected batch subsample count limit error")
	}
	halfMax := make([]byte, maxCDMInputBytes/2+10)
	if _, err := c.DecryptBatch(nil, []byte{1}, []BatchSample{
		{IV: []byte{1}, Input: halfMax},
		{IV: []byte{1}, Input: halfMax},
	}); err == nil {
		t.Fatal("expected batch total bytes limit error")
	}
	// Total subsamples > maxCDMBatchSubsamples (1<<20): 17 samples * 65536 subsamples > 1<<20
	subs64k := make([]Subsample, maxCDMSubsamples)
	manySubSamples := make([]BatchSample, 17)
	for i := range manySubSamples {
		manySubSamples[i] = BatchSample{IV: []byte{1}, Input: []byte{1}, Subsamples: subs64k}
	}
	if _, err := c.DecryptBatch(nil, []byte{1}, manySubSamples); err == nil {
		t.Fatal("expected excessive total subsamples error")
	}

	// totalIn == 0 returns cleared slice of len(samples)
	if out0, err := c.DecryptBatch(nil, []byte{1}, []BatchSample{{IV: []byte{1}, Input: nil}}); err != nil || len(out0) != 1 || out0[0] != nil {
		t.Fatalf("DecryptBatch zero totalIn = (%v, %v)", out0, err)
	}

	// Batch decrypt failure
	nativeDecryptBatch = func(unsafe.Pointer, []byte, []byte, unsafe.Pointer, []byte, unsafe.Pointer, unsafe.Pointer, unsafe.Pointer, unsafe.Pointer, uint32, uint32, []byte, unsafe.Pointer) int {
		return -6
	}
	samples := []BatchSample{
		{IV: []byte{1, 2}, Input: []byte("ab"), Subsamples: []Subsample{{ClearBytes: 1, CipherBytes: 1}}},
		{IV: []byte{3, 4}, Input: []byte("cde")},
	}
	if _, err := c.DecryptBatch(nil, []byte{1}, samples); err == nil {
		t.Fatal("expected batch decrypt fail error")
	}

	// Batch decrypt outSize overflow
	nativeDecryptBatch = func(_ unsafe.Pointer, _, _ []byte, _ unsafe.Pointer, _ []byte, _ unsafe.Pointer, _, _, _ unsafe.Pointer, _, _ uint32, _ []byte, outSizes unsafe.Pointer) int {
		sizes := unsafe.Slice((*uint32)(outSizes), 2) //nolint:gosec // G103: synthetic outSizes slice for unit test
		sizes[0] = 999
		sizes[1] = 3
		return 0
	}
	if _, err := c.DecryptBatch(nil, []byte{1}, samples); err == nil {
		t.Fatal("expected batch outSize overflow error")
	}

	// Batch decrypt success
	nativeDecryptBatch = func(_ unsafe.Pointer, _, _ []byte, _ unsafe.Pointer, in []byte, _ unsafe.Pointer, _, _, _ unsafe.Pointer, _, _ uint32, out []byte, outSizes unsafe.Pointer) int {
		copy(out, in)
		sizes := unsafe.Slice((*uint32)(outSizes), 2) //nolint:gosec // G103: synthetic outSizes slice for unit test
		sizes[0] = 2
		sizes[1] = 3
		return 0
	}
	var scratch DecryptScratch
	gotBatch, err := c.DecryptBatch(&scratch, []byte{1}, samples)
	if err != nil || len(gotBatch) != 2 || string(gotBatch[0]) != "ab" || string(gotBatch[1]) != "cde" {
		t.Fatalf("DecryptBatch ok = (%v, %v)", gotBatch, err)
	}

	// 9. Close with non-nil ctx
	var destroyed bool
	nativeDestroy = func(p unsafe.Pointer) {
		if p == fakePtr {
			destroyed = true
		}
	}
	if err := c.Close(); err != nil || !destroyed {
		t.Fatalf("Close() = (%v, destroyed=%v)", err, destroyed)
	}
}
