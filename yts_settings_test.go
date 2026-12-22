package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"torrent-server/database"
	"torrent-server/providers"
)

func TestMirrorSettings(t *testing.T) {
	original := providers.YTSBaseURL()
	defer providers.SetYTSBaseURL(original)
	db, e := database.New(t.TempDir()+"/test.db", "")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	worker := providers.NewYTSProvider()
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/list_movies.json" {
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		ioBody := `{"status":"ok","data":{"movie_count":1,"movies":[{"title":"Example","imdb_code":"tt1234567"}]}}`
		w.Write([]byte(ioBody))
	}))
	defer stub.Close()
	base := stub.URL + "/api/v2"
	call := func(h http.HandlerFunc, method, raw string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(method, "/", strings.NewReader(`{"mirror":"`+raw+`"}`)))
		return w
	}
	for _, raw := range []string{base, base + "/", " " + base + "// "} {
		for _, w := range []*httptest.ResponseRecorder{call(testYTSMirror, "POST", raw), call(saveYTSMirror(db), "PUT", raw)} {
			var result map[string]string
			if json.Unmarshal(w.Body.Bytes(), &result) != nil || w.Code != 200 || result["status"] != "ok" || result["mirror"] != base {
				t.Fatal(w.Code, w.Body.String())
			}
		}
	}
	hits, e := worker.SearchMoviesByQuery("Example", 1)
	if e != nil || len(hits) != 1 {
		t.Fatal(hits, e)
	}
	for _, bad := range []string{"not a URL/api/v2", "ftp://example.org/api/v2", "https://example.org/api/v1", "https://example.org/api/v2?x=bad", "https://user:password@example.org/api/v2"} {
		if call(saveYTSMirror(db), "PUT", bad).Code != 400 || !strings.Contains(call(testYTSMirror, "POST", bad).Body.String(), `"status":"error"`) {
			t.Fatal(bad)
		}
	}
	providers.SetYTSBaseURL(original)
	configureYTS(db)
	if providers.YTSBaseURL() != base {
		t.Fatal("saved mirror not restored")
	}
}

func TestCustomYTSMirror(t *testing.T) {
	const want = "https://movies-api.accel.li/api/v2"
	got, e := normalizeMirror(want + "/")
	if got != want || e != nil {
		t.Fatal(got, e)
	}
	if os.Getenv("OMNIUS_TEST_MIRROR") == "1" {
		old := providers.YTSBaseURL()
		defer providers.SetYTSBaseURL(old)
		db, err := database.New(t.TempDir()+"/custom.db", "")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, raw := range []string{want + "/", want} {
			for _, action := range []struct {
				method  string
				handler http.HandlerFunc
			}{{"POST", testYTSMirror}, {"PUT", saveYTSMirror(db)}} {
				w := httptest.NewRecorder()
				action.handler(w, httptest.NewRequest(action.method, "/", strings.NewReader(`{"mirror":"`+raw+`"}`)))
				var response map[string]string
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response["status"] != "ok" || response["mirror"] != want {
					t.Fatalf("%s: %s", action.method, w.Body.String())
				}
			}
		}
		if saved, e := db.SavedYTSMirror(); e != nil || saved != want {
			t.Fatal(saved, e)
		}
	}
}
func TestMirrorRejectsHTML(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>Not a movie listing</html>")) }))
	defer stub.Close()
	if probeYTS(stub.URL+"/api/v2") == nil {
		t.Fatal("HTML accepted")
	}
}
