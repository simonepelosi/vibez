package lastfm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGetSimilarTracks_PublicUnsignedAndSanitized(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		if r.Method != http.MethodGet {
			t.Errorf("method = %s, want GET", r.Method)
		}
		if r.URL.Query().Get("sk") != "" || r.URL.Query().Get("api_sig") != "" {
			t.Errorf("public similarity request must not include sk or api_sig: %s", gotQuery)
		}
		if r.URL.Query().Get("method") != "track.getSimilar" {
			t.Errorf("method param = %q, want track.getSimilar", r.URL.Query().Get("method"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"similartracks": {
				"track": [
					{"name": "Reckoner\u001b[31m", "match": 0.87, "artist": {"name": "Radiohead"}},
					{"name": "Jigsaw Falling Into Place", "match": "0.62", "artist": {"name": "Radiohead"}},
					{"name": "OutOfRange", "match": 1.75, "artist": {"name": "Clamped"}},
					{"name": "", "match": 0.5, "artist": {"name": "EmptyTitle"}}
				]
			}
		}`))
	}))
	defer srv.Close()

	c := NewClient("pub-key-123", "", "")
	c.baseURL = srv.URL

	tracks, err := c.GetSimilarTracks(context.Background(), "Thom Yorke", "Hearing Damage", 10)
	if err != nil {
		t.Fatalf("GetSimilarTracks: %v", err)
	}
	if !strings.Contains(gotQuery, "api_key=pub-key-123") || !strings.Contains(gotQuery, "autocorrect=1") {
		t.Fatalf("unexpected query: %s", gotQuery)
	}
	if len(tracks) != 3 {
		t.Fatalf("got %d tracks, want 3: %+v", len(tracks), tracks)
	}
	if tracks[0].Title != "Reckoner" || tracks[0].Artist != "Radiohead" || tracks[0].Match != 0.87 {
		t.Errorf("track[0] = %+v", tracks[0])
	}
	if tracks[1].Match != 0.62 {
		t.Errorf("track[1].Match = %v, want 0.62 (string float)", tracks[1].Match)
	}
	if tracks[2].Match != 1.0 {
		t.Errorf("track[2].Match = %v, want clamped 1.0", tracks[2].Match)
	}
}

func TestGetSimilarArtists(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("method") != "artist.getSimilar" {
			t.Errorf("method = %q, want artist.getSimilar", r.URL.Query().Get("method"))
		}
		_, _ = w.Write([]byte(`{
			"similarartists": {
				"artist": [
					{"name": "Justice", "match": "0.91"},
					{"name": "Air", "match": "0.74"}
				]
			}
		}`))
	}))
	defer srv.Close()

	c := NewClient("pub-key", "", "")
	c.baseURL = srv.URL

	artists, err := c.GetSimilarArtists(context.Background(), "Daft Punk", 10)
	if err != nil {
		t.Fatalf("GetSimilarArtists: %v", err)
	}
	if len(artists) != 2 || artists[0].Name != "Justice" || artists[0].Match != 0.91 {
		t.Fatalf("unexpected artists: %+v", artists)
	}
}

func TestGetTrackTopTags_FallbackToArtistAndFilterNoisy(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := r.URL.Query().Get("method")
		methods = append(methods, m)
		switch m {
		case "track.getTopTags":
			// Only noisy tags -> should trigger artist.getTopTags fallback.
			_, _ = w.Write([]byte(`{"toptags":{"tag":[{"name":"seen live"},{"name":"favorites"}]}}`))
		case "artist.getTopTags":
			_, _ = w.Write([]byte(`{"toptags":{"tag":[{"name":"seen live"},{"name":"shoegaze"},{"name":"dream pop"},{"name":"Shoegaze"}]}}`))
		}
	}))
	defer srv.Close()

	c := NewClient("pub-key", "", "")
	c.baseURL = srv.URL

	tags, err := c.GetTrackTopTags(context.Background(), "Slowdive", "Alison", 5)
	if err != nil {
		t.Fatalf("GetTrackTopTags: %v", err)
	}
	if len(methods) != 2 || methods[0] != "track.getTopTags" || methods[1] != "artist.getTopTags" {
		t.Fatalf("methods = %v, want [track.getTopTags artist.getTopTags]", methods)
	}
	if len(tags) != 2 || tags[0] != "shoegaze" || tags[1] != "dream pop" {
		t.Fatalf("tags = %v, want [shoegaze, dream pop]", tags)
	}
}

func TestGetTagTopTracks_AndMissingKey(t *testing.T) {
	empty := NewClient("", "", "")
	if _, err := empty.GetTagTopTracks(context.Background(), "shoegaze", 5); err == nil {
		t.Fatal("expected error when api key is empty")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("method") != "tag.getTopTracks" || r.URL.Query().Get("tag") != "shoegaze" {
			t.Errorf("unexpected request: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{
			"tracks": {
				"track": [
					{"name": "When You Sleep", "artist": {"name": "My Bloody Valentine"}}
				]
			}
		}`))
	}))
	defer srv.Close()

	c := NewClient("pub-key", "", "")
	c.baseURL = srv.URL

	tracks, err := c.GetTagTopTracks(context.Background(), "shoegaze", 5)
	if err != nil {
		t.Fatalf("GetTagTopTracks: %v", err)
	}
	if len(tracks) != 1 || tracks[0].Artist != "My Bloody Valentine" || tracks[0].Title != "When You Sleep" {
		t.Fatalf("unexpected tracks: %+v", tracks)
	}
}

