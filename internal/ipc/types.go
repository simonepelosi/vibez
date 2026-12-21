package ipc

import (
	"encoding/json"
	"errors"

	"github.com/simone-vibes/vibez/internal/provider"
)

const (
	// MethodGetState returns current playback status, active track, and queue summary.
	MethodGetState = "get_state"
	// MethodSearch searches the active catalog or local library.
	MethodSearch = "search"
	// MethodListPlaylists lists library playlists.
	MethodListPlaylists = "list_playlists"
	// MethodGetPlaylistTracks returns tracks inside a library or catalog playlist.
	MethodGetPlaylistTracks = "get_playlist_tracks"
	// MethodPlayTracks replaces the queue and starts playback immediately.
	MethodPlayTracks = "play_tracks"
	// MethodQueueTracks appends tracks to the queue or inserts them next.
	MethodQueueTracks = "queue_tracks"
	// MethodControl controls playback (play, pause, stop, next, previous, seek, volume, repeat, shuffle, clear_queue).
	MethodControl = "control"
)

// ErrNotRunning indicates that no running vibez instance with MCP IPC enabled
// could be reached at the configured control socket/pipe.
var ErrNotRunning = errors.New("vibez is not running with MCP IPC enabled (start vibez with --mcp-ipc or set \"mcp_ipc\": true in config.json)")

// QueueReader is optionally implemented by Player backends that expose their
// live queue and current index (e.g. browserless.Player and demo.Player).
type QueueReader interface {
	Queue() []provider.Track
	QueueIndex() int
}

// Request is a single line-delimited JSON RPC frame from client to server.
type Request struct {
	Token  string          `json:"token"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Response is a single line-delimited JSON RPC frame from server to client.
type Response struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// TrackInfo is a sanitized, agent-friendly representation of a provider.Track.
type TrackInfo struct {
	ID              string   `json:"id"`
	CatalogID       string   `json:"catalog_id,omitempty"`
	PlaybackID      string   `json:"playback_id"`
	Title           string   `json:"title"`
	Artist          string   `json:"artist"`
	Album           string   `json:"album,omitempty"`
	DurationSeconds float64  `json:"duration_seconds,omitempty"`
	Genres          []string `json:"genres,omitempty"`
	LocalFormat     string   `json:"local_format,omitempty"`
}

// AlbumInfo is a sanitized representation of a provider.Album.
type AlbumInfo struct {
	ID          string `json:"id"`
	CatalogID   string `json:"catalog_id,omitempty"`
	Title       string `json:"title"`
	Artist      string `json:"artist"`
	TrackCount  int    `json:"track_count,omitempty"`
	ReleaseDate string `json:"release_date,omitempty"`
}

// ArtistInfo is a sanitized representation of a provider.Artist.
type ArtistInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// PlaylistInfo is a sanitized representation of a provider.Playlist.
type PlaylistInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	TrackCount int    `json:"track_count,omitempty"`
	ReadOnly   bool   `json:"read_only,omitempty"`
}

// StateSnapshot is returned by MethodGetState.
type StateSnapshot struct {
	Provider        string      `json:"provider,omitempty"`
	Playing         bool        `json:"playing"`
	Loading         bool        `json:"loading,omitempty"`
	PositionSeconds float64     `json:"position_seconds"`
	DurationSeconds float64     `json:"duration_seconds,omitempty"`
	Volume          float64     `json:"volume"`
	BitrateKbps     int         `json:"bitrate_kbps,omitempty"`
	RepeatMode      string      `json:"repeat_mode"`
	Shuffle         bool        `json:"shuffle"`
	Track           *TrackInfo  `json:"track,omitempty"`
	QueueLength     int         `json:"queue_length"`
	QueueIndex      int         `json:"queue_index"`
	Queue           []TrackInfo `json:"queue,omitempty"`
}

// SearchParams configures MethodSearch.
type SearchParams struct {
	Query string `json:"query"`
	Limit int    `json:"limit,omitempty"`
}

// SearchResponse is returned by MethodSearch.
type SearchResponse struct {
	Query     string         `json:"query"`
	Tracks    []TrackInfo    `json:"tracks"`
	Albums    []AlbumInfo    `json:"albums,omitempty"`
	Artists   []ArtistInfo   `json:"artists,omitempty"`
	Playlists []PlaylistInfo `json:"playlists,omitempty"`
	Warnings  []string       `json:"warnings,omitempty"`
}

// ListPlaylistsParams configures MethodListPlaylists.
type ListPlaylistsParams struct {
	Limit int `json:"limit,omitempty"`
}

// ListPlaylistsResponse is returned by MethodListPlaylists.
type ListPlaylistsResponse struct {
	Playlists []PlaylistInfo `json:"playlists"`
}

// PlaylistTracksParams configures MethodGetPlaylistTracks.
type PlaylistTracksParams struct {
	PlaylistID string `json:"playlist_id"`
	Catalog    bool   `json:"catalog,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// PlaylistTracksResponse is returned by MethodGetPlaylistTracks.
type PlaylistTracksResponse struct {
	PlaylistID string      `json:"playlist_id"`
	Tracks     []TrackInfo `json:"tracks"`
}

// PlayTracksParams configures MethodPlayTracks.
type PlayTracksParams struct {
	TrackIDs   []string `json:"track_ids,omitempty"`
	PlaylistID string   `json:"playlist_id,omitempty"`
	StartIndex int      `json:"start_index,omitempty"`
}

// QueueTracksParams configures MethodQueueTracks.
type QueueTracksParams struct {
	TrackIDs []string `json:"track_ids"`
	PlayNext bool     `json:"play_next,omitempty"`
}

// ControlParams configures MethodControl.
type ControlParams struct {
	Action          string   `json:"action"`
	PositionSeconds *float64 `json:"position_seconds,omitempty"`
	Volume          *float64 `json:"volume,omitempty"`
	Repeat          string   `json:"repeat,omitempty"`
	Shuffle         *bool    `json:"shuffle,omitempty"`
}

// ActionResult is returned by mutating methods (play_tracks, queue_tracks, control).
type ActionResult struct {
	Status  string         `json:"status"`
	Message string         `json:"message,omitempty"`
	State   *StateSnapshot `json:"state,omitempty"`
}
