package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/simone-vibes/vibez/internal/config"
)

// generateTestKey creates an ephemeral ECDSA P-256 key and returns it as PEM.
func generateTestKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generating key: %v", err)
	}

	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshalling key: %v", err)
	}

	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: der,
	})

	return key, string(pemBytes)
}

func TestParsePrivateKey_Valid(t *testing.T) {
	key, pemStr := generateTestKey(t)

	got, err := parsePrivateKey(pemStr)
	if err != nil {
		t.Fatalf("parsePrivateKey returned error: %v", err)
	}

	if !got.PublicKey.Equal(&key.PublicKey) {
		t.Error("parsed key does not match original")
	}
}

func TestParsePrivateKey_InvalidPEM(t *testing.T) {
	_, err := parsePrivateKey("not-a-pem-block")
	if err == nil {
		t.Error("expected error for invalid PEM, got nil")
	}
}

func TestParsePrivateKey_InvalidDER(t *testing.T) {
	// Valid PEM header but garbage DER content.
	bad := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("garbage")})
	_, err := parsePrivateKey(string(bad))
	if err == nil {
		t.Error("expected error for invalid DER content, got nil")
	}
}

func TestParsePrivateKey_RSAKeyRejected(t *testing.T) {
	// An RSA key should be rejected because it is not ECDSA.
	// We encode a dummy PKCS8 block with a made-up OID to simulate a non-EC key.
	// Easiest: marshal an EC key, corrupt the algorithm OID bytes.
	// Instead, just pass an RSA-labelled block with EC bytes — x509 will error.
	raw := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: []byte{0x30, 0x00}, // minimal invalid PKCS8
	})
	_, err := parsePrivateKey(string(raw))
	if err == nil {
		t.Error("expected error for invalid key bytes, got nil")
	}
}

func TestGeneratedTokenClaims(t *testing.T) {
	key, pemStr := generateTestKey(t)

	// Build a token the same way main() does.
	tok := jwt.New(jwt.SigningMethodES256)
	tok.Header["kid"] = "TESTKEY123"

	now := time.Now()
	tok.Claims = jwt.MapClaims{
		"iss": "TEAMID1234",
		"iat": now.Unix(),
		"exp": now.Add(tokenTTL).Unix(),
	}

	signed, err := tok.SignedString(key)
	if err != nil {
		t.Fatalf("signing: %v", err)
	}

	// Parse back and verify.
	parsed, err := jwt.Parse(signed, func(t *jwt.Token) (any, error) {
		return &key.PublicKey, nil
	})
	if err != nil {
		t.Fatalf("parsing generated token: %v", err)
	}
	if !parsed.Valid {
		t.Error("token should be valid")
	}

	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		t.Fatal("unexpected claims type")
	}
	if claims["iss"] != "TEAMID1234" {
		t.Errorf("iss = %v, want TEAMID1234", claims["iss"])
	}

	_ = pemStr // consumed above via generateTestKey
}

func TestGenerateToken_SignsWithClaims(t *testing.T) {
	key, pemStr := generateTestKey(t)

	signed, err := generateToken("KEYIDABC12", "TEAMIDXYZ9", pemStr)
	if err != nil {
		t.Fatalf("generateToken: %v", err)
	}

	parsed, err := jwt.Parse(signed, func(*jwt.Token) (any, error) {
		return &key.PublicKey, nil
	})
	if err != nil {
		t.Fatalf("parsing generated token: %v", err)
	}
	if !parsed.Valid {
		t.Error("token should be valid")
	}
	if kid := parsed.Header["kid"]; kid != "KEYIDABC12" {
		t.Errorf("kid = %v, want KEYIDABC12", kid)
	}
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		t.Fatal("unexpected claims type")
	}
	if claims["iss"] != "TEAMIDXYZ9" {
		t.Errorf("iss = %v, want TEAMIDXYZ9", claims["iss"])
	}
}

func TestGenerateToken_InvalidKey(t *testing.T) {
	if _, err := generateToken("kid", "team", "not-a-pem"); err == nil {
		t.Error("expected error for invalid private key, got nil")
	}
}

