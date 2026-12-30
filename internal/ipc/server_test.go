package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/simone-vibes/vibez/internal/player"
)

type fakeTempFile struct {
	name     string
	chmodErr error
	writeErr error
	closeErr error
}

func (f *fakeTempFile) Name() string                    { return f.name }
func (f *fakeTempFile) Chmod(os.FileMode) error         { return f.chmodErr }
func (f *fakeTempFile) WriteString(string) (int, error) { return 0, f.writeErr }
func (f *fakeTempFile) Close() error                    { return f.closeErr }

type scriptedListener struct {
	actions []func() (net.Conn, error)
	idx     int
}

func (l *scriptedListener) Accept() (net.Conn, error) {
	if l.idx >= len(l.actions) {
		return nil, net.ErrClosed
	}
	fn := l.actions[l.idx]
	l.idx++
	return fn()
}
func (l *scriptedListener) Close() error   { return nil }
func (l *scriptedListener) Addr() net.Addr { return dummyAddr("scripted") }

type dummyAddr string

func (d dummyAddr) Network() string { return "dummy" }
func (d dummyAddr) String() string  { return string(d) }

type failingWriteConn struct {
	net.Conn
	writeErr error
}

func (c *failingWriteConn) Write([]byte) (int, error) { return 0, c.writeErr }

