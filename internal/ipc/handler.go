package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/simone-vibes/vibez/internal/player"
	"github.com/simone-vibes/vibez/internal/provider"
)

const (
	defaultSearchLimit   = 10
	maxSearchLimit       = 50
	defaultPlaylistLimit = 50
	maxPlaylistLimit     = 200
	maxTrackIDsPerCall   = 200
	maxQueryRunes        = 200
	maxQueueStateItems   = 50
)

// Handler dispatches validated control IPC requests against a live Player and Provider.
type Handler struct {
	Player         player.Player
	Provider       provider.Provider
	OnQueueChanged func([]provider.Track)
}

// queueLoader is implemented by players that let a later queue change win over
// a slow lookup that began before it.
type queueLoader interface {
	LoadQueue(load func() ([]provider.Track, error), c provider.Container) error
}

// nextInserter is implemented by players that look tracks up by ID and can
// insert them after the current track in one step.
type nextInserter interface {
	InsertNext(ids []string) error
}

// Handle dispatches a single authenticated IPC request and returns a JSON-encodable result.
func (h *Handler) Handle(ctx context.Context, method string, rawParams json.RawMessage) (any, error) {
	if h == nil || h.Player == nil {
		return nil, errors.New("player is not ready")
	}

	switch method {
	case MethodGetState:
		return h.GetState(ctx)
	case MethodSearch:
		var p SearchParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		return h.Search(ctx, p)
	case MethodListPlaylists:
		var p ListPlaylistsParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		return h.ListPlaylists(ctx, p)
	case MethodGetPlaylistTracks:
		var p PlaylistTracksParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		return h.GetPlaylistTracks(ctx, p)
	case MethodPlayTracks:
		var p PlayTracksParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		return h.PlayTracks(ctx, p)
	case MethodQueueTracks:
		var p QueueTracksParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		return h.QueueTracks(ctx, p)
	case MethodControl:
		var p ControlParams
		if err := decodeParams(rawParams, &p); err != nil {
			return nil, err
		}
		return h.Control(ctx, p)
	default:
		return nil, fmt.Errorf("unknown method %q", provider.Clean(method))
	}
}

func decodeParams(raw json.RawMessage, dst any) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid params: %w", err)
	}
	return nil
}

// GetState returns the sanitized playback state and optional queue snapshot.
func (h *Handler) GetState(_ context.Context) (*StateSnapshot, error) {
	st, err := h.Player.GetState()
	if err != nil {
		return nil, err
	}
	if st == nil {
		st = &player.State{}
	}
	snap := &StateSnapshot{
		Playing:         st.Playing,
		Loading:         st.Loading,
		PositionSeconds: roundSeconds(st.Position),
		Volume:          clampUnit(st.Volume),
		BitrateKbps:     st.Bitrate,
		RepeatMode:      formatRepeatMode(st.RepeatMode),
		Shuffle:         st.ShuffleMode,
		QueueIndex:      -1,
	}
	if h.Provider != nil {
		snap.Provider = provider.Clean(h.Provider.Name())
	}
	if st.Track != nil {
		ti := toTrackInfo(*st.Track)
		snap.Track = &ti
		snap.DurationSeconds = ti.DurationSeconds
	}
	if qr, ok := h.Player.(QueueReader); ok {
		q := qr.Queue()
		snap.QueueLength = len(q)
		snap.QueueIndex = qr.QueueIndex()
		limit := min(len(q), maxQueueStateItems)
		if limit > 0 {
			snap.Queue = make([]TrackInfo, 0, limit)
			for i := range limit {
				snap.Queue = append(snap.Queue, toTrackInfo(q[i]))
			}
		}
	}
	return snap, nil
}

