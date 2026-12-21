package mcp

import (
	"bytes"
	"context"
	"encoding/json"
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
