//go:build (linux || darwin || windows) && cgo

package cdm

/*
#cgo linux LDFLAGS: -ldl -lstdc++
#cgo darwin LDFLAGS: -ldl -lc++
#cgo windows LDFLAGS: -static -static-libgcc -static-libstdc++
#include "cdm_bridge.h"
#include <stdlib.h>
*/
import "C"

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"unsafe"
)

const (
	maxCDMInputBytes      = 64 << 20 // 64 MiB defensive CGo ceiling matching BufferImpl
	maxCDMSubsamples      = 65536
	maxCDMBatchSamples    = 65536
	maxCDMBatchSubsamples = 1 << 20
)

type CDM struct {
	mu      sync.Mutex
	ctx     unsafe.Pointer
	certSet bool
}

var (
	nativeCreate = func(libraryPath string) unsafe.Pointer {
		cPath := C.CString(libraryPath)
		defer C.free(unsafe.Pointer(cPath))
		return unsafe.Pointer(C.cdm_context_create(cPath))
	}
	nativeSetServerCert = func(ctx unsafe.Pointer, cert []byte) int {
		return int(C.cdm_context_set_server_certificate(
			(*C.cdm_context_t)(ctx),
			(*C.uint8_t)(unsafe.Pointer(&cert[0])),
			C.uint32_t(len(cert)), //nolint:gosec // bounded <= maxCDMInputBytes
		))
	}
	nativeGenerateChallenge = func(ctx unsafe.Pointer, kid []byte) (unsafe.Pointer, uint32, unsafe.Pointer, int) {
		var outChallenge *C.uint8_t
		var outChallengeSize C.uint32_t
		var outSessionID *C.char
		ret := int(C.cdm_context_generate_challenge(
			(*C.cdm_context_t)(ctx),
			(*C.uint8_t)(unsafe.Pointer(&kid[0])),
			C.uint32_t(len(kid)),
			&outChallenge,
			&outChallengeSize,
			&outSessionID, //nolint:gocritic // CGO wrapper triggers false-positive dupSubExpr
		))
		return unsafe.Pointer(outChallenge), uint32(outChallengeSize), unsafe.Pointer(outSessionID), ret
	}
	nativeFree     = func(p unsafe.Pointer) { C.free(p) }
	nativeGoBytes  = func(p unsafe.Pointer, n int) []byte { return C.GoBytes(p, C.int(n)) }
	nativeGoString = func(p unsafe.Pointer) string { return C.GoString((*C.char)(p)) }
	nativeUpdate   = func(ctx unsafe.Pointer, sessionID string, license []byte) int {
		cSessionID := C.CString(sessionID)
		defer C.free(unsafe.Pointer(cSessionID))
		return int(C.cdm_context_update_session(
			(*C.cdm_context_t)(ctx),
			cSessionID,
			(*C.uint8_t)(unsafe.Pointer(&license[0])),
			C.uint32_t(len(license)), //nolint:gosec // bounded <= maxCDMInputBytes
		))
	}
	nativeCloseSession = func(ctx unsafe.Pointer, sessionID string) int {
		cSessionID := C.CString(sessionID)
		defer C.free(unsafe.Pointer(cSessionID))
		return int(C.cdm_context_close_session((*C.cdm_context_t)(ctx), cSessionID))
	}
	nativeDecrypt = func(ctx unsafe.Pointer, keyID, iv, input []byte, clearPtr, cipherPtr unsafe.Pointer, numSubs uint32, out []byte) (int, uint32) {
		var outSize C.uint32_t
		ret := int(C.cdm_context_decrypt(
			(*C.cdm_context_t)(ctx),
			(*C.uint8_t)(unsafe.Pointer(&keyID[0])),
			C.uint32_t(len(keyID)), //nolint:gosec // bounded <= maxCDMInputBytes
			(*C.uint8_t)(unsafe.Pointer(&iv[0])),
			C.uint32_t(len(iv)), //nolint:gosec // bounded <= maxCDMInputBytes
			(*C.uint8_t)(unsafe.Pointer(&input[0])),
			C.uint32_t(len(input)), //nolint:gosec // bounded <= maxCDMInputBytes
			(*C.uint16_t)(clearPtr),
			(*C.uint32_t)(cipherPtr),
			C.uint32_t(numSubs),
			(*C.uint8_t)(unsafe.Pointer(&out[0])),
			&outSize,
		))
		return ret, uint32(outSize)
	}
	nativeDecryptBatch = func(
		ctx unsafe.Pointer,
		keyID, ivs []byte,
		ivSizes unsafe.Pointer,
		in []byte,
		inSizes, clearPtr, cipherPtr, subCnts unsafe.Pointer,
		totalSubs, numSamples uint32,
		out []byte,
		outSizes unsafe.Pointer,
	) int {
		return int(C.cdm_context_decrypt_batch(
			(*C.cdm_context_t)(ctx),
			(*C.uint8_t)(unsafe.Pointer(&keyID[0])),
			C.uint32_t(len(keyID)), //nolint:gosec // G115: bounded <= maxCDMInputBytes
			(*C.uint8_t)(unsafe.Pointer(&ivs[0])),
			C.uint32_t(len(ivs)), //nolint:gosec // G115: bounded <= maxCDMInputBytes
			(*C.uint32_t)(ivSizes),
			(*C.uint8_t)(unsafe.Pointer(&in[0])),
			C.uint32_t(len(in)), //nolint:gosec // G115: bounded <= maxCDMInputBytes
			(*C.uint32_t)(inSizes),
			(*C.uint16_t)(clearPtr),
			(*C.uint32_t)(cipherPtr),
			(*C.uint32_t)(subCnts),
			C.uint32_t(totalSubs),
			C.uint32_t(numSamples),
			(*C.uint8_t)(unsafe.Pointer(&out[0])),
			(*C.uint32_t)(outSizes),
		))
	}
	nativeDestroy = func(ctx unsafe.Pointer) {
		C.cdm_context_destroy((*C.cdm_context_t)(ctx))
	}
)

