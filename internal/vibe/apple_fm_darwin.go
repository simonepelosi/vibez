//go:build darwin

package vibe

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed apple_fm_helper.swift
var appleFMHelperSource []byte

const (
	appleFMFrameworkPath = "/System/Library/Frameworks/FoundationModels.framework"
	appleFMSiblingBinary = "vibez-apple-fm"
)

type swiftToolchainCandidate struct {
	root   string
	swiftc string
	sdk    string
}

var (
	appleFMBuildMu     sync.Mutex
	appleFMWarmupOnce  sync.Once
	appleFMFrameworkFn = func() bool {
		_, err := os.Stat(appleFMFrameworkPath)
		return err == nil
	}
	osUserCacheDir           = os.UserCacheDir
	osGetuid                 = os.Getuid
	osExecutable             = os.Executable
	compileAppleFMHelperFn   = compileAppleFMHelper
	appleFMDefaultToolchains = []swiftToolchainCandidate{
		{
			root:   "/Library/Developer/CommandLineTools",
			swiftc: "/Library/Developer/CommandLineTools/usr/bin/swiftc",
			sdk:    "/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk",
		},
		{
			root:   "/Applications/Xcode.app/Contents/Developer",
			swiftc: "/Applications/Xcode.app/Contents/Developer/Toolchains/XcodeDefault.xctoolchain/usr/bin/swiftc",
			sdk:    "/Applications/Xcode.app/Contents/Developer/Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk",
		},
	}
)

func appleFMHelperHash() string {
	sum := sha256.Sum256(appleFMHelperSource)
	return hex.EncodeToString(sum[:8])
}

func appleFMCacheDir() (string, error) {
	base, err := osUserCacheDir()
	if err != nil || strings.TrimSpace(base) == "" {
		return "", errors.New("cannot determine user cache directory")
	}
	return filepath.Join(base, "vibez"), nil
}

func verifyOwnedExecutable(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("helper path %q must be absolute", path)
	}
	fi, err := os.Lstat(path) //nolint:gosec // G703: path validated as absolute before lstat
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return errors.New("helper must be a regular non-symlink file")
	}
	if fi.Mode()&0o111 == 0 {
		return errors.New("helper is not executable")
	}
	if fi.Mode()&0o022 != 0 {
		return errors.New("helper must not be group- or world-writable")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		uid := osGetuid()
		if uid >= 0 && int64(st.Uid) != int64(uid) && st.Uid != 0 {
			return errors.New("helper is owned by another user")
		}
	}
	return nil
}

func verifyToolchainBinary(path, rootDir string) (string, error) {
	if !filepath.IsAbs(path) || !filepath.IsAbs(rootDir) {
		return "", errors.New("toolchain path must be absolute")
	}
	// Apple's swiftc is typically a symlink to swift-frontend inside the same
	// toolchain tree; resolve symlinks and verify the target remains confined
	// under rootDir and passes strict ownership/permission checks.
	resolvedRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return "", err
	}
	resolvedBin, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(resolvedRoot, resolvedBin)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("toolchain binary escapes developer root")
	}
	if err := verifyOwnedExecutable(resolvedBin); err != nil {
		return "", err
	}
	return path, nil
}

// findConcreteSwiftToolchain locates a real swiftc binary and matching macOS
// SDK without invoking /usr/bin/swiftc or /usr/bin/xcrun shims, which would
// pop up the macOS Command Line Tools installation GUI dialog on machines
// without CLT installed.
func findConcreteSwiftToolchain() (swiftcPath, sdkPath string, ok bool) {
	var cands []swiftToolchainCandidate
	if devDir := strings.TrimSpace(os.Getenv("DEVELOPER_DIR")); devDir != "" && filepath.IsAbs(devDir) {
		cands = append(cands,
			swiftToolchainCandidate{
				root:   devDir,
				swiftc: filepath.Join(devDir, "Toolchains", "XcodeDefault.xctoolchain", "usr", "bin", "swiftc"),
				sdk:    filepath.Join(devDir, "Platforms", "MacOSX.platform", "Developer", "SDKs", "MacOSX.sdk"),
			},
			swiftToolchainCandidate{
				root:   devDir,
				swiftc: filepath.Join(devDir, "usr", "bin", "swiftc"),
				sdk:    filepath.Join(devDir, "SDKs", "MacOSX.sdk"),
			},
		)
	}
	cands = append(cands, appleFMDefaultToolchains...)

	for _, c := range cands {
		verified, err := verifyToolchainBinary(c.swiftc, c.root)
		if err != nil {
			continue
		}
		fmModule := filepath.Join(c.sdk, "System", "Library", "Frameworks", "FoundationModels.framework", "Modules", "FoundationModels.swiftmodule")
		if info, err := os.Stat(fmModule); err == nil && info.IsDir() {
			return verified, c.sdk, true
		}
	}
	return "", "", false
}

