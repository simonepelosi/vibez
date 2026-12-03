package lyrics

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Lyrics come from a community database and are printed in the terminal, so a
// line must never carry an escape sequence through.
func TestParseLRCStripsControlSequences(t *testing.T) {
	lines, err := parseLRC("[00:01.00] hello \x1b[2Jworld\x1b]0;pwned\x07\n[00:02.50] \u202edrawkcab")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	for _, l := range lines {
		if strings.ContainsAny(l.Text, "\x1b\x07\u202e") {
			t.Errorf("line %q still carries a control or override character", l.Text)
		}
	}
	if lines[0].Text != "hello world" {
		t.Errorf("line 0 = %q", lines[0].Text)
	}
}

func TestParseLRCEnhancedWordTimestamps(t *testing.T) {
	raw := "[00:10.00] <00:10.00>We're <00:10.50>up <00:11.00>all <00:11.50>night\n[00:13.00] plain line without word tags"
	lines, err := parseLRC(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	if lines[0].Text != "We're up all night" {
		t.Errorf("line 0 Text = %q, want %q", lines[0].Text, "We're up all night")
	}
	if len(lines[0].Words) != 4 {
		t.Fatalf("line 0 Words len = %d, want 4", len(lines[0].Words))
	}
	if lines[0].Words[1].Text != "up " || lines[0].Words[1].Start != 10500*time.Millisecond {
		t.Errorf("word 1 = %+v, want {Start:10.5s Text:\"up \"}", lines[0].Words[1])
	}
	if lines[1].Words != nil {
		t.Errorf("line 1 Words = %v, want nil for plain LRC line", lines[1].Words)
	}
}

func TestParseLRCSyllableTimestampsPreserveWords(t *testing.T) {
	raw := "[00:01.00] <00:01.00>Hel<00:01.20>lo <00:01.50>world"
	lines, err := parseLRC(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1", len(lines))
	}
	if lines[0].Text != "Hello world" {
		t.Errorf("line 0 Text = %q, want %q", lines[0].Text, "Hello world")
	}
	if len(lines[0].Words) != 3 {
		t.Fatalf("line 0 Words len = %d, want 3", len(lines[0].Words))
	}
	if lines[0].Words[0].Text != "Hel" || lines[0].Words[1].Text != "lo " || lines[0].Words[2].Text != "world" {
		t.Errorf("words = %+v, want [\"Hel\", \"lo \", \"world\"]", lines[0].Words)
	}
}

func TestCleanSearchTerm(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Get Lucky (feat. Pharrell Williams) [Radio Edit]", "Get Lucky"},
		{"Random Access Memories (10th Anniversary Edition)", "Random Access Memories"},
		{"Veridis Quo - Single", "Veridis Quo"},
		{"Bohemian Rhapsody - Remastered 2011", "Bohemian Rhapsody"},
		{"Get Lucky - Radio Edit", "Get Lucky"},
		{"A-Punk", "A-Punk"},
		{"Daft Punk", "Daft Punk"},
	}
	for _, tc := range cases {
		if got := cleanSearchTerm(tc.in); got != tc.want {
			t.Errorf("cleanSearchTerm(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFetchFallsBackToSearchOn404(t *testing.T) {
	var searchTrack, searchArtist string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/get":
			w.WriteHeader(http.StatusNotFound)
		case "/api/search":
			searchTrack = r.URL.Query().Get("track_name")
			searchArtist = r.URL.Query().Get("artist_name")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"trackName":"Get Lucky","artistName":"Daft Punk","duration":248,"plainLyrics":"plain only"},
				{"trackName":"Get Lucky","artistName":"Daft Punk","duration":248,"syncedLyrics":"[00:01.00] Like the legend of the phoenix"}
			]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient()
	c.baseURL = srv.URL

	res, err := c.Fetch(
		context.Background(),
		"Daft Punk (feat. Pharrell Williams)",
		"Get Lucky (Radio Edit) - Single",
		"Random Access Memories (Deluxe Edition)",
		248*time.Second,
	)
	if err != nil {
		t.Fatalf("Fetch() unexpected error: %v", err)
	}
	if searchTrack != "Get Lucky" || searchArtist != "Daft Punk" {
		t.Errorf("search query = (%q, %q), want (Get Lucky, Daft Punk)", searchTrack, searchArtist)
	}
	if !res.Synced || len(res.Lines) != 1 || res.Lines[0].Text != "Like the legend of the phoenix" {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestParseLRCTimestamp_RejectsNegativeAndOverflow(t *testing.T) {
	for _, bad := range []string{"-01:00", "01:-10", "01:60", "9999999999:00", "01:00.-5", "01:00.", "abc:00"} {
		if _, err := parseLRCTimestamp(bad); err == nil {
			t.Errorf("parseLRCTimestamp(%q) succeeded, want error", bad)
		}
	}
	d, err := parseLRCTimestamp("02:05.5")
	if err != nil || d != 2*time.Minute+5500*time.Millisecond {
		t.Errorf("parseLRCTimestamp(02:05.5) = %v, %v", d, err)
	}
}

func TestFetch_RejectsRemoteHTTPAndRedirects(t *testing.T) {
	c := NewClient()
	c.baseURL = "http://lrclib.example"
	if _, err := c.Fetch(context.Background(), "a", "b", "", 0); err == nil {
		t.Fatal("expected error for remote non-HTTPS baseURL")
	}

	redirTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer redirTarget.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirTarget.URL+"/steal", http.StatusFound)
	}))
	defer srv.Close()

	c2 := NewClient()
	c2.baseURL = srv.URL
	if _, err := c2.Fetch(context.Background(), "a", "b", "", 0); err == nil {
		t.Fatal("expected error on cross-origin redirect")
	}
}