// New loads the Widevine CDM shared library from the given path after validating
// path safety, permissions, ownership, and regular file identity.
func New(libraryPath string) (*CDM, error) {
	if _, err := ValidateLibraryPath(libraryPath); err != nil {
		return nil, err
	}

	ctx := nativeCreate(libraryPath)
	if ctx == nil {
		return nil, fmt.Errorf("failed to initialize Widevine CDM from %s", libraryPath)
	}

	return &CDM{ctx: ctx}, nil
}

// SetServerCertificate sets the Widevine server certificate obtained from Apple.
func (c *CDM) SetServerCertificate(cert []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(cert) == 0 || len(cert) > maxCDMInputBytes {
		return errors.New("invalid server certificate size")
	}
	if c.ctx == nil {
		return errors.New("cdm context is closed")
	}
	if c.certSet {
		return nil
	}

	ret := nativeSetServerCert(c.ctx, cert)
	if ret != 0 {
		return fmt.Errorf("failed to set server certificate: %d", ret)
	}
	c.certSet = true
	return nil
}

// GenerateChallenge creates a playback session for the given 16-byte Key ID (KID)
// and returns the raw binary license challenge and the assigned session ID.
//
//nolint:gocritic // CGo-generated wrapper triggers false-positive dupSubExpr
func (c *CDM) GenerateChallenge(kid []byte) ([]byte, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(kid) != 16 {
		return nil, "", fmt.Errorf("invalid KID length: %d (expected 16)", len(kid))
	}
	if c.ctx == nil {
		return nil, "", errors.New("cdm context is closed")
	}

	outChallenge, outChallengeSize, outSessionID, ret := nativeGenerateChallenge(c.ctx, kid)
	if ret != 0 {
		return nil, "", fmt.Errorf("failed to generate license challenge: %d", ret)
	}
	defer nativeFree(outChallenge)
	defer nativeFree(outSessionID)

	if outChallenge == nil || outSessionID == nil || outChallengeSize == 0 || uint64(outChallengeSize) > math.MaxInt32 {
		return nil, "", fmt.Errorf("invalid license challenge output size: %d", outChallengeSize)
	}

	challenge := nativeGoBytes(outChallenge, int(outChallengeSize))
	sessionID := nativeGoString(outSessionID)

	return challenge, sessionID, nil
}

