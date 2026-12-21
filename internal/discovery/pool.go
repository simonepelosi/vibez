package discovery

import (
	"math/rand"
	"strings"

	"github.com/simone-vibes/vibez/internal/provider"
)

// PrimaryGenre returns the first specific genre tag from genres, skipping the
// catch-all "Music" label Apple Music often appends.
func PrimaryGenre(genres []string) string {
	for _, g := range genres {
		g = strings.TrimSpace(g)
		if g != "" && !strings.EqualFold(g, "Music") {
			return g
		}
	}
	return ""
}

// FallbackQueries builds search queries from seed + similarity when primary
// similarity APIs (Apple Similar Artists, Last.fm, stations, local library)
// are unavailable or returned too few tracks.
//
// Preserves the #162 guarantee: when similarity >= SameArtistThreshold, only
// queries targeting seed.Artist are emitted.
func FallbackQueries(seed *provider.Track, similarity float64) []string {
	if seed == nil {
		return nil
	}
	artist := strings.TrimSpace(seed.Artist)
	album := strings.TrimSpace(seed.Album)
	genre := PrimaryGenre(seed.Genres)
	pool := CuratedArtistPool(genre)

	pick := func(from []string, n int, exclude ...string) []string {
		excl := make(map[string]bool, len(exclude))
		for _, e := range exclude {
			excl[strings.ToLower(strings.TrimSpace(e))] = true
		}
		shuffled := make([]string, len(from))
		copy(shuffled, from)
		rand.Shuffle(len(shuffled), func(i, j int) { //nolint:gosec // music shuffle
			shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
		})
		var out []string
		for _, a := range shuffled {
			if !excl[strings.ToLower(a)] {
				out = append(out, a)
				if len(out) == n {
					break
				}
			}
		}
		return out
	}

	switch {
	case similarity >= SameArtistThreshold:
		var qs []string
		if artist != "" {
			qs = append(qs, artist)
			if album != "" {
				qs = append(qs, artist+" "+album)
			}
		}
		return qs

	case similarity >= 0.65:
		var qs []string
		if artist != "" {
			qs = append(qs, artist)
		}
		qs = append(qs, pick(pool, 2, artist)...)
		return qs

	case similarity >= 0.45:
		var qs []string
		if artist != "" {
			qs = append(qs, artist)
		}
		qs = append(qs, pick(pool, 3, artist)...)
		return qs

	case similarity >= 0.20:
		adj := CuratedArtistPool(AdjacentGenre(genre))
		qs := pick(pool, 2, artist)
		qs = append(qs, pick(adj, 1, append([]string{artist}, qs...)...)...)
		return qs

	default:
		genres := []string{
			"Electronic", "Jazz", "Hip-Hop/Rap", "R&B/Soul",
			"Folk", "Classical", "Country", "Reggae",
			"Funk", "Ambient", "World", "Blues", "Post-Punk",
		}
		rand.Shuffle(len(genres), func(i, j int) { //nolint:gosec // music shuffle
			genres[i], genres[j] = genres[j], genres[i]
		})
		p1 := CuratedArtistPool(genres[0])
		p2 := CuratedArtistPool(genres[1])
		qs := pick(p1, 2, artist)
		qs = append(qs, pick(p2, 1, append([]string{artist}, qs...)...)...)
		return qs
	}
}

// AdjacentGenre returns a genre stylistically adjacent to g.
func AdjacentGenre(g string) string {
	adjs := AdjacentGenres(g)
	if len(adjs) > 0 {
		return adjs[0]
	}
	return "Electronic"
}

