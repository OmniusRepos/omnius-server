package providers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTorznab(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("apikey") != "test-key" || q.Get("q") != "Mrs. Davis" {
			t.Error("bad query")
		}
		if q.Get("t") == "movie" {
			if q.Get("year") != "2023" {
				t.Error("missing year")
			}
			http.Error(w, "test-key", 503)
			return
		}
		if q.Get("t") != "tvsearch" || q.Get("season") != "1" || q.Get("ep") != "5" {
			t.Error("incorrect episode")
		}
		fmt.Fprint(w, `<rss xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>`)
		for _, n := range []int{1, 4, 0} {
			fmt.Fprintf(w, `<item><title>Mrs.Davis.S01E05.1080p</title><link>https://invalid/?apikey=test-key</link><torznab:attr name="infohash" value="%s"/><torznab:attr name="seeders" value="%d"/></item>`, strings.Repeat("b", 40), n)
		}
		fmt.Fprint(w, `</channel></rss>`)
	}))
	defer srv.Close()
	p, err := NewTorznab(srv.URL, "test-key")
	if err != nil {
		t.Fatal(err)
	}
	rs, e := p.SearchSeries("Mrs. Davis", 1, 5)
	if e != nil || len(rs) != 1 || rs[0].Seeds != 4 || rs[0].MagnetURL != "" {
		t.Fatalf("%+v %v", rs, e)
	}
	if _, e = p.SearchMovie("Mrs. Davis", 2023); e == nil || strings.Contains(e.Error(), "test-key") {
		t.Fatal("expected sanitized error")
	}
}

func TestSeasonNumbers(t *testing.T) {
	for name, want := range map[string][2]int{
		"Show.S01.COMPLETE.1080p": {1, 0},
		"Show Season 1 S01 2160p": {1, 0},
		"Show.S02E03-E04":         {2, 0},
		"Show.S02E03E04":          {2, 0},
		"Show.1x05":               {1, 5},
		"Show.S01E110":            {1, 110},
		"Show 2024 720p":          {0, 0},
	} {
		season, ep := ParseSeasonEpisode(name)
		if [2]int{season, ep} != want {
			t.Errorf("%s = %d, %d", name, season, ep)
		}
	}
}
