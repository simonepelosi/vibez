package apple_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGetSimilarArtistsForSong_CatalogAndLibrary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/me/library/songs/i.LIB42":
			_, _ = w.Write([]byte(`{
				"data": [{
					"id": "i.LIB42",
					"attributes": {"playParams": {"id": "i.LIB42", "catalogId": "cat100", "kind": "song"}}
				}]
			}`))
		case r.URL.Path == "/catalog/us/songs/cat100" && r.URL.Query().Get("include") == "artists":
			_, _ = w.Write([]byte(`{
				"data": [{
					"id": "cat100",
					"relationships": {"artists": {"data": [{"id": "art55", "attributes": {"name": "Daft Punk"}}]}}
				}]
			}`))
		case r.URL.Path == "/catalog/us/artists/art55/view/similar-artists":
			_, _ = w.Write([]byte(`{
				"data": [
					{"id": "art77", "attributes": {"name": "Justice\u001b[31m"}},
					{"id": "../bad", "attributes": {"name": "BadID"}},
					{"id": "art88", "attributes": {"name": "Air"}}
				]
			}`))
		default:
			t.Errorf("unexpected request: %s?%s", r.URL.Path, r.URL.RawQuery)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	artists, err := p.GetSimilarArtistsForSong(context.Background(), "i.LIB42", 10)
	if err != nil {
		t.Fatalf("GetSimilarArtistsForSong: %v", err)
	}
	if len(artists) != 2 {
		t.Fatalf("got %d artists, want 2 (invalid ID filtered): %+v", len(artists), artists)
	}
	if artists[0].ID != "art77" || artists[0].Name != "Justice" {
		t.Errorf("artists[0] = %+v, want art77/Justice", artists[0])
	}
	if artists[1].ID != "art88" || artists[1].Name != "Air" {
		t.Errorf("artists[1] = %+v, want art88/Air", artists[1])
	}

	if _, err := p.GetSongArtistID(context.Background(), "../evil"); err == nil {
		t.Error("GetSongArtistID should reject path traversal IDs")
	}
	if _, err := p.GetSimilarArtists(context.Background(), "../evil", 5); err == nil {
		t.Error("GetSimilarArtists should reject path traversal IDs")
	}
}

func TestGetArtistTopSongs_FiltersPlayableAndRetriesWithoutExtend(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/catalog/us/artists/art77/view/top-songs") {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		calls++
		if r.URL.Query().Get("extend") == "audioVariants" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{
			"data": [
				{
					"id": "s1",
					"attributes": {
						"name": "D.A.N.C.E.",
						"artistName": "Justice",
						"albumName": "Cross",
						"durationInMillis": 242000,
						"playParams": {"id": "s1", "kind": "song"}
					}
				},
				{
					"id": "mv1",
					"attributes": {
						"name": "Music Video",
						"artistName": "Justice",
						"playParams": {"id": "mv1", "kind": "music-video"}
					}
				},
				{
					"id": "unavail",
					"attributes": {
						"name": "No PlayParams",
						"artistName": "Justice"
					}
				}
			]
		}`))
	}))
	defer srv.Close()

	p := newTestProvider(t, srv)
	tracks, err := p.GetArtistTopSongs(context.Background(), "art77", 10)
	if err != nil {
		t.Fatalf("GetArtistTopSongs: %v", err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2 (retry without extend=audioVariants on 400)", calls)
	}
	if len(tracks) != 1 || tracks[0].ID != "s1" || tracks[0].Title != "D.A.N.C.E." {
		t.Fatalf("tracks = %+v, want only playable song s1", tracks)
	}
	if _, err := p.GetArtistTopSongs(context.Background(), "../bad", 5); err == nil {
		t.Error("GetArtistTopSongs should reject invalid artist ID")
	}
}
