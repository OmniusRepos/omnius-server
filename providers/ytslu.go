package providers

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// YTS.LU (en.yts.lu) exposes a PHP-style query API that the site's Nuxt frontend
// consumes:  https://en.yts.lu/?api=<action>&...
//
// It is a TMDB metadata proxy (poster/backdrop/still paths are TMDB image paths)
// bundled with a torrent-search endpoint that returns real magnet links/hashes.
// This provider is a thin, typed client over that surface — TV and movie.
//
// Confirmed actions:
//   tv_details      id                                  -> TV show metadata + seasons
//   season_details  id, season                          -> season metadata + episodes
//   torrents        mode, name, year, quality           -> {hits:[...]} magnet results
//   popular         mode, page, sort                    -> list
//   top_rated       mode, page, sort                    -> list
//   discover        mode, page, sort, genre, year       -> list
//   search          mode, q, page                       -> list
//   trending_all    mode, page, sort, time              -> mixed-media list (media_type)
//   upcoming        mode=movie, page, sort              -> list (+ dates)
//   now_playing     mode=movie, page, sort              -> list (+ dates)
//   on_the_air      mode=tv, page, sort                 -> list
//   airing_today    mode=tv, page, sort                 -> list

// YTSLUBaseURL is the yts.lu API host (overridable for mirrors/testing).
var YTSLUBaseURL = "https://en.yts.lu"

// tmdbImageBase is the prefix for TMDB image paths returned by yts.lu.
const tmdbImageBase = "https://image.tmdb.org/t/p/"

// ytsluUserAgent is sent on every request; yts.lu rejects the default Go UA.
const ytsluUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) " +
	"AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36"

var ytsluClient = &http.Client{Timeout: 20 * time.Second}

type YTSLUProvider struct {
	baseURL string
}

func NewYTSLUProvider() *YTSLUProvider {
	return &YTSLUProvider{baseURL: YTSLUBaseURL}
}

func (p *YTSLUProvider) Name() string { return "YTS.LU" }

// --- shared sub-types ------------------------------------------------------

type YTSLUGenre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type YTSLUNetwork struct {
	ID            int    `json:"id"`
	Name          string `json:"name"`
	LogoPath      string `json:"logo_path"`
	OriginCountry string `json:"origin_country"`
}

type YTSLUPerson struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	ProfilePath string `json:"profile_path"`
}

// --- tv_details ------------------------------------------------------------

type YTSLUSeasonSummary struct {
	ID           int     `json:"id"`
	Name         string  `json:"name"`
	Overview     string  `json:"overview"`
	AirDate      string  `json:"air_date"`
	EpisodeCount int     `json:"episode_count"`
	SeasonNumber int     `json:"season_number"`
	VoteAverage  float64 `json:"vote_average"`
	PosterPath   string  `json:"poster_path"`
	PosterURL    string  `json:"poster_url"`
}

type YTSLUTVDetails struct {
	ID               int                  `json:"id"`
	Name             string               `json:"name"`
	OriginalName     string               `json:"original_name"`
	Overview         string               `json:"overview"`
	Tagline          string               `json:"tagline"`
	Status           string               `json:"status"`
	Type             string               `json:"type"`
	Homepage         string               `json:"homepage"`
	FirstAirDate     string               `json:"first_air_date"`
	LastAirDate      string               `json:"last_air_date"`
	Year             int                  `json:"year"`
	InProduction     bool                 `json:"in_production"`
	NumberOfSeasons  int                  `json:"number_of_seasons"`
	NumberOfEpisodes int                  `json:"number_of_episodes"`
	Popularity       float64              `json:"popularity"`
	VoteAverage      float64              `json:"vote_average"`
	VoteCount        int                  `json:"vote_count"`
	OriginCountry    []string             `json:"origin_country"`
	OriginalLanguage string               `json:"original_language"`
	PosterPath       string               `json:"poster_path"`
	BackdropPath     string               `json:"backdrop_path"`
	PosterURL        string               `json:"poster_url"`
	BackdropURL      string               `json:"backdrop_url"`
	Genres           []YTSLUGenre         `json:"genres"`
	Networks         []YTSLUNetwork       `json:"networks"`
	CreatedBy        []YTSLUPerson        `json:"created_by"`
	Seasons          []YTSLUSeasonSummary `json:"seasons"`
}

