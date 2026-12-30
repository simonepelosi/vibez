package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/simone-vibes/vibez/internal/ipc"
	demoPlayer "github.com/simone-vibes/vibez/internal/player/demo"
	demoProvider "github.com/simone-vibes/vibez/internal/provider/demo"
)

func runSession(t *testing.T, backend Backend, lines ...string) []rpcResponse {
	t.Helper()
	input := strings.Join(lines, "\n") + "\n"
	var out bytes.Buffer
	srv := NewServer(backend)
	if err := srv.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var resps []rpcResponse
	for raw := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		var r rpcResponse
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatalf("decode MCP response %q: %v", raw, err)
		}
		resps = append(resps, r)
	}
	return resps
}

func TestServer_InitializeListAndToolCalls(t *testing.T) {
	plyr := demoPlayer.New()
	defer func() { _ = plyr.Close() }()
	handler := &ipc.Handler{
		Player:   plyr,
		Provider: demoProvider.Provider{},
	}

	resps := runSession(t, handler,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"test"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"vibez_get_state","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"vibez_search","arguments":{"query":"e","limit":2}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"vibez_list_playlists","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"vibez_control","arguments":{"action":"pause"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"vibez_control","arguments":{"action":"volume","volume":0.5}}}`,
	)

	// Notification must not produce a response: 8 requests -> 8 responses.
	if len(resps) != 8 {
		t.Fatalf("got %d responses, want 8", len(resps))
	}

	// Verify initialize negotiated 2025-06-18.
	initRaw, _ := json.Marshal(resps[0].Result)
	if !strings.Contains(string(initRaw), `"protocolVersion":"2025-06-18"`) {
		t.Errorf("initialize result = %s, want protocolVersion 2025-06-18", string(initRaw))
	}

	// Verify tools/list exposes all 7 tools.
	listRaw, _ := json.Marshal(resps[2].Result)
	for _, tool := range []string{
		"vibez_get_state",
		"vibez_search",
		"vibez_list_playlists",
		"vibez_get_playlist_tracks",
		"vibez_play_tracks",
		"vibez_queue_tracks",
		"vibez_control",
	} {
		if !strings.Contains(string(listRaw), `"`+tool+`"`) {
			t.Errorf("tools/list missing tool %q", tool)
		}
	}

	// Verify vibez_get_state succeeded without isError and decodes to a live StateSnapshot.
	stateRaw, _ := json.Marshal(resps[3].Result)
	var toolRes callToolResult
	if err := json.Unmarshal(stateRaw, &toolRes); err != nil {
		t.Fatalf("decode callToolResult: %v", err)
	}
	if toolRes.IsError || len(toolRes.Content) != 1 {
		t.Fatalf("unexpected vibez_get_state toolRes: %+v", toolRes)
	}
	var snap ipc.StateSnapshot
	if err := json.Unmarshal([]byte(toolRes.Content[0].Text), &snap); err != nil {
		t.Fatalf("decode StateSnapshot from tool output: %v", err)
	}
	if !snap.Playing || snap.Track == nil || snap.QueueLength == 0 {
		t.Errorf("vibez_get_state snapshot = %+v, want playing track with non-empty queue", snap)
	}

	// Verify pause actually paused demo player.
	st, err := plyr.GetState()
	if err != nil || st.Playing {
		t.Fatalf("expected demo player paused after vibez_control pause, got state=%+v err=%v", st, err)
	}
}

type failingBackend struct{ err error }

func (f failingBackend) GetState(context.Context) (*ipc.StateSnapshot, error) { return nil, f.err }
func (f failingBackend) Search(context.Context, ipc.SearchParams) (*ipc.SearchResponse, error) {
	return nil, f.err
}
func (f failingBackend) ListPlaylists(context.Context, ipc.ListPlaylistsParams) (*ipc.ListPlaylistsResponse, error) {
	return nil, f.err
}
func (f failingBackend) GetPlaylistTracks(context.Context, ipc.PlaylistTracksParams) (*ipc.PlaylistTracksResponse, error) {
	return nil, f.err
}
func (f failingBackend) PlayTracks(context.Context, ipc.PlayTracksParams) (*ipc.ActionResult, error) {
	return nil, f.err
}
func (f failingBackend) QueueTracks(context.Context, ipc.QueueTracksParams) (*ipc.ActionResult, error) {
	return nil, f.err
}
func (f failingBackend) Control(context.Context, ipc.ControlParams) (*ipc.ActionResult, error) {
	return nil, f.err
}

func TestServer_ErrorHandling(t *testing.T) {
	resps := runSession(t, failingBackend{err: ipc.ErrNotRunning},
		`not json`,
		`{"jsonrpc":"2.0","id":1,"method":"unknown/method"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"does_not_exist"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"vibez_get_state"}}`,
	)
	if len(resps) != 4 {
		t.Fatalf("got %d responses, want 4", len(resps))
	}
	if resps[0].Error == nil || resps[0].Error.Code != -32700 {
		t.Errorf("invalid JSON response = %+v, want -32700", resps[0])
	}
	if resps[1].Error == nil || resps[1].Error.Code != -32601 {
		t.Errorf("unknown method response = %+v, want -32601", resps[1])
	}
	if resps[2].Error == nil || resps[2].Error.Code != -32602 {
		t.Errorf("unknown tool response = %+v, want -32602", resps[2])
	}
	rawToolErr, _ := json.Marshal(resps[3].Result)
	if !strings.Contains(string(rawToolErr), `"isError":true`) || !strings.Contains(string(rawToolErr), "--mcp-ipc") {
		t.Errorf("tool execution error response = %s, want isError:true with --mcp-ipc hint", string(rawToolErr))
	}

	// Verify Serve rejects nil backend.
	if err := NewServer(nil).Serve(context.Background(), strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error when backend is nil")
	}
}

type stubBackend struct {
	stateFn          func(context.Context) (*ipc.StateSnapshot, error)
	playlistTracksFn func(context.Context, ipc.PlaylistTracksParams) (*ipc.PlaylistTracksResponse, error)
	playTracksFn     func(context.Context, ipc.PlayTracksParams) (*ipc.ActionResult, error)
	queueTracksFn    func(context.Context, ipc.QueueTracksParams) (*ipc.ActionResult, error)
}

func (s stubBackend) GetState(ctx context.Context) (*ipc.StateSnapshot, error) {
	if s.stateFn != nil {
		return s.stateFn(ctx)
	}
	return &ipc.StateSnapshot{}, nil
}

func (stubBackend) Search(_ context.Context, p ipc.SearchParams) (*ipc.SearchResponse, error) {
	return &ipc.SearchResponse{Query: p.Query}, nil
}

func (stubBackend) ListPlaylists(_ context.Context, _ ipc.ListPlaylistsParams) (*ipc.ListPlaylistsResponse, error) {
	return &ipc.ListPlaylistsResponse{}, nil
}

func (s stubBackend) GetPlaylistTracks(ctx context.Context, p ipc.PlaylistTracksParams) (*ipc.PlaylistTracksResponse, error) {
	if s.playlistTracksFn != nil {
		return s.playlistTracksFn(ctx, p)
	}
	return &ipc.PlaylistTracksResponse{PlaylistID: p.PlaylistID}, nil
}

func (s stubBackend) PlayTracks(ctx context.Context, p ipc.PlayTracksParams) (*ipc.ActionResult, error) {
	if s.playTracksFn != nil {
		return s.playTracksFn(ctx, p)
	}
	return &ipc.ActionResult{Status: "ok"}, nil
}

func (s stubBackend) QueueTracks(ctx context.Context, p ipc.QueueTracksParams) (*ipc.ActionResult, error) {
	if s.queueTracksFn != nil {
		return s.queueTracksFn(ctx, p)
	}
	return &ipc.ActionResult{Status: "ok"}, nil
}

func (stubBackend) Control(_ context.Context, _ ipc.ControlParams) (*ipc.ActionResult, error) {
	return &ipc.ActionResult{Status: "ok"}, nil
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func decodeToolResult(t *testing.T, resp rpcResponse) callToolResult {
	t.Helper()
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var res callToolResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatalf("unmarshal callToolResult: %v", err)
	}
	return res
}

func TestServer_AllToolBranchesAndArgDecoding(t *testing.T) {
	var (
		gotPlaylistID string
		gotPlayIDs    []string
		gotQueueIDs   []string
		gotPlayNext   bool
	)
	backend := stubBackend{
		playlistTracksFn: func(_ context.Context, p ipc.PlaylistTracksParams) (*ipc.PlaylistTracksResponse, error) {
			gotPlaylistID = p.PlaylistID
			return &ipc.PlaylistTracksResponse{PlaylistID: p.PlaylistID}, nil
		},
		playTracksFn: func(_ context.Context, p ipc.PlayTracksParams) (*ipc.ActionResult, error) {
			gotPlayIDs = p.TrackIDs
			return &ipc.ActionResult{Status: "playing"}, nil
		},
		queueTracksFn: func(_ context.Context, p ipc.QueueTracksParams) (*ipc.ActionResult, error) {
			gotQueueIDs = p.TrackIDs
			gotPlayNext = p.PlayNext
			return &ipc.ActionResult{Status: "queued"}, nil
		},
	}

	resps := runSession(t, backend,
		// Unsupported protocol version falls back to defaultProtocolVersion.
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`,
		// Invalid params and blank tool name -> -32602.
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":"not-an-object"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"   "}}`,
		// Omitted and null arguments exercise decodeArgs empty/null branch.
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"vibez_list_playlists"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"vibez_list_playlists","arguments":null}}`,
		// Success paths for playlist tracks, play tracks, and queue tracks.
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"vibez_get_playlist_tracks","arguments":{"playlist_id":"p.123","limit":10}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"vibez_play_tracks","arguments":{"track_ids":["t1","t2"]}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"vibez_queue_tracks","arguments":{"track_ids":["t3"],"play_next":true}}}`,
		// Invalid arguments JSON for every tool that calls decodeArgs.
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"vibez_search","arguments":"bad"}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"vibez_list_playlists","arguments":"bad"}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"vibez_get_playlist_tracks","arguments":"bad"}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"vibez_play_tracks","arguments":"bad"}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"vibez_queue_tracks","arguments":"bad"}}`,
		`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"vibez_control","arguments":"bad"}}`,
	)

	if len(resps) != 14 {
		t.Fatalf("got %d responses, want 14", len(resps))
	}
	initRaw, err := json.Marshal(resps[0].Result)
	if err != nil {
		t.Fatalf("marshal initialize result: %v", err)
	}
	if !strings.Contains(string(initRaw), `"`+defaultProtocolVersion+`"`) {
		t.Errorf("initialize fallback = %s, want %s", initRaw, defaultProtocolVersion)
	}
	for _, idx := range []int{1, 2} {
		if resps[idx].Error == nil || resps[idx].Error.Code != -32602 {
			t.Errorf("resp[%d] = %+v, want -32602", idx, resps[idx])
		}
	}
	for _, idx := range []int{3, 4, 5, 6, 7} {
		if resps[idx].Error != nil {
			t.Errorf("resp[%d] unexpected RPC error: %+v", idx, resps[idx].Error)
		}
		if res := decodeToolResult(t, resps[idx]); res.IsError {
			t.Errorf("resp[%d] unexpected tool error: %+v", idx, res)
		}
	}
	if gotPlaylistID != "p.123" {
		t.Errorf("playlist_id = %q, want p.123", gotPlaylistID)
	}
	if len(gotPlayIDs) != 2 || gotPlayIDs[0] != "t1" || gotPlayIDs[1] != "t2" {
		t.Errorf("play track_ids = %v, want [t1 t2]", gotPlayIDs)
	}
	if len(gotQueueIDs) != 1 || gotQueueIDs[0] != "t3" || !gotPlayNext {
		t.Errorf("queue args = ids:%v play_next:%v, want [t3] true", gotQueueIDs, gotPlayNext)
	}
	for idx := 8; idx < 14; idx++ {
		res := decodeToolResult(t, resps[idx])
		if !res.IsError || len(res.Content) != 1 || !strings.Contains(res.Content[0].Text, "invalid arguments") {
			t.Errorf("resp[%d] = %+v, want invalid arguments toolError", idx, res)
		}
	}

	// Verify tool result JSON marshaling failure is converted to a toolError.
	nanBackend := stubBackend{
		stateFn: func(context.Context) (*ipc.StateSnapshot, error) {
			return &ipc.StateSnapshot{PositionSeconds: math.NaN()}, nil
		},
	}
	nanResps := runSession(t, nanBackend,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"vibez_get_state"}}`,
	)
	if len(nanResps) != 1 {
		t.Fatalf("got %d responses, want 1", len(nanResps))
	}
	if res := decodeToolResult(t, nanResps[0]); !res.IsError {
		t.Fatalf("expected IsError on NaN marshal failure, got %+v", res)
	}

	// Verify toolError(nil) uses the default message.
	nilErrRes := toolError(nil)
	if !nilErrRes.IsError || len(nilErrRes.Content) != 1 || nilErrRes.Content[0].Text != "error" {
		t.Errorf("toolError(nil) = %+v, want IsError with text 'error'", nilErrRes)
	}
}

