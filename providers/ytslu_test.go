package providers

import (
	"os"
	"testing"
)

// These tests hit the live en.yts.lu API. They are skipped unless YTSLU_LIVE=1
// is set, so normal `go test ./...` / CI stays offline and deterministic.
//
//	YTSLU_LIVE=1 go test ./providers/ -run YTSLU -v

func liveOrSkip(t *testing.T) *YTSLUProvider {
	t.Helper()
	if os.Getenv("YTSLU_LIVE") != "1" {
		t.Skip("set YTSLU_LIVE=1 to run live yts.lu API tests")
	}
	return NewYTSLUProvider()
}

func TestYTSLUPopularTV(t *testing.T) {
	p := liveOrSkip(t)
	res, err := p.Popular("tv", 1, "popularity.desc")
	if err != nil {
		t.Fatalf("Popular(tv): %v", err)
	}
	if len(res.Results) == 0 {
		t.Fatal("Popular(tv): no results")
	}
	first := res.Results[0]
	if first.ID == 0 || first.DisplayTitle() == "" {
		t.Fatalf("Popular(tv): bad first row %+v", first)
	}
	if first.PosterPath != "" && first.PosterURL == "" {
		t.Error("Popular(tv): poster_url not enriched")
	}
}

func TestYTSLUTrendingAllMixedMedia(t *testing.T) {
	p := liveOrSkip(t)
	res, err := p.TrendingAll("movie", 1, "popularity.desc", "week")
	if err != nil {
		t.Fatalf("TrendingAll: %v", err)
	}
	if len(res.Results) == 0 {
		t.Fatal("TrendingAll: no results")
	}
	for _, it := range res.Results {
		if it.MediaType != "tv" && it.MediaType != "movie" {
			t.Fatalf("TrendingAll: row %d has unexpected media_type %q", it.ID, it.MediaType)
		}
		if it.DisplayTitle() == "" {
			t.Fatalf("TrendingAll: row %d missing title/name", it.ID)
		}
	}
}

func TestYTSLUTVDetailsAndSeason(t *testing.T) {
	p := liveOrSkip(t)
	const theBoys = 76479
	d, err := p.GetTVDetails(theBoys)
	if err != nil {
		t.Fatalf("GetTVDetails: %v", err)
	}
	if d.Name == "" || d.NumberOfSeasons == 0 || len(d.Seasons) == 0 {
		t.Fatalf("GetTVDetails: incomplete %+v", d)
	}
	if d.Year == 0 {
		t.Error("GetTVDetails: year not derived from first_air_date")
	}

	season, err := p.GetSeasonDetails(theBoys, 1)
	if err != nil {
		t.Fatalf("GetSeasonDetails: %v", err)
	}
	if len(season.Episodes) == 0 {
		t.Fatal("GetSeasonDetails: no episodes")
	}
	if season.Episodes[0].EpisodeNumber == 0 {
		t.Error("GetSeasonDetails: first episode number is 0")
	}
}

func TestYTSLUSearchTorrents(t *testing.T) {
	p := liveOrSkip(t)
	hits, err := p.SearchTorrents("tv", "The Boys", 2019, "all")
	if err != nil {
		t.Fatalf("SearchTorrents: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("SearchTorrents: no hits")
	}
	for _, h := range hits {
		if h.Hash == "" || h.MagnetURL == "" {
			t.Fatalf("SearchTorrents: hit missing hash/magnet: %+v", h)
		}
		if h.Size == "" {
			t.Errorf("SearchTorrents: hit %q missing formatted size", h.Title)
		}
	}
}

func TestYTSLUUnknownActionIsError(t *testing.T) {
	p := liveOrSkip(t)
	// movie_details is not a real action — must surface as an error, not silent empty.
	var out map[string]any
	err := p.get(map[string][]string{"api": {"movie_details"}, "id": {"1226863"}}, &out)
	if err == nil {
		t.Fatal("expected error for unknown action, got nil")
	}
}
