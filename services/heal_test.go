package services

import (
	"path/filepath"
	"testing"
	"time"

	"torrent-server/database"
	"torrent-server/models"
)

func TestMovieIssues(t *testing.T) {
	good := models.Movie{
		Title: "Alien", Year: 1979, MediumCoverImage: "c.jpg", Summary: "s", Genres: models.StringSlice{"Horror"},
		BackgroundImage: "bg.jpg", Cast: models.CastSlice{{Name: "Sigourney Weaver"}},
		Torrents: []models.Torrent{{Hash: "a", Seeds: 12}},
	}
	if got := MovieIssues(&good); len(got) != 0 {
		t.Fatalf("healthy movie reported issues: %v", got)
	}

	noDetails := good
	noDetails.Title = ""
	if got := MovieIssues(&noDetails); len(got) != 1 || got[0] != IssueMissingDetails {
		t.Errorf("blank title: got %v", got)
	}

	noTorrents := good
	noTorrents.Torrents = nil
	if got := MovieIssues(&noTorrents); len(got) != 1 || got[0] != IssueNoTorrents {
		t.Errorf("no torrents: got %v", got)
	}

	dead := good
	dead.Torrents = []models.Torrent{{Hash: "a", Seeds: 0}, {Hash: "b", Seeds: 0}}
	if got := MovieIssues(&dead); len(got) != 1 || got[0] != IssueDeadTorrents {
		t.Errorf("dead torrents: got %v", got)
	}

	// The "Social Reckoning" case: plays fine, but the page is bare.
	thin := good
	thin.BackgroundImage, thin.Cast = "", nil
	if got := MovieIssues(&thin); len(got) != 1 || got[0] != IssueThinDetails {
		t.Errorf("thin details: got %v", got)
	}
	if !isPlayable(MovieIssues(&thin)) {
		t.Error("a movie with thin details must still count as playable")
	}

	// One live torrent among dead ones is playable.
	mixed := good
	mixed.Torrents = []models.Torrent{{Hash: "a", Seeds: 0}, {Hash: "b", Seeds: 3}}
	if got := MovieIssues(&mixed); len(got) != 0 {
		t.Errorf("mixed torrents: got %v", got)
	}

	// Coming-soon titles are expected to have nothing to play yet.
	soon := noTorrents
	soon.Status = "coming_soon"
	if got := MovieIssues(&soon); len(got) != 0 {
		t.Errorf("coming soon: got %v", got)
	}
}

func TestSeriesIssues(t *testing.T) {
	s := models.Series{Title: "Dark", Year: 2017, PosterImage: "p", Summary: "s", Genres: models.StringSlice{"Drama"}, TotalSeasons: 3}
	if got := SeriesIssues(&s, 10, 4); len(got) != 0 {
		t.Errorf("healthy series: %v", got)
	}
	if got := SeriesIssues(&s, 0, 0); len(got) != 1 || got[0] != IssueNoTorrents {
		t.Errorf("no torrents: %v", got)
	}
	if got := SeriesIssues(&s, 5, 0); len(got) != 1 || got[0] != IssueDeadTorrents {
		t.Errorf("dead torrents: %v", got)
	}
	blank := models.Series{ImdbCode: "tt1"}
	if got := SeriesIssues(&blank, 3, 3); len(got) != 1 || got[0] != IssueMissingDetails {
		t.Errorf("blank series: %v", got)
	}
}

func TestHealBackoff(t *testing.T) {
	cases := map[int]time.Duration{0: 6 * time.Hour, 1: 6 * time.Hour, 2: 12 * time.Hour, 3: 24 * time.Hour, 4: 48 * time.Hour, 10: 7 * 24 * time.Hour, 60: 7 * 24 * time.Hour}
	for attempts, want := range cases {
		if got := healBackoff(attempts); got != want {
			t.Errorf("healBackoff(%d) = %v, want %v", attempts, got, want)
		}
	}
}

