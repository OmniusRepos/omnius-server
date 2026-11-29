package services

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"torrent-server/models"
)

const socialReckoningMeta = `{"meta":{
 "cast":["Billy Magnussen","Betty Gilpin","Jeremy Allen White"],
 "director":["Aaron Sorkin"], "writer":"Aaron Sorkin", "country":"United States",
 "imdbRating":"", "awards":null,
 "background":"https://images.example/background/tt37510326",
 "trailerStreams":[{"title":"x","ytId":"R8ANzYpaZaY"},{"ytId":"other"}]}}`

func cinemetaStub(t *testing.T, routes map[string]string) *IMDBService {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := cinemetaBaseURL
	cinemetaBaseURL = srv.URL
	t.Cleanup(func() { cinemetaBaseURL = old })
	return NewIMDBService()
}

func TestCinemetaFillsThinMovieDetails(t *testing.T) {
	s := cinemetaStub(t, map[string]string{"/meta/movie/tt37510326.json": socialReckoningMeta})
	meta, err := s.fetchCinemetaMeta("movie", "tt37510326")
	if err != nil {
		t.Fatal(err)
	}

	// What the basic lookup gives today: title, plot, poster — nothing else.
	data := &RichMovieData{Title: "The Social Reckoning", Year: 2026, Plot: "plot", PosterURL: "poster.jpg", Genres: []string{"Biography", "Drama"}}
	meta.enrichMovie(data)

	if len(data.Cast) != 3 || data.Cast[0].Name != "Billy Magnussen" {
		t.Errorf("cast = %+v", data.Cast)
	}
	if len(data.Directors) != 1 || data.Directors[0] != "Aaron Sorkin" {
		t.Errorf("directors = %v", data.Directors)
	}
	if len(data.Writers) != 1 || data.Writers[0] != "Aaron Sorkin" {
		t.Errorf("writer given as a plain string was not read: %v", data.Writers)
	}
	if data.BackgroundURL != "https://images.example/background/tt37510326" {
		t.Errorf("background = %q", data.BackgroundURL)
	}
	if data.YouTubeTrailerID != "R8ANzYpaZaY" {
		t.Errorf("trailer = %q", data.YouTubeTrailerID)
	}
	if data.Country != "United States" || data.Rating != 0 {
		t.Errorf("country=%q rating=%v (empty imdbRating must stay 0)", data.Country, data.Rating)
	}

	movie := data.ToMovie("tt37510326")
	movie.Torrents = []models.Torrent{{Hash: "a", Seeds: 5}}
	if issues := MovieIssues(movie); len(issues) != 0 {
		t.Errorf("movie still has issues after enrichment: %v", issues)
	}
	if movie.YtTrailerCode != "R8ANzYpaZaY" || movie.Country != "United States" {
		t.Errorf("ToMovie dropped trailer/country: %q %q", movie.YtTrailerCode, movie.Country)
	}
}

func TestCinemetaNeverOverwritesExistingData(t *testing.T) {
	s := cinemetaStub(t, map[string]string{"/meta/movie/tt1.json": socialReckoningMeta})
	meta, _ := s.fetchCinemetaMeta("movie", "tt1")

	data := &RichMovieData{
		Directors: []string{"Kept Director"}, Cast: []models.Cast{{Name: "Kept Actor", CharacterName: "Role"}},
		BackgroundURL: "kept.jpg", YouTubeTrailerID: "kept", Rating: 8.1,
	}
	meta.enrichMovie(data)
	if data.Directors[0] != "Kept Director" || len(data.Cast) != 1 || data.Cast[0].CharacterName != "Role" ||
		data.BackgroundURL != "kept.jpg" || data.YouTubeTrailerID != "kept" || data.Rating != 8.1 {
		t.Errorf("existing data was overwritten: %+v", data)
	}
}

func TestCinemetaSeriesAndErrors(t *testing.T) {
	s := cinemetaStub(t, map[string]string{
		"/meta/series/tt0903747.json": `{"meta":{"director":null,"imdbRating":"9.5","background":"bb.jpg","cast":["Bryan Cranston"]}}`,
		"/meta/movie/ttempty.json":    `{"meta":null}`,
	})
	meta, err := s.fetchCinemetaMeta("series", "tt0903747")
	if err != nil {
		t.Fatal(err)
	}
	data := &RichSeriesData{Title: "Breaking Bad"}
	meta.enrichSeries(data)
	if data.BackgroundURL != "bb.jpg" || data.Rating != 9.5 {
		t.Errorf("series enrichment: %+v", data)
	}

	if _, err := s.fetchCinemetaMeta("movie", "ttempty"); err == nil {
		t.Error("empty record returned no error")
	}
	if _, err := s.fetchCinemetaMeta("movie", "ttmissing"); err == nil {
		t.Error("404 returned no error")
	}
}
