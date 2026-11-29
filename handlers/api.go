package handlers

import (
	"time"
	"math/rand"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"torrent-server/database"
	"torrent-server/models"
	"torrent-server/services"
)

type APIHandler struct {
	db          *database.DB
	syncService *services.SyncService
	healService *services.HealService
}

// SetHealService wires self-heal so opening a broken movie queues a repair.
func (h *APIHandler) SetHealService(s *services.HealService) {
	h.healService = s
}

func NewAPIHandler(db *database.DB) *APIHandler {
	return &APIHandler{db: db}
}

// SetSyncService wires the sync service for online-search auto-import.
func (h *APIHandler) SetSyncService(s *services.SyncService) {
	h.syncService = s
}

// ListMovies handles GET /api/v2/list_movies.json
func (h *APIHandler) ListMovies(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	filter := database.MovieFilter{
		Limit:         parseInt(q.Get("limit"), 20),
		Page:          parseInt(q.Get("page"), 1),
		Quality:       q.Get("quality"),
		MinimumRating: parseFloat(q.Get("minimum_rating"), 0),
		QueryTerm:     q.Get("query_term"),
		Genre:         q.Get("genre"),
		SortBy:        q.Get("sort_by"),
		OrderBy:       q.Get("order_by"),
		Year:          parseInt(q.Get("year"), 0),
		MinimumYear:   parseInt(q.Get("minimum_year"), 0),
		MaximumYear:   parseInt(q.Get("maximum_year"), 0),
		Status:        q.Get("status"), // "available", "coming_soon", or "" for all
	}

	movies, totalCount, err := h.db.ListMovies(filter)
	if err != nil {
		writeError(w, "Failed to fetch movies: "+err.Error())
		return
	}

	// Auto-import from YTS when searching and local matches are sparse.
	if h.syncService != nil && filter.QueryTerm != "" && totalCount < 3 {
		if _, err := h.syncService.SearchAndSyncFromYTS(filter.QueryTerm, 5); err == nil {
			movies, totalCount, _ = h.db.ListMovies(filter)
		}
	}

	if movies == nil {
		movies = []models.Movie{}
	}

	data := models.MovieListData{
		MovieCount: totalCount,
		Limit:      filter.Limit,
		PageNumber: filter.Page,
		Movies:     movies,
	}

	writeSuccess(w, data)
}

// SearchOnline handles GET /api/v2/search_online.json?query_term=X — explicit
// trigger that searches YTS and imports new matches, then returns the refreshed
// local list for the same query.
func (h *APIHandler) SearchOnline(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("query_term"))
	if query == "" {
		writeError(w, "query_term is required")
		return
	}
	if h.syncService == nil {
		writeError(w, "sync service unavailable")
		return
	}

	synced, syncErr := h.syncService.SearchAndSyncFromYTS(query, parseInt(q.Get("limit"), 5))
	filter := database.MovieFilter{
		Limit:     parseInt(q.Get("limit"), 20),
		Page:      parseInt(q.Get("page"), 1),
		QueryTerm: query,
	}
	movies, totalCount, _ := h.db.ListMovies(filter)
	if movies == nil {
		movies = []models.Movie{}
	}

	data := map[string]interface{}{
		"movie_count":  totalCount,
		"limit":        filter.Limit,
		"page_number":  filter.Page,
		"movies":       movies,
		"synced_count": len(synced),
	}
	if syncErr != nil {
		data["sync_error"] = syncErr.Error()
	}
	writeSuccess(w, data)
}

// MovieDetails handles GET /api/v2/movie_details.json
func (h *APIHandler) MovieDetails(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	var movie *models.Movie
	var err error

	movieID := parseInt(q.Get("movie_id"), 0)
	imdbID := q.Get("imdb_id")

	if movieID > 0 {
		movie, err = h.db.GetMovie(uint(movieID))
	} else if imdbID != "" {
		movie, err = h.db.GetMovieByIMDB(imdbID)
	} else {
		writeError(w, "movie_id or imdb_id is required")
		return
	}

	if err != nil || movie == nil {
		writeError(w, "Movie not found")
		return
	}

	// Self-heal: if this movie lacks details or playable torrents, repair it in
	// the background (rate-limited per movie) so the next open is better.
	if h.healService != nil {
		h.healService.HealMovieIfBroken(movie)
	}

	data := models.MovieDetailsData{
		Movie: *movie,
	}

	writeSuccess(w, data)
}