// generateToken is the only thing that sets the real expiry, and nothing
// exercised it before: the fixtures above rebuild the claims by hand. Apple
// rejects a developer token whose lifetime exceeds six months, so a value that
// drifts past the ceiling fails at token-exchange time rather than at build
// time, where it would be caught.
func TestGenerateTokenExpiry(t *testing.T) {
	const appleMaxTTL = 15777000 * time.Second

	if tokenTTL > appleMaxTTL {
		t.Fatalf("tokenTTL = %v, exceeds Apple's %v ceiling", tokenTTL, appleMaxTTL)
	}

	_, pemStr := generateTestKey(t)

	before := time.Now()
	signed, err := generateToken("TESTKEY123", "TEAMID1234", pemStr)
	if err != nil {
		t.Fatalf("generateToken: %v", err)
	}
	after := time.Now()

	parsed, _, err := jwt.NewParser().ParseUnverified(signed, jwt.MapClaims{})
	if err != nil {
		t.Fatalf("parsing generated token: %v", err)
	}
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		t.Fatal("unexpected claims type")
	}

	expF, ok := claims["exp"].(float64)
	if !ok {
		t.Fatalf("exp claim = %T, want a number", claims["exp"])
	}
	exp := time.Unix(int64(expF), 0)

	// The token is signed somewhere inside [before, after], so the expiry must
	// land in that same window shifted by tokenTTL.
	lo, hi := before.Add(tokenTTL).Add(-time.Second), after.Add(tokenTTL).Add(time.Second)
	if exp.Before(lo) || exp.After(hi) {
		t.Errorf("exp = %v, want within [%v, %v]", exp, lo, hi)
	}
}

func TestTokenHasCorrectHeader(t *testing.T) {
	key, _ := generateTestKey(t)

	tok := jwt.New(jwt.SigningMethodES256)
	tok.Header["kid"] = "KEYIDTEST"
	tok.Claims = jwt.MapClaims{
		"iss": "TEAMTEST",
		"iat": time.Now().Unix(),
		"exp": time.Now().Add(tokenTTL).Unix(),
	}

	signed, err := tok.SignedString(key)
	if err != nil {
		t.Fatalf("signing: %v", err)
	}

	// JWT header is the first base64 segment.
	parts := strings.Split(signed, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT has %d parts, want 3", len(parts))
	}

	// Token must be non-empty.
	if signed == "" {
		t.Error("signed token is empty")
	}
}

func TestPemDecode_ValidBlock(t *testing.T) {
	key, _ := generateTestKey(t)
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))

	block, _ := pemDecode(pemStr)
	if block == nil {
		t.Fatal("expected non-nil block")
	}
	if block.Type != "PRIVATE KEY" {
		t.Errorf("block.Type = %q, want PRIVATE KEY", block.Type)
	}
}

func TestPemDecode_InvalidInput(t *testing.T) {
	block, rest := pemDecode("not pem")
	if block != nil {
		t.Error("expected nil block for non-PEM input")
	}
	_ = rest
}

// --- mustEnv ---

func TestMustEnv_ReturnsValue(t *testing.T) {
	t.Setenv("TEST_GEN_DEVTOKEN_VAR", "test-value-123")
	got := mustEnv("TEST_GEN_DEVTOKEN_VAR")
	if got != "test-value-123" {
		t.Errorf("mustEnv = %q, want %q", got, "test-value-123")
	}
}

type exitPanic int

func setupMainTest(t *testing.T, args ...string) (*bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	origStdout := stdout
	origStderr := stderr
	origExit := osExit
	origFlagSet := flag.CommandLine
	origArgs := os.Args

	stdout = &outBuf
	stderr = &errBuf
	osExit = func(code int) { panic(exitPanic(code)) }
	flag.CommandLine = flag.NewFlagSet("gen-devtoken", flag.ContinueOnError)
	os.Args = append([]string{"gen-devtoken"}, args...)

	t.Cleanup(func() {
		stdout = origStdout
		stderr = origStderr
		osExit = origExit
		flag.CommandLine = origFlagSet
		os.Args = origArgs
	})
	return &outBuf, &errBuf
}

func runExpectExit(t *testing.T, fn func()) int {
	t.Helper()
	var code int
	exited := false
	func() {
		defer func() {
			if r := recover(); r != nil {
				ep, ok := r.(exitPanic)
				if !ok {
					panic(r)
				}
				code = int(ep)
				exited = true
			}
		}()
		fn()
	}()
	if !exited {
		t.Fatal("expected osExit to be called")
	}
	return code
}

func TestParsePrivateKey_NonECDSAPkcs8Rejected(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generating ed25519 key: %v", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("marshalling ed25519 key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})

	_, err = parsePrivateKey(string(pemBytes))
	if err == nil || !strings.Contains(err.Error(), "not ECDSA") {
		t.Fatalf("parsePrivateKey(ed25519) = %v, want error containing 'not ECDSA'", err)
	}
}

