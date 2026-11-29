package database

import (
	"fmt"
	"path/filepath"
	"testing"

	"torrent-server/models"
)

// Paging through movies that all tie on the sort column must return every
// movie exactly once (regression: the Android "Year" list showed duplicates).
func TestListMoviesPaginationStableWithTies(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}

	const total = 65
	for i := 0; i < total; i++ {
		m := models.Movie{
			Title:    fmt.Sprintf("Movie %02d", i),
			ImdbCode: fmt.Sprintf("tt%07d", i),
			Year:     2026,
			Rating:   7.0,
		}
		if err := db.DB.Create(&m).Error; err != nil {
			t.Fatalf("create movie: %v", err)
		}
	}

	for _, sortBy := range []string{"year", "rating", "download_count"} {
		seen := map[uint]int{}
		var lastID uint
		for page := 1; page <= 4; page++ {
			movies, count, err := db.ListMovies(MovieFilter{Limit: 20, Page: page, SortBy: sortBy, OrderBy: "desc", Year: 2026})
			if err != nil {
				t.Fatalf("%s page %d: %v", sortBy, page, err)
			}
			if count != total {
				t.Fatalf("%s: count = %d, want %d", sortBy, count, total)
			}
			for _, m := range movies {
				seen[m.ID]++
				if lastID != 0 && m.ID >= lastID {
					t.Errorf("%s: tied rows not ordered by id desc (%d after %d)", sortBy, m.ID, lastID)
				}
				lastID = m.ID
			}
		}
		if len(seen) != total {
			t.Errorf("%s: saw %d distinct movies across pages, want %d", sortBy, len(seen), total)
		}
		for id, n := range seen {
			if n > 1 {
				t.Errorf("%s: movie %d returned %d times", sortBy, id, n)
			}
		}
	}
}

func newTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := New(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	return db
}