type healFixture struct {
	db   *database.DB
	heal *HealService
	now  time.Time

	swarm          map[string]SwarmStats // what the fake trackers answer
	refreshCalls   int
	torrentLookups int
	onRefresh      func(*models.Movie)
	onFindTorrents func(*models.Movie) int
}

func newHealFixture(t *testing.T) *healFixture {
	t.Helper()
	db, err := database.New(filepath.Join(t.TempDir(), "heal.db"), "")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	f := &healFixture{db: db, now: time.Unix(1_800_000_000, 0), swarm: map[string]SwarmStats{}}
	h := NewHealService(db, nil)
	h.pause = 0
	h.now = func() time.Time { return f.now }
	h.scrape = func(hashes []string) map[string]SwarmStats {
		out := map[string]SwarmStats{}
		for _, hash := range hashes {
			if st, ok := f.swarm[hash]; ok {
				out[hash] = st
			}
		}
		return out
	}
	h.refreshMovie = func(m *models.Movie) error {
		f.refreshCalls++
		if f.onRefresh != nil {
			f.onRefresh(m)
		}
		return nil
	}
	h.findTorrents = func(m *models.Movie) int {
		f.torrentLookups++
		if f.onFindTorrents != nil {
			return f.onFindTorrents(m)
		}
		return 0
	}
	h.refreshSeries = func(*models.Series) error { return nil }
	f.heal = h
	return f
}

func hash40(c byte) string {
	b := make([]byte, 40)
	for i := range b {
		b[i] = c
	}
	return string(b)
}

func (f *healFixture) addMovie(t *testing.T, m models.Movie, torrents ...models.Torrent) uint {
	t.Helper()
	if err := f.db.CreateMovie(&m); err != nil {
		t.Fatalf("create movie: %v", err)
	}
	for i := range torrents {
		torrents[i].MovieID = m.ID
		if err := f.db.CreateTorrent(&torrents[i]); err != nil {
			t.Fatalf("create torrent: %v", err)
		}
	}
	return m.ID
}

func completeMovie(imdb, title string) models.Movie {
	return models.Movie{
		ImdbCode: imdb, Title: title, Year: 2020, MediumCoverImage: "c.jpg", Summary: "plot", Genres: models.StringSlice{"Drama"},
		BackgroundImage: "bg.jpg", Cast: models.CastSlice{{Name: "Someone"}},
	}
}

func TestHealRefetchesMissingDetails(t *testing.T) {
	f := newHealFixture(t)
	alive := hash40('a')
	id := f.addMovie(t, models.Movie{ImdbCode: "tt0000001"}, models.Torrent{Hash: alive, Seeds: 5})
	f.swarm[alive] = SwarmStats{Seeds: 9, Peers: 2}
	f.onRefresh = func(m *models.Movie) {
		m.Title, m.Year, m.MediumCoverImage, m.Summary = "Found Title", 2021, "cover.jpg", "plot"
		m.Genres = models.StringSlice{"Drama"}
		m.BackgroundImage, m.Cast = "bg.jpg", models.CastSlice{{Name: "Someone"}}
		if err := f.db.UpdateMovie(m); err != nil {
			t.Fatalf("update: %v", err)
		}
	}

	if err := f.heal.Run(10, 10); err != nil {
		t.Fatal(err)
	}

	m, _ := f.db.GetMovie(id)
	if m.Title != "Found Title" || len(MovieIssues(m)) != 0 {
		t.Fatalf("movie not healed: title=%q issues=%v", m.Title, MovieIssues(m))
	}
	if m.Torrents[0].Seeds != 9 {
		t.Errorf("swarm stats not refreshed: seeds=%d", m.Torrents[0].Seeds)
	}
	rec := f.db.GetHealRecord("movie", id)
	if rec == nil || !rec.Healed || rec.Attempts != 1 {
		t.Fatalf("heal record = %+v", rec)
	}
	st := f.heal.GetStatus()
	if st.MoviesBroken != 1 || st.MoviesTried != 1 || st.MoviesHealed != 1 || st.Running {
		t.Errorf("status = %+v", st)
	}
}