func TestServer_StartAndLifecycleErrors(t *testing.T) {
	// Nil handler and nil player.
	if _, err := Start("", nil, nil); err == nil {
		t.Fatal("expected error for nil handler")
	}
	if _, err := Start("", &Handler{}, nil); err == nil {
		t.Fatal("expected error for handler with nil player")
	}

	// Nil server methods.
	var nilSrv *Server
	if nilSrv.Endpoint() != "" {
		t.Fatalf("nilSrv.Endpoint() = %q, want empty", nilSrv.Endpoint())
	}
	if err := nilSrv.Close(); err != nil {
		t.Fatalf("nilSrv.Close() = %v, want nil", err)
	}

	h := &Handler{Player: &stubPlayer{state: &player.State{}}}

	// Empty endpoint when defaultEndpointFn fails.
	origDefault := defaultEndpointFn
	t.Cleanup(func() { defaultEndpointFn = origDefault })
	defaultEndpointFn = func() (string, error) { return "", errors.New("no default endpoint") }
	if _, err := Start("", h, nil); err == nil {
		t.Fatal("expected Start to fail when defaultEndpointFn fails")
	}
	defaultEndpointFn = origDefault

	// tokenPathForEndpointFn error.
	origTokenPath := tokenPathForEndpointFn
	t.Cleanup(func() { tokenPathForEndpointFn = origTokenPath })
	tokenPathForEndpointFn = func(string) (string, error) { return "", errors.New("bad token path") }
	if _, err := Start(testEndpoint(t), h, nil); err == nil {
		t.Fatal("expected Start to fail when tokenPathForEndpointFn fails")
	}
	tokenPathForEndpointFn = origTokenPath

	// randReadFn error (generateToken).
	origRand := randReadFn
	t.Cleanup(func() { randReadFn = origRand })
	randReadFn = func([]byte) (int, error) { return 0, errors.New("entropy error") }
	if _, err := Start(testEndpoint(t), h, nil); err == nil {
		t.Fatal("expected Start to fail when randReadFn fails")
	}
	randReadFn = origRand

	// writeTokenFile error after listenLocal succeeds.
	origCreateTemp := createTempTokenFileFn
	t.Cleanup(func() { createTempTokenFileFn = origCreateTemp })
	createTempTokenFileFn = func(string, string) (tokenTempFile, error) {
		return nil, errors.New("disk full")
	}
	if _, err := Start(testEndpoint(t), h, nil); err == nil {
		t.Fatal("expected Start to fail when writeTokenFile fails")
	}
	createTempTokenFileFn = origCreateTemp

	// Start with empty endpoint using defaultEndpointFn pointing to temp endpoint.
	ep := testEndpoint(t)
	defaultEndpointFn = func() (string, error) { return ep, nil }
	srv, err := Start("", h, nil)
	if err != nil {
		t.Fatalf("Start with default endpoint: %v", err)
	}
	if srv.Endpoint() != ep {
		t.Fatalf("Endpoint() = %q, want %q", srv.Endpoint(), ep)
	}
	if err := srv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Idempotent second Close.
	if err := srv.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestServer_AcceptLoop_TransientErrorAndSemaphoreFull(t *testing.T) {
	c1, c2 := net.Pipe()
	defer func() { _ = c2.Close() }()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ln := &scriptedListener{
		actions: []func() (net.Conn, error){
			func() (net.Conn, error) { return nil, errors.New("temporary accept glitch") },
			func() (net.Conn, error) { return c1, nil },
			func() (net.Conn, error) { return nil, net.ErrClosed },
		},
	}

	// Semaphore with capacity 1, pre-filled so the default branch closes c1 immediately.
	sem := make(chan struct{}, 1)
	sem <- struct{}{}
	srv := &Server{
		listener: ln,
		ctx:      ctx,
		cancel:   cancel,
		sem:      sem,
	}
	srv.wg.Add(1)
	go srv.acceptLoop()
	srv.wg.Wait()

	// c1 must have been closed by acceptLoop's default branch.
	buf := make([]byte, 1)
	if _, err := c2.Read(buf); err == nil {
		t.Fatal("expected peer connection to be closed when semaphore is full")
	}
}

func TestServer_ServeConn_AllErrorPaths(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	validToken := strings.Repeat("a", 64)
	srv := &Server{
		token:   validToken,
		handler: &Handler{Player: &stubPlayer{state: &player.State{}}},
		ctx:     ctx,
		cancel:  cancel,
	}

	origVerify := verifyServerPeerFn
	origMarshal := jsonMarshalFn
	t.Cleanup(func() {
		verifyServerPeerFn = origVerify
		jsonMarshalFn = origMarshal
	})

	runServe := func(send func(net.Conn)) Response {
		t.Helper()
		serverConn, clientConn := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			srv.serveConn(serverConn)
		}()
		send(clientConn)
		raw, _ := io.ReadAll(clientConn)
		_ = clientConn.Close()
		<-done
		var resp Response
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &resp); err != nil {
				t.Fatalf("unmarshal response %q: %v", string(raw), err)
			}
		}
		return resp
	}

	// 1. Unauthorized peer.
	verifyServerPeerFn = func(net.Conn) error { return errors.New("bad uid") }
	resp := runServe(func(net.Conn) {})
	if resp.OK || resp.Error != "unauthorized peer" {
		t.Fatalf("unexpected unauthorized peer resp: %+v", resp)
	}

	verifyServerPeerFn = func(net.Conn) error { return nil }

	// 2. Oversized request line -> readBoundedLine non-EOF error.
	resp = runServe(func(c net.Conn) {
		_, _ = c.Write([]byte(strings.Repeat("x", maxIPCMessageBytes+16) + "\n"))
	})
	if resp.OK || resp.Error != "failed to read request" {
		t.Fatalf("unexpected oversized resp: %+v", resp)
	}

	// 3. Empty/whitespace request -> no response written.
	resp = runServe(func(c net.Conn) {
		_, _ = c.Write([]byte("   \n"))
	})
	if resp.OK || resp.Error != "" {
		t.Fatalf("expected empty response for blank line, got: %+v", resp)
	}

	// 4. Malformed JSON.
	resp = runServe(func(c net.Conn) {
		_, _ = c.Write([]byte("{not-json\n"))
	})
	if resp.OK || resp.Error != "malformed JSON request" {
		t.Fatalf("unexpected malformed JSON resp: %+v", resp)
	}

	// 5. Handler returns error (unknown method).
	resp = runServe(func(c net.Conn) {
		req, _ := json.Marshal(Request{Token: validToken, Method: "bogus"})
		_, _ = c.Write(append(req, '\n'))
	})
	if resp.OK || !strings.Contains(resp.Error, "unknown method") {
		t.Fatalf("unexpected unknown method resp: %+v", resp)
	}

	// 6. jsonMarshalFn fails on result encoding, succeeds on error response.
	var calls atomic.Int32
	jsonMarshalFn = func(v any) ([]byte, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("marshal boom")
		}
		return json.Marshal(v)
	}
	resp = runServe(func(c net.Conn) {
		req, _ := json.Marshal(Request{Token: validToken, Method: MethodGetState})
		_, _ = c.Write(append(req, '\n'))
	})
	if resp.OK || resp.Error != "failed to encode result" {
		t.Fatalf("unexpected encode result error resp: %+v", resp)
	}

	// 7. writeResponse returns silently when jsonMarshalFn fails.
	jsonMarshalFn = func(any) ([]byte, error) { return nil, errors.New("marshal resp boom") }
	c1, c2 := net.Pipe()
	go func() {
		srv.writeResponse(c1, Response{OK: true})
		_ = c1.Close()
	}()
	data, _ := io.ReadAll(c2)
	_ = c2.Close()
	if len(data) != 0 {
		t.Fatalf("expected no bytes written when writeResponse marshal fails, got %q", string(data))
	}
}