// AdjacentGenres returns stylistically neighboring genres for g.
func AdjacentGenres(g string) []string {
	type adjEntry struct {
		key  string
		near []string
	}
	table := []adjEntry{
		{"shoegaze", []string{"Alternative", "Dream Pop", "Post-Punk"}},
		{"post-punk", []string{"Alternative", "Electronic", "Indie"}},
		{"ambient", []string{"Electronic", "Classical", "Jazz"}},
		{"techno", []string{"Electronic", "Ambient", "House"}},
		{"house", []string{"Electronic", "Funk", "Disco"}},
		{"alternative", []string{"Electronic", "Indie", "Post-Punk"}},
		{"indie", []string{"Folk", "Alternative", "Pop"}},
		{"electronic", []string{"Ambient", "Alternative", "Jazz"}},
		{"pop", []string{"R&B/Soul", "Indie", "Electronic"}},
		{"hip-hop", []string{"R&B/Soul", "Jazz", "Funk"}},
		{"rap", []string{"R&B/Soul", "Jazz", "Funk"}},
		{"r&b", []string{"Soul", "Hip-Hop/Rap", "Funk"}},
		{"funk", []string{"Soul", "Jazz", "R&B/Soul"}},
		{"soul", []string{"Jazz", "Funk", "R&B/Soul"}},
		{"folk", []string{"Indie", "Country", "Blues"}},
		{"jazz", []string{"Soul", "Classical", "Ambient"}},
		{"blues", []string{"Soul", "Rock", "Folk"}},
		{"rock", []string{"Alternative", "Post-Punk", "Blues"}},
		{"punk", []string{"Post-Punk", "Rock", "Alternative"}},
		{"metal", []string{"Rock", "Post-Punk", "Ambient"}},
		{"classical", []string{"Ambient", "Jazz", "Soundtrack"}},
		{"soundtrack", []string{"Classical", "Ambient", "Electronic"}},
		{"country", []string{"Folk", "Blues", "Rock"}},
		{"reggae", []string{"Soul", "Funk", "World"}},
		{"latin", []string{"Jazz", "World", "Soul"}},
		{"world", []string{"Jazz", "Folk", "Funk"}},
		{"k-pop", []string{"Pop", "R&B/Soul", "Electronic"}},
		{"j-pop", []string{"Pop", "Electronic", "Jazz"}},
	}
	low := strings.ToLower(strings.TrimSpace(g))
	for _, e := range table {
		if strings.Contains(low, e.key) {
			return e.near
		}
	}
	return []string{"Electronic", "Jazz", "Soul"}
}

// DiverseDiscoveryTags returns Last.fm tags outside the seed's genres/tags
// for pure-discovery exploration.
func DiverseDiscoveryTags(exclude []string) []string {
	all := []string{
		"ambient", "shoegaze", "neo-soul", "afrobeat", "bossa nova",
		"trip-hop", "post-punk", "nu jazz", "synthwave", "dream pop",
		"dub", "krautrock", "modern classical", "funk", "folk",
		"downtempo", "city pop", "desert blues", "uk garage", "soul",
		"psych rock", "idm", "indie folk", "jazz fusion",
	}
	excl := make(map[string]bool, len(exclude))
	for _, e := range exclude {
		if norm := strings.ToLower(strings.TrimSpace(e)); norm != "" {
			excl[norm] = true
		}
	}
	out := make([]string, 0, len(all))
	for _, tag := range all {
		skip := false
		for ex := range excl {
			if strings.Contains(ex, tag) || strings.Contains(tag, ex) {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, tag)
		}
	}
	if len(out) == 0 {
		out = append(out, all...)
	}
	rand.Shuffle(len(out), func(i, j int) { //nolint:gosec // music shuffle
		out[i], out[j] = out[j], out[i]
	})
	return out
}