// Search queries the active music provider and returns bounded, sanitized results.
func (h *Handler) Search(ctx context.Context, params SearchParams) (*SearchResponse, error) {
	if h.Provider == nil {
		return nil, errors.New("provider is not ready")
	}
	query := strings.TrimSpace(provider.Clean(params.Query))
	if query == "" {
		return nil, errors.New("query is required")
	}
	if utf8.RuneCountInString(query) > maxQueryRunes {
		query = string([]rune(query)[:maxQueryRunes])
	}
	limit := clampLimit(params.Limit, defaultSearchLimit, maxSearchLimit)

	res, err := h.Provider.Search(ctx, query)
	if err != nil {
		return nil, err
	}
	out := &SearchResponse{
		Query:  query,
		Tracks: make([]TrackInfo, 0),
	}
	if res == nil {
		return out, nil
	}
	for i := 0; i < len(res.Tracks) && i < limit; i++ {
		out.Tracks = append(out.Tracks, toTrackInfo(res.Tracks[i]))
	}
	for i := 0; i < len(res.Albums) && i < limit; i++ {
		a := res.Albums[i]
		out.Albums = append(out.Albums, AlbumInfo{
			ID:          provider.Clean(a.ID),
			CatalogID:   provider.Clean(a.CatalogID),
			Title:       provider.Clean(a.Title),
			Artist:      provider.Clean(a.Artist),
			TrackCount:  a.TrackCount,
			ReleaseDate: provider.Clean(a.ReleaseDate),
		})
	}
	for i := 0; i < len(res.Artists) && i < limit; i++ {
		ar := res.Artists[i]
		out.Artists = append(out.Artists, ArtistInfo{
			ID:   provider.Clean(ar.ID),
			Name: provider.Clean(ar.Name),
		})
	}
	for i := 0; i < len(res.Playlists) && i < limit; i++ {
		pl := res.Playlists[i]
		out.Playlists = append(out.Playlists, toPlaylistInfo(pl))
	}
	for _, w := range res.Warnings {
		if cw := provider.Clean(w); cw != "" {
			out.Warnings = append(out.Warnings, cw)
		}
	}
	return out, nil
}

// ListPlaylists returns bounded, sanitized library playlists.
func (h *Handler) ListPlaylists(ctx context.Context, params ListPlaylistsParams) (*ListPlaylistsResponse, error) {
	if h.Provider == nil {
		return nil, errors.New("provider is not ready")
	}
	limit := clampLimit(params.Limit, defaultPlaylistLimit, maxPlaylistLimit)
	playlists, err := h.Provider.GetLibraryPlaylists(ctx)
	if err != nil {
		return nil, err
	}
	out := &ListPlaylistsResponse{
		Playlists: make([]PlaylistInfo, 0, min(len(playlists), limit)),
	}
	for i := 0; i < len(playlists) && i < limit; i++ {
		out.Playlists = append(out.Playlists, toPlaylistInfo(playlists[i]))
	}
	return out, nil
}

// GetPlaylistTracks returns bounded, sanitized tracks for a library or catalog playlist.
func (h *Handler) GetPlaylistTracks(ctx context.Context, params PlaylistTracksParams) (*PlaylistTracksResponse, error) {
	if h.Provider == nil {
		return nil, errors.New("provider is not ready")
	}
	id := strings.TrimSpace(provider.Clean(params.PlaylistID))
	if id == "" {
		return nil, errors.New("playlist_id is required")
	}
	limit := clampLimit(params.Limit, defaultPlaylistLimit, maxPlaylistLimit)

	var (
		tracks []provider.Track
		err    error
	)
	if params.Catalog || strings.HasPrefix(id, "pl.") {
		tracks, err = h.Provider.GetCatalogPlaylistTracks(ctx, id)
	} else {
		tracks, err = h.Provider.GetPlaylistTracks(ctx, id)
	}
	if err != nil {
		return nil, err
	}

	out := &PlaylistTracksResponse{
		PlaylistID: id,
		Tracks:     make([]TrackInfo, 0, min(len(tracks), limit)),
	}
	for i := 0; i < len(tracks) && i < limit; i++ {
		out.Tracks = append(out.Tracks, toTrackInfo(tracks[i]))
	}
	return out, nil
}

// PlayTracks replaces the queue and starts playback immediately.
func (h *Handler) PlayTracks(ctx context.Context, params PlayTracksParams) (*ActionResult, error) {
	if playlistID := strings.TrimSpace(provider.Clean(params.PlaylistID)); playlistID != "" {
		startIdx := max(0, params.StartIndex)
		if strings.HasPrefix(playlistID, "pl.") {
			if h.Provider == nil {
				return nil, errors.New("provider is not ready")
			}
			if err := h.playCatalogPlaylist(ctx, playlistID, startIdx); err != nil {
				return nil, err
			}
		} else if err := h.Player.SetPlaylist(playlistID, startIdx); err != nil {
			return nil, err
		}
		h.notifyQueueChanged()
		st, _ := h.GetState(ctx)
		return &ActionResult{
			Status:  "ok",
			Message: fmt.Sprintf("playing playlist %s from index %d", playlistID, startIdx),
			State:   st,
		}, nil
	}

	ids, err := sanitizeTrackIDs(params.TrackIDs)
	if err != nil {
		return nil, err
	}
	if err := h.Player.SetQueue(ids); err != nil {
		return nil, err
	}
	h.notifyQueueChanged()
	st, _ := h.GetState(ctx)
	return &ActionResult{
		Status:  "ok",
		Message: fmt.Sprintf("playing %d track(s)", len(ids)),
		State:   st,
	}, nil
}