// UpdateSession updates the session with the license payload returned from Apple.
func (c *CDM) UpdateSession(sessionID string, license []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if sessionID == "" || len(sessionID) > 4096 || strings.ContainsRune(sessionID, 0) || len(license) == 0 || len(license) > maxCDMInputBytes {
		return errors.New("invalid session update payload")
	}
	if c.ctx == nil {
		return errors.New("cdm context is closed")
	}

	ret := nativeUpdate(c.ctx, sessionID, license)
	if ret != 0 {
		return fmt.Errorf("failed to update session with license: %d", ret)
	}
	return nil
}

// CloseSession closes a Widevine session and releases any key state held by the CDM.
func (c *CDM) CloseSession(sessionID string) error {
	if c == nil || sessionID == "" {
		return nil
	}
	if len(sessionID) > 4096 || strings.ContainsRune(sessionID, 0) {
		return errors.New("invalid session ID")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.ctx == nil {
		return errors.New("cdm context is closed")
	}

	if ret := nativeCloseSession(c.ctx, sessionID); ret != 0 {
		return fmt.Errorf("failed to close session: %d", ret)
	}
	return nil
}

// Subsample specifies the clear and encrypted byte counts in an audio sample.
type Subsample struct {
	ClearBytes  uint16
	CipherBytes uint32
}

// DecryptScratch holds reusable per-segment CGo and output buffers for
// DecryptSubsamplesReuse and DecryptBatch, avoiding per-sample heap allocations.
type DecryptScratch struct {
	out      []byte
	clear    []C.uint16_t
	cipher   []C.uint32_t
	ivs      []byte
	in       []byte
	ivSizes  []C.uint32_t
	inSizes  []C.uint32_t
	subCnts  []C.uint32_t
	outSizes []C.uint32_t
	slices   [][]byte
}

// BatchSample describes one sample to decrypt in a DecryptBatch call.
type BatchSample struct {
	IV         []byte
	Input      []byte
	Subsamples []Subsample
}

// Decrypt decrypts an encrypted audio frame using AES-CTR (cenc).
func (c *CDM) Decrypt(keyID, iv, ciphertext []byte) ([]byte, error) {
	return c.DecryptSubsamples(keyID, iv, ciphertext, nil)
}

// DecryptSubsamples decrypts an audio frame with a subsample table using AES-CTR (cenc).
func (c *CDM) DecryptSubsamples(keyID, iv, input []byte, subsamples []Subsample) ([]byte, error) {
	return c.DecryptSubsamplesReuse(&DecryptScratch{}, keyID, iv, input, subsamples)
}

// DecryptSubsamplesReuse decrypts an audio frame into reusable scratch buffers.
// The returned slice aliases scratch's internal buffer and remains valid until
// the next DecryptSubsamplesReuse call using the same scratch.
func (c *CDM) DecryptSubsamplesReuse(scratch *DecryptScratch, keyID, iv, input []byte, subsamples []Subsample) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(keyID) == 0 || len(keyID) > maxCDMInputBytes || len(iv) == 0 || len(iv) > maxCDMInputBytes {
		return nil, errors.New("invalid decrypt input parameters")
	}
	if len(input) == 0 {
		return []byte{}, nil
	}
	if len(input) > maxCDMInputBytes {
		return nil, fmt.Errorf("decrypt input size %d exceeds maximum (%d)", len(input), maxCDMInputBytes)
	}
	if len(subsamples) > maxCDMSubsamples {
		return nil, fmt.Errorf("excessive subsample count: %d", len(subsamples))
	}
	if len(subsamples) > 0 {
		var total uint64
		for _, sub := range subsamples {
			total += uint64(sub.ClearBytes) + uint64(sub.CipherBytes)
			if total > uint64(len(input)) {
				return nil, fmt.Errorf("subsample byte sum exceeds input size (%d)", len(input))
			}
		}
	}
	if c.ctx == nil {
		return nil, errors.New("cdm context is closed")
	}

	if scratch == nil {
		scratch = &DecryptScratch{}
	}
	if cap(scratch.out) < len(input) {
		scratch.out = make([]byte, len(input))
	}
	decrypted := scratch.out[:len(input)]

	var clearPtr, cipherPtr unsafe.Pointer
	numSubs := uint32(len(subsamples)) //nolint:gosec // bounded <= maxCDMSubsamples
	if len(subsamples) > 0 {
		if cap(scratch.clear) < len(subsamples) {
			scratch.clear = make([]C.uint16_t, len(subsamples))
			scratch.cipher = make([]C.uint32_t, len(subsamples))
		}
		clearBytes := scratch.clear[:len(subsamples)]
		cipherBytes := scratch.cipher[:len(subsamples)]
		for i, sub := range subsamples {
			clearBytes[i] = C.uint16_t(sub.ClearBytes)
			cipherBytes[i] = C.uint32_t(sub.CipherBytes)
		}
		clearPtr = unsafe.Pointer(&clearBytes[0])
		cipherPtr = unsafe.Pointer(&cipherBytes[0])
	}

	ret, outSize := nativeDecrypt(c.ctx, keyID, iv, input, clearPtr, cipherPtr, numSubs, decrypted)
	if ret != 0 {
		return nil, fmt.Errorf("decryption failed with status %d", ret)
	}
	if uint64(outSize) > uint64(len(decrypted)) {
		return nil, fmt.Errorf("decryption output size %d exceeds buffer %d", outSize, len(decrypted))
	}

	return decrypted[:outSize], nil
}