// GenreNames returns just the genre labels.
func (d YTSLUTVDetails) GenreNames() []string {
	names := make([]string, 0, len(d.Genres))
	for _, g := range d.Genres {
		names = append(names, g.Name)
	}
	return names
}

// NetworkName returns the first network name (the de-facto "network").
func (d YTSLUTVDetails) NetworkName() string {
	if len(d.Networks) > 0 {
		return d.Networks[0].Name
	}
	return ""
}

// --- season_details --------------------------------------------------------

type YTSLUEpisode struct {
	ID             int     `json:"id"`
	ShowID         int     `json:"show_id"`
	Name           string  `json:"name"`
	Overview       string  `json:"overview"`
	AirDate        string  `json:"air_date"`
	EpisodeNumber  int     `json:"episode_number"`
	SeasonNumber   int     `json:"season_number"`
	EpisodeType    string  `json:"episode_type"`
	ProductionCode string  `json:"production_code"`
	Runtime        int     `json:"runtime"`
	VoteAverage    float64 `json:"vote_average"`
	VoteCount      int     `json:"vote_count"`
	StillPath      string  `json:"still_path"`
	StillURL       string  `json:"still_url"`
}

type YTSLUSeasonDetails struct {
	ID           int            `json:"id"`
	Name         string         `json:"name"`
	Overview     string         `json:"overview"`
	AirDate      string         `json:"air_date"`
	SeasonNumber int            `json:"season_number"`
	VoteAverage  float64        `json:"vote_average"`
	PosterPath   string         `json:"poster_path"`
	PosterURL    string         `json:"poster_url"`
	Episodes     []YTSLUEpisode `json:"episodes"`
}

// --- torrents --------------------------------------------------------------

type ytsluTorrentsResponse struct {
	Hits []ytsluTorrentHit `json:"hits"`
}

type ytsluTorrentHit struct {
	Title     string `json:"title"`
	Seeds     int    `json:"seeds"`
	Peers     int    `json:"peers"`
	Bytes     int64  `json:"bytes"`
	MagnetURL string `json:"magnetUrl"`
	Hash      string `json:"hash"`
	Source    string `json:"source"`
}

// YTSLUTorrent is a torrent hit enriched with quality/size and the season/episode
// parsed from the release title (season/episode are 0 for season packs / movies).
type YTSLUTorrent struct {
	Title     string `json:"title"`
	Hash      string `json:"hash"`
	MagnetURL string `json:"magnet_url"`
	Quality   string `json:"quality"`
	Seeds     int    `json:"seeds"`
	Peers     int    `json:"peers"`
	Size      string `json:"size"`
	SizeBytes uint64 `json:"size_bytes"`
	Season    int    `json:"season"`
	Episode   int    `json:"episode"`
	Source    string `json:"source"`
}

// --- popular / top_rated / discover / search / trending / etc. -------------

// YTSLUListItem is the union of a TMDB movie and TV row. TV rows carry
// name/original_name/first_air_date/origin_country; movie rows carry
// title/original_title/release_date. trending_all rows also set media_type.
type YTSLUListItem struct {
	ID            int      `json:"id"`
	MediaType     string   `json:"media_type,omitempty"`
	Title         string   `json:"title,omitempty"`          // movie
	Name          string   `json:"name,omitempty"`           // tv
	OriginalTitle string   `json:"original_title,omitempty"` // movie
	OriginalName  string   `json:"original_name,omitempty"`  // tv
	Overview      string   `json:"overview"`
	ReleaseDate   string   `json:"release_date,omitempty"`   // movie
	FirstAirDate  string   `json:"first_air_date,omitempty"` // tv
	Year          int      `json:"year,omitempty"`
	GenreIDs      []int    `json:"genre_ids"`
	Genres        []string `json:"genres,omitempty"`
	Popularity    float64  `json:"popularity"`
	VoteAverage   float64  `json:"vote_average"`
	VoteCount     int      `json:"vote_count"`
	OriginCountry []string `json:"origin_country,omitempty"`
	OriginalLang  string   `json:"original_language,omitempty"`
	PosterPath    string   `json:"poster_path"`
	BackdropPath  string   `json:"backdrop_path"`
	PosterURL     string   `json:"poster_url"`
	BackdropURL   string   `json:"backdrop_url"`
}