// playCatalogPlaylist replaces the queue with a catalog playlist from startIdx.
func (h *Handler) playCatalogPlaylist(ctx context.Context, playlistID string, startIdx int) error {
	load := func() ([]provider.Track, error) {
		tracks, err := h.Provider.GetCatalogPlaylistTracks(ctx, playlistID)
		if err != nil {
			return nil, err
		}
		if len(tracks) == 0 {
			return nil, fmt.Errorf("catalog playlist %s has no tracks", playlistID)
		}
		if startIdx >= len(tracks) {
			return nil, fmt.Errorf("start_index %d out of range for playlist with %d track(s)", startIdx, len(tracks))
		}
		playable := make([]provider.Track, 0, len(tracks)-startIdx)
		for _, t := range tracks[startIdx:] {
			if trackPlaybackID(t) != "" {
				playable = append(playable, t)
			}
		}
		if len(playable) == 0 {
			return nil, fmt.Errorf("catalog playlist %s has no playable tracks", playlistID)
		}
		return playable, nil
	}
	if q, ok := h.Player.(queueLoader); ok {
		return q.LoadQueue(load, provider.Container{})
	}
	tracks, err := load()
	if err != nil {
		return err
	}
	ids := make([]string, len(tracks))
	for i, t := range tracks {
		ids[i] = trackPlaybackID(t)
	}
	return h.Player.SetQueue(ids)
}

// QueueTracks appends tracks to the queue or inserts them immediately next.
func (h *Handler) QueueTracks(ctx context.Context, params QueueTracksParams) (*ActionResult, error) {
	ids, err := sanitizeTrackIDs(params.TrackIDs)
	if err != nil {
		return nil, err
	}
	if params.PlayNext {
		if ni, ok := h.Player.(nextInserter); ok {
			if err := ni.InsertNext(ids); err != nil {
				return nil, err
			}
		} else if nq, ok := h.Player.(player.NextQueuer); ok {
			if err := nq.PlayNext(ids); err != nil {
				return nil, err
			}
		} else if qr, ok := h.Player.(QueueReader); ok {
			beforeLen := len(qr.Queue())
			curIdx := qr.QueueIndex()
			if err := h.Player.AppendQueue(ids); err != nil {
				return nil, err
			}
			added := len(qr.Queue()) - beforeLen
			if curIdx >= 0 && curIdx < beforeLen && added > 0 {
				target := curIdx + 1
				for i := range added {
					_ = h.Player.MoveInQueue(beforeLen+i, target+i)
				}
			}
		} else if err := h.Player.AppendQueue(ids); err != nil {
			return nil, err
		}
	} else if err := h.Player.AppendQueue(ids); err != nil {
		return nil, err
	}

	h.notifyQueueChanged()
	st, _ := h.GetState(ctx)
	verb := "queued"
	if params.PlayNext {
		verb = "queued next"
	}
	return &ActionResult{
		Status:  "ok",
		Message: fmt.Sprintf("%s %d track(s)", verb, len(ids)),
		State:   st,
	}, nil
}