// dailyTop builds a "top today" list: the watched titles first (in the order
// given, without repeats), then titles from pool in an order that is stable
// within one day and different the next, until limit is reached.
func dailyTop(watched, pool []models.Movie, limit int, day time.Time) []models.Movie {
	if limit <= 0 {
		limit = 10
	}
	out := make([]models.Movie, 0, limit)
	seen := map[uint]bool{}
	for _, m := range watched {
		if len(out) == limit {
			return out
		}
		if !seen[m.ID] {
			seen[m.ID] = true
			out = append(out, m)
		}
	}

	rest := make([]models.Movie, 0, len(pool))
	for _, m := range pool {
		if !seen[m.ID] {
			seen[m.ID] = true
			rest = append(rest, m)
		}
	}
	// Seeded by the calendar day: everyone sees the same list all day.
	y, mo, d := day.Date()
	rng := rand.New(rand.NewSource(int64(y)*10000 + int64(mo)*100 + int64(d)))
	rng.Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
	for _, m := range rest {
		if len(out) == limit {
			break
		}
		out = append(out, m)
	}
	return out
}

// homeRowSort picks the ordering for a genre/general home row.
//
// Rows sorted by rating all surface the same handful of top-rated titles and
// never change, so a row configured with the default "rating" sort (or none)
// shows the latest added titles first instead; the row's minimum rating still
// applies as the quality floor. "Top rated"/"Top 10" rows are not affected,
// and any other explicitly configured sort (year, title, …) is honoured.
func homeRowSort(sortBy, orderBy, latestColumn string) (string, string) {
	if sortBy == "" || sortBy == "rating" {
		return latestColumn, "desc"
	}
	return sortBy, orderBy
}

// HomeMovieSlim is a lightweight movie for home section cards (no torrents, synopsis, cast, etc.)
type HomeMovieSlim struct {
	ID               uint    `json:"id"`
	Title            string  `json:"title"`
	Year             uint    `json:"year"`
	Rating           float32 `json:"rating"`
	MediumCoverImage string  `json:"medium_cover_image"`
}

// HomeMovieHero has more fields for the hero slider display
type HomeMovieHero struct {
	ID                      uint     `json:"id"`
	Title                   string   `json:"title"`
	Year                    uint     `json:"year"`
	Rating                  float32  `json:"rating"`
	Runtime                 uint     `json:"runtime"`
	Genres                  []string `json:"genres"`
	Summary                 string   `json:"summary"`
	BackgroundImage         string   `json:"background_image"`
	BackgroundImageOriginal string   `json:"background_image_original,omitempty"`
	MediumCoverImage        string   `json:"medium_cover_image"`
	LargeCoverImage         string   `json:"large_cover_image"`
}

// HomeSectionResponse is the response format for home sections
type HomeSectionResponse struct {
	ID          string           `json:"id"`
	Title       string           `json:"title"`
	Type        string           `json:"type"`         // data source: recent, top_rated, genre, curated_list, query
	DisplayType string           `json:"display_type"` // UI layout: carousel, grid, featured, hero, banner, slider
	ContentType string           `json:"content_type"` // "movie" (default) or "series"
	Movies      []HomeMovieSlim  `json:"movies,omitempty"`
	Series      []HomeSeriesSlim `json:"series,omitempty"`
}

// HomeSeriesSlim is the compact series shape for home rows
type HomeSeriesSlim struct {
	ID          uint    `json:"id"`
	Title       string  `json:"title"`
	Year        uint    `json:"year"`
	Rating      float32 `json:"rating"`
	PosterImage string  `json:"poster_image"`
}

func toSlimSeries(s models.Series) HomeSeriesSlim {
	return HomeSeriesSlim{
		ID:          s.ID,
		Title:       s.Title,
		Year:        s.Year,
		Rating:      s.Rating,
		PosterImage: s.PosterImage,
	}
}

func toSlimSeriesList(list []models.Series) []HomeSeriesSlim {
	slim := make([]HomeSeriesSlim, len(list))
	for i, s := range list {
		slim[i] = toSlimSeries(s)
	}
	return slim
}

func toSlimMovie(m models.Movie) HomeMovieSlim {
	return HomeMovieSlim{
		ID:               m.ID,
		Title:            m.Title,
		Year:             m.Year,
		Rating:           m.Rating,
		MediumCoverImage: m.MediumCoverImage,
	}
}

func toSlimMovies(movies []models.Movie) []HomeMovieSlim {
	slim := make([]HomeMovieSlim, len(movies))
	for i, m := range movies {
		slim[i] = toSlimMovie(m)
	}
	return slim
}