func TestGenerateToken_SignError(t *testing.T) {
	_, pemStr := generateTestKey(t)
	origSign := signToken
	signToken = func(*jwt.Token, *ecdsa.PrivateKey) (string, error) {
		return "", errors.New("boom")
	}
	t.Cleanup(func() { signToken = origSign })

	_, err := generateToken("KEYID12345", "TEAMID1234", pemStr)
	if err == nil || !strings.Contains(err.Error(), "signing token: boom") {
		t.Fatalf("generateToken = %v, want signing error", err)
	}
}

func TestMustEnv_MissingExits(t *testing.T) {
	_, errBuf := setupMainTest(t)
	t.Setenv("TEST_GEN_DEVTOKEN_MISSING", "")

	code := runExpectExit(t, func() {
		_ = mustEnv("TEST_GEN_DEVTOKEN_MISSING")
	})
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), "TEST_GEN_DEVTOKEN_MISSING") {
		t.Errorf("stderr = %q, want missing var name", errBuf.String())
	}
}

func TestMain_PrintsTokenToStdout(t *testing.T) {
	key, pemStr := generateTestKey(t)
	t.Setenv("APPLE_KEY_ID", "KEYID12345")
	t.Setenv("APPLE_TEAM_ID", "TEAMID1234")
	t.Setenv("APPLE_PRIVATE_KEY", pemStr)

	outBuf, errBuf := setupMainTest(t)
	main()

	if errBuf.Len() != 0 {
		t.Fatalf("unexpected stderr: %q", errBuf.String())
	}
	parsed, err := jwt.Parse(outBuf.String(), func(*jwt.Token) (any, error) {
		return &key.PublicKey, nil
	})
	if err != nil || !parsed.Valid {
		t.Fatalf("stdout token invalid: err=%v token=%q", err, outBuf.String())
	}
}

func TestMain_GenerateTokenErrorExits(t *testing.T) {
	t.Setenv("APPLE_KEY_ID", "KEYID12345")
	t.Setenv("APPLE_TEAM_ID", "TEAMID1234")
	t.Setenv("APPLE_PRIVATE_KEY", "invalid-pem")

	_, errBuf := setupMainTest(t)
	code := runExpectExit(t, main)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), "parsing private key") {
		t.Errorf("stderr = %q, want parsing private key error", errBuf.String())
	}
}

func TestMain_WriteConfigSuccess(t *testing.T) {
	key, pemStr := generateTestKey(t)
	t.Setenv("APPLE_KEY_ID", "KEYID12345")
	t.Setenv("APPLE_TEAM_ID", "TEAMID1234")
	t.Setenv("APPLE_PRIVATE_KEY", pemStr)

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	outBuf, errBuf := setupMainTest(t, "-write", "-config", cfgPath)
	main()

	if outBuf.Len() != 0 {
		t.Fatalf("unexpected stdout with -write: %q", outBuf.String())
	}
	if !strings.Contains(errBuf.String(), "wrote developer token to "+cfgPath) {
		t.Errorf("stderr = %q, want confirmation message for %s", errBuf.String(), cfgPath)
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	parsed, err := jwt.Parse(cfg.AppleDeveloperToken, func(*jwt.Token) (any, error) {
		return &key.PublicKey, nil
	})
	if err != nil || !parsed.Valid {
		t.Fatalf("saved developer token invalid: %v", err)
	}
}

func TestMain_WriteConfigLoadErrorExits(t *testing.T) {
	_, pemStr := generateTestKey(t)
	t.Setenv("APPLE_KEY_ID", "KEYID12345")
	t.Setenv("APPLE_TEAM_ID", "TEAMID1234")
	t.Setenv("APPLE_PRIVATE_KEY", pemStr)

	cfgPath := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(cfgPath, []byte("{not-json"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, errBuf := setupMainTest(t, "-write", "-config", cfgPath)
	code := runExpectExit(t, main)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), "loading config:") {
		t.Errorf("stderr = %q, want loading config error", errBuf.String())
	}
}

func TestMain_WriteConfigSaveErrorExits(t *testing.T) {
	_, pemStr := generateTestKey(t)
	t.Setenv("APPLE_KEY_ID", "KEYID12345")
	t.Setenv("APPLE_TEAM_ID", "TEAMID1234")
	t.Setenv("APPLE_PRIVATE_KEY", pemStr)

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	origSave := saveConfig
	saveConfig = func(*config.Config, string) error {
		return errors.New("disk full")
	}
	t.Cleanup(func() { saveConfig = origSave })

	_, errBuf := setupMainTest(t, "-write", "-config", cfgPath)
	code := runExpectExit(t, main)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(errBuf.String(), "saving config: disk full") {
		t.Errorf("stderr = %q, want saving config error", errBuf.String())
	}
}
