package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"torrent-server/models"
)

// cinemetaBaseURL is Stremio's Cinemeta, the upstream behind our own metadata
// service. That service only relays the basic title (name, year, plot, poster);
// the full record — cast, director, writers, backdrop, trailer, rating — is
// read from here. Override with CINEMETA_META_URL.
var cinemetaBaseURL = func() string {
	if u := strings.TrimRight(os.Getenv("CINEMETA_META_URL"), "/"); u != "" {
		return u
	}
	return "https://v3-cinemeta.strem.io"
}()

// stringList decodes a JSON value that may be an array of strings, a single
// string, or null. Cinemeta is not consistent about which one it sends.
type stringList []string

func (l *stringList) UnmarshalJSON(b []byte) error {
	*l = nil
	var many []string
	if err := json.Unmarshal(b, &many); err == nil {
		*l = many
		return nil
	}
	var one string
	if err := json.Unmarshal(b, &one); err == nil && one != "" {
		*l = []string{one}
	}
	return nil // anything else: treat as absent rather than failing the record
}

type cinemetaMeta struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Description    string          `json:"description"`
	Year           json.RawMessage `json:"year"`
	Poster         string          `json:"poster"`
	Genres         stringList      `json:"genres"`
	Cast           stringList      `json:"cast"`
	Director       stringList      `json:"director"`
	Writer         stringList      `json:"writer"`
	Background     string          `json:"background"`
	ImdbRating     string          `json:"imdbRating"`
	Country        string          `json:"country"`
	Awards         string          `json:"awards"`
	TrailerStreams []struct {
		YtID string `json:"ytId"`
	} `json:"trailerStreams"`
}

// fetchCinemetaMeta reads the full Cinemeta record. kind is "movie" or "series".
func (s *IMDBService) fetchCinemetaMeta(kind, imdbID string) (*cinemetaMeta, error) {
	resp, err := s.client.Get(cinemetaBaseURL + "/meta/" + kind + "/" + imdbID + ".json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cinemeta returned %d", resp.StatusCode)
	}
	var body struct {
		Meta *cinemetaMeta `json:"meta"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	if body.Meta == nil || (body.Meta.ID != "" && body.Meta.ID != imdbID) {
		return nil, fmt.Errorf("cinemeta has no record for %s", imdbID)
	}
	return body.Meta, nil
}

func (m *cinemetaMeta) rating() float64 {
	r, _ := strconv.ParseFloat(strings.TrimSpace(m.ImdbRating), 64)
	return r
}

func (m *cinemetaMeta) trailer() string {
	for _, t := range m.TrailerStreams {
		if t.YtID != "" {
			return t.YtID
		}
	}
	return ""
}

// enrichMovie fills whatever the basic lookup left empty. It never replaces a
// value that is already set.
func (m *cinemetaMeta) enrichMovie(data *RichMovieData) {
	if data.Title == "" {
		data.Title = m.Name
	}
	if data.Plot == "" {
		data.Plot = m.Description
	}
	if data.PosterURL == "" {
		data.PosterURL = m.Poster
	}
	if len(data.Genres) == 0 {
		data.Genres = m.Genres
	}
	if data.Year == 0 {
		data.Year, _ = strconv.Atoi(strings.Trim(string(m.Year), "\""))
	}
	if len(data.Directors) == 0 {
		data.Directors = m.Director
	}
	if len(data.Writers) == 0 {
		data.Writers = m.Writer
	}
	if len(data.Cast) == 0 {
		for i, name := range m.Cast {
			if i == 10 {
				break
			}
			data.Cast = append(data.Cast, models.Cast{Name: name})
		}
	}
	if data.BackgroundURL == "" {
		data.BackgroundURL = m.Background
	}
	if data.YouTubeTrailerID == "" {
		data.YouTubeTrailerID = m.trailer()
	}
	if data.Rating == 0 {
		data.Rating = m.rating()
	}
	if data.Country == "" {
		data.Country = m.Country
	}
	if data.Awards == "" {
		data.Awards = m.Awards
	}
}

func (m *cinemetaMeta) enrichSeries(data *RichSeriesData) {
	if data.BackgroundURL == "" {
		data.BackgroundURL = m.Background
	}
	if data.Rating == 0 {
		data.Rating = m.rating()
	}
}