func TestServer_NotificationsAndMissingMethod(t *testing.T) {
	resps := runSession(t, stubBackend{},
		"",
		"   ",
		`{"jsonrpc":"2.0"}`,
		`{"jsonrpc":"2.0","id":null}`,
		`{"jsonrpc":"2.0","method":"ping"}`,
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":10}`,
	)
	if len(resps) != 1 {
		t.Fatalf("got %d responses, want 1: %+v", len(resps), resps)
	}
	if resps[0].Error == nil || resps[0].Error.Code != -32600 {
		t.Fatalf("missing method response = %+v, want -32600", resps[0])
	}
}

func TestServer_ServeEdgeCases(t *testing.T) {
	srv := NewServer(stubBackend{})

	// Nil receiver is rejected.
	var nilSrv *Server
	if err := nilSrv.Serve(t.Context(), strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("expected error for nil Server receiver")
	}

	// Canceled context exits immediately with ctx.Err().
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := srv.Serve(ctx, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Serve(canceled) = %v, want context.Canceled", err)
	}

	// Write failure propagates out of Serve.
	writeErr := errors.New("broken pipe")
	if err := srv.Serve(t.Context(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), errWriter{err: writeErr}); !errors.Is(err, writeErr) {
		t.Fatalf("Serve(errWriter) = %v, want %v", err, writeErr)
	}

	// writeResponse returns marshal errors for unmarshalable results.
	if err := srv.writeResponse(&bytes.Buffer{}, &rpcResponse{
		JSONRPC: "2.0",
		ID:      json.RawMessage("1"),
		Result:  make(chan int),
	}); err == nil {
		t.Fatal("expected json.Marshal error from writeResponse")
	}

	// Valid line larger than the 16 KiB bufio buffer spans multiple ReadLine chunks.
	longLine := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + strings.Repeat(" ", 20*1024)
	longResps := runSession(t, stubBackend{}, longLine)
	if len(longResps) != 1 || longResps[0].Error != nil {
		t.Fatalf("long valid line responses = %+v, want 1 clean response", longResps)
	}

	// Oversized line (> maxMCPMessageBytes) writes a -32700 parse error and returns error.
	var oversizeOut bytes.Buffer
	oversize := strings.Repeat("a", maxMCPMessageBytes+1) + "\n"
	err := srv.Serve(t.Context(), strings.NewReader(oversize), &oversizeOut)
	if err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("Serve(oversize) err = %v, want size limit error", err)
	}
	var oversizeResp rpcResponse
	if uerr := json.Unmarshal(bytes.TrimSpace(oversizeOut.Bytes()), &oversizeResp); uerr != nil {
		t.Fatalf("unmarshal oversize response %q: %v", oversizeOut.String(), uerr)
	}
	if oversizeResp.Error == nil || oversizeResp.Error.Code != -32700 {
		t.Fatalf("oversize response = %+v, want -32700", oversizeResp)
	}

	// Non-EOF reader error writes -32700 error response and returns reader error.
	readErr := errors.New("stdin read failure")
	var readErrOut bytes.Buffer
	if err := srv.Serve(t.Context(), errReader{err: readErr}, &readErrOut); !errors.Is(err, readErr) {
		t.Fatalf("Serve(errReader) = %v, want %v", err, readErr)
	}
	var readErrResp rpcResponse
	if uerr := json.Unmarshal(bytes.TrimSpace(readErrOut.Bytes()), &readErrResp); uerr != nil {
		t.Fatalf("unmarshal readErr response %q: %v", readErrOut.String(), uerr)
	}
	if readErrResp.Error == nil || readErrResp.Error.Code != -32700 {
		t.Fatalf("readErr response = %+v, want -32700", readErrResp)
	}
}