func siblingAppleFMHelperPath() string {
	exe, err := osExecutable()
	if err != nil || exe == "" {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err == nil && resolved != "" {
		exe = resolved
	}
	cand := filepath.Join(filepath.Dir(exe), appleFMSiblingBinary)
	if err := verifyOwnedExecutable(cand); err == nil {
		return cand
	}
	return ""
}

func resolveAppleFMHelper(ctx context.Context, allowCompile bool) (string, error) {
	if !appleFMFrameworkFn() {
		return "", errAppleFMUnsupported
	}
	if sibling := siblingAppleFMHelperPath(); sibling != "" {
		return sibling, nil
	}

	cacheDir, err := appleFMCacheDir()
	if err != nil {
		return "", err
	}
	cachedPath := filepath.Join(cacheDir, "apple-fm-"+appleFMHelperHash())
	if err := verifyOwnedExecutable(cachedPath); err == nil {
		return cachedPath, nil
	}

	swiftc, sdk, ok := findConcreteSwiftToolchain()
	if !ok {
		return "", errors.New("apple-fm helper not built and Swift macOS 26+ toolchain not found")
	}

	if !allowCompile {
		appleFMWarmupOnce.Do(func() {
			go func() {
				buildCtx, cancel := context.WithTimeout(context.Background(), appleFMCompileTimeout)
				defer cancel()
				_, _ = compileAppleFMHelperFn(buildCtx, swiftc, sdk, cacheDir, cachedPath)
			}()
		})
		return "", errors.New("apple-fm helper compiling in background")
	}

	return compileAppleFMHelperFn(ctx, swiftc, sdk, cacheDir, cachedPath)
}

func compileAppleFMHelper(ctx context.Context, swiftc, sdk, cacheDir, dstPath string) (string, error) {
	appleFMBuildMu.Lock()
	defer appleFMBuildMu.Unlock()

	if err := verifyOwnedExecutable(dstPath); err == nil {
		return dstPath, nil
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return "", fmt.Errorf("create apple-fm cache dir: %w", err)
	}
	_ = os.Chmod(cacheDir, 0o700) //nolint:gosec // G302: owner-only cache directory

	tmpDir, err := osMkdirTemp(cacheDir, ".apple-fm-build-*")
	if err != nil {
		return "", fmt.Errorf("create apple-fm build dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	_ = os.Chmod(tmpDir, 0o700) //nolint:gosec // G302: owner-only temporary build directory

	srcPath := filepath.Join(tmpDir, "apple_fm_helper.swift")
	if err := os.WriteFile(srcPath, appleFMHelperSource, 0o600); err != nil {
		return "", fmt.Errorf("write apple-fm helper source: %w", err)
	}
	tmpBin := filepath.Join(tmpDir, "vibez-apple-fm")

	compileCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		compileCtx, cancel = context.WithTimeout(ctx, appleFMCompileTimeout)
		defer cancel()
	}

	cmd := exec.CommandContext(compileCtx, swiftc, //nolint:gosec // G204: swiftc verified via verifyOwnedExecutable against concrete Apple SDK paths
		"-Onone",
		"-parse-as-library",
		"-sdk", sdk,
		"-framework", "FoundationModels",
		srcPath,
		"-o", tmpBin,
	)
	cmd.Dir = tmpDir
	cmd.Env = scrubbedCLIEnv()
	var stderrBuf limitedBuffer
	stderrBuf.max = 16 << 10
	cmd.Stderr = &stderrBuf
	cmd.WaitDelay = 500 * time.Millisecond

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("compile apple-fm helper: %w (%s)", err, sanitizeVibeText(stderrBuf.String()))
	}
	if err := os.Chmod(tmpBin, 0o700); err != nil { //nolint:gosec // G302: owner-only executable helper
		return "", fmt.Errorf("chmod apple-fm helper: %w", err)
	}
	if err := os.Rename(tmpBin, dstPath); err != nil {
		return "", fmt.Errorf("install apple-fm helper: %w", err)
	}
	if err := verifyOwnedExecutable(dstPath); err != nil {
		return "", err
	}
	return dstPath, nil
}