func toHeroMovie(m models.Movie) HomeMovieHero {
	return HomeMovieHero{
		ID:                      m.ID,
		Title:                   m.Title,
		Year:                    m.Year,
		Rating:                  m.Rating,
		Runtime:                 m.Runtime,
		Genres:                  m.Genres,
		Summary:                 m.Summary,
		BackgroundImage:         m.BackgroundImage,
		BackgroundImageOriginal: m.BackgroundImageOriginal,
		MediumCoverImage:        m.MediumCoverImage,
		LargeCoverImage:         m.LargeCoverImage,
	}
}

// Home handles GET /api/v2/home.json - returns home page content
func (h *APIHandler) Home(w http.ResponseWriter, r *http.Request) {
	var sections []HomeSectionResponse

	// Get configured home sections from database
	dbSections, err := h.db.ListHomeSections(false)
	if err != nil || len(dbSections) == 0 {
		// Fallback to default sections if none configured
		sections = h.getDefaultHomeSections()
	} else {
		// Build sections from database config
		for _, s := range dbSections {
			var movies []models.Movie

			// Hero/Banner sections with specific content_id — skip from sections (handled in hero_slider)
			if (s.DisplayType == "hero" || s.DisplayType == "banner") && s.ContentID != nil {
				continue
			}

			// Series-based query sections (content_type=="series"). Mirrors the
			// movie mapping but reads from ListSeries, so a home row can be a TV
			// shows carousel/grid.
			if s.ContentType == "series" {
				var series []models.Series
				seriesSort, seriesOrder := homeRowSort(s.SortBy, s.OrderBy, "date_added")
				switch s.SectionType {
				case "recent":
					series, _, _ = h.db.ListSeries(database.SeriesFilter{Limit: s.LimitCount, Page: 1, SortBy: "date_added", OrderBy: "desc"})
				case "genre":
					series, _, _ = h.db.ListSeries(database.SeriesFilter{Limit: s.LimitCount, Page: 1, Genre: s.Genre, MinimumRating: s.MinimumRating, SortBy: seriesSort, OrderBy: seriesOrder})
				case "top_rated":
					series, _, _ = h.db.ListSeries(database.SeriesFilter{Limit: s.LimitCount, Page: 1, MinimumRating: s.MinimumRating, SortBy: "rating", OrderBy: "desc"})
				default:
					series, _, _ = h.db.ListSeries(database.SeriesFilter{Limit: s.LimitCount, Page: 1, Genre: s.Genre, MinimumRating: s.MinimumRating, SortBy: seriesSort, OrderBy: seriesOrder})
				}
				if len(series) > 0 {
					sections = append(sections, HomeSectionResponse{
						ID:          s.SectionID,
						Title:       s.Title,
						Type:        s.SectionType,
						DisplayType: s.DisplayType,
						ContentType: "series",
						Series:      toSlimSeriesList(series),
					})
				}
				continue
			}

			// Query-based sections (carousel, grid, featured, top10)
			movieSort, movieOrder := homeRowSort(s.SortBy, s.OrderBy, "date_uploaded")
			switch s.SectionType {
			case "top_viewed":
				movies, _ = h.db.GetTopMovies(7, s.Genre, s.LimitCount)
			case "recent":
				movies, _, _ = h.db.ListMovies(database.MovieFilter{
					Limit:   s.LimitCount,
					Page:    1,
					SortBy:  "date_uploaded",
					OrderBy: "desc",
				})
			case "top_rated":
				if s.DisplayType == "top10" {
					// A "Top 10 Today" ranked purely by rating never changes.
					// Lead with what was actually watched (today, then this
					// week) and fill the rest from a daily rotation of the
					// best-rated titles.
					today, _ := h.db.GetTopMovies(1, "", s.LimitCount)
					week, _ := h.db.GetTopMovies(7, "", s.LimitCount)
					pool, _, _ := h.db.ListMovies(database.MovieFilter{
						Limit:         50,
						Page:          1,
						MinimumRating: s.MinimumRating,
						SortBy:        "rating",
						OrderBy:       "desc",
					})
					movies = dailyTop(append(today, week...), pool, s.LimitCount, time.Now().UTC())
					break
				}
				movies, _, _ = h.db.ListMovies(database.MovieFilter{
					Limit:         s.LimitCount,
					Page:          1,
					MinimumRating: s.MinimumRating,
					SortBy:        "rating",
					OrderBy:       "desc",
				})
			case "genre":
				movies, _, _ = h.db.ListMovies(database.MovieFilter{
					Limit:         s.LimitCount,
					Page:          1,
					Genre:         s.Genre,
					MinimumRating: s.MinimumRating,
					SortBy:        movieSort,
					OrderBy:       movieOrder,
				})
			case "curated_list":
				if s.CuratedListID != nil {
					list, err := h.db.GetCuratedListByID(*s.CuratedListID)
					if err == nil {
						movies, _ = h.db.GetCuratedListMovies(list)
					}
				}
			default:
				movies, _, _ = h.db.ListMovies(database.MovieFilter{
					Limit:         s.LimitCount,
					Page:          1,
					MinimumRating: s.MinimumRating,
					Genre:         s.Genre,
					SortBy:        movieSort,
					OrderBy:       movieOrder,
				})
			}

			if len(movies) > 0 {
				sections = append(sections, HomeSectionResponse{
					ID:          s.SectionID,
					Title:       s.Title,
					Type:        s.SectionType,
					DisplayType: s.DisplayType,
					ContentType: "movie",
					Movies:      toSlimMovies(movies),
				})
			}
		}
	}

	// Build hero slider from all hero/banner sections
	var heroSlider []HomeMovieHero
	for _, s := range dbSections {
		if (s.DisplayType == "hero" || s.DisplayType == "banner" || s.DisplayType == "slider") && s.ContentID != nil {
			if s.ContentType == "movie" {
				movie, err := h.db.GetMovie(*s.ContentID)
				if err == nil && movie != nil {
					heroSlider = append(heroSlider, toHeroMovie(*movie))
				}
			}
		}
	}

	// If no hero movies configured, use top 5 rated
	if len(heroSlider) == 0 {
		topMovies, _, _ := h.db.ListMovies(database.MovieFilter{
			Limit:         5,
			Page:          1,
			MinimumRating: 8.0,
			SortBy:        "rating",
			OrderBy:       "desc",
		})
		for _, m := range topMovies {
			heroSlider = append(heroSlider, toHeroMovie(m))
		}
	}

	writeSuccess(w, map[string]interface{}{
		"sections":    sections,
		"hero_slider": heroSlider,
	})
}

