package provider

import "testing"

func TestArtworkPaletteHasColors(t *testing.T) {
	cases := []struct {
		name    string
		palette ArtworkPalette
		want    bool
	}{
		{name: "empty", palette: ArtworkPalette{}, want: false},
		{name: "bg only", palette: ArtworkPalette{BgColor: "#112233"}, want: false},
		{name: "text1", palette: ArtworkPalette{TextColor1: "#ffffff"}, want: true},
		{name: "text2", palette: ArtworkPalette{TextColor2: "#eeeeee"}, want: true},
		{name: "text3", palette: ArtworkPalette{TextColor3: "#dddddd"}, want: true},
		{name: "text4", palette: ArtworkPalette{TextColor4: "#cccccc"}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.palette.HasColors(); got != tc.want {
				t.Errorf("HasColors() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNormalizeISRC(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"USRC17607839", "USRC17607839"},
		{"us-rc1-76-07839", "USRC17607839"},
		{" \tUS-rc1 76\r\n07839\x00", "USRC17607839"},
		{"", ""},
		{"USRC1760783", ""},
		{"USRC176078390", ""},
		{"US-RC1-76-07839-X", ""},
		{"USRC1760783!", ""},
		{"USRC_7607839", ""},
		{"USRC1760783é", ""},
	}
	for _, tc := range cases {
		if got := NormalizeISRC(tc.in); got != tc.want {
			t.Errorf("NormalizeISRC(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTrackReleaseYear(t *testing.T) {
	cases := []struct {
		date string
		want string
	}{
		{"2024-05-17", "2024"},
		{"1999", "1999"},
		{"", ""},
		{"202", ""},
		{"20a4-01-01", ""},
		{"20/4", ""},
		{"20:4", ""},
		{"abcd", ""},
	}
	for _, tc := range cases {
		tr := Track{ReleaseDate: tc.date}
		if got := tr.ReleaseYear(); got != tc.want {
			t.Errorf("Track{ReleaseDate:%q}.ReleaseYear() = %q, want %q", tc.date, got, tc.want)
		}
	}
}