func TestFlexFloatAndClamping(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want float64
	}{
		{"empty", "   ", 0},
		{"null", "null", 0},
		{"bad string json", `"unterminated`, 0},
		{"non-numeric string", `"not-a-float"`, 0},
		{"nan string", `"NaN"`, 0},
		{"inf string", `"Inf"`, 0},
		{"negative string", `"-0.5"`, 0},
		{"valid string", `"0.42"`, 0.42},
		{"gt1 string", `"2.5"`, 1},
		{"non-number json", `true`, 0},
		{"negative number", `-0.25`, 0},
		{"valid number", `0.75`, 0.75},
		{"gt1 number", `1.5`, 1},
	}
	for _, tc := range cases {
		var f flexFloat
		if err := f.UnmarshalJSON([]byte(tc.raw)); err != nil {
			t.Errorf("%s: unexpected error: %v", tc.name, err)
		}
		if float64(f) != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, float64(f), tc.want)
		}
	}

	if got := clampSimilarLimit(0, 25, 50); got != 25 {
		t.Errorf("clampSimilarLimit(0) = %d, want 25", got)
	}
	if got := clampSimilarLimit(100, 25, 50); got != 50 {
		t.Errorf("clampSimilarLimit(100) = %d, want 50", got)
	}
	if got := clampSimilarLimit(12, 25, 50); got != 12 {
		t.Errorf("clampSimilarLimit(12) = %d, want 12", got)
	}
}

func TestSimilarEndpoints_EdgeCasesAndErrors(t *testing.T) {
	c := NewClient("pub-key", "", "")

	// Blank inputs short-circuit without network calls.
	if tracks, err := c.GetSimilarTracks(t.Context(), " ", "Song", 5); err != nil || tracks != nil {
		t.Fatalf("GetSimilarTracks blank artist = (%v, %v), want (nil, nil)", tracks, err)
	}
	if artists, err := c.GetSimilarArtists(t.Context(), "  ", 5); err != nil || artists != nil {
		t.Fatalf("GetSimilarArtists blank = (%v, %v), want (nil, nil)", artists, err)
	}
	if tags, err := c.GetTrackTopTags(t.Context(), "  ", "Song", 5); err != nil || tags != nil {
		t.Fatalf("GetTrackTopTags blank artist = (%v, %v), want (nil, nil)", tags, err)
	}
	if tracks, err := c.GetTagTopTracks(t.Context(), "  ", 5); err != nil || tracks != nil {
		t.Fatalf("GetTagTopTracks blank = (%v, %v), want (nil, nil)", tracks, err)
	}

	// Missing API key errors for GetSimilarTracks and GetSimilarArtists.
	empty := NewClient("", "", "")
	if _, err := empty.GetSimilarTracks(t.Context(), "Artist", "Track", 5); err == nil {
		t.Error("GetSimilarTracks should fail without API key")
	}
	if _, err := empty.GetSimilarArtists(t.Context(), "Artist", 5); err == nil {
		t.Error("GetSimilarArtists should fail without API key")
	}

	// Invalid JSON responses for all endpoints.
	badJSONSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not-json"))
	}))
	defer badJSONSrv.Close()
	c.baseURL = badJSONSrv.URL

	if _, err := c.GetSimilarTracks(t.Context(), "A", "T", 0); err == nil {
		t.Error("expected parse error for GetSimilarTracks")
	}
	if _, err := c.GetSimilarArtists(t.Context(), "A", 99); err == nil {
		t.Error("expected parse error for GetSimilarArtists")
	}
	if _, err := c.GetTagTopTracks(t.Context(), "rock", 5); err == nil {
		t.Error("expected parse error for GetTagTopTracks")
	}
	if tags := parseTopTags([]byte("not-json"), 5); tags != nil {
		t.Errorf("parseTopTags invalid JSON = %v, want nil", tags)
	}
}