// getDefaultHomeSections returns fallback sections when none are configured
func (h *APIHandler) getDefaultHomeSections() []HomeSectionResponse {
	var sections []HomeSectionResponse

	// Recently Added
	recentMovies, _, _ := h.db.ListMovies(database.MovieFilter{
		Limit: 10, Page: 1, SortBy: "date_uploaded", OrderBy: "desc",
	})
	if len(recentMovies) > 0 {
		sections = append(sections, HomeSectionResponse{ID: "recently_added", Title: "Recently Added", Type: "recent", DisplayType: "carousel", Movies: toSlimMovies(recentMovies)})
	}

	// Top Rated
	topRated, _, _ := h.db.ListMovies(database.MovieFilter{
		Limit: 10, Page: 1, MinimumRating: 7.0, SortBy: "rating", OrderBy: "desc",
	})
	if len(topRated) > 0 {
		sections = append(sections, HomeSectionResponse{ID: "top_rated", Title: "Top Rated", Type: "top_rated", DisplayType: "carousel", Movies: toSlimMovies(topRated)})
	}

	// Curated lists
	curatedLists, _ := h.db.ListCuratedLists(false)
	for _, list := range curatedLists {
		movies, _ := h.db.GetCuratedListMovies(&list)
		if len(movies) > 0 {
			sections = append(sections, HomeSectionResponse{ID: "curated_" + list.Slug, Title: list.Name, Type: "curated_list", DisplayType: "carousel", Movies: toSlimMovies(movies)})
		}
	}

	return sections
}

// MovieSuggestions handles GET /api/v2/movie_suggestions.json
func (h *APIHandler) MovieSuggestions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	movieID := parseInt(q.Get("movie_id"), 0)
	if movieID == 0 {
		writeError(w, "movie_id is required")
		return
	}

	movies, err := h.db.GetMovieSuggestions(uint(movieID), 4)
	if err != nil {
		movies = []models.Movie{}
	}

	data := models.MovieSuggestionsData{
		MovieCount: len(movies),
		Movies:     movies,
	}

	writeSuccess(w, data)
}

// FranchiseMovies handles GET /api/v2/franchise_movies.json
// Returns all movies in the same franchise as the given movie
func (h *APIHandler) FranchiseMovies(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	movieID := parseInt(q.Get("movie_id"), 0)
	if movieID == 0 {
		writeError(w, "movie_id is required")
		return
	}

	// Get the movie to find its franchise
	movie, err := h.db.GetMovie(uint(movieID))
	if err != nil {
		writeError(w, "Movie not found")
		return
	}

	if movie.Franchise == "" {
		// No franchise, return empty
		data := models.MovieSuggestionsData{
			MovieCount: 0,
			Movies:     []models.Movie{},
		}
		writeSuccess(w, data)
		return
	}

	movies, err := h.db.GetFranchiseMovies(uint(movieID), movie.Franchise)
	if err != nil {
		movies = []models.Movie{}
	}

	data := models.MovieSuggestionsData{
		MovieCount: len(movies),
		Movies:     movies,
	}

	writeSuccess(w, data)
}