func TestHealFindsNewTorrentsForDeadMovie(t *testing.T) {
	f := newHealFixture(t)
	dead, fresh := hash40('b'), hash40('c')
	id := f.addMovie(t, completeMovie("tt0000002", "Dead Swarm"), models.Torrent{Hash: dead, Seeds: 40})
	f.swarm[dead] = SwarmStats{} // trackers answer: nobody is seeding
	f.onFindTorrents = func(m *models.Movie) int {
		if err := f.db.CreateTorrent(&models.Torrent{MovieID: m.ID, Hash: fresh, Seeds: 25, Quality: "1080p"}); err != nil {
			t.Fatalf("create torrent: %v", err)
		}
		return 1
	}

	if err := f.heal.Run(10, 10); err != nil {
		t.Fatal(err)
	}

	m, _ := f.db.GetMovie(id)
	if len(m.Torrents) != 2 {
		t.Fatalf("want old + new torrent, got %d", len(m.Torrents))
	}
	if issues := MovieIssues(m); len(issues) != 0 {
		t.Fatalf("still broken: %v", issues)
	}
	if f.refreshCalls != 0 {
		t.Errorf("details were fine; refresh should not run (ran %d times)", f.refreshCalls)
	}
}

func TestHealBacksOffThenMarksUnavailableAndRecovers(t *testing.T) {
	f := newHealFixture(t)
	dead := hash40('d')
	id := f.addMovie(t, completeMovie("tt0000003", "Nobody Seeds"), models.Torrent{Hash: dead, Seeds: 3})
	f.swarm[dead] = SwarmStats{}

	run := func() {
		t.Helper()
		if err := f.heal.Run(10, 10); err != nil {
			t.Fatal(err)
		}
	}

	run() // attempt 1
	if f.torrentLookups != 1 {
		t.Fatalf("attempt 1: lookups=%d", f.torrentLookups)
	}

	// An hour later it is still inside the 6h backoff: no new attempt.
	f.now = f.now.Add(time.Hour)
	run()
	if f.torrentLookups != 1 {
		t.Fatalf("retried inside backoff: lookups=%d", f.torrentLookups)
	}
	if m, _ := f.db.GetMovie(id); m.State == StateUnavailable {
		t.Fatal("marked unavailable after a single attempt")
	}

	f.now = f.now.Add(7 * time.Hour) // past 6h -> attempt 2
	run()
	f.now = f.now.Add(13 * time.Hour) // past 12h -> attempt 3
	run()
	if f.torrentLookups != 3 {
		t.Fatalf("want 3 attempts, got %d", f.torrentLookups)
	}
	m, _ := f.db.GetMovie(id)
	if m.State != StateUnavailable {
		t.Fatalf("state = %q after 3 failed attempts, want unavailable", m.State)
	}
	if rec := f.db.GetHealRecord("movie", id); rec == nil || rec.Healed || rec.Attempts != 3 || rec.Issues != IssueDeadTorrents {
		t.Fatalf("record = %+v", rec)
	}

	// The swarm comes back: next pass sees seeders and restores the movie
	// without waiting for the backoff.
	f.swarm[dead] = SwarmStats{Seeds: 7}
	f.now = f.now.Add(time.Hour)
	run()
	m, _ = f.db.GetMovie(id)
	if m.State != StateOK {
		t.Fatalf("state = %q after swarm recovered, want ok", m.State)
	}
	if rec := f.db.GetHealRecord("movie", id); rec == nil || !rec.Healed {
		t.Fatalf("record not closed: %+v", rec)
	}
}

