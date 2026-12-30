//go:build windows

package ipc

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func TestTransportWindowsEdgeBranches(t *testing.T) {
	origCurUser := winGetCurrentTokenUser
	origCacheDir := winUserCacheDir
	origListen := winListenPipe
	origDial := winDialPipeContext
	origVerify := winVerifyPipePeerSID
	origOwner := winGetSecurityInfoOwner
	origPID := winGetPipeServerPID
	origOpenProc := winOpenProcess
	origOpenTok := winOpenProcessToken
	origPeerUser := winGetProcessTokenUser
	origTokInfo := winGetTokenInformation
	t.Cleanup(func() {
		winGetCurrentTokenUser = origCurUser
		winUserCacheDir = origCacheDir
		winListenPipe = origListen
		winDialPipeContext = origDial
		winVerifyPipePeerSID = origVerify
		winGetSecurityInfoOwner = origOwner
		winGetPipeServerPID = origPID
		winOpenProcess = origOpenProc
		winOpenProcessToken = origOpenTok
		winGetProcessTokenUser = origPeerUser
		winGetTokenInformation = origTokInfo
	})

	// currentUserSID / DefaultEndpoint / listenLocal SID failure.
	winGetCurrentTokenUser = func(windows.Token) (*windows.Tokenuser, error) {
		return nil, errors.New("sid err")
	}
	if _, err := DefaultEndpoint(); err == nil {
		t.Fatal("expected DefaultEndpoint SID error")
	}
	if _, err := listenLocal(`\\.\pipe\vibez-test`); err == nil {
		t.Fatal("expected listenLocal SID error")
	}
	if err := verifyPipePeerSID(dummyHandleConn{fd: 42}); err == nil {
		t.Fatal("expected verifyPipePeerSID curUser error")
	}
	winGetCurrentTokenUser = origCurUser

	// tokenPathForEndpoint cache dir error.
	winUserCacheDir = func() (string, error) { return "", errors.New("no cache") }
	if _, err := tokenPathForEndpoint(`\\.\pipe\vibez-test`); err == nil {
		t.Fatal("expected tokenPathForEndpoint error")
	}
	winUserCacheDir = origCacheDir

	// listenLocal pipe listen error.
	winListenPipe = func(string, *winio.PipeConfig) (net.Listener, error) { return nil, errors.New("listen err") }
	if _, err := listenLocal(`\\.\pipe\vibez-test`); err == nil {
		t.Fatal("expected listenLocal pipe error")
	}
	winListenPipe = origListen

	// Start listenLocal error & dialLocal DialPipeContext error on nonexistent pipe.
	if _, err := Start("/not-a-pipe", &Handler{Player: &stubPlayer{}}, nil); err == nil {
		t.Fatal("expected Start listenLocal error")
	}
	if _, err := dialLocal(context.Background(), `\\.\pipe\vibez-nonexistent-test-pipe-999999`); err == nil {
		t.Fatal("expected dialLocal error on nonexistent pipe")
	}

	// dialLocal verify error closes conn.
	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
	winDialPipeContext = func(context.Context, string) (net.Conn, error) { return c1, nil }
	winVerifyPipePeerSID = func(net.Conn) error { return errors.New("verify err") }
	if _, err := dialLocal(context.Background(), `\\.\pipe\vibez-test`); err == nil {
		t.Fatal("expected dialLocal verify error")
	}
	winDialPipeContext = origDial
	winVerifyPipePeerSID = origVerify

	// Default security/PID error paths with a NULL handle (InvalidHandle == -1 is GetCurrentProcess()).
	if _, err := origOwner(0); err == nil {
		t.Fatal("expected GetSecurityInfo error on zero handle")
	}
	if _, err := origPID(0); err == nil {
		t.Fatal("expected GetNamedPipeServerProcessId error on zero handle")
	}

	// Owner query error.
	winGetSecurityInfoOwner = func(windows.Handle) (*windows.SID, error) { return nil, errors.New("owner err") }
	if err := verifyPipePeerSID(dummyHandleConn{fd: 42}); err == nil {
		t.Fatal("expected owner query error")
	}

	// Owner SID mismatch (also exercises real tokenOwnerMatches returning false).
	otherSID, err := windows.StringToSid("S-1-5-18")
	if err != nil {
		t.Fatal(err)
	}
	winGetSecurityInfoOwner = func(windows.Handle) (*windows.SID, error) { return otherSID, nil }
	if err := verifyPipePeerSID(dummyHandleConn{fd: 42}); err == nil {
		t.Fatal("expected owner SID mismatch error")
	}

	// tokenOwnerMatches error paths.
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

	// Matching owner SID -> server PID, OpenProcess, OpenProcessToken, peer user errors.
	curUser, err := origCurUser(curTok)
	if err != nil {
		t.Fatal(err)
	}
	winGetSecurityInfoOwner = func(windows.Handle) (*windows.SID, error) { return curUser.User.Sid, nil }

	winGetPipeServerPID = func(windows.Handle) (uint32, error) { return 0, errors.New("pid err") }
	if err := verifyPipePeerSID(dummyHandleConn{fd: 42}); err == nil {
		t.Fatal("expected server PID error")
	}

	winGetPipeServerPID = func(windows.Handle) (uint32, error) { return 1234, nil }
	winOpenProcess = func(uint32, bool, uint32) (windows.Handle, error) { return 0, errors.New("open proc err") }
	if err := verifyPipePeerSID(dummyHandleConn{fd: 42}); err == nil {
		t.Fatal("expected OpenProcess error")
	}

	winOpenProcess = func(uint32, bool, uint32) (windows.Handle, error) { return windows.InvalidHandle, nil }
	winOpenProcessToken = func(windows.Handle, uint32, *windows.Token) error { return errors.New("open tok err") }
	if err := verifyPipePeerSID(dummyHandleConn{fd: 42}); err == nil {
		t.Fatal("expected OpenProcessToken error")
	}

	winOpenProcessToken = func(windows.Handle, uint32, *windows.Token) error { return nil }
	winGetProcessTokenUser = func(windows.Token) (*windows.Tokenuser, error) { return nil, errors.New("peer user err") }
	if err := verifyPipePeerSID(dummyHandleConn{fd: 42}); err == nil {
		t.Fatal("expected peer user error")
	}
}