// CuratedArtistPool returns representative artists for genre g (used only as a
// final fallback when catalog/Last.fm similarity APIs return nothing).
func CuratedArtistPool(g string) []string {
	low := strings.ToLower(strings.TrimSpace(g))

	type genreEntry struct {
		key     string
		artists []string
	}
	entries := []genreEntry{
		{"ambient", []string{
			"Brian Eno", "Stars of the Lid", "Tim Hecker", "William Basinski",
			"Grouper", "Hiroshi Yoshimura", "A Winged Victory for the Sullen",
			"Boards of Canada", "Harold Budd", "Kaitlyn Aurelia Smith",
		}},
		{"post-punk", []string{
			"Joy Division", "Talking Heads", "Wire", "The Cure", "Fontaines D.C.",
			"Interpol", "Dry Cleaning", "Siouxsie and the Banshees", "Gang of Four", "IDLES",
		}},
		{"shoegaze", []string{
			"My Bloody Valentine", "Slowdive", "Cocteau Twins", "Ride", "Lush",
			"Alvvays", "Beach House", "DIIV", "M83", "Ringo Deathstarr",
		}},
		{"alternative", []string{
			"Radiohead", "The National", "Pixies", "Sonic Youth", "Pavement",
			"Dinosaur Jr", "Built to Spill", "Yo La Tengo",
			"My Bloody Valentine", "Slowdive", "Ride", "Mazzy Star", "Neutral Milk Hotel",
		}},
		{"indie", []string{
			"Bon Iver", "Fleet Foxes", "Arcade Fire", "Modest Mouse", "Death Cab for Cutie",
			"Sufjan Stevens", "Bright Eyes", "Big Thief", "Phoebe Bridgers",
			"Waxahatchee", "Angel Olsen", "Sharon Van Etten", "Alvvays", "Khruangbin",
		}},
		{"electronic", []string{
			"Four Tet", "Burial", "Aphex Twin", "Caribou", "James Blake",
			"Boards of Canada", "Massive Attack", "Portishead", "Thom Yorke",
			"Floating Points", "Jon Hopkins", "Nils Frahm", "Nicolas Jaar", "Bicep",
		}},
		{"pop", []string{
			"Lorde", "Lana Del Rey", "Grimes", "FKA twigs", "Charli XCX",
			"Caroline Polachek", "Carly Rae Jepsen", "Perfume Genius", "Weyes Blood", "Robyn",
		}},
		{"hip-hop", []string{
			"Kendrick Lamar", "Frank Ocean", "Tyler the Creator", "Danny Brown", "Vince Staples",
			"JPEGMAFIA", "Denzel Curry", "Little Simz", "MF DOOM", "billy woods",
		}},
		{"rap", []string{
			"Kendrick Lamar", "Little Simz", "Vince Staples", "Denzel Curry",
			"JID", "Freddie Gibbs", "A Tribe Called Quest", "Outkast", "Nas", "MF DOOM",
		}},
		{"r&b", []string{
			"Frank Ocean", "SZA", "Blood Orange", "Solange", "Kelela",
			"Syd", "Moses Sumney", "Sampha", "NAO", "Cleo Sol",
		}},
		{"funk", []string{
			"Parliament", "Funkadelic", "Vulfpeck", "Khruangbin", "Thundercat",
			"Parcels", "Bootsy Collins", "Sly & The Family Stone", "Cymande", "D'Angelo",
		}},
		{"soul", []string{
			"Leon Bridges", "Curtis Mayfield", "Anderson .Paak", "Charles Bradley",
			"Sharon Jones", "Michael Kiwanuka", "Lianne La Havas", "Cleo Sol", "Marvin Gaye",
		}},
		{"folk", []string{
			"Iron & Wine", "Gillian Welch", "Jason Isbell", "Gregory Alan Isakov",
			"Adrianne Lenker", "Anaïs Mitchell", "The Tallest Man on Earth", "Nick Drake", "John Martyn",
		}},
		{"jazz", []string{
			"Brad Mehldau", "Nubya Garcia", "Kamasi Washington", "Snarky Puppy", "Thundercat",
			"Makaya McCraven", "Sons of Kemet", "Shabaka Hutchings", "Charles Mingus", "Bill Evans",
		}},
		{"blues", []string{
			"Muddy Waters", "Howlin' Wolf", "B.B. King", "Gary Clark Jr.",
			"Buddy Guy", "John Lee Hooker", "Tedeschi Trucks Band", "Rory Gallagher",
		}},
		{"rock", []string{
			"Wilco", "The War on Drugs", "Kurt Vile", "Spoon", "Parquet Courts",
			"Queens of the Stone Age", "Steve Gunn", "Tame Impala", "Ty Segall", "King Gizzard",
		}},
		{"metal", []string{
			"Mastodon", "Baroness", "Converge", "Neurosis", "Pallbearer",
			"Gojira", "Opeth", "Deafheaven", "Tool",
		}},
		{"classical", []string{
			"Nils Frahm", "Max Richter", "Jóhann Jóhannsson", "Ólafur Arnalds",
			"Ludovico Einaudi", "Dustin O'Halloran", "Ryuichi Sakamoto", "Hania Rani",
		}},
		{"soundtrack", []string{
			"Ennio Morricone", "Joe Hisaishi", "Ryuichi Sakamoto", "Trent Reznor",
			"Jonny Greenwood", "Jóhann Jóhannsson", "Max Richter", "Vangelis",
		}},
		{"country", []string{
			"Sturgill Simpson", "Chris Stapleton", "Jason Isbell", "Colter Wall",
			"Tyler Childers", "Charley Crockett", "Sierra Ferrell", "Margo Price",
		}},
		{"reggae", []string{
			"Bob Marley", "Toots and the Maytals", "Peter Tosh", "Lee Scratch Perry",
			"Burning Spear", "Steel Pulse", "The Congos", "Augustus Pablo",
		}},
		{"world", []string{
			"Fela Kuti", "Tinariwen", "Mulatu Astatke", "Ali Farka Touré",
			"Buena Vista Social Club", "João Gilberto", "Khruangbin", "Mdou Moctar",
		}},
		{"latin", []string{
			"João Gilberto", "Caetano Veloso", "Natalia Lafourcade", "Jorge Ben Jor",
			"Buena Vista Social Club", "Hermanos Gutiérrez", "Silvana Estrada", "Celia Cruz",
		}},
	}

	for _, e := range entries {
		if strings.Contains(low, e.key) {
			return e.artists
		}
	}

	return []string{
		"Radiohead", "Bon Iver", "Khruangbin", "Four Tet", "Floating Points",
		"Nubya Garcia", "Michael Kiwanuka", "Little Simz", "Big Thief",
		"Weyes Blood", "Beach House", "Nils Frahm", "Kamasi Washington", "Parcels",
	}
}