func TestClient_Call_AllPathsAndWrappers(t *testing.T) {
	ctx := t.Context()

	origDefault := defaultEndpointFn
	origTokenPath := tokenPathForEndpointFn
	origDial := dialLocalFn
	origMarshal := jsonMarshalFn
	t.Cleanup(func() {
		defaultEndpointFn = origDefault
		tokenPathForEndpointFn = origTokenPath
		dialLocalFn = origDial
		jsonMarshalFn = origMarshal
	})

	// 1. Default endpoint error.
	defaultEndpointFn = func() (string, error) { return "", errors.New("no endpoint") }
	if err := NewClient("").Call(ctx, MethodGetState, nil, nil); err == nil {
		t.Fatal("expected error when defaultEndpointFn fails")
	}

	// 2. Default endpoint success (no server running -> ErrNotRunning).
	ep := testEndpoint(t)
	defaultEndpointFn = func() (string, error) { return ep, nil }
	if err := NewClient("").Call(ctx, MethodGetState, nil, nil); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Call with default endpoint = %v, want ErrNotRunning", err)
	}
	defaultEndpointFn = origDefault

	// 3. tokenPathForEndpointFn error.
	tokenPathForEndpointFn = func(string) (string, error) { return "", errors.New("bad path") }
	if err := NewClient(ep).Call(ctx, MethodGetState, nil, nil); err == nil {
		t.Fatal("expected tokenPathForEndpointFn error")
	}
	tokenPathForEndpointFn = origTokenPath

	// 4. All typed wrapper error branches (no server running).
	c := NewClient(ep)
	if _, err := c.Search(ctx, SearchParams{Query: "a"}); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Search error = %v, want ErrNotRunning", err)
	}
	if _, err := c.ListPlaylists(ctx, ListPlaylistsParams{}); !errors.Is(err, ErrNotRunning) {
		t.Errorf("ListPlaylists error = %v, want ErrNotRunning", err)
	}
	if _, err := c.GetPlaylistTracks(ctx, PlaylistTracksParams{PlaylistID: "p.1"}); !errors.Is(err, ErrNotRunning) {
		t.Errorf("GetPlaylistTracks error = %v, want ErrNotRunning", err)
	}
	if _, err := c.PlayTracks(ctx, PlayTracksParams{TrackIDs: []string{"t1"}}); !errors.Is(err, ErrNotRunning) {
		t.Errorf("PlayTracks error = %v, want ErrNotRunning", err)
	}
	if _, err := c.QueueTracks(ctx, QueueTracksParams{TrackIDs: []string{"t1"}}); !errors.Is(err, ErrNotRunning) {
		t.Errorf("QueueTracks error = %v, want ErrNotRunning", err)
	}
	if _, err := c.Control(ctx, ControlParams{Action: "pause"}); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Control error = %v, want ErrNotRunning", err)
	}

	// Prepare a real token file for endpoint so Client.Call reaches dialLocalFn.
	tokPath, err := tokenPathForEndpoint(ep)
	if err != nil {
		t.Fatalf("tokenPathForEndpoint: %v", err)
	}
	// 5. Malformed token file -> non-ErrNotExist read error.
	if err := writeTokenFile(tokPath, "short"); err != nil {
		t.Fatalf("writeTokenFile: %v", err)
	}
	if err := c.Call(ctx, MethodGetState, nil, nil); err == nil || errors.Is(err, ErrNotRunning) {
		t.Fatalf("expected non-ErrNotRunning token error, got %v", err)
	}

	// Write a valid 64-char token.
	validTok := strings.Repeat("b", 64)
	if err := writeTokenFile(tokPath, validTok); err != nil {
		t.Fatalf("writeTokenFile valid: %v", err)
	}

	// 6. dialLocalFn returns error -> ErrNotRunning.
	dialLocalFn = func(context.Context, string) (net.Conn, error) { return nil, errors.New("refused") }
	if err := c.Call(ctx, MethodGetState, nil, nil); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("dial error = %v, want ErrNotRunning", err)
	}

	// Helper to run Client.Call against a scripted pipe peer.
	callWithPeer := func(method string, params, out any, peer func(net.Conn)) error {
		dialLocalFn = func(context.Context, string) (net.Conn, error) {
			clientConn, serverConn := net.Pipe()
			go func() {
				defer func() { _ = serverConn.Close() }()
				peer(serverConn)
			}()
			return clientConn, nil
		}
		return c.Call(ctx, method, params, out)
	}

	// 7. Unmarshalable params.
	if err := callWithPeer(MethodSearch, make(chan int), nil, func(net.Conn) {}); err == nil {
		t.Fatal("expected error for unmarshalable params")
	}

	// 8. Request marshal failure.
	jsonMarshalFn = func(any) ([]byte, error) { return nil, errors.New("req marshal boom") }
	if err := callWithPeer(MethodGetState, nil, nil, func(net.Conn) {}); err == nil {
		t.Fatal("expected error for Request marshal failure")
	}
	jsonMarshalFn = origMarshal

	// 9. conn.Write failure.
	dialLocalFn = func(context.Context, string) (net.Conn, error) {
		c1, c2 := net.Pipe()
		_ = c2.Close()
		return &failingWriteConn{Conn: c1, writeErr: errors.New("broken pipe")}, nil
	}
	if err := c.Call(ctx, MethodGetState, nil, nil); err == nil || !strings.Contains(err.Error(), "write request") {
		t.Fatalf("expected write request error, got %v", err)
	}

	drainReq := func(conn net.Conn) {
		_, _ = bufio.NewReader(conn).ReadString('\n')
	}

	// 10. Server closes without writing response -> read response EOF error.
	if err := callWithPeer(MethodGetState, nil, nil, drainReq); err == nil || !strings.Contains(err.Error(), "read response") {
		t.Fatalf("expected read response error on empty EOF, got %v", err)
	}

	// 11. Invalid JSON response -> decode response error.
	if err := callWithPeer(MethodGetState, nil, nil, func(conn net.Conn) {
		drainReq(conn)
		_, _ = conn.Write([]byte("not-json\n"))
	}); err == nil || !strings.Contains(err.Error(), "decode response") {
		t.Fatalf("expected decode response error, got %v", err)
	}

	// 12. !resp.OK with empty Error -> "ipc: request failed".
	if err := callWithPeer(MethodGetState, nil, nil, func(conn net.Conn) {
		drainReq(conn)
		_, _ = conn.Write([]byte(`{"ok":false}` + "\n"))
	}); err == nil || err.Error() != "ipc: request failed" {
		t.Fatalf("expected generic request failed error, got %v", err)
	}

	// 13. !resp.OK with custom Error.
	if err := callWithPeer(MethodGetState, nil, nil, func(conn net.Conn) {
		drainReq(conn)
		_, _ = conn.Write([]byte(`{"ok":false,"error":"custom fail"}` + "\n"))
	}); err == nil || err.Error() != "custom fail" {
		t.Fatalf("expected custom fail error, got %v", err)
	}

	// 14. Result decode failure into out.
	var snap StateSnapshot
	if err := callWithPeer(MethodGetState, nil, &snap, func(conn net.Conn) {
		drainReq(conn)
		_, _ = conn.Write([]byte(`{"ok":true,"result":"not-an-object"}` + "\n"))
	}); err == nil || !strings.Contains(err.Error(), "decode result") {
		t.Fatalf("expected decode result error, got %v", err)
	}

	// 15. Valid JSON response terminated by EOF (no trailing newline).
	if err := callWithPeer(MethodGetState, nil, &snap, func(conn net.Conn) {
		drainReq(conn)
		_, _ = conn.Write([]byte(`{"ok":true,"result":{"playing":true}}`))
	}); err != nil || !snap.Playing {
		t.Fatalf("EOF-terminated JSON failed: snap=%+v err=%v", snap, err)
	}
}