// AvailabilityInfo represents availability status for a single movie
type AvailabilityInfo struct {
	Available bool   `json:"available"`
	Title     string `json:"title,omitempty"`
	ID        uint   `json:"id,omitempty"`
	Poster    string `json:"poster,omitempty"`
}

// CheckAvailability handles GET /api/v2/check_availability
// Returns availability status for multiple IMDB codes
// Used by Streamer app to check if "coming soon" movies are now available
func (h *APIHandler) CheckAvailability(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	// Get comma-separated IMDB codes
	imdbCodesParam := q.Get("imdb_codes")
	if imdbCodesParam == "" {
		writeError(w, "imdb_codes parameter is required")
		return
	}

	imdbCodes := splitAndTrim(imdbCodesParam)
	result := make(map[string]AvailabilityInfo)

	for _, imdbCode := range imdbCodes {
		if imdbCode == "" {
			continue
		}

		movie, err := h.db.GetMovieByIMDB(imdbCode)
		if err != nil || movie == nil {
			// Movie not found in database
			result[imdbCode] = AvailabilityInfo{Available: false}
			continue
		}

		// Movie is available if it has torrents and is not "coming_soon"
		hasContent := len(movie.Torrents) > 0 && movie.Status != "coming_soon"

		result[imdbCode] = AvailabilityInfo{
			Available: hasContent,
			Title:     movie.Title,
			ID:        movie.ID,
			Poster:    movie.MediumCoverImage,
		}
	}

	writeSuccess(w, result)
}

// splitAndTrim splits a comma-separated string and trims whitespace
func splitAndTrim(s string) []string {
	var result []string
	for _, part := range strings.Split(s, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

// SearchResult represents a unified search result
type SearchResult struct {
	Type string      `json:"type"` // "movie", "series", "channel"
	Data interface{} `json:"data"`
}

// UnifiedSearchResponse is the response for unified search
type UnifiedSearchResponse struct {
	Query    string         `json:"query"`
	Movies   []models.Movie `json:"movies"`
	Series   []models.Series `json:"series"`
	Channels []models.Channel `json:"channels"`
}

// UnifiedSearch handles GET /api/v2/search.json
// Searches across movies, series, and channels
func (h *APIHandler) UnifiedSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	query := q.Get("query")
	if query == "" {
		writeError(w, "query parameter is required")
		return
	}

	limit := parseInt(q.Get("limit"), 10)
	if limit > 50 {
		limit = 50
	}

	// Search movies
	movies, _, _ := h.db.ListMovies(database.MovieFilter{
		Limit:     limit,
		Page:      1,
		QueryTerm: query,
	})
	if movies == nil {
		movies = []models.Movie{}
	}

	// Search series (in-memory case-insensitive match below)
	series, _, _ := h.db.ListSeries(database.SeriesFilter{Limit: limit, Page: 1, QueryTerm: query})
	var matchedSeries []models.Series
	queryLower := strings.ToLower(query)
	for _, s := range series {
		if strings.Contains(strings.ToLower(s.Title), queryLower) {
			matchedSeries = append(matchedSeries, s)
			if len(matchedSeries) >= limit {
				break
			}
		}
	}
	if matchedSeries == nil {
		matchedSeries = []models.Series{}
	}

	// Search channels
	channels, _, _ := h.db.ListChannels(database.ChannelFilter{
		Limit:     limit,
		Page:      1,
		QueryTerm: query,
	})
	if channels == nil {
		channels = []models.Channel{}
	}

	response := UnifiedSearchResponse{
		Query:    query,
		Movies:   movies,
		Series:   matchedSeries,
		Channels: channels,
	}

	writeSuccess(w, response)
}

func writeSuccess(w http.ResponseWriter, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	response := models.ApiResponse[interface{}]{
		Status:        "ok",
		StatusMessage: "Query was successful",
		Data:          data,
	}

	json.NewEncoder(w).Encode(response)
}

func writeError(w http.ResponseWriter, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusBadRequest)

	response := models.NewErrorResponse(message)
	json.NewEncoder(w).Encode(response)
}

func parseInt(s string, defaultVal int) int {
	if s == "" {
		return defaultVal
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return defaultVal
	}
	return v
}

func parseFloat(s string, defaultVal float32) float32 {
	if s == "" {
		return defaultVal
	}
	v, err := strconv.ParseFloat(s, 32)
	if err != nil {
		return defaultVal
	}
	return float32(v)
}