func TestSimilarEndpoints_SkipEmptyAndTopTagsPaths(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("method") {
		case "artist.getSimilar":
			_, _ = w.Write([]byte(`{"similarartists":{"artist":[{"name":""},{"name":"Valid"}]}}`))
		case "tag.getTopTracks":
			_, _ = w.Write([]byte(`{"tracks":{"track":[{"name":"","artist":{"name":"A"}},{"name":"T","artist":{"name":"A"}}]}}`))
		case "track.getTopTags":
			switch r.URL.Query().Get("track") {
			case "many":
				_, _ = w.Write([]byte(`{"toptags":{"tag":[{"name":"ambient"},{"name":"drone"},{"name":"electronic"}]}}`))
			case "fail-then-ok", "fail-both":
				w.WriteHeader(http.StatusInternalServerError)
			}
		case "artist.getTopTags":
			switch r.URL.Query().Get("artist") {
			case "fail-both", "artist-only-fail":
				w.WriteHeader(http.StatusBadGateway)
			default:
				_, _ = w.Write([]byte(`{"toptags":{"tag":[{"name":"post-rock"}]}}`))
			}
		}
	}))
	defer srv.Close()

	c := NewClient("pub-key", "", "")
	c.baseURL = srv.URL

	artists, err := c.GetSimilarArtists(t.Context(), "Artist", 5)
	if err != nil || len(artists) != 1 || artists[0].Name != "Valid" {
		t.Fatalf("GetSimilarArtists = (%+v, %v), want [Valid]", artists, err)
	}

	tracks, err := c.GetTagTopTracks(t.Context(), "rock", 5)
	if err != nil || len(tracks) != 1 || tracks[0].Title != "T" {
		t.Fatalf("GetTagTopTracks = (%+v, %v), want [T]", tracks, err)
	}

	// Limit truncation in parseTopTags.
	tags, err := c.GetTrackTopTags(t.Context(), "Artist", "many", 2)
	if err != nil || len(tags) != 2 || tags[0] != "ambient" || tags[1] != "drone" {
		t.Fatalf("GetTrackTopTags limit = (%v, %v), want [ambient drone]", tags, err)
	}

	// track.getTopTags error falls back to artist.getTopTags.
	tags, err = c.GetTrackTopTags(t.Context(), "Artist", "fail-then-ok", 5)
	if err != nil || len(tags) != 1 || tags[0] != "post-rock" {
		t.Fatalf("GetTrackTopTags fallback = (%v, %v), want [post-rock]", tags, err)
	}

	// Both track.getTopTags (500) and artist.getTopTags (502) fail -> returns track error (500).
	_, err = c.GetTrackTopTags(t.Context(), "fail-both", "fail-both", 5)
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("GetTrackTopTags both fail err = %v, want HTTP 500", err)
	}

	// Empty track skips track.getTopTags; artist.getTopTags fails -> returns artist error (502).
	_, err = c.GetTrackTopTags(t.Context(), "artist-only-fail", "", 5)
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("GetTrackTopTags artist-only fail err = %v, want HTTP 502", err)
	}
}
