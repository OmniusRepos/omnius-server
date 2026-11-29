package database

import (
	"reflect"
	"testing"

	"torrent-server/models"
)

func TestRedundantTorrentIDs(t *testing.T) {
	rows := []TorrentRow{
		// owner 1, 1080p: three seeded -> keep the best (id 3)
		{ID: 1, Owner: 1, Hash: "aaa", Quality: "1080p", Seeds: 40},
		{ID: 2, Owner: 1, Hash: "bbb", Quality: "1080P ", Seeds: 0},
		{ID: 3, Owner: 1, Hash: "ccc", Quality: "1080p", Seeds: 900},
		// owner 1, 720p: only one -> keep
		{ID: 4, Owner: 1, Hash: "ddd", Quality: "720p", Seeds: 5},
		// owner 1: exact duplicate of id 3 (different case) -> remove
		{ID: 5, Owner: 1, Hash: "CCC", Quality: "1080p", Seeds: 900},
		// owner 2, 1080p: nothing seeded -> keep both distinct ones, drop the repeat
		{ID: 6, Owner: 2, Hash: "eee", Quality: "1080p", Seeds: 0},
		{ID: 7, Owner: 2, Hash: "fff", Quality: "1080p", Seeds: 0},
		{ID: 8, Owner: 2, Hash: "eee", Quality: "1080p", Seeds: 0},
		// owner 3: same hash as owner 1's best is NOT a duplicate (different owner)
		{ID: 9, Owner: 3, Hash: "ccc", Quality: "1080p", Seeds: 900},
		// owner 4, tie on seeds -> lowest id stays
		{ID: 10, Owner: 4, Hash: "ggg", Quality: "", Seeds: 7},
		{ID: 11, Owner: 4, Hash: "hhh", Quality: "", Seeds: 7},
	}
	got := RedundantTorrentIDs(rows)
	want := []uint{1, 2, 5, 8, 11}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("redundant = %v, want %v", got, want)
	}
	if len(RedundantTorrentIDs(nil)) != 0 {
		t.Error("nil input must give nothing")
	}
}

// The "Pluribus S1E4" shape: 19 rows that are 4 real torrents repeated.
func TestRedundantTorrentIDsCollapsesRepeats(t *testing.T) {
	var rows []TorrentRow
	id := uint(0)
	for rep := 0; rep < 5; rep++ {
		for _, tr := range []TorrentRow{
			{Hash: "h1080", Quality: "1080p", Seeds: 438},
			{Hash: "h720", Quality: "720p", Seeds: 67},
			{Hash: "h480", Quality: "480p", Seeds: 10},
			{Hash: "h2160", Quality: "2160p", Seeds: 17},
		} {
			id++
			tr.ID, tr.Owner = id, 77
			rows = append(rows, tr)
		}
	}
	redundant := RedundantTorrentIDs(rows)
	if len(rows)-len(redundant) != 4 {
		t.Fatalf("%d rows left, want 4", len(rows)-len(redundant))
	}
	for _, r := range redundant {
		if r <= 4 {
			t.Errorf("an original row (id %d) was removed instead of a repeat", r)
		}
	}
}

func TestPruneRedundantTorrents(t *testing.T) {
	db := newTestDB(t)
	m := models.Movie{Title: "M", ImdbCode: "tt5000001"}
	other := models.Movie{Title: "Other", ImdbCode: "tt5000002"}
	for _, x := range []*models.Movie{&m, &other} {
		if err := db.CreateMovie(x); err != nil {
			t.Fatal(err)
		}
	}
	add := func(movieID uint, hash, quality string, seeds uint) {
		t.Helper()
		// Straight insert: these are rows from before the insert-time rule existed.
		if err := db.Create(&models.Torrent{MovieID: movieID, Hash: hash, Quality: quality, Seeds: seeds}).Error; err != nil {
			t.Fatal(err)
		}
	}
	add(m.ID, "a", "1080p", 10)
	add(m.ID, "b", "1080p", 500)
	add(m.ID, "b", "1080p", 500) // exact repeat
	add(m.ID, "c", "720p", 0)
	add(m.ID, "d", "720p", 0) // nothing seeded in 720p: both stay
	add(other.ID, "e", "1080p", 1)

	s := models.Series{Title: "S", ImdbCode: "tt5000003"}
	if err := db.CreateSeries(&s); err != nil {
		t.Fatal(err)
	}
	ep := models.Episode{SeriesID: s.ID, SeasonNumber: 1, EpisodeNumber: 1, Title: "E"}
	if err := db.CreateEpisode(&ep); err != nil {
		t.Fatal(err)
	}
	eps, _ := db.GetEpisodes(s.ID, 1)
	epID := eps[0].ID
	for i := 0; i < 4; i++ {
		if err := db.Create(&models.EpisodeTorrent{EpisodeID: epID, SeriesID: s.ID, Hash: "ep1080", Quality: "1080p", Seeds: 438}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&models.EpisodeTorrent{EpisodeID: epID, SeriesID: s.ID, Hash: "ep720", Quality: "720p", Seeds: 67}).Error; err != nil {
		t.Fatal(err)
	}

	movies, episodes, err := db.PruneRedundantTorrents()
	if err != nil {
		t.Fatal(err)
	}
	if movies != 2 || episodes != 3 {
		t.Fatalf("pruned %d movie + %d episode torrents, want 2 + 3", movies, episodes)
	}

	left, _ := db.GetTorrentsForMovie(m.ID)
	hashes := map[string]int{}
	for _, tr := range left {
		hashes[tr.Hash]++
	}
	if !reflect.DeepEqual(hashes, map[string]int{"b": 1, "c": 1, "d": 1}) {
		t.Errorf("movie torrents left = %v", hashes)
	}
	if o, _ := db.GetTorrentsForMovie(other.ID); len(o) != 1 {
		t.Errorf("another movie's torrent was touched: %d left", len(o))
	}
	eps, _ = db.GetEpisodes(s.ID, 1)
	if len(eps[0].Torrents) != 2 {
		t.Errorf("episode torrents left = %d, want 2", len(eps[0].Torrents))
	}

	// Idempotent
	if movies, episodes, _ = db.PruneRedundantTorrents(); movies != 0 || episodes != 0 {
		t.Errorf("second run pruned %d + %d, want nothing", movies, episodes)
	}
}
