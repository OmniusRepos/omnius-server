package providers

import "testing"

func TestBelongsToMovie(t *testing.T) {
	cases := []struct {
		name   string
		result TorrentResult
		imdb   string
		title  string
		year   int
		want   bool
	}{
		{"imdb match wins", TorrentResult{Title: "Anything", ImdbCode: "tt0078748"}, "tt0078748", "Alien", 1979, true},
		{"imdb mismatch rejects same title", TorrentResult{Title: "Alien (1979) - 1080p", ImdbCode: "tt0090605"}, "tt0078748", "Alien", 1979, false},
		{"imdb case-insensitive", TorrentResult{Title: "x", ImdbCode: "TT0078748"}, "tt0078748", "Alien", 1979, true},
		{"title + year", TorrentResult{Title: "Alien.1979.1080p.BluRay.x264"}, "tt0078748", "Alien", 1979, true},
		{"sequel with longer word", TorrentResult{Title: "Aliens.1986.1080p.BluRay"}, "tt0078748", "Alien", 1979, false},
		{"other film sharing a prefix", TorrentResult{Title: "Alien Covenant 2017 1080p"}, "tt0078748", "Alien", 1979, false},
		{"wrong year remake", TorrentResult{Title: "Dune 1984 720p"}, "tt1160419", "Dune", 2021, false},
		{"punctuation ignored", TorrentResult{Title: "Spider-Man: No Way Home (2021) [1080p]"}, "", "Spider Man No Way Home", 2021, true},
		{"unknown year accepts title match", TorrentResult{Title: "Echo Point 1080p WEB"}, "", "Echo Point", 0, true},
		{"unknown year still needs a word boundary", TorrentResult{Title: "Echo Pointless 1080p"}, "", "Echo Point", 0, false},
		{"blank movie title never matches", TorrentResult{Title: "Whatever 2020"}, "", "", 2020, false},
		{"unrelated", TorrentResult{Title: "The Matrix 1999"}, "", "Alien", 1979, false},
	}
	for _, c := range cases {
		if got := c.result.BelongsToMovie(c.imdb, c.title, c.year); got != c.want {
			t.Errorf("%s: BelongsToMovie = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestBestPerQuality(t *testing.T) {
	in := []TorrentResult{
		{Hash: "a", Quality: "1080p", Seeds: 40},
		{Hash: "b", Quality: "720p", Seeds: 300},
		{Hash: "c", Quality: "1080P ", Seeds: 900}, // same quality, different spelling, better seeded
		{Hash: "d", Quality: "1080p", Seeds: 900},  // tie: first seen wins
		{Hash: "e", Quality: "2160p", Seeds: 0},
		{Hash: "", Quality: "480p", Seeds: 9999}, // no hash: unusable
		{Hash: "f", Quality: "", Seeds: 5},
		{Hash: "g", Quality: "", Seeds: 7},
	}
	got := BestPerQuality(in)

	want := []string{"c", "b", "g", "e"} // one per quality, best seeded first
	if len(got) != len(want) {
		t.Fatalf("got %d results, want %d: %+v", len(got), len(want), got)
	}
	for i, h := range want {
		if got[i].Hash != h {
			t.Errorf("position %d: hash %q, want %q (%+v)", i, got[i].Hash, h, got)
		}
	}
	if len(BestPerQuality(nil)) != 0 {
		t.Error("nil input should give no results")
	}
	if QualityKey(" 1080P") != "1080p" || QualityKey("") != "unknown" {
		t.Error("QualityKey normalization wrong")
	}
}
