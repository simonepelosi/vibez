//go:build windows

package ipc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

var (
	procGetNamedPipeServerProcessId = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetNamedPipeServerProcessId")
	winGetCurrentTokenUser          = func(tok windows.Token) (*windows.Tokenuser, error) { return tok.GetTokenUser() }
	winUserCacheDir                 = os.UserCacheDir
	winListenPipe                   = winio.ListenPipe
	winDialPipeContext              = winio.DialPipeContext
	winVerifyPipePeerSID            = verifyPipePeerSID
	winGetSecurityInfoOwner         = func(handle windows.Handle) (*windows.SID, error) {
		sd, err := windows.GetSecurityInfo(handle, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
		if err != nil {
			return nil, err
		}
		owner, _, err := sd.Owner()
		return owner, err
	}
	winGetPipeServerPID = func(handle windows.Handle) (uint32, error) {
		var serverPID uint32
		//nolint:gosec // G103: Win32 GetNamedPipeServerProcessId writes a uint32 PID into serverPID
		r1, _, callErr := procGetNamedPipeServerProcessId.Call(uintptr(handle), uintptr(unsafe.Pointer(&serverPID)))
		if r1 == 0 || serverPID == 0 {
			return 0, callErr
		}
		return serverPID, nil
	}
	winOpenProcess         = windows.OpenProcess
	winOpenProcessToken    = windows.OpenProcessToken
	winGetProcessTokenUser = func(tok windows.Token) (*windows.Tokenuser, error) { return tok.GetTokenUser() }
	winGetTokenInformation = windows.GetTokenInformation
)

func currentUserSID() (*windows.SID, string, error) {
	tok := windows.GetCurrentProcessToken()
	usr, err := winGetCurrentTokenUser(tok)
	if err != nil || usr == nil || usr.User.Sid == nil {
		return nil, "", errors.New("ipc: failed to query current Windows user SID")
	}
	return usr.User.Sid, usr.User.Sid.String(), nil
}

// DefaultEndpoint returns the per-user Windows named pipe path for local IPC.
func DefaultEndpoint() (string, error) {
	_, sidStr, err := currentUserSID()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(sidStr))
	return `\\.\pipe\vibez-control-` + hex.EncodeToString(sum[:8]), nil
}

func tokenPathForEndpoint(endpoint string) (string, error) {
	base, err := winUserCacheDir()
	if err != nil || strings.TrimSpace(base) == "" {
		return "", errors.New("ipc: cannot determine Windows user cache directory")
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(endpoint))))
	return filepath.Join(base, "vibez", "control-"+hex.EncodeToString(sum[:6])+".token"), nil
}

func listenLocal(endpoint string) (net.Listener, error) {
	if !strings.HasPrefix(strings.ToLower(endpoint), `\\.\pipe\`) {
		return nil, fmt.Errorf("ipc endpoint %q must be a Windows named pipe", endpoint)
	}
	_, sidStr, err := currentUserSID()
	if err != nil {
		return nil, err
	}
	// Restrict pipe DACL exclusively to the current user SID.
	sddl := fmt.Sprintf("D:P(A;;GA;;;%s)", sidStr)
	cfg := &winio.PipeConfig{
		SecurityDescriptor: sddl,
		InputBufferSize:    64 << 10,
		OutputBufferSize:   64 << 10,
	}
	ln, err := winListenPipe(endpoint, cfg)
	if err != nil {
		return nil, fmt.Errorf("listen pipe %s: %w", endpoint, err)
	}
	return ln, nil
}

func dialLocal(ctx context.Context, endpoint string) (net.Conn, error) {
	if !strings.HasPrefix(strings.ToLower(endpoint), `\\.\pipe\`) {
		return nil, fmt.Errorf("ipc endpoint %q must be a Windows named pipe", endpoint)
	}
	dialCtx, cancel := context.WithTimeout(ctx, ipcDialTimeout)
	defer cancel()
	conn, err := winDialPipeContext(dialCtx, endpoint)
	if err != nil {
		return nil, err
	}
	if err := winVerifyPipePeerSID(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// On Windows the named pipe's DACL restricts connections exclusively to the
// current user SID, and every request additionally carries the 256-bit token.
func verifyServerPeer(_ net.Conn) error { return nil }

func cleanupEndpoint(_ string) {}

func verifyPipePeerSID(conn net.Conn) error {
	fc, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("ipc connection does not expose native pipe handle")
	}
	handle := windows.Handle(fc.Fd())
	if handle == 0 || handle == windows.InvalidHandle {
		return errors.New("ipc invalid native pipe handle")
	}

	curTok := windows.GetCurrentProcessToken()
	curUser, err := winGetCurrentTokenUser(curTok)
	if err != nil || curUser == nil || curUser.User.Sid == nil {
		return errors.New("ipc failed to read current user SID")
	}

	owner, err := winGetSecurityInfoOwner(handle)
	if err != nil {
		return fmt.Errorf("ipc pipe owner query: %w", err)
	}
	if owner == nil || (!owner.Equals(curUser.User.Sid) && !tokenOwnerMatches(curTok, owner)) {
		return errors.New("ipc pipe owner SID mismatch")
	}

	serverPID, callErr := winGetPipeServerPID(handle)
	if callErr != nil {
		return fmt.Errorf("ipc pipe server PID query: %w", callErr)
	}
	proc, err := winOpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, serverPID)
	if err != nil {
		return fmt.Errorf("ipc pipe server open process: %w", err)
	}
	defer func() { _ = windows.CloseHandle(proc) }()

	var procToken windows.Token
	if err := winOpenProcessToken(proc, windows.TOKEN_QUERY, &procToken); err != nil {
		return fmt.Errorf("ipc pipe server token query: %w", err)
	}
	defer func() { _ = procToken.Close() }()

	peerUser, err := winGetProcessTokenUser(procToken)
	if err != nil || peerUser == nil || peerUser.User.Sid == nil || !peerUser.User.Sid.Equals(curUser.User.Sid) {
		return errors.New("ipc pipe server user SID mismatch")
	}
	return nil
}

type winTokenOwner struct {
	Owner *windows.SID
}

func tokenOwnerMatches(tok windows.Token, owner *windows.SID) bool {
	var needed uint32
	err := winGetTokenInformation(tok, windows.TokenOwner, nil, 0, &needed)
	if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || needed < uint32(unsafe.Sizeof(winTokenOwner{})) {
		return false
	}
	buf := make([]byte, needed)
	if err := winGetTokenInformation(tok, windows.TokenOwner, &buf[0], needed, &needed); err != nil {
		return false
	}
	//nolint:gosec // G103: Win32 TOKEN_OWNER struct populated in buf by GetTokenInformation
	to := (*winTokenOwner)(unsafe.Pointer(&buf[0]))
	match := to.Owner != nil && owner.Equals(to.Owner)
	runtime.KeepAlive(buf)
	return match
}
