package services

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"torrent-server/database"
	"torrent-server/models"
	"torrent-server/providers"
)

type catalogSource struct {
	results []providers.TorrentResult
	fail    bool
	calls   []int
}

func (*catalogSource) Name() string { return "fixture" }
func (p *catalogSource) SearchMovie(string, int) ([]providers.TorrentResult, error) {
	return p.results, nil
}
func (p *catalogSource) SearchSeries(_ string, _, ep int) ([]providers.TorrentResult, error) {
	p.calls = append(p.calls, ep)
	if p.fail {
		return nil, errors.New("offline")
	}
	return p.results, nil
}
func testCatalog(t *testing.T) *SyncService {
	t.Helper()
	db, e := database.New(t.TempDir()+"/catalog.db", "")
	if e != nil {
		t.Fatal(e)
	}
	return &SyncService{db: db, itemLocks: map[string]*sync.Mutex{}}
}
func testShow(t *testing.T, s *SyncService) *models.Series {
	show := &models.Series{Title: "Mrs. Davis", Year: 2023, ImdbCode: "tt1234567", PosterImage: "cover", Genres: []string{"Drama"}, Summary: "Summary", TotalSeasons: 1, TotalEpisodes: 8}
	if e := s.db.CreateSeries(show); e != nil {
		t.Fatal(e)
	}
	for n := uint(1); n <= 8; n++ {
		ep := &models.Episode{SeriesID: show.ID, SeasonNumber: 1, EpisodeNumber: n}
		if err := s.db.CreateEpisode(ep); err != nil {
			t.Fatal(err)
		}
		if n <= 4 {
			if err := s.db.CreateEpisodeTorrent(&models.EpisodeTorrent{EpisodeID: ep.ID, SeriesID: show.ID, SeasonNumber: 1, EpisodeNumber: n, Seeds: 3, Hash: fmt.Sprintf("%040x", n), Quality: "1080p"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	return show
}
func TestMrsDavisRepair(t *testing.T) {
	s := testCatalog(t)
	show := testShow(t, s)
	h := NewHealService(s.db, s)
	if len(h.seriesIssues(show, 4, 4)) == 0 {
		t.Fatal("half a season counted as healthy")
	}
	pack := strings.Repeat("a", 40)
	source := &catalogSource{results: []providers.TorrentResult{
		{Title: "Mrs.Davis.S01.Complete", Hash: pack, Seeds: 8, Quality: "1080p"},
		{Title: "Mrs.Davis.Returns.S01E08", Hash: strings.Repeat("f", 40), Seeds: 12},
		{Title: "Mrs.Davis.S01E08", Hash: strings.Repeat("b", 40), Seeds: 0},
		{Title: "Mrs.Davis.S01E08", Hash: strings.Repeat("c", 40), Seeds: 8, ImdbCode: "tt7654321"},
		{Title: "Mrs.Davis.S01E08", Hash: strings.Repeat("d", 40), Seeds: 3},
	}}
	s.alternates = []providers.TorrentProvider{&catalogSource{fail: true}, source}
	s.packFiles = func(hash string) ([]packFile, error) {
		if hash != pack {
			t.Fatal("unexpected pack")
		}
		return []packFile{{"Mrs.Davis.S01E06E07.mkv", 120}, {"Sample/S01E05.mkv", 12}, {"S01E05.srt", 3}, {"Mrs.Davis.S01E05.mp4", 88}}, nil
	}
	s.repairEpisodes(show)
	s.repairEpisodes(show)
	if len(h.seriesIssues(show, 8, 8)) != 0 {
		t.Fatal("still missing episodes")
	}
	eps, err := s.db.GetEpisodes(show.ID, 1)
	if err != nil || len(eps) != 8 {
		t.Fatal(err)
	}
	for i, ep := range eps {
		if len(ep.Torrents) != 1 {
			t.Fatalf("ep %d: %+v", i+1, ep.Torrents)
		}
		r := ep.Torrents[0]
		if i < 4 && r.Hash != fmt.Sprintf("%040x", i+1) {
			t.Fatal("existing source lost")
		}
		if r.FileIndex != []int{-1, -1, -1, -1, 3, 0, 0, -1}[i] {
			t.Fatalf("wrong file index %d for %d", r.FileIndex, i+1)
		}
		if i == 7 && r.Hash != strings.Repeat("d", 40) {
			t.Fatal("incorrect alternative")
		}
	}
	if len(source.calls) != 1 {
		t.Fatal(source.calls)
	}
}
func TestSeasonMapping(t *testing.T) {
	files := []packFile{{"S01E02-E04.mkv", 5}, {"S01E01.mp4", 5}, {"1x01.avi", 3}, {"S02E05.mkv", 2}, {"s01e05.sample.mp4", 4}, {"Extras/S01E06.mkv", 9}, {"1x07.mkv", 3}, {"S01E08.rar", 5}, {"S00E09.mkv", 5}, {"S01E10.mkv", 0}, {"01.avi", 1}}
	if got := mapPack(files, 1); !reflect.DeepEqual(got, map[uint]int{2: 0, 3: 0, 4: 0, 7: 6}) {
		t.Fatal(got)
	}
}
func TestMoviePublication(t *testing.T) {
	s := testCatalog(t)
	const id = "tt1234567"
	details := RichMovieData{Title: "Example", Year: 2024, Plot: "Summary", Genres: []string{"Drama"}, Cast: []models.Cast{{Name: "Actor"}}, BackgroundURL: "bg", PosterURL: "poster"}
	s.fetchMovie = func(string) (*RichMovieData, error) { return &details, nil }
	p := &catalogSource{}
	s.providers = []providers.TorrentProvider{p}
	hash := strings.Repeat("e", 40)
	for _, r := range []providers.TorrentResult{
		{Title: "Example 2024", Hash: hash},
		{Title: "Example 20240", Hash: hash, Seeds: 2},
		{Title: "Example 2024", Hash: hash, Seeds: 2, ImdbCode: "tt7654321"},
		{Title: "Example 2024", Hash: "bad", Seeds: 2},
	} {
		p.results = []providers.TorrentResult{r}
		if _, err := s.SyncMovie(id); err == nil {
			t.Fatal("accepted unusable result")
		}
	}
	p.results = []providers.TorrentResult{{Title: "Example 2024", Hash: hash, Seeds: 3}}
	details.PosterURL = ""
	if _, err := s.SyncMovie(id); err == nil {
		t.Fatal("missing poster accepted")
	}
	if m, _ := s.db.GetMovieByIMDB(id); m != nil {
		t.Fatal("partial publication")
	}
	details.PosterURL = "cover"
	m, e := s.SyncMovie(id)
	if e != nil || len(m.Torrents) != 1 {
		t.Fatalf("publication: %+v %v", m, e)
	}
	other := details.ToMovie("tt2222222")
	other.Torrents = []models.Torrent{{Hash: strings.Repeat("c", 40), Seeds: 1}, {Hash: hash, Seeds: 3}}
	if _, e := s.db.MergeMovie(*other); e == nil {
		t.Fatal("accepted hash collision")
	}
	if got, _ := s.db.GetMovieByIMDB(other.ImdbCode); got != nil {
		t.Fatal("failed rollback")
	}
	if e = s.db.Model(&models.Torrent{}).Where("movie_id = ?", m.ID).Update("seeds", 0).Error; e != nil {
		t.Fatal(e)
	}
	if e = s.db.Model(m).Updates(map[string]any{"title": "Curated", "year": 0}).Error; e != nil {
		t.Fatal(e)
	}
	p.results[0].ImdbCode = id
	m, e = s.SyncMovie(id)
	if e != nil || len(m.Torrents) != 1 || m.Torrents[0].Seeds != 3 || m.Year != 2024 || m.Title != "Curated" {
		t.Fatalf("repair: %+v %v", m, e)
	}
}

func TestSingleSeedBackupSurvivesPruning(t *testing.T) {
	s := testCatalog(t)
	show := testShow(t, s)
	eps, _ := s.db.GetEpisodes(show.ID, 1)
	for _, ep := range eps[4:] {
		if err := s.db.CreateEpisodeTorrent(&models.EpisodeTorrent{EpisodeID: ep.ID, SeriesID: show.ID, Hash: fmt.Sprintf("%040x", ep.EpisodeNumber), Quality: "1080p", Seeds: 4}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.db.Model(&models.EpisodeTorrent{}).Where("episode_id=?", eps[3].ID).Update("seeds", 1).Error; err != nil {
		t.Fatal(err)
	}
	p := &catalogSource{results: []providers.TorrentResult{
		{Title: "Mrs.Davis.S01E04.1080p", Hash: fmt.Sprintf("%040x", 4), Quality: "1080p", Seeds: 1},
		{Title: "Mrs.Davis.S01E04.1080p", Hash: strings.Repeat("f", 40), Quality: "1080p", Seeds: 1},
	}}
	s.alternates = []providers.TorrentProvider{p}
	s.repairEpisodes(show)
	if _, _, e := s.db.PruneRedundantTorrents(); e != nil {
		t.Fatal(e)
	}
	rows, e := s.db.GetEpisodeTorrents(eps[3].ID)
	if e != nil || len(rows) != 2 {
		t.Fatalf("backup lost: %+v %v", rows, e)
	}
}
