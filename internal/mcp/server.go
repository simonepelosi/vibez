package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/simone-vibes/vibez/internal/ipc"
	"github.com/simone-vibes/vibez/internal/provider"
	"github.com/simone-vibes/vibez/internal/version"
)

const (
	defaultProtocolVersion = "2025-03-26"
	maxMCPMessageBytes     = 1 << 20 // 1 MiB cap per incoming stdio JSON-RPC line
)

var supportedProtocolVersions = []string{
	"2025-06-18",
	"2025-03-26",
	"2024-11-05",
}

// Backend executes vibez control operations on behalf of the MCP server.
// Both *ipc.Client and *ipc.Handler satisfy this interface.
type Backend interface {
	GetState(ctx context.Context) (*ipc.StateSnapshot, error)
	Search(ctx context.Context, params ipc.SearchParams) (*ipc.SearchResponse, error)
	ListPlaylists(ctx context.Context, params ipc.ListPlaylistsParams) (*ipc.ListPlaylistsResponse, error)
	GetPlaylistTracks(ctx context.Context, params ipc.PlaylistTracksParams) (*ipc.PlaylistTracksResponse, error)
	PlayTracks(ctx context.Context, params ipc.PlayTracksParams) (*ipc.ActionResult, error)
	QueueTracks(ctx context.Context, params ipc.QueueTracksParams) (*ipc.ActionResult, error)
	Control(ctx context.Context, params ipc.ControlParams) (*ipc.ActionResult, error)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type toolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

type toolDefinition struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	InputSchema json.RawMessage  `json:"inputSchema"`
	Annotations *toolAnnotations `json:"annotations,omitempty"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type callToolResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

// Server implements a Model Context Protocol (MCP) stdio JSON-RPC 2.0 server
// exposing vibez playback, search, library playlist, and queue controls.
type Server struct {
	backend Backend
	writeMu sync.Mutex
}

// NewServer constructs an MCP server backed by backend.
func NewServer(backend Backend) *Server {
	return &Server{backend: backend}
}

// Serve processes newline-delimited JSON-RPC 2.0 MCP requests from r and
// writes responses to w until EOF or ctx cancellation.
func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	if s == nil || s.backend == nil {
		return errors.New("mcp: backend is required")
	}
	br := bufio.NewReaderSize(r, 16*1024)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := readBoundedLine(br, maxMCPMessageBytes)
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			if resp := s.handleMessage(ctx, trimmed); resp != nil {
				if werr := s.writeResponse(w, resp); werr != nil {
					return werr
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			// Report oversized frame as JSON-RPC parse error and continue if readable.
			resp := &rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: err.Error()},
			}
			_ = s.writeResponse(w, resp)
			return err
		}
	}
}

func (s *Server) writeResponse(w io.Writer, resp *rpcResponse) error {
	raw, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = w.Write(raw)
	return err
}

func (s *Server) handleMessage(ctx context.Context, raw []byte) *rpcResponse {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: -32700, Message: "parse error: invalid JSON"},
		}
	}

	isNotification := len(req.ID) == 0 || string(bytes.TrimSpace(req.ID)) == "null"
	if req.Method == "" {
		if isNotification {
			return nil
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32600, Message: "invalid request: missing method"},
		}
	}

	// JSON-RPC notifications must never elicit a response.
	if strings.HasPrefix(req.Method, "notifications/") {
		return nil
	}
	if isNotification {
		return nil
	}

	switch req.Method {
	case "initialize":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  s.handleInitialize(req.Params),
		}
	case "ping":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}
	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": toolDefinitions(),
			},
		}
	case "tools/call":
		res, rpcErr := s.handleToolsCall(ctx, req.Params)
		if rpcErr != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   rpcErr,
			}
		}
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}
	default:
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", provider.Clean(req.Method))},
		}
	}
}

func (s *Server) handleInitialize(params json.RawMessage) map[string]any {
	var initReq struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &initReq)
	proto := defaultProtocolVersion
	if slices.Contains(supportedProtocolVersions, initReq.ProtocolVersion) {
		proto = initReq.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": proto,
		"capabilities": map[string]any{
			"tools": map[string]any{
				"listChanged": false,
			},
		},
		"serverInfo": map[string]string{
			"name":    "vibez",
			"version": version.Version,
		},
		"instructions": "Control a running vibez music player instance. Use vibez_search or vibez_list_playlists/vibez_get_playlist_tracks to find track playback_ids, then pass them to vibez_play_tracks or vibez_queue_tracks.",
	}
}

func (s *Server) handleToolsCall(ctx context.Context, rawParams json.RawMessage) (*callToolResult, *rpcError) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &call); err != nil || strings.TrimSpace(call.Name) == "" {
		return nil, &rpcError{Code: -32602, Message: "invalid params: tool name is required"}
	}

	var (
		res any
		err error
	)
	switch call.Name {
	case "vibez_get_state":
		res, err = s.backend.GetState(ctx)
	case "vibez_search":
		var p ipc.SearchParams
		if derr := decodeArgs(call.Arguments, &p); derr != nil {
			return toolError(derr), nil
		}
		res, err = s.backend.Search(ctx, p)
	case "vibez_list_playlists":
		var p ipc.ListPlaylistsParams
		if derr := decodeArgs(call.Arguments, &p); derr != nil {
			return toolError(derr), nil
		}
		res, err = s.backend.ListPlaylists(ctx, p)
	case "vibez_get_playlist_tracks":
		var p ipc.PlaylistTracksParams
		if derr := decodeArgs(call.Arguments, &p); derr != nil {
			return toolError(derr), nil
		}
		res, err = s.backend.GetPlaylistTracks(ctx, p)
	case "vibez_play_tracks":
		var p ipc.PlayTracksParams
		if derr := decodeArgs(call.Arguments, &p); derr != nil {
			return toolError(derr), nil
		}
		res, err = s.backend.PlayTracks(ctx, p)
	case "vibez_queue_tracks":
		var p ipc.QueueTracksParams
		if derr := decodeArgs(call.Arguments, &p); derr != nil {
			return toolError(derr), nil
		}
		res, err = s.backend.QueueTracks(ctx, p)
	case "vibez_control":
		var p ipc.ControlParams
		if derr := decodeArgs(call.Arguments, &p); derr != nil {
			return toolError(derr), nil
		}
		res, err = s.backend.Control(ctx, p)
	default:
		return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", provider.Clean(call.Name))}
	}

	if err != nil {
		return toolError(err), nil
	}
	formatted, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return toolError(err), nil
	}
	return &callToolResult{
		Content: []toolContent{{Type: "text", Text: string(formatted)}},
	}, nil
}

func decodeArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func toolError(err error) *callToolResult {
	msg := "error"
	if err != nil {
		msg = provider.Clean(err.Error())
	}
	return &callToolResult{
		Content: []toolContent{{Type: "text", Text: msg}},
		IsError: true,
	}
}

func toolDefinitions() []toolDefinition {
	readOnly := &toolAnnotations{ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: false}
	mutating := &toolAnnotations{ReadOnlyHint: false, DestructiveHint: false, IdempotentHint: false, OpenWorldHint: false}
	return []toolDefinition{
		{
			Name:        "vibez_get_state",
			Description: "Get current playback state from the running vibez player, including now-playing track, position, volume, repeat/shuffle mode, and queue summary.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
			Annotations: readOnly,
		},
		{
			Name:        "vibez_search",
			Description: "Search the active vibez music catalog (Apple Music, local library, or demo) for tracks, albums, artists, and playlists. Use each track's playback_id with vibez_play_tracks or vibez_queue_tracks.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Search query (artist, song title, album, genre, or mood)."},"limit":{"type":"integer","minimum":1,"maximum":50,"description":"Maximum results per category (default 10, max 50)."}},"required":["query"],"additionalProperties":false}`),
			Annotations: readOnly,
		},
		{
			Name:        "vibez_list_playlists",
			Description: "List playlists in the user's vibez library.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer","minimum":1,"maximum":200,"description":"Maximum playlists to return (default 50, max 200)."}},"additionalProperties":false}`),
			Annotations: readOnly,
		},
		{
			Name:        "vibez_get_playlist_tracks",
			Description: "Fetch tracks inside a library or catalog playlist so you can inspect or cherry-pick tracks to play or queue.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"playlist_id":{"type":"string","description":"Playlist ID from vibez_list_playlists or vibez_search."},"catalog":{"type":"boolean","description":"Set true for Apple Music catalog playlists (pl.* IDs are auto-detected)."},"limit":{"type":"integer","minimum":1,"maximum":200,"description":"Maximum tracks to return (default 50, max 200)."}},"required":["playlist_id"],"additionalProperties":false}`),
			Annotations: readOnly,
		},
		{
			Name:        "vibez_play_tracks",
			Description: "Replace the current vibez queue and start playing immediately, either from explicit track playback_ids or from a library (p.*) or catalog (pl.*) playlist_id.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"track_ids":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":200,"description":"Track playback_id values to play immediately."},"playlist_id":{"type":"string","description":"Library (p.*) or catalog (pl.*) playlist ID to start playing instead of track_ids."},"start_index":{"type":"integer","minimum":0,"description":"Zero-based track offset when starting a playlist_id."}},"additionalProperties":false}`),
			Annotations: mutating,
		},
		{
			Name:        "vibez_queue_tracks",
			Description: "Add tracks to the vibez queue without interrupting the current song (append to end or insert next).",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"track_ids":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":200,"description":"Track playback_id values to add to the queue."},"play_next":{"type":"boolean","description":"When true, insert right after the currently playing track."}},"required":["track_ids"],"additionalProperties":false}`),
			Annotations: mutating,
		},
		{
			Name:        "vibez_control",
			Description: "Control playback transport and player settings in the running vibez instance.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["play","pause","stop","next","previous","seek","volume","repeat","shuffle","clear_queue"],"description":"Control action to execute."},"position_seconds":{"type":"number","minimum":0,"maximum":86400,"description":"Target timestamp in seconds (required when action=seek)."},"volume":{"type":"number","minimum":0,"maximum":1,"description":"Volume level from 0.0 to 1.0 (required when action=volume)."},"repeat":{"type":"string","enum":["off","one","all"],"description":"Repeat mode (required when action=repeat)."},"shuffle":{"type":"boolean","description":"Enable or disable shuffle (required when action=shuffle)."}},"required":["action"],"additionalProperties":false}`),
			Annotations: mutating,
		},
	}
}

func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var line []byte
	for {
		frag, isPrefix, err := r.ReadLine()
		if len(frag) > 0 {
			if len(line)+len(frag) > maxBytes {
				return nil, errors.New("message exceeds maximum size")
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
