//go:build !windows

package ipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

var (
	unixLstat      = os.Lstat
	unixChmod      = os.Chmod
	unixRemove     = os.Remove
	unixGetUID     = os.Getuid
	unixVerifyPeer = verifyPeerUID
)

// DefaultEndpoint returns the per-user Unix domain socket path for local IPC.
func DefaultEndpoint() (string, error) {
	return filepath.Join(defaultRuntimeDir(), "control.sock"), nil
}

func defaultRuntimeDir() string {
	if xdg := filepath.Clean(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" && filepath.IsAbs(xdg) {
		if info, err := os.Stat(xdg); err == nil && info.IsDir() { //nolint:gosec // G703: XDG_RUNTIME_DIR validated as clean absolute path
			return filepath.Join(xdg, "vibez")
		}
	}
	if cache, err := os.UserCacheDir(); err == nil && cache != "" && filepath.IsAbs(cache) {
		return filepath.Join(cache, "vibez")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("vibez-%d", unixGetUID()))
}

func tokenPathForEndpoint(endpoint string) (string, error) {
	if !filepath.IsAbs(endpoint) {
		return "", fmt.Errorf("ipc endpoint %q must be an absolute path", endpoint)
	}
	return filepath.Join(filepath.Dir(endpoint), tokenFileName), nil
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = unixChmod(dir, 0o700) //nolint:gosec // G302: owner-only socket directory
	fi, err := unixLstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return errors.New("ipc directory must be a real directory, not a symlink")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != unixGetUID() {
		return errors.New("ipc directory is owned by another user")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return errors.New("ipc directory permissions must be owner-only (0700)")
	}
	return nil
}

func listenLocal(endpoint string) (net.Listener, error) {
	if !filepath.IsAbs(endpoint) {
		return nil, fmt.Errorf("ipc endpoint %q must be an absolute path", endpoint)
	}
	if err := ensurePrivateDir(filepath.Dir(endpoint)); err != nil {
		return nil, err
	}

	// Safely clean up a stale socket owned by the current user, refusing to
	// unlink symlinks, regular files, or an actively listening socket.
	if fi, err := unixLstat(endpoint); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("ipc path %q exists and is not a socket", endpoint)
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != unixGetUID() {
			return nil, errors.New("existing ipc socket is owned by another user")
		}
		if probe, dialErr := (&net.Dialer{Timeout: 200 * time.Millisecond}).Dial("unix", endpoint); dialErr == nil {
			_ = probe.Close()
			return nil, errors.New("another vibez IPC server is already listening")
		}
		if err := unixRemove(endpoint); err != nil {
			return nil, fmt.Errorf("remove stale ipc socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	ln, err := net.Listen("unix", endpoint)
	if err != nil {
		return nil, fmt.Errorf("listen unix %s: %w", endpoint, err)
	}
	if err := unixChmod(endpoint, 0o600); err != nil { //nolint:gosec // G302: owner-only socket permissions
		_ = ln.Close()
		_ = unixRemove(endpoint)
		return nil, fmt.Errorf("chmod ipc socket: %w", err)
	}
	return ln, nil
}

func dialLocal(ctx context.Context, endpoint string) (net.Conn, error) {
	if !filepath.IsAbs(endpoint) {
		return nil, fmt.Errorf("ipc endpoint %q must be an absolute path", endpoint)
	}
	fi, err := unixLstat(endpoint)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return nil, errors.New("ipc endpoint is not a socket")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != unixGetUID() {
		return nil, errors.New("ipc socket is owned by another user")
	}
	conn, err := (&net.Dialer{Timeout: ipcDialTimeout}).DialContext(ctx, "unix", endpoint)
	if err != nil {
		return nil, err
	}
	if err := unixVerifyPeer(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func verifyServerPeer(conn net.Conn) error {
	return unixVerifyPeer(conn)
}

func cleanupEndpoint(endpoint string) {
	if fi, err := unixLstat(endpoint); err == nil && fi.Mode()&os.ModeSocket != 0 {
		_ = unixRemove(endpoint)
	}
}
