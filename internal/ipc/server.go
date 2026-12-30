package ipc

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxIPCMessageBytes = 512 << 10 // 512 KiB max request/response frame
	ipcConnTimeout     = 15 * time.Second
	ipcDialTimeout     = 2 * time.Second
	maxConcurrentConns = 16
	tokenFileName      = "control.token"
)

type tokenTempFile interface {
	Name() string
	Chmod(os.FileMode) error
	WriteString(string) (int, error)
	Close() error
}

var (
	defaultEndpointFn      = DefaultEndpoint
	tokenPathForEndpointFn = tokenPathForEndpoint
	dialLocalFn            = dialLocal
	verifyServerPeerFn     = verifyServerPeer
	randReadFn             = rand.Read
	jsonMarshalFn          = json.Marshal
	readTokenBytesFn       = os.ReadFile
	createTempTokenFileFn  = func(dir, pattern string) (tokenTempFile, error) {
		return os.CreateTemp(dir, pattern)
	}
)

// Server listens on a user-private local IPC endpoint (Unix domain socket on
// Linux/macOS, per-user DACL named pipe on Windows) and authenticates every
// connection with both OS peer credentials and a per-session 256-bit token.
type Server struct {
	endpoint  string
	tokenPath string
	token     string
	listener  net.Listener
	handler   *Handler
	logFn     func(string)

	ctx       context.Context
	cancel    context.CancelFunc
	sem       chan struct{}
	wg        sync.WaitGroup
	closeOnce sync.Once
}

// Start creates and starts an authenticated local IPC server. If endpoint is
// empty, DefaultEndpoint() is used.
func Start(endpoint string, handler *Handler, logFn func(string)) (*Server, error) {
	if handler == nil || handler.Player == nil {
		return nil, errors.New("ipc: player handler is required")
	}
	if strings.TrimSpace(endpoint) == "" {
		var err error
		endpoint, err = defaultEndpointFn()
		if err != nil {
			return nil, err
		}
	}
	tokenPath, err := tokenPathForEndpointFn(endpoint)
	if err != nil {
		return nil, err
	}

	token, err := generateToken()
	if err != nil {
		return nil, fmt.Errorf("ipc: generate auth token: %w", err)
	}

	ln, err := listenLocal(endpoint)
	if err != nil {
		return nil, err
	}

	if err := writeTokenFile(tokenPath, token); err != nil {
		_ = ln.Close()
		cleanupEndpoint(endpoint)
		return nil, fmt.Errorf("ipc: write auth token: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background()) //nolint:gosec // G118: cancel is stored in s.cancel and called in Server.Close()
	s := &Server{
		endpoint:  endpoint,
		tokenPath: tokenPath,
		token:     token,
		listener:  ln,
		handler:   handler,
		logFn:     logFn,
		ctx:       ctx,
		cancel:    cancel,
		sem:       make(chan struct{}, maxConcurrentConns),
	}
	s.wg.Add(1)
	go s.acceptLoop()
	return s, nil
}

// Endpoint returns the listening Unix socket or Windows named pipe path.
func (s *Server) Endpoint() string {
	if s == nil {
		return ""
	}
	return s.endpoint
}

// Close stops accepting connections, waits for in-flight requests, and removes
// the socket and auth token file.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	var closeErr error
	s.closeOnce.Do(func() {
		s.cancel()
		closeErr = s.listener.Close()
		s.wg.Wait()
		_ = os.Remove(s.tokenPath)
		cleanupEndpoint(s.endpoint)
	})
	return closeErr
}

func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if s.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		select {
		case s.sem <- struct{}{}:
			s.wg.Add(1)
			go func(c net.Conn) {
				defer s.wg.Done()
				defer func() { <-s.sem }()
				s.serveConn(c)
			}(conn)
		default:
			_ = conn.Close()
		}
	}
}