func TestTokenFileHelpers_AndReadBoundedLine(t *testing.T) {
	dir := t.TempDir()

	// writeTokenFile: MkdirAll error (parent is regular file).
	regFile := filepath.Join(dir, "blocker")
	if err := os.WriteFile(regFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeTokenFile(filepath.Join(regFile, "sub", "tok"), "abc"); err == nil {
		t.Fatal("expected MkdirAll error")
	}

	origCreate := createTempTokenFileFn
	origRead := readTokenBytesFn
	t.Cleanup(func() {
		createTempTokenFileFn = origCreate
		readTokenBytesFn = origRead
	})

	tokPath := filepath.Join(dir, "control.token")

	// Chmod error.
	createTempTokenFileFn = func(string, string) (tokenTempFile, error) {
		return &fakeTempFile{name: filepath.Join(dir, "tmp1"), chmodErr: errors.New("chmod fail")}, nil
	}
	if err := writeTokenFile(tokPath, "abc"); err == nil {
		t.Fatal("expected Chmod error")
	}

	// WriteString error.
	createTempTokenFileFn = func(string, string) (tokenTempFile, error) {
		return &fakeTempFile{name: filepath.Join(dir, "tmp2"), writeErr: errors.New("write fail")}, nil
	}
	if err := writeTokenFile(tokPath, "abc"); err == nil {
		t.Fatal("expected WriteString error")
	}

	// Close error.
	createTempTokenFileFn = func(string, string) (tokenTempFile, error) {
		return &fakeTempFile{name: filepath.Join(dir, "tmp3"), closeErr: errors.New("close fail")}, nil
	}
	if err := writeTokenFile(tokPath, "abc"); err == nil {
		t.Fatal("expected Close error")
	}
	createTempTokenFileFn = origCreate

	// Rename error: destination is an existing non-empty directory.
	targetDir := filepath.Join(dir, "occupied")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "keep"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeTokenFile(targetDir, strings.Repeat("c", 64)); err == nil {
		t.Fatal("expected Rename error when target is non-empty dir")
	}

	// readTokenFile: non-regular (directory).
	if _, err := readTokenFile(targetDir); err == nil {
		t.Fatal("expected error reading directory as token file")
	}

	// readTokenFile: oversized (> 4096 bytes).
	bigPath := filepath.Join(dir, "big.token")
	if err := os.WriteFile(bigPath, []byte(strings.Repeat("x", 5000)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readTokenFile(bigPath); err == nil {
		t.Fatal("expected error for oversized token file")
	}

	// readTokenFile: readTokenBytesFn error.
	validPath := filepath.Join(dir, "valid.token")
	if err := writeTokenFile(validPath, strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	readTokenBytesFn = func(string) ([]byte, error) { return nil, errors.New("read fail") }
	if _, err := readTokenFile(validPath); err == nil {
		t.Fatal("expected readTokenBytesFn error")
	}
	readTokenBytesFn = origRead

	// readBoundedLine: multi-chunk line (isPrefix == true), oversized, and EOF.
	longLine := strings.Repeat("a", 40)
	got, err := readBoundedLine(bufio.NewReaderSize(strings.NewReader(longLine+"\n"), 16), 100)
	if err != nil || string(got) != longLine {
		t.Fatalf("readBoundedLine multi-chunk = %q, err=%v", string(got), err)
	}
	if _, err := readBoundedLine(bufio.NewReaderSize(strings.NewReader(longLine+"\n"), 16), 20); err == nil {
		t.Fatal("expected size limit error")
	}
	got, err = readBoundedLine(bufio.NewReaderSize(strings.NewReader("partial"), 16), 100)
	if err != nil || string(got) != "partial" {
		t.Fatalf("readBoundedLine partial = %q, err=%v", string(got), err)
	}
	got, err = readBoundedLine(bufio.NewReaderSize(strings.NewReader(""), 16), 100)
	if !errors.Is(err, io.EOF) || len(got) != 0 {
		t.Fatalf("readBoundedLine empty EOF = %q, err=%v", string(got), err)
	}
}