// DisplayTitle returns the TV name or movie title, whichever is set.
func (i YTSLUListItem) DisplayTitle() string {
	if i.Name != "" {
		return i.Name
	}
	return i.Title
}

// Date returns first_air_date (tv) or release_date (movie).
func (i YTSLUListItem) Date() string {
	if i.FirstAirDate != "" {
		return i.FirstAirDate
	}
	return i.ReleaseDate
}

// kind classifies the row as "tv" or "movie".
func (i YTSLUListItem) kind() string {
	if i.MediaType != "" {
		return i.MediaType
	}
	if i.Name != "" || i.FirstAirDate != "" {
		return "tv"
	}
	return "movie"
}

type ytsluDateRange struct {
	Maximum string `json:"maximum"`
	Minimum string `json:"minimum"`
}

// YTSLUListResult is the shared response of every list endpoint.
type YTSLUListResult struct {
	Page         int             `json:"page"`
	TotalPages   int             `json:"total_pages"`
	TotalResults int             `json:"total_results"`
	Dates        *ytsluDateRange `json:"dates,omitempty"` // upcoming / now_playing
	Results      []YTSLUListItem `json:"results"`
}

// --- HTTP core -------------------------------------------------------------

func (p *YTSLUProvider) get(params url.Values, out any) error {
	endpoint := p.baseURL + "/?" + params.Encode()
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", ytsluUserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := ytsluClient.Do(req)
	if err != nil {
		return fmt.Errorf("YTS.LU request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("YTS.LU returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("YTS.LU read failed: %w", err)
	}

	// The API reports failures as {"error":"..."} with a 200 status.
	var apiErr struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &apiErr) == nil && apiErr.Error != "" {
		return fmt.Errorf("YTS.LU error: %s", apiErr.Error)
	}

	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("YTS.LU decode failed: %w", err)
	}
	return nil
}

// --- detail endpoints ------------------------------------------------------

// GetTVDetails fetches show metadata + season summaries for a TMDB show id.
func (p *YTSLUProvider) GetTVDetails(id int) (*YTSLUTVDetails, error) {
	params := url.Values{}
	params.Set("api", "tv_details")
	params.Set("id", strconv.Itoa(id))

	var d YTSLUTVDetails
	if err := p.get(params, &d); err != nil {
		return nil, err
	}
	d.PosterURL = TMDBImageURL(d.PosterPath, "w500")
	d.BackdropURL = TMDBImageURL(d.BackdropPath, "w1280")
	d.Year = yearFromDate(d.FirstAirDate)
	for i := range d.Seasons {
		d.Seasons[i].PosterURL = TMDBImageURL(d.Seasons[i].PosterPath, "w342")
	}
	return &d, nil
}

// GetSeasonDetails fetches a single season (with episodes) for a show id.
func (p *YTSLUProvider) GetSeasonDetails(id, season int) (*YTSLUSeasonDetails, error) {
	params := url.Values{}
	params.Set("api", "season_details")
	params.Set("id", strconv.Itoa(id))
	params.Set("season", strconv.Itoa(season))

	var s YTSLUSeasonDetails
	if err := p.get(params, &s); err != nil {
		return nil, err
	}
	s.PosterURL = TMDBImageURL(s.PosterPath, "w342")
	for i := range s.Episodes {
		s.Episodes[i].StillURL = TMDBImageURL(s.Episodes[i].StillPath, "w300")
	}
	return &s, nil
}

// --- torrents --------------------------------------------------------------