func FuzzParseLRC(f *testing.F) {
	f.Add("[00:01.00] hello\n[9999999999:99.9999] x")
	f.Add("[01:02.3] <01:02.30>word <99:99.abc>next")
	f.Fuzz(func(_ *testing.T, s string) {
		_, _ = parseLRC(s)
	})
}

func TestFetchUsesPositiveAndNegativeCache(t *testing.T) {
	var hits, searchHits, serverErrHits atomic.Int32
	failMode := atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/get":
			if failMode.Load() {
				serverErrHits.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			switch r.URL.Query().Get("track_name") {
			case "Cached Track":
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"trackName":"Cached Track","artistName":"Artist","plainLyrics":"hello"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case "/api/v2/search", "/api/search":
			if failMode.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			searchHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient()
	c.baseURL = srv.URL

	// Positive result cached on second Fetch.
	res1, err := c.Fetch(context.Background(), "Artist", "Cached Track", "Album", 180*time.Second)
	if err != nil || res1 == nil {
		t.Fatalf("first Fetch failed: res=%v err=%v", res1, err)
	}
	res2, err := c.Fetch(context.Background(), " artist ", "CACHED TRACK", "album", 180*time.Second)
	if err != nil || res2 != res1 {
		t.Fatalf("second Fetch did not return cached pointer: err=%v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("/api/get hits = %d, want 1", hits.Load())
	}

	// 404 + empty search is negative-cached within TTL.
	_, err1 := c.Fetch(context.Background(), "Nobody", "Missing Song", "", 100*time.Second)
	_, err2 := c.Fetch(context.Background(), "Nobody", "Missing Song", "", 100*time.Second)
	if err1 == nil || err2 == nil {
		t.Fatalf("expected missing lyrics error, got (%v, %v)", err1, err2)
	}
	if searchHits.Load() != 1 {
		t.Fatalf("search hits on negative-cached miss = %d, want 1", searchHits.Load())
	}

	// Transient 5xx errors must not be negative-cached.
	failMode.Store(true)
	_, _ = c.Fetch(context.Background(), "ErrArtist", "ErrSong", "", 120*time.Second)
	_, _ = c.Fetch(context.Background(), "ErrArtist", "ErrSong", "", 120*time.Second)
	if serverErrHits.Load() != 2 {
		t.Fatalf("5xx error calls = %d, want 2 (never negative-cached)", serverErrHits.Load())
	}
}

func TestFetchUsesV2SearchAndGetByID(t *testing.T) {
	var gotUA string
	var v1SearchHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		switch r.URL.Path {
		case "/api/get":
			w.WriteHeader(http.StatusNotFound)
		case "/api/v2/search":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"id":101,"trackName":"SICKO MODE","artistName":"Travis Scott","duration":312,"hasPlainLyrics":true,"hasSyncedLyrics":false},
				{"id":202,"trackName":"SICKO MODE","artistName":"Travis Scott","duration":312,"hasPlainLyrics":true,"hasSyncedLyrics":true}
			]`))
		case "/api/get/202":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":202,"trackName":"SICKO MODE","artistName":"Travis Scott","duration":312,"syncedLyrics":"[00:01.00] Astro, yeah"}`))
		case "/api/search":
			v1SearchHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient()
	c.baseURL = srv.URL

	res, err := c.Fetch(context.Background(), "Travis Scott", "SICKO MODE", "ASTROWORLD (Deluxe)", 312*time.Second)
	if err != nil {
		t.Fatalf("Fetch() unexpected error: %v", err)
	}
	if v1SearchHits.Load() != 0 {
		t.Errorf("legacy /api/search called %d times when /api/v2/search succeeded", v1SearchHits.Load())
	}
	if !strings.HasPrefix(gotUA, "vibez v") || !strings.Contains(gotUA, "https://github.com/simonepelosi/vibez") {
		t.Errorf("User-Agent = %q, want identified LRCLIB format", gotUA)
	}
	if !res.Synced || len(res.Lines) != 1 || res.Lines[0].Text != "Astro, yeah" {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestFetchV1SearchFallbackHandlesLargePayload(t *testing.T) {
	// Simulate LRCLIB v1 /api/search returning >1 MiB because of YAML lyricsfile blobs.
	bigYAML := strings.Repeat("word ", 260_000) // ~1.3 MiB
	payload := `[{"trackName":"Rap God","artistName":"Eminem","duration":363,"syncedLyrics":"[00:01.00] Look, I was gonna go easy on you","lyricsfile":"` + bigYAML + `"}]`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/get", "/api/v2/search":
			w.WriteHeader(http.StatusNotFound)
		case "/api/search":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(payload))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient()
	c.baseURL = srv.URL

	res, err := c.Fetch(context.Background(), "Eminem", "Rap God", "MMLP2 (Deluxe)", 363*time.Second)
	if err != nil {
		t.Fatalf("Fetch() failed on >1 MiB v1 search response: %v", err)
	}
	if !res.Synced || len(res.Lines) != 1 || res.Lines[0].Text != "Look, I was gonna go easy on you" {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestFetchRetriesOn429And503WithRetryAfter(t *testing.T) {
	var getAttempts, searchHits atomic.Int32
	var slept []time.Duration

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/get":
			n := getAttempts.Add(1)
			if n == 1 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if n == 2 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"trackName":"Stress Relief","artistName":"late night drive home","duration":205,"syncedLyrics":"[00:27.94] I never thought"}`))
		default:
			searchHits.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient()
	c.baseURL = srv.URL
	c.sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}

	res, err := c.Fetch(context.Background(), "late night drive home", "Stress Relief", "Am I sinking or Am I swimming? - EP", 205*time.Second)
	if err != nil {
		t.Fatalf("Fetch() unexpected error after 503/429 retries: %v", err)
	}
	if getAttempts.Load() != 3 {
		t.Errorf("/api/get attempts = %d, want 3", getAttempts.Load())
	}
	if searchHits.Load() != 0 {
		t.Errorf("search endpoints hit %d times during 503/429 retry, want 0", searchHits.Load())
	}
	if len(slept) != 2 || slept[0] < time.Second || slept[1] < 2*time.Second {
		t.Errorf("retry delays = %v, want >=1s then >=2s", slept)
	}
	if !res.Synced || len(res.Lines) != 1 || res.Lines[0].Text != "I never thought" {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestFetchDoesNotFallbackOrMaskTransientErrors(t *testing.T) {
	t.Run("no search fallback on /api/get 500 or long Retry-After", func(t *testing.T) {
		var searchHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/get" {
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			searchHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		}))
		defer srv.Close()

		c := NewClient()
		c.baseURL = srv.URL
		c.sleep = func(_ context.Context, _ time.Duration) error { return nil }

		_, err := c.Fetch(context.Background(), "Artist", "Track", "Album", 200*time.Second)
		if err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("expected non-ErrNotFound error, got %v", err)
		}
		if searchHits.Load() != 0 {
			t.Errorf("search hit %d times after 429 on /api/get, want 0", searchHits.Load())
		}
	})

	t.Run("search 500 after /api/get 404 is not masked as ErrNotFound or negative-cached", func(t *testing.T) {
		var v2Hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/get":
				w.WriteHeader(http.StatusNotFound)
			case "/api/v2/search":
				v2Hits.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		c := NewClient()
		c.baseURL = srv.URL

		_, err := c.Fetch(context.Background(), "Artist", "Track", "Album", 200*time.Second)
		if err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("expected transient 500 error (not ErrNotFound), got %v", err)
		}
		_, _ = c.Fetch(context.Background(), "Artist", "Track", "Album", 200*time.Second)
		if v2Hits.Load() != 2 {
			t.Errorf("v2 search hits = %d, want 2 (transient search error must not be negative-cached)", v2Hits.Load())
		}
	})
}

func TestFetchOmitsOutOfRangeDuration(t *testing.T) {
	var seenDurations []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/get" {
			seenDurations = append(seenDurations, r.URL.Query().Get("duration"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"trackName":"Long Set","artistName":"DJ","plainLyrics":"hello"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	c := NewClient()
	c.baseURL = srv.URL

	if _, err := c.Fetch(context.Background(), "DJ", "Long Set", "", 2*time.Hour); err != nil {
		t.Fatalf("Fetch(>3600s) failed: %v", err)
	}
	if _, err := c.Fetch(context.Background(), "DJ", "Short Clip", "", 200*time.Millisecond); err != nil {
		t.Fatalf("Fetch(<1s) failed: %v", err)
	}
	if len(seenDurations) != 2 || seenDurations[0] != "" || seenDurations[1] != "" {
		t.Errorf("duration query params = %q, want both omitted for out-of-range durations", seenDurations)
	}
}

func TestPickBestSummary_PrefersWordSyncWithinDurationTier(t *testing.T) {
	// Equal duration tier: word-synced candidate wins over line-only synced.
	best := pickBestSummary([]lrclibSearchSummary{
		{ID: 1, Duration: 205, HasSyncedLyrics: true, HasWordSync: false},
		{ID: 2, Duration: 205, HasSyncedLyrics: true, HasWordSync: true},
	}, 205*time.Second)
	if best == nil || best.ID != 2 {
		t.Fatalf("pickBestSummary(equal duration) = %+v, want ID 2 (hasWordSync)", best)
	}

	// Closer duration tier still wins over word-sync bonus.
	best = pickBestSummary([]lrclibSearchSummary{
		{ID: 10, Duration: 205, HasSyncedLyrics: true, HasWordSync: false},
		{ID: 11, Duration: 209, HasSyncedLyrics: true, HasWordSync: true},
	}, 205*time.Second)
	if best == nil || best.ID != 10 {
		t.Fatalf("pickBestSummary(closer duration) = %+v, want ID 10", best)
	}
}