// DecryptBatch decrypts all samples in a single lock/CGo round-trip using
// reusable scratch buffers. Returned slices alias scratch's internal buffer and
// remain valid until the next Decrypt* call with the same scratch.
func (c *CDM) DecryptBatch(scratch *DecryptScratch, keyID []byte, samples []BatchSample) ([][]byte, error) {
	if c == nil {
		return nil, errors.New("cdm context is closed")
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(keyID) == 0 || len(keyID) > maxCDMInputBytes {
		return nil, errors.New("invalid decrypt input parameters")
	}
	if len(samples) > maxCDMBatchSamples {
		return nil, fmt.Errorf("excessive batch sample count: %d", len(samples))
	}
	if len(samples) == 0 {
		return nil, nil
	}

	var totalIVs, totalIn, totalSubs uint64
	for i, s := range samples {
		if len(s.IV) == 0 || len(s.IV) > maxCDMInputBytes {
			return nil, errors.New("invalid decrypt input parameters")
		}
		if len(s.Input) > maxCDMInputBytes {
			return nil, fmt.Errorf("decrypt input size %d exceeds maximum (%d)", len(s.Input), maxCDMInputBytes)
		}
		if len(s.Subsamples) > maxCDMSubsamples {
			return nil, fmt.Errorf("excessive subsample count: %d", len(s.Subsamples))
		}
		var subTotal uint64
		for _, sub := range s.Subsamples {
			subTotal += uint64(sub.ClearBytes) + uint64(sub.CipherBytes)
			if subTotal > uint64(len(s.Input)) {
				return nil, fmt.Errorf("subsample byte sum exceeds input size (%d) at sample %d", len(s.Input), i)
			}
		}
		totalIVs += uint64(len(s.IV))
		totalIn += uint64(len(s.Input))
		totalSubs += uint64(len(s.Subsamples))
		if totalIVs > maxCDMInputBytes || totalIn > maxCDMInputBytes {
			return nil, fmt.Errorf("batch decrypt total bytes exceeds maximum (%d)", maxCDMInputBytes)
		}
		if totalSubs > maxCDMBatchSubsamples {
			return nil, fmt.Errorf("excessive total subsamples: %d", totalSubs)
		}
	}
	if c.ctx == nil {
		return nil, errors.New("cdm context is closed")
	}

	if scratch == nil {
		scratch = &DecryptScratch{}
	}
	n := len(samples)
	if cap(scratch.slices) < n {
		scratch.slices = make([][]byte, n)
	}
	outSlices := scratch.slices[:n]
	if totalIn == 0 {
		clear(outSlices)
		return outSlices, nil
	}

	scratch.ivs = scratch.ivs[:0]
	scratch.in = scratch.in[:0]
	if cap(scratch.ivSizes) < n {
		scratch.ivSizes = make([]C.uint32_t, n)
		scratch.inSizes = make([]C.uint32_t, n)
		scratch.subCnts = make([]C.uint32_t, n)
		scratch.outSizes = make([]C.uint32_t, n)
	}
	ivSizes := scratch.ivSizes[:n]
	inSizes := scratch.inSizes[:n]
	subCnts := scratch.subCnts[:n]
	outSizes := scratch.outSizes[:n]

	scratch.clear = scratch.clear[:0]
	scratch.cipher = scratch.cipher[:0]
	if uint64(cap(scratch.out)) < totalIn {
		scratch.out = make([]byte, totalIn)
	}
	outBuf := scratch.out[:totalIn]

	for i, s := range samples {
		scratch.ivs = append(scratch.ivs, s.IV...)
		scratch.in = append(scratch.in, s.Input...)
		ivSizes[i] = C.uint32_t(len(s.IV))         //nolint:gosec // G115: bounded <= maxCDMInputBytes
		inSizes[i] = C.uint32_t(len(s.Input))      //nolint:gosec // G115: bounded <= maxCDMInputBytes
		subCnts[i] = C.uint32_t(len(s.Subsamples)) //nolint:gosec // G115: bounded <= maxCDMSubsamples
		for _, sub := range s.Subsamples {
			scratch.clear = append(scratch.clear, C.uint16_t(sub.ClearBytes))
			scratch.cipher = append(scratch.cipher, C.uint32_t(sub.CipherBytes))
		}
	}

	var clearPtr, cipherPtr unsafe.Pointer
	if len(scratch.clear) > 0 {
		clearPtr = unsafe.Pointer(&scratch.clear[0])
		cipherPtr = unsafe.Pointer(&scratch.cipher[0])
	}

	ret := nativeDecryptBatch(
		c.ctx,
		keyID,
		scratch.ivs,
		unsafe.Pointer(&ivSizes[0]),
		scratch.in,
		unsafe.Pointer(&inSizes[0]),
		clearPtr,
		cipherPtr,
		unsafe.Pointer(&subCnts[0]),
		uint32(len(scratch.clear)), //nolint:gosec // G115: bounded <= maxCDMBatchSubsamples
		uint32(n),                  //nolint:gosec // G115: bounded <= maxCDMBatchSamples
		outBuf,
		unsafe.Pointer(&outSizes[0]),
	)
	if ret != 0 {
		return nil, fmt.Errorf("batch decryption failed with status %d", ret)
	}

	var pos uint64
	for i := range n {
		sz := uint64(outSizes[i])
		if sz > uint64(inSizes[i]) || pos+sz > totalIn {
			return nil, fmt.Errorf("batch decryption output size %d exceeds buffer at sample %d", sz, i)
		}
		outSlices[i] = outBuf[pos : pos+sz]
		pos += sz
	}
	return outSlices, nil
}

// Close destroys the CDM instance and frees resources.
func (c *CDM) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.ctx != nil {
		nativeDestroy(c.ctx)
		c.ctx = nil
	}
	return nil
}