func (s *Server) serveConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(ipcConnTimeout))

	if err := verifyServerPeerFn(conn); err != nil {
		s.writeResponse(conn, Response{OK: false, Error: "unauthorized peer"})
		return
	}

	line, err := readBoundedLine(bufio.NewReaderSize(conn, 8192), maxIPCMessageBytes)
	if err != nil && !errors.Is(err, io.EOF) {
		s.writeResponse(conn, Response{OK: false, Error: "failed to read request"})
		return
	}
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}

	var req Request
	if err := json.Unmarshal(trimmed, &req); err != nil {
		s.writeResponse(conn, Response{OK: false, Error: "malformed JSON request"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(s.token)) != 1 {
		s.writeResponse(conn, Response{OK: false, Error: "invalid auth token"})
		return
	}

	reqCtx, cancel := context.WithTimeout(s.ctx, ipcConnTimeout)
	defer cancel()

	result, err := s.handler.Handle(reqCtx, req.Method, req.Params)
	if err != nil {
		s.writeResponse(conn, Response{OK: false, Error: err.Error()})
		return
	}
	raw, err := jsonMarshalFn(result)
	if err != nil {
		s.writeResponse(conn, Response{OK: false, Error: "failed to encode result"})
		return
	}
	s.writeResponse(conn, Response{OK: true, Result: raw})
}

func (s *Server) writeResponse(conn net.Conn, resp Response) {
	raw, err := jsonMarshalFn(resp)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	_, _ = conn.Write(raw)
}

// Client sends authenticated control requests to a running vibez IPC Server.
type Client struct {
	Endpoint string
}

// NewClient creates a local IPC client targeting endpoint (or DefaultEndpoint when empty).
func NewClient(endpoint string) *Client {
	return &Client{Endpoint: strings.TrimSpace(endpoint)}
}

// Call executes method with params against the running vibez instance and
// unmarshals the JSON result into out (when non-nil).
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	endpoint := c.Endpoint
	if endpoint == "" {
		var err error
		endpoint, err = defaultEndpointFn()
		if err != nil {
			return err
		}
	}
	tokenPath, err := tokenPathForEndpointFn(endpoint)
	if err != nil {
		return err
	}
	token, err := readTokenFile(tokenPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ErrNotRunning
		}
		return fmt.Errorf("ipc: read auth token: %w", err)
	}

	conn, err := dialLocalFn(ctx, endpoint)
	if err != nil {
		return ErrNotRunning
	}
	defer func() { _ = conn.Close() }()

	deadline := time.Now().Add(ipcConnTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)

	var rawParams json.RawMessage
	if params != nil {
		b, err := jsonMarshalFn(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	rawReq, err := jsonMarshalFn(Request{
		Token:  token,
		Method: method,
		Params: rawParams,
	})
	if err != nil {
		return err
	}
	rawReq = append(rawReq, '\n')
	if _, err := conn.Write(rawReq); err != nil {
		return fmt.Errorf("ipc: write request: %w", err)
	}

	line, err := readBoundedLine(bufio.NewReaderSize(conn, 8192), maxIPCMessageBytes)
	if err != nil && (!errors.Is(err, io.EOF) || len(bytes.TrimSpace(line)) == 0) {
		return fmt.Errorf("ipc: read response: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
		return fmt.Errorf("ipc: decode response: %w", err)
	}
	if !resp.OK {
		if resp.Error == "" {
			return errors.New("ipc: request failed")
		}
		return errors.New(resp.Error)
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("ipc: decode result: %w", err)
		}
	}
	return nil
}

// GetState fetches current playback state from the running vibez instance.
func (c *Client) GetState(ctx context.Context) (*StateSnapshot, error) {
	var out StateSnapshot
	if err := c.Call(ctx, MethodGetState, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Search searches tracks/albums/artists/playlists via the running vibez instance.
func (c *Client) Search(ctx context.Context, params SearchParams) (*SearchResponse, error) {
	var out SearchResponse
	if err := c.Call(ctx, MethodSearch, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListPlaylists lists library playlists via the running vibez instance.
func (c *Client) ListPlaylists(ctx context.Context, params ListPlaylistsParams) (*ListPlaylistsResponse, error) {
	var out ListPlaylistsResponse
	if err := c.Call(ctx, MethodListPlaylists, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetPlaylistTracks lists tracks in a library or catalog playlist via the running vibez instance.
func (c *Client) GetPlaylistTracks(ctx context.Context, params PlaylistTracksParams) (*PlaylistTracksResponse, error) {
	var out PlaylistTracksResponse
	if err := c.Call(ctx, MethodGetPlaylistTracks, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PlayTracks replaces the queue and starts playback immediately.
func (c *Client) PlayTracks(ctx context.Context, params PlayTracksParams) (*ActionResult, error) {
	var out ActionResult
	if err := c.Call(ctx, MethodPlayTracks, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// QueueTracks appends tracks or inserts them next in the queue.
func (c *Client) QueueTracks(ctx context.Context, params QueueTracksParams) (*ActionResult, error) {
	var out ActionResult
	if err := c.Call(ctx, MethodQueueTracks, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Control performs a playback control action.
func (c *Client) Control(ctx context.Context, params ControlParams) (*ActionResult, error) {
	var out ActionResult
	if err := c.Call(ctx, MethodControl, params, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func generateToken() (string, error) {
	var buf [32]byte
	if _, err := randReadFn(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func writeTokenFile(path, token string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o700) //nolint:gosec // G302: owner-only runtime directory

	tmp, err := createTempTokenFileFn(dir, ".control-token-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.WriteString(token + "\n"); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func readTokenFile(path string) (string, error) {
	fi, err := os.Lstat(path) //nolint:gosec // G703: token path derived from user runtime directory or validated endpoint
	if err != nil {
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return "", errors.New("token path must be a regular non-symlink file")
	}
	if fi.Size() > 4096 {
		return "", errors.New("token file unexpectedly large")
	}
	raw, err := readTokenBytesFn(path) //nolint:gosec // G304,G703: validated regular token file
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(raw))
	if len(tok) < 32 {
		return "", errors.New("auth token is empty or malformed")
	}
	return tok, nil
}

func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var line []byte
	for {
		frag, isPrefix, err := r.ReadLine()
		if len(frag) > 0 {
			if len(line)+len(frag) > maxBytes {
				return nil, errors.New("message exceeds size limit")
			}
			line = append(line, frag...)
		}
		if err != nil {
			return line, err
		}
		if !isPrefix {
			return line, nil
		}
	}
}