func TestHealLeavesUnansweredHashesAlone(t *testing.T) {
	f := newHealFixture(t)
	h := hash40('e')
	id := f.addMovie(t, completeMovie("tt0000004", "Trackers Down"), models.Torrent{Hash: h, Seeds: 11})
	// f.swarm is empty: no tracker answered. That is "unknown", not "dead".

	if err := f.heal.Run(10, 10); err != nil {
		t.Fatal(err)
	}
	m, _ := f.db.GetMovie(id)
	if m.Torrents[0].Seeds != 11 {
		t.Fatalf("seeds overwritten to %d although no tracker answered", m.Torrents[0].Seeds)
	}
	if f.torrentLookups != 0 || f.heal.GetStatus().MoviesBroken != 0 {
		t.Fatalf("healthy movie treated as broken")
	}
}

func TestHealRespectsBatchLimit(t *testing.T) {
	f := newHealFixture(t)
	for i := 0; i < 5; i++ {
		f.addMovie(t, completeMovie("tt100000"+string(rune('0'+i)), "No Torrents"))
	}
	if err := f.heal.Run(2, 10); err != nil {
		t.Fatal(err)
	}
	st := f.heal.GetStatus()
	if st.MoviesBroken != 5 || st.MoviesTried != 2 {
		t.Fatalf("broken=%d tried=%d, want 5 and 2", st.MoviesBroken, st.MoviesTried)
	}
}

// A movie already in backoff for one problem must be retried at once when it
// shows a different problem (the "Social Reckoning" case: tried earlier for
// torrents, later found to have thin details).
func TestHealRetriesImmediatelyWhenIssuesChange(t *testing.T) {
	f := newHealFixture(t)
	dead := hash40('f')
	m := completeMovie("tt0000005", "Changing Problems")
	id := f.addMovie(t, m, models.Torrent{Hash: dead, Seeds: 1})
	f.swarm[dead] = SwarmStats{}

	if err := f.heal.Run(10, 10); err != nil { // attempt 1: dead torrents, not fixed
		t.Fatal(err)
	}
	if f.torrentLookups != 1 || f.refreshCalls != 0 {
		t.Fatalf("attempt 1: lookups=%d refreshes=%d", f.torrentLookups, f.refreshCalls)
	}

	// Ten minutes later the swarm is alive again but the details went thin.
	f.now = f.now.Add(10 * time.Minute)
	f.swarm[dead] = SwarmStats{Seeds: 30}
	stored, _ := f.db.GetMovie(id)
	stored.BackgroundImage = ""
	if err := f.db.UpdateMovie(stored); err != nil {
		t.Fatal(err)
	}
	f.onRefresh = func(m *models.Movie) {
		m.BackgroundImage = "bg.jpg"
		if err := f.db.UpdateMovie(m); err != nil {
			t.Fatalf("update: %v", err)
		}
	}

	if err := f.heal.Run(10, 10); err != nil {
		t.Fatal(err)
	}
	if f.refreshCalls != 1 {
		t.Fatalf("new issue was held back by the old backoff: refreshes=%d", f.refreshCalls)
	}
	if got, _ := f.db.GetMovie(id); len(MovieIssues(got)) != 0 {
		t.Fatalf("not healed: %v", MovieIssues(got))
	}
}

func TestInBackoff(t *testing.T) {
	now := int64(1000)
	if inBackoff(nil, []string{IssueNoTorrents}, now) {
		t.Error("no record must not be in backoff")
	}
	rec := &models.HealRecord{Issues: IssueNoTorrents, NextAttemptUnix: 2000}
	if !inBackoff(rec, []string{IssueNoTorrents}, now) {
		t.Error("same issue inside the window must wait")
	}
	if inBackoff(rec, []string{IssueThinDetails}, now) {
		t.Error("a different issue must not wait")
	}
	if inBackoff(rec, []string{IssueNoTorrents}, 2000) {
		t.Error("window elapsed: must not wait")
	}
}
