package discord

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

// readTestFrame reads one Discord IPC frame from the peer side of a test connection.
func readTestFrame(r io.Reader) (uint32, []byte, error) {
	header := make([]byte, 8)
	if _, err := io.ReadFull(r, header); err != nil {
		return 0, nil, err
	}
	op := binary.LittleEndian.Uint32(header[0:4])
	length := binary.LittleEndian.Uint32(header[4:8])
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return op, payload, nil
}

// writeTestFrame writes one Discord IPC frame from the peer side of a test connection.
func writeTestFrame(w io.Writer, op uint32, payload []byte) error {
	header := make([]byte, 8)
	binary.LittleEndian.PutUint32(header[0:4], op)
	binary.LittleEndian.PutUint32(header[4:8], uint32(len(payload))) //nolint:gosec
	if _, err := w.Write(header); err != nil {
		return err
	}
	if len(payload) == 0 {
		return nil
	}
	_, err := w.Write(payload)
	return err
}

// dialTestIPC connects to a test IPC endpoint with the platform's production dialer.
func dialTestIPC(t *testing.T, path string) net.Conn {
	t.Helper()
	conn, err := dialIPCPath(path)
	if err != nil {
		t.Fatalf("failed to dial mock server: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// mockDiscordServer creates a fake Discord IPC listener on the platform's IPC transport.
func mockDiscordServer(t *testing.T) (string, chan []byte) {
	t.Helper()
	l, path := listenTestIPC(t)
	return path, serveMockDiscord(l)
}

// serveMockDiscord accepts one connection on l and answers it like the Discord client,
// publishing every received payload on the returned channel.
func serveMockDiscord(l net.Listener) chan []byte {
	frames := make(chan []byte, 10)

	go func() {
		defer close(frames)
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		for {
			op, payload, err := readTestFrame(conn)
			if err != nil {
				return
			}

			frames <- payload

			// Respond to handshake or frames
			switch op {
			case OpHandshake:
				_ = writeTestFrame(conn, OpFrame, []byte(`{"cmd":"DISPATCH","evt":"READY","data":{"v":1}}`))
			case OpFrame:
				_ = writeTestFrame(conn, OpFrame, []byte(`{"cmd":"SET_ACTIVITY","data":{},"evt":null}`))
			}
		}
	}()

	return frames
}

// expectHandshake asserts that the next payload the mock server received is a handshake for DefaultClientID.
func expectHandshake(t *testing.T, frames <-chan []byte) {
	t.Helper()
	select {
	case payload := <-frames:
		var req map[string]any
		if err := json.Unmarshal(payload, &req); err != nil {
			t.Fatalf("invalid handshake payload: %v", err)
		}
		if req["client_id"] != DefaultClientID {
			t.Errorf("client_id = %v, want %v", req["client_id"], DefaultClientID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for handshake frame on server")
	}
}

func TestIPCClient_Handshake(t *testing.T) {
	path, frames := mockDiscordServer(t)

	client := &IPCClient{conn: dialTestIPC(t, path)}
	if err := client.Handshake(DefaultClientID); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	expectHandshake(t, frames)
}

func TestIPCClient_PingPongAndPeerClose(t *testing.T) {
	l, path := listenTestIPC(t)

	pongs := make(chan []byte, 1)
	serverErr := make(chan error, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer func() { _ = conn.Close() }()

		if op, _, err := readTestFrame(conn); err != nil || op != OpHandshake {
			serverErr <- fmt.Errorf("handshake read: op=%d err=%v", op, err)
			return
		}
		if err := writeTestFrame(conn, OpFrame, []byte(`{"cmd":"DISPATCH","evt":"READY"}`)); err != nil {
			serverErr <- err
			return
		}
		if err := writeTestFrame(conn, OpPing, []byte(`{"nonce":"ping-1"}`)); err != nil {
			serverErr <- err
			return
		}
		op, payload, err := readTestFrame(conn)
		if err != nil {
			serverErr <- err
			return
		}
		if op != OpPong {
			serverErr <- fmt.Errorf("reply opcode = %d, want OpPong", op)
			return
		}
		pongs <- payload
		// Returning closes the server end, as Discord does when it shuts down.
	}()

	client := &IPCClient{conn: dialTestIPC(t, path)}
	if err := client.Handshake(DefaultClientID); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	select {
	case payload := <-pongs:
		if string(payload) != `{"nonce":"ping-1"}` {
			t.Fatalf("pong payload = %q, want the ping payload echoed", payload)
		}
	case err := <-serverErr:
		t.Fatalf("mock server: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pong")
	}

	deadline := time.Now().Add(2 * time.Second)
	for !errors.Is(client.WriteFrame(OpFrame, []byte(`{}`)), ErrClosed) {
		if time.Now().After(deadline) {
			t.Fatal("client stayed open after the peer closed the connection")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIPCClient_CloseDisconnectsPeer(t *testing.T) {
	l, path := listenTestIPC(t)

	peerReadErr := make(chan error, 1)
	go func() {
		conn, err := l.Accept()
		if err != nil {
			peerReadErr <- err
			return
		}
		defer func() { _ = conn.Close() }()

		if _, _, err := readTestFrame(conn); err != nil {
			peerReadErr <- err
			return
		}
		if err := writeTestFrame(conn, OpFrame, []byte(`{"cmd":"DISPATCH","evt":"READY"}`)); err != nil {
			peerReadErr <- err
			return
		}
		_, _, err = readTestFrame(conn)
		peerReadErr <- err
	}()

	client := &IPCClient{conn: dialTestIPC(t, path)}
	if err := client.Handshake(DefaultClientID); err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}

	// The background reader is now blocked on the connection; Close must still return promptly.
	closed := make(chan error, 1)
	go func() { closed <- client.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked while the background reader was active")
	}

	select {
	case err := <-peerReadErr:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("peer read after client Close = %v, want io.EOF", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("peer did not observe the client closing the connection")
	}

	if err := client.WriteFrame(OpFrame, []byte(`{}`)); !errors.Is(err, ErrClosed) {
		t.Fatalf("WriteFrame after Close = %v, want ErrClosed", err)
	}
}

func TestService_EndToEnd(t *testing.T) {
	path, frames := mockDiscordServer(t)

	svc := NewService(DefaultClientID)
	svc.client = &IPCClient{conn: dialTestIPC(t, path)}

	var logs []string
	svc.SetLogger(func(msg string) {
		logs = append(logs, msg)
	})

	// Send playing state
	svc.Update(player.State{
		Track: &provider.Track{
			ID:     "track-1",
			Title:  "Redbone",
			Artist: "Childish Gambino",
			Album:  "Awaken, My Love!",
		},
		Playing: true,
	})

	select {
	case payload := <-frames:
		var cmd setActivityCmd
		if err := json.Unmarshal(payload, &cmd); err != nil {
			t.Fatalf("failed to unmarshal setActivityCmd: %v", err)
		}
		if cmd.Cmd != "SET_ACTIVITY" {
			t.Errorf("cmd = %q, want SET_ACTIVITY", cmd.Cmd)
		}
		if cmd.Args.Activity == nil || cmd.Args.Activity.Details != "Redbone" {
			t.Errorf("activity details = %v, want Redbone", cmd.Args.Activity)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for activity frame")
	}

	// Close service should clear activity
	_ = svc.Close()
	select {
	case payload := <-frames:
		var cmd setActivityCmd
		if err := json.Unmarshal(payload, &cmd); err != nil {
			t.Fatalf("failed to unmarshal clear activity cmd: %v", err)
		}
		if cmd.Args.Activity != nil {
			t.Errorf("activity on close = %+v, want nil (cleared)", cmd.Args.Activity)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for clear activity frame on close")
	}
}

func TestService_SeekAndRepeatOneDrift(t *testing.T) {
	path, frames := mockDiscordServer(t)

	svc := NewService(DefaultClientID)
	svc.client = &IPCClient{conn: dialTestIPC(t, path)}
	defer func() { _ = svc.Close() }()

	tr := &provider.Track{
		ID:       "track-seek",
		Title:    "Sunflower",
		Artist:   "Post Malone",
		Duration: 200 * time.Second,
	}

	// 1. Initial play at position 10s
	svc.Update(player.State{
		Track:    tr,
		Playing:  true,
		Position: 10 * time.Second,
	})

	select {
	case <-frames:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial frame")
	}

	// 2. Normal playback tick (position 11s, ~1s diff) -> should be deduplicated (no frame)
	svc.Update(player.State{
		Track:    tr,
		Playing:  true,
		Position: 11 * time.Second,
	})

	select {
	case <-frames:
		t.Fatal("expected frame to be deduplicated, but received one")
	case <-time.After(100 * time.Millisecond):
		// Expected deduplication
	}

	// 3. User seeks to position 80s (drift > 2s) -> should send new activity
	svc.Update(player.State{
		Track:    tr,
		Playing:  true,
		Position: 80 * time.Second,
	})

	select {
	case payload := <-frames:
		var cmd setActivityCmd
		if err := json.Unmarshal(payload, &cmd); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if cmd.Args.Activity == nil || cmd.Args.Activity.Timestamps == nil {
			t.Fatal("expected non-nil timestamps after seek")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for seek frame")
	}

	// 4. Repeat-one loops back to position 0s -> should send new activity
	svc.Update(player.State{
		Track:    tr,
		Playing:  true,
		Position: 0 * time.Second,
	})

	select {
	case payload := <-frames:
		var cmd setActivityCmd
		if err := json.Unmarshal(payload, &cmd); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if cmd.Args.Activity == nil || cmd.Args.Activity.Timestamps == nil {
			t.Fatal("expected non-nil timestamps after loop")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for loop frame")
	}
}

func TestIPCClient_HandshakeTimeout(t *testing.T) {
	l, path := listenTestIPC(t)

	// Accept connection but do nothing (silent / hung server)
	go func() {
		conn, err := l.Accept()
		if err == nil {
			// Read handshake to keep buffer clear, but never reply
			buf := make([]byte, 1024)
			_, _ = conn.Read(buf)
			// keep conn open until listener is closed
			<-time.After(2 * defaultTimeout)
			_ = conn.Close()
		}
	}()

	client := &IPCClient{conn: dialTestIPC(t, path)}
	start := time.Now()
	err := client.Handshake(DefaultClientID)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected Handshake to fail due to timeout, but it succeeded")
	}
	if elapsed > defaultTimeout+2*time.Second {
		t.Fatalf("Handshake took too long to time out: %v", elapsed)
	}
}

func TestReadFrameFrom_RejectsOversizedFrame(t *testing.T) {
	var hdr [8]byte
	binary.LittleEndian.PutUint32(hdr[0:4], OpFrame)
	binary.LittleEndian.PutUint32(hdr[4:8], maxIPCFrameSize+1)
	if _, _, err := readFrameFrom(bytes.NewReader(hdr[:])); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("readFrameFrom error = %v, want oversized frame error", err)
	}
}

func TestFormatArtworkURL_Validation(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"https://is1-ssl.mzstatic.com/image/{w}x{h}.jpg", "https://is1-ssl.mzstatic.com/image/512x512.jpg"},
		{"http://is1-ssl.mzstatic.com/image/art.jpg", ""},
		{"https://127.0.0.1/art.jpg", ""},
		{"https://100.64.0.1/art.jpg", ""},
		{"https://[::1%25lo]/art.jpg", ""},
		{"https://2130706433/art.jpg", ""},
		{"javascript:alert(1)", ""},
		{"https://user:pass@example.com/a.jpg", ""},
		{"https://example.com/\x00bad.jpg", ""},
		{"file:///etc/passwd", ""},
	}
	for _, tc := range cases {
		if got := formatArtworkURL(tc.in); got != tc.want {
			t.Errorf("formatArtworkURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func FuzzReadFrame(f *testing.F) {
	f.Add([]byte{1, 0, 0, 0, 2, 0, 0, 0, '{', '}'})
	f.Add([]byte{1, 0, 0, 0, 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _, _ = readFrameFrom(bytes.NewReader(data))
	})
}

type failWriteConn struct {
	net.Conn
	failOnCall int
	calls      int
}

func (f *failWriteConn) Write(p []byte) (int, error) {
	f.calls++
	if f.calls == f.failOnCall {
		return 0, errors.New("write boom")
	}
	return len(p), nil
}

func (f *failWriteConn) SetWriteDeadline(time.Time) error { return nil }
func (f *failWriteConn) Close() error                     { return nil }

func TestDialIPC_NoActiveEndpoint(t *testing.T) {
	origPaths := ipcPathsFn
	t.Cleanup(func() { ipcPathsFn = origPaths })

	ipcPathsFn = func() []string { return nil }
	if _, err := DialIPC(); err == nil || !strings.Contains(err.Error(), "no active discord ipc") {
		t.Fatalf("DialIPC() = %v, want no active endpoint error", err)
	}
}

func TestIPCClient_WriteAndReadErrors(t *testing.T) {
	// Closed/nil-conn ReadFrame and Close return deterministic results.
	c := &IPCClient{}
	if _, _, err := c.ReadFrame(); !errors.Is(err, ErrClosed) {
		t.Fatalf("ReadFrame(nil conn) = %v, want ErrClosed", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close(nil conn) = %v, want nil", err)
	}

	// Oversized frame rejected before touching conn.
	if err := c.WriteFrame(OpFrame, make([]byte, maxIPCFrameSize+1)); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("WriteFrame(oversized) = %v, want exceeds error", err)
	}

	// Header write succeeds, payload write fails.
	fc := &failWriteConn{failOnCall: 2}
	c = &IPCClient{conn: fc}
	if err := c.WriteFrame(OpFrame, []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "write boom") {
		t.Fatalf("WriteFrame(payload fail) = %v, want write boom", err)
	}

	// Truncated payload in readFrameFrom.
	var buf bytes.Buffer
	var hdr [8]byte
	binary.LittleEndian.PutUint32(hdr[0:4], OpFrame)
	binary.LittleEndian.PutUint32(hdr[4:8], 10)
	buf.Write(hdr[:])
	buf.WriteString("ab")
	if _, _, err := readFrameFrom(&buf); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("readFrameFrom(truncated) = %v, want ErrUnexpectedEOF", err)
	}

	// sanitizeIPCPreview truncates >256 bytes and strips control chars.
	long := bytes.Repeat([]byte("a"), 300)
	if got := sanitizeIPCPreview(long); len(got) != 256 {
		t.Errorf("len(sanitizeIPCPreview(300)) = %d, want 256", len(got))
	}
	if got := sanitizeIPCPreview([]byte("hi\x00\x1b\x7f\u0085!")); got != "hi!" {
		t.Errorf("sanitizeIPCPreview(ctrl) = %q, want 'hi!'", got)
	}
}

func TestIPCClient_HandshakeErrorsAndOnFrame(t *testing.T) {
	t.Run("marshal error", func(t *testing.T) {
		origMarshal := jsonMarshal
		t.Cleanup(func() { jsonMarshal = origMarshal })
		jsonMarshal = func(any) ([]byte, error) { return nil, errors.New("marshal boom") }

		c := &IPCClient{}
		if err := c.Handshake(DefaultClientID); err == nil || !strings.Contains(err.Error(), "marshal boom") {
			t.Fatalf("Handshake(marshal err) = %v", err)
		}
	})

	t.Run("write error", func(t *testing.T) {
		c := &IPCClient{} // nil conn -> ErrClosed
		if err := c.Handshake(DefaultClientID); !errors.Is(err, ErrClosed) {
			t.Fatalf("Handshake(closed) = %v, want ErrClosed", err)
		}
	})

	t.Run("OpClose rejection", func(t *testing.T) {
		c1, c2 := net.Pipe()
		t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
		go func() {
			_, _, _ = readTestFrame(c2)
			_ = writeTestFrame(c2, OpClose, []byte(`{"message":"bad client"}`))
		}()
		client := &IPCClient{conn: c1}
		if err := client.Handshake(DefaultClientID); err == nil || !strings.Contains(err.Error(), "handshake rejected") {
			t.Fatalf("Handshake(OpClose) = %v, want handshake rejected", err)
		}
	})

	t.Run("unexpected opcode", func(t *testing.T) {
		c1, c2 := net.Pipe()
		t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
		go func() {
			_, _, _ = readTestFrame(c2)
			_ = writeTestFrame(c2, OpPong, []byte(`{}`))
		}()
		client := &IPCClient{conn: c1}
		if err := client.Handshake(DefaultClientID); err == nil || !strings.Contains(err.Error(), "unexpected opcode") {
			t.Fatalf("Handshake(OpPong) = %v, want unexpected opcode", err)
		}
	})

	t.Run("startReader dispatches onFrame", func(t *testing.T) {
		c1, c2 := net.Pipe()
		t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })

		gotFrame := make(chan string, 1)
		client := &IPCClient{conn: c1}
		client.SetOnFrame(func(op uint32, payload []byte) {
			if op == OpFrame {
				gotFrame <- string(payload)
			}
		})

		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, _ = readTestFrame(c2)
			_ = writeTestFrame(c2, OpFrame, []byte(`{"evt":"READY"}`))
			_ = writeTestFrame(c2, OpFrame, []byte(`{"evt":"HELLO"}`))
			_ = c2.Close()
		}()

		if err := client.Handshake(DefaultClientID); err != nil {
			t.Fatalf("Handshake: %v", err)
		}
		select {
		case msg := <-gotFrame:
			if msg != `{"evt":"HELLO"}` {
				t.Errorf("onFrame payload = %q, want HELLO", msg)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for onFrame callback")
		}
		<-done
	})
}

func TestService_LifecycleErrorsAndEnsureConnected(t *testing.T) {
	origDial := dialIPC
	origMarshal := jsonMarshal
	t.Cleanup(func() {
		dialIPC = origDial
		jsonMarshal = origMarshal
	})

	// Empty clientID falls back to DefaultClientID.
	svc := NewService("")
	if svc.clientID != DefaultClientID {
		t.Fatalf("NewService('').clientID = %q, want %q", svc.clientID, DefaultClientID)
	}
	// Close when disconnected returns nil; subsequent Update is ignored.
	if err := svc.Close(); err != nil {
		t.Fatalf("Close(nil client): %v", err)
	}
	svc.Update(player.State{Track: &provider.Track{ID: "ignored", Title: "X"}})

	// Dial failure -> sets lastConnErr -> second call hits reconnectCooldown.
	svc = NewService(DefaultClientID)
	var dialCalls int
	dialIPC = func() (*IPCClient, error) {
		dialCalls++
		return nil, errors.New("dial failed")
	}
	svc.Update(player.State{Track: &provider.Track{ID: "t1", Title: "Song"}})
	svc.Update(player.State{Track: &provider.Track{ID: "t2", Title: "Song2"}})
	if dialCalls != 1 {
		t.Fatalf("dialCalls = %d, want 1 (second should hit reconnectCooldown)", dialCalls)
	}

	// Handshake failure inside ensureConnected.
	svc = NewService(DefaultClientID)
	var logMu sync.Mutex
	var logs []string
	svc.SetLogger(func(m string) {
		logMu.Lock()
		logs = append(logs, m)
		logMu.Unlock()
	})
	dialIPC = func() (*IPCClient, error) {
		c1, c2 := net.Pipe()
		go func() {
			defer func() { _ = c2.Close() }()
			_, _, _ = readTestFrame(c2)
			_ = writeTestFrame(c2, OpClose, []byte(`{"message":"denied"}`))
		}()
		return &IPCClient{conn: c1}, nil
	}
	svc.Update(player.State{Track: &provider.Track{ID: "t1", Title: "Song"}})

	// Successful ensureConnected + OnFrame (non-OpFrame, ERROR event, normal event),
	// presence clear (nil track), marshal error, and write error.
	svc = NewService(DefaultClientID)
	errLogged := make(chan string, 2)
	svc.SetLogger(func(m string) {
		logMu.Lock()
		logs = append(logs, m)
		logMu.Unlock()
		if strings.Contains(m, "SET_ACTIVITY error") {
			errLogged <- m
		}
	})

	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		defer func() { _ = c2.Close() }()
		// 1. Handshake
		if _, _, err := readTestFrame(c2); err != nil {
			return
		}
		_ = writeTestFrame(c2, OpFrame, []byte(`{"cmd":"DISPATCH","evt":"READY"}`))
		// 2. First SET_ACTIVITY (playing)
		if _, _, err := readTestFrame(c2); err != nil {
			return
		}
		// Send a non-OpFrame frame (ignored by OnFrame) + an ERROR frame.
		_ = writeTestFrame(c2, OpPong, []byte(`{}`))
		_ = writeTestFrame(c2, OpFrame, []byte(`{"cmd":"SET_ACTIVITY","evt":"ERROR","data":{"code":4000,"message":"bad\u001bact"}}`))
		// 3. Presence cleared (Track == nil)
		if _, _, err := readTestFrame(c2); err != nil {
			return
		}
	}()

	dialIPC = func() (*IPCClient, error) {
		return &IPCClient{conn: c1}, nil
	}
	svc.Update(player.State{
		Track:   &provider.Track{ID: "t1", Title: "Track One", Artist: "Artist"},
		Playing: true,
	})
	select {
	case msg := <-errLogged:
		if !strings.Contains(msg, "4000") {
			t.Errorf("logged error = %q, want code 4000", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ERROR frame log")
	}

	// Presence cleared branch (act == nil).
	svc.Update(player.State{Track: nil})
	<-serverDone

	// Marshal error branch in Update.
	svc.client = &IPCClient{conn: &failWriteConn{failOnCall: 99}}
	jsonMarshal = func(any) ([]byte, error) { return nil, errors.New("marshal fail") }
	svc.Update(player.State{Track: &provider.Track{ID: "t-marshal", Title: "M"}, Playing: true})
	jsonMarshal = origMarshal

	// WriteFrame error branch in Update.
	svc.client = &IPCClient{conn: &failWriteConn{failOnCall: 1}}
	svc.Update(player.State{Track: &provider.Track{ID: "t-write", Title: "W"}, Playing: true})
	if svc.client != nil {
		t.Error("expected svc.client to be cleared on WriteFrame error")
	}
}

type mockSubscriber struct {
	ch chan player.State
}

func (m mockSubscriber) Subscribe() <-chan player.State { return m.ch }

func TestService_Start(t *testing.T) {
	origDial := dialIPC
	t.Cleanup(func() { dialIPC = origDial })

	path, frames := mockDiscordServer(t)
	dialIPC = func() (*IPCClient, error) {
		conn, err := dialIPCPath(path)
		if err != nil {
			return nil, err
		}
		return &IPCClient{conn: conn}, nil
	}

	sub := mockSubscriber{ch: make(chan player.State, 1)}
	var logMu sync.Mutex
	var logs []string
	svc := Start(DefaultClientID, sub, func(m string) {
		logMu.Lock()
		logs = append(logs, m)
		logMu.Unlock()
	})

	sub.ch <- player.State{
		Track:   &provider.Track{ID: "start-1", Title: "Started", Artist: "Tester"},
		Playing: true,
	}

	// Wait for handshake + SET_ACTIVITY frames.
	expectHandshake(t, frames)
	select {
	case <-frames:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Start activity frame")
	}

	// Close subscriber channel and wait for Start goroutine to call svc.Close().
	close(sub.ch)
	deadline := time.Now().Add(2 * time.Second)
	for {
		svc.mu.Lock()
		closed := svc.closed
		svc.mu.Unlock()
		if closed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for Start goroutine to close service")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Drain remaining clear-activity frame until server closes frames channel.
	for range frames {
	}
}