// Control executes transport and playback-setting actions.
func (h *Handler) Control(ctx context.Context, params ControlParams) (*ActionResult, error) {
	action := strings.ToLower(strings.TrimSpace(provider.Clean(params.Action)))
	switch action {
	case "play":
		if err := h.Player.Play(); err != nil {
			return nil, err
		}
	case "pause":
		if err := h.Player.Pause(); err != nil {
			return nil, err
		}
	case "stop":
		if err := h.Player.Stop(); err != nil {
			return nil, err
		}
	case "next":
		if err := h.Player.Next(); err != nil {
			return nil, err
		}
	case "previous", "prev":
		if err := h.Player.Previous(); err != nil {
			return nil, err
		}
	case "seek":
		if params.PositionSeconds == nil {
			return nil, errors.New("position_seconds is required for seek")
		}
		sec := *params.PositionSeconds
		if math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 0 || sec > 86400 {
			return nil, errors.New("position_seconds must be between 0 and 86400")
		}
		if err := h.Player.Seek(time.Duration(sec * float64(time.Second))); err != nil {
			return nil, err
		}
	case "volume":
		if params.Volume == nil {
			return nil, errors.New("volume is required for volume action")
		}
		vol := *params.Volume
		if math.IsNaN(vol) || math.IsInf(vol, 0) || vol < 0 || vol > 1 {
			return nil, errors.New("volume must be between 0.0 and 1.0")
		}
		if err := h.Player.SetVolume(vol); err != nil {
			return nil, err
		}
	case "repeat":
		mode, err := parseRepeatMode(params.Repeat)
		if err != nil {
			return nil, err
		}
		if err := h.Player.SetRepeat(mode); err != nil {
			return nil, err
		}
	case "shuffle":
		if params.Shuffle == nil {
			return nil, errors.New("shuffle (boolean) is required for shuffle action")
		}
		if err := h.Player.SetShuffle(*params.Shuffle); err != nil {
			return nil, err
		}
	case "clear_queue":
		if err := h.Player.ClearQueue(); err != nil {
			return nil, err
		}
		h.notifyQueueChanged()
	default:
		return nil, fmt.Errorf("unsupported control action %q", action)
	}

	st, _ := h.GetState(ctx)
	return &ActionResult{
		Status:  "ok",
		Message: action,
		State:   st,
	}, nil
}

func (h *Handler) notifyQueueChanged() {
	if h.OnQueueChanged == nil {
		return
	}
	if qr, ok := h.Player.(QueueReader); ok {
		h.OnQueueChanged(qr.Queue())
	}
}

func sanitizeTrackIDs(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("track_ids must contain at least one track ID")
	}
	if len(raw) > maxTrackIDsPerCall {
		return nil, fmt.Errorf("track_ids exceeds maximum of %d items", maxTrackIDsPerCall)
	}
	ids := make([]string, 0, len(raw))
	for _, r := range raw {
		id := strings.TrimSpace(provider.Clean(r))
		if id == "" {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, errors.New("track_ids contains no valid IDs")
	}
	return ids, nil
}

func trackPlaybackID(t provider.Track) string {
	cleanID := provider.Clean(t.ID)
	cleanCatID := provider.Clean(t.CatalogID)
	// Match views.PlaybackID: library tracks (i.*) use their library ID directly.
	if !strings.HasPrefix(cleanID, "i.") && cleanCatID != "" {
		return cleanCatID
	}
	return cleanID
}

func toTrackInfo(t provider.Track) TrackInfo {
	cleanID := provider.Clean(t.ID)
	cleanCatID := provider.Clean(t.CatalogID)
	playID := trackPlaybackID(t)
	var genres []string
	for _, g := range t.Genres {
		if cg := provider.Clean(g); cg != "" {
			genres = append(genres, cg)
		}
	}
	return TrackInfo{
		ID:              cleanID,
		CatalogID:       cleanCatID,
		PlaybackID:      playID,
		Title:           provider.Clean(t.Title),
		Artist:          provider.Clean(t.Artist),
		Album:           provider.Clean(t.Album),
		DurationSeconds: roundSeconds(t.Duration),
		Genres:          genres,
		LocalFormat:     provider.Clean(t.LocalFormat),
	}
}

func toPlaylistInfo(pl provider.Playlist) PlaylistInfo {
	return PlaylistInfo{
		ID:         provider.Clean(pl.ID),
		Name:       provider.Clean(pl.Name),
		TrackCount: pl.TrackCount,
		ReadOnly:   pl.ReadOnly,
	}
}

func formatRepeatMode(mode int) string {
	switch mode {
	case player.RepeatModeOne:
		return "one"
	case player.RepeatModeAll:
		return "all"
	default:
		return "off"
	}
}

func parseRepeatMode(raw string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off", "none", "0":
		return player.RepeatModeOff, nil
	case "one", "1":
		return player.RepeatModeOne, nil
	case "all", "2":
		return player.RepeatModeAll, nil
	default:
		return 0, fmt.Errorf("invalid repeat mode %q (expected off, one, or all)", provider.Clean(raw))
	}
}

func clampLimit(val, def, maxVal int) int {
	if val <= 0 {
		return def
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func clampUnit(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return math.Round(v*1000) / 1000
}

func roundSeconds(d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return math.Round(d.Seconds()*10) / 10
}