// SearchTorrents queries the torrents endpoint. mode is "tv" or "movie";
// quality is e.g. "all", "1080p", "720p". Season packs / movies report
// season=0 / episode=0.
func (p *YTSLUProvider) SearchTorrents(mode, name string, year int, quality string) ([]YTSLUTorrent, error) {
	if mode == "" {
		mode = "tv"
	}
	if quality == "" {
		quality = "all"
	}
	params := url.Values{}
	params.Set("api", "torrents")
	params.Set("mode", mode)
	params.Set("name", name)
	if year > 0 {
		params.Set("year", strconv.Itoa(year))
	}
	params.Set("quality", quality)

	var resp ytsluTorrentsResponse
	if err := p.get(params, &resp); err != nil {
		return nil, err
	}

	out := make([]YTSLUTorrent, 0, len(resp.Hits))
	for _, h := range resp.Hits {
		if h.Hash == "" {
			continue
		}
		season, episode := ParseSeasonEpisode(h.Title)
		out = append(out, YTSLUTorrent{
			Title:     h.Title,
			Hash:      strings.ToUpper(h.Hash),
			MagnetURL: h.MagnetURL,
			Quality:   detectQuality(h.Title),
			Seeds:     h.Seeds,
			Peers:     h.Peers,
			Size:      formatSize(uint64(h.Bytes)),
			SizeBytes: uint64(h.Bytes),
			Season:    season,
			Episode:   episode,
			Source:    h.Source,
		})
	}
	return out, nil
}

// --- list endpoints --------------------------------------------------------

func (p *YTSLUProvider) list(action, mode string, page int, extra url.Values) (*YTSLUListResult, error) {
	params := url.Values{}
	params.Set("api", action)
	if mode != "" {
		params.Set("mode", mode)
	}
	if page < 1 {
		page = 1
	}
	params.Set("page", strconv.Itoa(page))
	for k, vs := range extra {
		for _, v := range vs {
			params.Add(k, v)
		}
	}

	var res YTSLUListResult
	if err := p.get(params, &res); err != nil {
		return nil, err
	}
	for i := range res.Results {
		it := &res.Results[i]
		it.PosterURL = TMDBImageURL(it.PosterPath, "w342")
		it.BackdropURL = TMDBImageURL(it.BackdropPath, "w780")
		it.Year = yearFromDate(it.Date())
		it.Genres = tmdbGenreNames(it.GenreIDs)
		if it.MediaType == "" {
			it.MediaType = it.kind()
		}
	}
	return &res, nil
}

// Popular returns the popular list for "tv" or "movie".
func (p *YTSLUProvider) Popular(mode string, page int, sort string) (*YTSLUListResult, error) {
	return p.list("popular", mode, page, sortParam(sort))
}

// TopRated returns the top-rated list for "tv" or "movie".
func (p *YTSLUProvider) TopRated(mode string, page int, sort string) (*YTSLUListResult, error) {
	return p.list("top_rated", mode, page, sortParam(sort))
}

// Discover returns a filtered list. genre is a TMDB genre id ("" = any);
// year is a release/first-air year (0 = any).
func (p *YTSLUProvider) Discover(mode string, page int, sort, genre string, year int) (*YTSLUListResult, error) {
	extra := sortParam(sort)
	if genre != "" {
		extra.Set("genre", genre)
	}
	extra.Set("year", strconv.Itoa(year))
	return p.list("discover", mode, page, extra)
}

// Search runs a title search for "tv" or "movie".
func (p *YTSLUProvider) Search(mode, query string, page int) (*YTSLUListResult, error) {
	extra := url.Values{}
	extra.Set("q", query)
	return p.list("search", mode, page, extra)
}

// TrendingAll returns the mixed-media trending list. timeWindow is "day" or
// "week" (defaults to "week"). Rows carry media_type.
func (p *YTSLUProvider) TrendingAll(mode string, page int, sort, timeWindow string) (*YTSLUListResult, error) {
	extra := sortParam(sort)
	if timeWindow == "" {
		timeWindow = "week"
	}
	extra.Set("time", timeWindow)
	return p.list("trending_all", mode, page, extra)
}

// Upcoming returns upcoming movies.
func (p *YTSLUProvider) Upcoming(page int, sort string) (*YTSLUListResult, error) {
	return p.list("upcoming", "movie", page, sortParam(sort))
}

