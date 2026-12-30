//go:build windows

package discord

import (
	"errors"
	"net"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

type fakeHandleConn struct {
	net.Conn
	fd uintptr
}

func (f fakeHandleConn) Fd() uintptr { return f.fd }

func TestDiscordIPCWindowsEdgeBranches(t *testing.T) {
	origDial := winDialPipe
	origVerify := winVerifyPipePeerSID
	origCurUser := winGetCurrentTokenUser
	origOwner := winGetSecurityInfoOwner
	origPID := winGetPipeServerPID
	origOpenProc := winOpenProcess
	origOpenTok := winOpenProcessToken
	origPeerUser := winGetProcessTokenUser
	origTokInfo := winGetTokenInformation
	t.Cleanup(func() {
		winDialPipe = origDial
		winVerifyPipePeerSID = origVerify
		winGetCurrentTokenUser = origCurUser
		winGetSecurityInfoOwner = origOwner
		winGetPipeServerPID = origPID
		winOpenProcess = origOpenProc
		winOpenProcessToken = origOpenTok
		winGetProcessTokenUser = origPeerUser
		winGetTokenInformation = origTokInfo
	})

	// dialIPCPath verify error closes conn and returns error.
	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
	winDialPipe = func(string, *time.Duration) (net.Conn, error) { return c1, nil }
	winVerifyPipePeerSID = func(net.Conn) error { return errors.New("verify failed") }
	if _, err := dialIPCPath(`\\.\pipe\test`); err == nil {
		t.Fatal("expected dialIPCPath verify error")
	}
	winDialPipe = origDial
	winVerifyPipePeerSID = origVerify

	// Invalid handle checks.
	if err := verifyPipePeerSID(fakeHandleConn{fd: 0}); err == nil {
		t.Fatal("expected invalid handle 0 error")
	}
	if err := verifyPipePeerSID(fakeHandleConn{fd: uintptr(windows.InvalidHandle)}); err == nil {
		t.Fatal("expected InvalidHandle error")
	}

	// Default security/PID error paths with a bogus handle.
	if _, err := origOwner(windows.InvalidHandle); err == nil {
		t.Fatal("expected GetSecurityInfo error on InvalidHandle")
	}
	if _, err := origPID(windows.InvalidHandle); err == nil {
		t.Fatal("expected GetNamedPipeServerProcessId error on InvalidHandle")
	}

	// Current token user error.
	winGetCurrentTokenUser = func(windows.Token) (*windows.Tokenuser, error) {
		return nil, errors.New("tok err")
	}
	if err := verifyPipePeerSID(fakeHandleConn{fd: 42}); err == nil {
		t.Fatal("expected curUser error")
	}
	winGetCurrentTokenUser = origCurUser

	// Owner query error.
	winGetSecurityInfoOwner = func(windows.Handle) (*windows.SID, error) {
		return nil, errors.New("owner err")
	}
	if err := verifyPipePeerSID(fakeHandleConn{fd: 42}); err == nil {
		t.Fatal("expected owner query error")
	}

	// Owner SID mismatch (also exercises real tokenOwnerMatches returning false).
	otherSID, err := windows.StringToSid("S-1-5-18")
	if err != nil {
		t.Fatal(err)
	}
	winGetSecurityInfoOwner = func(windows.Handle) (*windows.SID, error) {
		return otherSID, nil
	}
	if err := verifyPipePeerSID(fakeHandleConn{fd: 42}); err == nil {
		t.Fatal("expected owner SID mismatch error")
	}

	// tokenOwnerMatches error branches.
	curTok := windows.GetCurrentProcessToken()
	winGetTokenInformation = func(windows.Token, uint32, *byte, uint32, *uint32) error {
		return errors.New("not insufficient buffer")
	}
	if tokenOwnerMatches(curTok, otherSID) {
		t.Fatal("expected false on first GetTokenInformation error")
	}
	calls := 0
	winGetTokenInformation = func(_ windows.Token, _ uint32, _ *byte, _ uint32, outLen *uint32) error {
		calls++
		if calls == 1 {
			*outLen = 64
			return windows.ERROR_INSUFFICIENT_BUFFER
		}
		return errors.New("second call failed")
	}
	if tokenOwnerMatches(curTok, otherSID) {
		t.Fatal("expected false on second GetTokenInformation error")
	}
	winGetTokenInformation = origTokInfo

	// Restore matching owner SID, test server PID, OpenProcess, OpenProcessToken, and peer SID errors.
	curUser, err := origCurUser(curTok)
	if err != nil {
		t.Fatal(err)
	}
	winGetSecurityInfoOwner = func(windows.Handle) (*windows.SID, error) {
		return curUser.User.Sid, nil
	}

	winGetPipeServerPID = func(windows.Handle) (uint32, error) { return 0, errors.New("pid err") }
	if err := verifyPipePeerSID(fakeHandleConn{fd: 42}); err == nil {
		t.Fatal("expected server PID error")
	}

	winGetPipeServerPID = func(windows.Handle) (uint32, error) { return 1234, nil }
	winOpenProcess = func(uint32, bool, uint32) (windows.Handle, error) { return 0, errors.New("open proc err") }
	if err := verifyPipePeerSID(fakeHandleConn{fd: 42}); err == nil {
		t.Fatal("expected OpenProcess error")
	}

	winOpenProcess = func(uint32, bool, uint32) (windows.Handle, error) { return windows.InvalidHandle, nil }
	winOpenProcessToken = func(windows.Handle, uint32, *windows.Token) error { return errors.New("open tok err") }
	if err := verifyPipePeerSID(fakeHandleConn{fd: 42}); err == nil {
		t.Fatal("expected OpenProcessToken error")
	}

	winOpenProcessToken = func(windows.Handle, uint32, *windows.Token) error { return nil }
	winGetProcessTokenUser = func(windows.Token) (*windows.Tokenuser, error) { return nil, errors.New("peer user err") }
	if err := verifyPipePeerSID(fakeHandleConn{fd: 42}); err == nil {
		t.Fatal("expected peer user SID error")
	}
}
