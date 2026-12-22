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
