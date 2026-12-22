package handlers

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"torrent-server/database"
	"torrent-server/models"
	"torrent-server/services"
)

func TestLocalSearchDoesNotImport(t *testing.T) {
	db, err := database.New(t.TempDir()+"/search.db", "")
	if err != nil {
		t.Fatal(err)
	}
	s := &models.Series{Title: "A Show", Year: 2023, ImdbCode: "tt2222222"}
	if err = db.CreateSeries(s); err != nil {
		t.Fatal(err)
	}
	api := NewAPIHandler(db)
	shows := NewSeriesHandler(db)
	// An unwired service makes accidental attempts to invoke online imports fail.
	api.SetSyncService(&services.SyncService{})
	shows.SetSyncService(&services.SyncService{})
	for _, q := range []string{"Show", "tt2222222", "Missing"} {
		api.ListMovies(httptest.NewRecorder(), httptest.NewRequest("GET", "/list_movies.json?query_term="+q, nil))
		shows.ListSeries(httptest.NewRecorder(), httptest.NewRequest("GET", "/list_series.json?query_term="+q, nil))
		w := httptest.NewRecorder()
		api.UnifiedSearch(w, httptest.NewRequest("GET", "/search.json?query="+q, nil))
		var got struct{ Data UnifiedSearchResponse }
		if err = json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if q != "Missing" && (len(got.Data.Series) != 1 || got.Data.Series[0].ID != s.ID) {
			t.Fatalf("%s: %s", q, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	NewRatingsHandler(db, nil).SyncSeries(w, httptest.NewRequest("POST", "/sync_series", strings.NewReader(`{"imdb_code":"tt1111111"}`)))
	showsAfter, e := db.AllSeries()
	if e != nil || len(showsAfter) != 1 || showsAfter[0].Title != s.Title {
		t.Fatal("unexpected series import", e)
	}
	movies, e := db.AllMovies()
	if e != nil || len(movies) != 0 {
		t.Fatal("unexpected movie import", e)
	}
}