// NowPlaying returns movies now in theaters.
func (p *YTSLUProvider) NowPlaying(page int, sort string) (*YTSLUListResult, error) {
	return p.list("now_playing", "movie", page, sortParam(sort))
}

// OnTheAir returns TV shows currently airing.
func (p *YTSLUProvider) OnTheAir(page int, sort string) (*YTSLUListResult, error) {
	return p.list("on_the_air", "tv", page, sortParam(sort))
}

// AiringToday returns TV shows airing today.
func (p *YTSLUProvider) AiringToday(page int, sort string) (*YTSLUListResult, error) {
	return p.list("airing_today", "tv", page, sortParam(sort))
}

// --- TorrentProvider interface ---------------------------------------------

// SearchMovie satisfies TorrentProvider using the movie torrents endpoint.
func (p *YTSLUProvider) SearchMovie(title string, year int) ([]TorrentResult, error) {
	hits, err := p.SearchTorrents("movie", title, year, "all")
	if err != nil {
		return nil, err
	}
	return ytsluToTorrentResults(hits, 0, 0), nil
}

// SearchSeries satisfies TorrentProvider using the tv torrents endpoint,
// optionally filtering to a season/episode (season packs are kept).
func (p *YTSLUProvider) SearchSeries(title string, season, episode int) ([]TorrentResult, error) {
	hits, err := p.SearchTorrents("tv", title, 0, "all")
	if err != nil {
		return nil, err
	}
	return ytsluToTorrentResults(hits, season, episode), nil
}

func ytsluToTorrentResults(hits []YTSLUTorrent, season, episode int) []TorrentResult {
	var results []TorrentResult
	for _, h := range hits {
		if season > 0 && h.Season != 0 && h.Season != season {
			continue
		}
		if episode > 0 && h.Episode != 0 && h.Episode != episode {
			continue
		}
		results = append(results, TorrentResult{
			Title:     h.Title,
			Hash:      h.Hash,
			MagnetURL: h.MagnetURL,
			Quality:   h.Quality,
			Type:      "web",
			Seeds:     uint(h.Seeds),
			Peers:     uint(h.Peers),
			Size:      h.Size,
			SizeBytes: h.SizeBytes,
			Source:    "YTS.LU",
		})
	}
	return results
}

// --- helpers ---------------------------------------------------------------

// TMDBImageURL builds a full image URL from a TMDB path ("" -> "").
func TMDBImageURL(path, size string) string {
	if path == "" {
		return ""
	}
	if size == "" {
		size = "original"
	}
	return tmdbImageBase + size + path
}

func yearFromDate(date string) int {
	if len(date) < 4 {
		return 0
	}
	y, err := strconv.Atoi(date[:4])
	if err != nil {
		return 0
	}
	return y
}

func sortParam(sort string) url.Values {
	if sort == "" {
		sort = "popularity.desc"
	}
	v := url.Values{}
	v.Set("sort", sort)
	return v
}

// tmdbGenres maps TMDB genre ids (movie + tv) to names. List endpoints return
// only genre_ids, so we resolve them locally.
var tmdbGenres = map[int]string{
	28:    "Action",
	12:    "Adventure",
	16:    "Animation",
	35:    "Comedy",
	80:    "Crime",
	99:    "Documentary",
	18:    "Drama",
	10751: "Family",
	14:    "Fantasy",
	36:    "History",
	27:    "Horror",
	10402: "Music",
	9648:  "Mystery",
	10749: "Romance",
	878:   "Science Fiction",
	10770: "TV Movie",
	53:    "Thriller",
	10752: "War",
	37:    "Western",
	10759: "Action & Adventure",
	10762: "Kids",
	10763: "News",
	10764: "Reality",
	10765: "Sci-Fi & Fantasy",
	10766: "Soap",
	10767: "Talk",
	10768: "War & Politics",
}

func tmdbGenreNames(ids []int) []string {
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		if name, ok := tmdbGenres[id]; ok {
			names = append(names, name)
		}
	}
	return names
}