func TestTitleSearchIsCaseInsensitive(t *testing.T) {
	db := newTestDB(t)
	if err := db.CreateMovie(&models.Movie{Title: "The Matrix", ImdbCode: "tt0133093", Year: 1999}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSeries(&models.Series{Title: "Breaking Bad", ImdbCode: "tt0903747"}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"matrix", "MATRIX", "the mat"} {
		movies, count, err := db.ListMovies(MovieFilter{QueryTerm: q})
		if err != nil || count != 1 || len(movies) != 1 {
			t.Errorf("movie search %q: count=%d len=%d err=%v", q, count, len(movies), err)
		}
	}
	series, count, err := db.ListSeries(SeriesFilter{QueryTerm: "breaking BAD"})
	if err != nil || count != 1 || len(series) != 1 {
		t.Errorf("series search: count=%d len=%d err=%v", count, len(series), err)
	}
}

func TestListMoviesLoadsTorrents(t *testing.T) {
	db := newTestDB(t)
	for i := 0; i < 3; i++ {
		m := models.Movie{Title: fmt.Sprintf("M%d", i), ImdbCode: fmt.Sprintf("tt90000%02d", i)}
		if err := db.CreateMovie(&m); err != nil {
			t.Fatal(err)
		}
		for j := 0; j <= i; j++ {
			if err := db.CreateTorrent(&models.Torrent{MovieID: m.ID, Hash: fmt.Sprintf("%040d", i*10+j)}); err != nil {
				t.Fatal(err)
			}
		}
	}
	movies, _, err := db.ListMovies(MovieFilter{SortBy: "title", OrderBy: "asc"})
	if err != nil || len(movies) != 3 {
		t.Fatalf("list: len=%d err=%v", len(movies), err)
	}
	for i, m := range movies {
		if len(m.Torrents) != i+1 {
			t.Errorf("%s has %d torrents, want %d", m.Title, len(m.Torrents), i+1)
		}
	}
	all, err := db.AllMovies()
	if err != nil || len(all) != 3 {
		t.Fatalf("AllMovies: len=%d err=%v", len(all), err)
	}
}

// Bulk jobs used ListMovies with a huge limit, which is silently capped to 20.
func TestAllMoviesIsNotCapped(t *testing.T) {
	db := newTestDB(t)
	const total = 73
	for i := 0; i < total; i++ {
		if err := db.CreateMovie(&models.Movie{Title: fmt.Sprintf("M%03d", i), ImdbCode: fmt.Sprintf("tt8%06d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	capped, _, _ := db.ListMovies(MovieFilter{Limit: 10000})
	if len(capped) != 20 {
		t.Fatalf("ListMovies page = %d rows; this test documents the 20-row cap", len(capped))
	}
	all, err := db.AllMovies()
	if err != nil || len(all) != total {
		t.Fatalf("AllMovies = %d rows, want %d (err=%v)", len(all), total, err)
	}
}

func TestEpisodeTorrentIsNotDuplicated(t *testing.T) {
	db := newTestDB(t)
	s := models.Series{Title: "Show", ImdbCode: "tt7000001"}
	if err := db.CreateSeries(&s); err != nil {
		t.Fatal(err)
	}
	ep := models.Episode{SeriesID: s.ID, SeasonNumber: 1, EpisodeNumber: 1, Title: "Pilot"}
	if err := db.CreateEpisode(&ep); err != nil {
		t.Fatal(err)
	}
	eps, _ := db.GetEpisodes(s.ID, 1)
	if len(eps) != 1 {
		t.Fatalf("episodes = %d", len(eps))
	}
	epID := eps[0].ID

	hash := "ABCDEF0123456789ABCDEF0123456789ABCDEF01"
	for i, h := range []string{hash, hash, "abcdef0123456789abcdef0123456789abcdef01"} {
		if err := db.CreateEpisodeTorrent(&models.EpisodeTorrent{EpisodeID: epID, SeriesID: s.ID, Hash: h, Seeds: 4}); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	// A different release for the same episode is still stored.
	if err := db.CreateEpisodeTorrent(&models.EpisodeTorrent{EpisodeID: epID, SeriesID: s.ID, Hash: "1111111111111111111111111111111111111111", Quality: "720p"}); err != nil {
		t.Fatal(err)
	}

	eps, _ = db.GetEpisodes(s.ID, 1)
	if got := len(eps[0].Torrents); got != 2 {
		t.Fatalf("episode has %d torrents, want 2 (same hash stored once)", got)
	}
	total, alive := db.CountSeriesTorrents(s.ID)
	if total != 2 || alive != 1 {
		t.Errorf("CountSeriesTorrents = %d/%d, want 2 total, 1 alive", total, alive)
	}

	// One good torrent per quality: with a live 1080p (20 seeds) in place, a
	// weaker or equal 1080p release is skipped, a better one and another
	// quality are kept.
	add := func(hash, quality string, seeds uint) {
		t.Helper()
		if err := db.CreateEpisodeTorrent(&models.EpisodeTorrent{EpisodeID: epID, SeriesID: s.ID, Hash: hash, Quality: quality, Seeds: seeds}); err != nil {
			t.Fatal(err)
		}
	}
	add("2222222222222222222222222222222222222222", "1080p", 20)
	add("3333333333333333333333333333333333333333", "1080p", 5)   // weaker: skipped
	add("4444444444444444444444444444444444444444", "1080P ", 20) // equal: skipped
	add("5555555555555555555555555555555555555555", "1080p", 90)  // better: kept
	add("6666666666666666666666666666666666666666", "720p", 1)    // other quality: kept
	eps, _ = db.GetEpisodes(s.ID, 1)
	hashes := map[string]bool{}
	for _, tr := range eps[0].Torrents {
		hashes[tr.Hash[:1]] = true
	}
	if len(eps[0].Torrents) != 5 || hashes["3"] || hashes["4"] || !hashes["2"] || !hashes["5"] || !hashes["6"] {
		t.Fatalf("per-quality rule: got %d torrents, kept=%v", len(eps[0].Torrents), hashes)
	}
}

func TestSwarmStatsUpdateAndHashLookup(t *testing.T) {
	db := newTestDB(t)
	m := models.Movie{Title: "M", ImdbCode: "tt6000001"}
	if err := db.CreateMovie(&m); err != nil {
		t.Fatal(err)
	}
	upper := "ABCDEFABCDEFABCDEFABCDEFABCDEFABCDEFABCD"
	if err := db.CreateTorrent(&models.Torrent{MovieID: m.ID, Hash: upper, Seeds: 1}); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateTorrent(&models.Torrent{MovieID: m.ID, Hash: "not-a-real-hash"}); err != nil {
		t.Fatal(err)
	}

	hashes, err := db.AllTorrentHashes()
	if err != nil || len(hashes) != 1 || hashes[0] != "abcdefabcdefabcdefabcdefabcdefabcdefabcd" {
		t.Fatalf("AllTorrentHashes = %v (err=%v), want the one valid hash lower-cased", hashes, err)
	}
	if err := db.UpdateSwarmStats(hashes[0], 77, 8); err != nil {
		t.Fatal(err)
	}
	got, _ := db.GetTorrentByHash(upper)
	if got == nil || got.Seeds != 77 || got.Peers != 8 {
		t.Fatalf("torrent after update = %+v", got)
	}
	if !db.TorrentHashKnown(hashes[0]) || db.TorrentHashKnown("0000000000000000000000000000000000000000") {
		t.Error("TorrentHashKnown wrong")
	}
}

func TestCuratedListBySlugOrID(t *testing.T) {
	db := newTestDB(t)
	list := models.CuratedList{Name: "Staff Picks", Slug: "staff-picks"}
	if err := db.Create(&list).Error; err != nil {
		t.Fatal(err)
	}
	bySlug, err := db.GetCuratedList("staff-picks")
	if err != nil || bySlug.ID != list.ID {
		t.Fatalf("by slug: %+v err=%v", bySlug, err)
	}
	byID, err := db.GetCuratedList(fmt.Sprint(list.ID))
	if err != nil || byID.Slug != "staff-picks" {
		t.Fatalf("by id: %+v err=%v", byID, err)
	}
	if _, err := db.GetCuratedList("no-such-list"); err == nil {
		t.Error("missing list returned no error")
	}
}
