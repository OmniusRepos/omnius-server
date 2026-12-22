package services

import (
	"errors"
	"fmt"
	"gorm.io/gorm"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"torrent-server/database"
	"torrent-server/models"
	"torrent-server/providers"
)

type SyncService struct {
	ext             *providers.EXT
	packFiles       func(string) ([]packFile, error)
	alternates      []providers.TorrentProvider
	fetchMovie      func(string) (*RichMovieData, error)
	db              *database.DB
	providers       []providers.TorrentProvider
	imdb            *IMDBService
	ytslu           *providers.YTSLUProvider
	subtitleService *SubtitleService
	running         bool

	// One lock per IMDb id. A single global lock used to serialize every sync
	// behind whichever title was slowest, stalling unrelated requests.
	itemLocksMu sync.Mutex
	itemLocks   map[string]*sync.Mutex

	searchCache   map[string]time.Time
	searchCacheMu sync.Mutex
}

const searchCacheTTL = 5 * time.Minute

func NewSyncService(db *database.DB, subtitlesDir string) *SyncService {
	svc := &SyncService{
		db:              db,
		alternates:      []providers.TorrentProvider{providers.NewTPBProvider(), providers.NewL337xProvider()},
		imdb:            NewIMDBService(),
		ytslu:           providers.NewYTSLUProvider(),
		subtitleService: NewSubtitleServiceWithDB(db, subtitlesDir),
		providers: []providers.TorrentProvider{
			providers.NewYTSProvider(),
			providers.NewTPBProvider(),
			providers.NewL337xProvider(),
		},
		searchCache: make(map[string]time.Time),
		itemLocks:   make(map[string]*sync.Mutex),
	}
	if os.Getenv("EXT_ENABLED") == "1" {
		svc.ext = providers.NewEXT()
	}
	if endpoint := os.Getenv("TORZNAB_URL"); endpoint != "" {
		if p, err := providers.NewTorznab(endpoint, os.Getenv("TORZNAB_API_KEY")); err != nil {
			log.Print(err)
		} else {
			svc.alternates = append([]providers.TorrentProvider{p}, svc.alternates...)
			svc.providers = append([]providers.TorrentProvider{p}, svc.providers...)
		}
	}
	return svc
}

// lockItem locks the given catalog item and returns its unlock func.
func (s *SyncService) lockItem(key string) func() {
	s.itemLocksMu.Lock()
	m, ok := s.itemLocks[key]
	if !ok {
		m = &sync.Mutex{}
		s.itemLocks[key] = m
	}
	s.itemLocksMu.Unlock()
	m.Lock()
	return m.Unlock
}

// pruneSearchCache drops expired entries so the cache cannot grow without
// bound (its keys come from unauthenticated search queries). Caller holds
// searchCacheMu.
func (s *SyncService) pruneSearchCache() {
	if len(s.searchCache) < 500 {
		return
	}
	for k, t := range s.searchCache {
		if time.Since(t) >= searchCacheTTL {
			delete(s.searchCache, k)
		}
	}
}

// SearchAndSyncFromYTS queries YTS for a free-text term and syncs up to max hits.
// Results are cached per normalized query for searchCacheTTL to avoid spam.
// Returns the list of synced/updated movies.
func (s *SyncService) SearchAndSyncFromYTS(query string, max int) ([]models.Movie, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, nil
	}
	if max <= 0 {
		max = 5
	}

	s.searchCacheMu.Lock()
	if t, ok := s.searchCache[q]; ok && time.Since(t) < searchCacheTTL {
		s.searchCacheMu.Unlock()
		return nil, nil
	}
	s.pruneSearchCache()
	s.searchCache[q] = time.Now()
	s.searchCacheMu.Unlock()

	yts := providers.NewYTSProvider()
	hits, err := yts.SearchMoviesByQuery(query, max)
	if err != nil {
		return nil, err
	}

	synced := make([]models.Movie, 0, len(hits))
	for i, h := range hits {
		if i >= max {
			break
		}
		m, err := s.SyncMovie(h.ImdbCode)
		if err != nil {
			log.Printf("[SearchAndSync] %s (%s) failed: %v", h.Title, h.ImdbCode, err)
			continue
		}
		if m != nil {
			synced = append(synced, *m)
		}
	}
	log.Printf("[SearchAndSync] query=%q yts_hits=%d synced=%d", query, len(hits), len(synced))
	return synced, nil
}

// SearchAndSyncSeries queries IMDB for tvSeries matching query, filters to those
// with EZTV torrents, and syncs (+ refreshes) them. Cached per query like movies.
// Returns the list of synced/updated series.
func (s *SyncService) SearchAndSyncSeries(query string, max int) ([]models.Series, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, nil
	}
	if max <= 0 {
		max = 5
	}

	cacheKey := "series:" + q
	s.searchCacheMu.Lock()
	if t, ok := s.searchCache[cacheKey]; ok && time.Since(t) < searchCacheTTL {
		s.searchCacheMu.Unlock()
		return nil, nil
	}
	s.pruneSearchCache()
	s.searchCache[cacheKey] = time.Now()
	s.searchCacheMu.Unlock()

	titles, err := s.imdb.SearchTitles(query, "tvSeries")
	if err != nil {
		return nil, err
	}

	synced := make([]models.Series, 0, max)
	checked := 0
	for _, t := range titles {
		if len(synced) >= max {
			break
		}
		// Cap total IMDB lookups to avoid unbounded EZTV probes
		if checked >= max*3 {
			break
		}
		checked++

		imdbID := strings.TrimPrefix(t.ID, "tt")
		eztvHits, _ := providers.FetchEZTVTorrents(imdbID)
		hasTorrents := len(eztvHits) > 0
		if !hasTorrents {
			// Fallback: admit shows yts.lu has torrents for even when EZTV doesn't.
			ytsluHits, _ := s.ytslu.SearchTorrents("tv", t.PrimaryTitle, t.StartYear, "all")
			hasTorrents = len(ytsluHits) > 0
		}
		if !hasTorrents {
			continue
		}

		series, _, err := s.ensureSeries(t.ID)
		if err != nil {
			log.Printf("[SearchAndSyncSeries] %s (%s) sync failed: %v", t.PrimaryTitle, t.ID, err)
			continue
		}
		refreshed, err := s.RefreshSeries(series)
		if err != nil {
			log.Printf("[SearchAndSyncSeries] %s (%s) refresh failed: %v", t.PrimaryTitle, t.ID, err)
			// Keep the basic entry even if refresh fails
			synced = append(synced, *series)
			continue
		}
		synced = append(synced, *refreshed)
	}
	log.Printf("[SearchAndSyncSeries] query=%q imdb_hits=%d synced=%d", query, len(titles), len(synced))
	return synced, nil
}

// SyncMovie fetches metadata and torrents for a movie
func (s *SyncService) SyncMovie(imdbCode string) (*models.Movie, error) {
	m, _, err := s.ImportMovie(models.Movie{ImdbCode: imdbCode})
	return m, err
}

// ImportMovie resolves new imports against the canonical title before publishing.
// Existing imports may fill individual gaps without erasing richer fields.
func (s *SyncService) ImportMovie(in models.Movie) (*models.Movie, bool, error) {
	id := strings.ToLower(strings.TrimSpace(in.ImdbCode))
	if !database.ValidIMDbID(id) {
		return nil, false, errors.New("invalid movie IMDb ID")
	}
	defer s.lockItem(id)()
	old, err := s.db.GetMovieByIMDB(id)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, err
	}
	created := false
	if old == nil {
		m, e := s.movieDetails(id)
		if e != nil {
			return nil, false, e
		}
		if !database.CompleteMovie(m) {
			return nil, false, errors.New("incomplete movie metadata")
		}
		m.Franchise = in.Franchise
		m.ReleaseDate = in.ReleaseDate
		m.Torrents = s.movieSources(m)
		created, e = s.db.MergeMovie(*m)
		if e != nil {
			return nil, false, e
		}
	} else {
		if _, err = s.db.MergeMovie(in); err != nil {
			return nil, false, err
		}
		old, err = s.db.GetMovieByIMDB(id)
		if err != nil {
			return nil, false, err
		}
		if !database.CompleteMovie(old) {
			if err = s.repairMovieDetails(old); err != nil {
				log.Printf("movie details %s: %v", id, err)
			}
		}
		s.syncMovieTorrents(old)
	}
	m, err := s.db.GetMovieByIMDB(id)
	if err == nil && s.subtitleService != nil {
		go s.syncSubtitles(id)
	}
	return m, created, err
}

func (s *SyncService) repairMovieDetails(m *models.Movie) error {
	details, err := s.movieDetails(m.ImdbCode)
	if err != nil {
		return err
	}
	if _, err = s.db.MergeMovie(*details); err != nil {
		return err
	}
	fresh, err := s.db.GetMovieByIMDB(m.ImdbCode)
	if err == nil {
		*m = *fresh
	}
	return err
}

func (s *SyncService) movieDetails(imdbCode string) (*models.Movie, error) {
	fetch := s.fetchMovie
	if fetch == nil {
		fetch = s.imdb.FetchRichData
	}
	richData, err := fetch(imdbCode)
	if err != nil {
		return nil, fmt.Errorf("fetch movie details: %w", err)
	}
	movie := richData.ToMovie(imdbCode)
	// Set additional data from rich response
	if len(richData.Directors) > 0 {
		movie.Director = richData.Directors[0]
	}
	movie.Writers = richData.Writers
	movie.Cast = richData.Cast
	movie.Budget = richData.Budget
	movie.BoxOfficeGross = richData.BoxOfficeGross
	movie.AllImages = richData.AllImages
	movie.Provider = "imdb"
	movie.ContentType = "movie"
	log.Printf("Fetched rich data from IMDB for %s", imdbCode)

	return movie, nil
}

// ScanAllMovieTorrents checks YTS for new torrents for all movies in the DB
func (s *SyncService) ScanAllMovieTorrents() (scanned, added, skipped int) {
	movies, err := s.db.AllMovies() // ListMovies caps a page at 50 rows
	if err != nil {
		log.Printf("[ScanTorrents] Failed to list movies: %v", err)
		return
	}

	total := len(movies)
	for i, movie := range movies {
		if movie.ImdbCode == "" {
			skipped++
			continue
		}

		log.Printf("[ScanTorrents] [%d/%d] Checking %s (%s)...", i+1, total, movie.Title, movie.ImdbCode)

		beforeCount := len(movie.Torrents)
		s.SyncMovieTorrents(&movie)

		// Re-fetch to get updated torrent count
		updated, err := s.db.GetMovieByIMDB(movie.ImdbCode)
		if err == nil && updated != nil {
			newTorrents := len(updated.Torrents) - beforeCount
			if newTorrents > 0 {
				added += newTorrents
				log.Printf("[ScanTorrents]   Found %d new torrent(s)", newTorrents)

				// If movie was coming_soon and now has torrents, mark as available
				if updated.Status == "coming_soon" {
					updated.Status = "available"
					s.db.UpdateMovie(updated)
					log.Printf("[ScanTorrents]   Marked %s as available", movie.Title)
				}
			}
		}
		scanned++

		// Rate limiting
		time.Sleep(500 * time.Millisecond)
	}

	log.Printf("[ScanTorrents] Done: %d scanned, %d new torrents added, %d skipped", scanned, added, skipped)
	return
}

// RefreshAllMovies refreshes all movies in the database
func (s *SyncService) RefreshAllMovies() {
	log.Println("Starting refresh all movies...")

	movies, err := s.db.AllMovies() // ListMovies caps a page at 50 rows
	if err != nil {
		log.Printf("Failed to list movies: %v", err)
		return
	}

	total := len(movies)
	refreshed := 0
	failed := 0

	for i, movie := range movies {
		if movie.ImdbCode == "" {
			log.Printf("[%d/%d] Skipping %s - no IMDB code", i+1, total, movie.Title)
			continue
		}

		log.Printf("[%d/%d] Refreshing %s (%s)...", i+1, total, movie.Title, movie.ImdbCode)
		_, err := s.RefreshMovie(&movie)
		if err != nil {
			log.Printf("  Failed: %v", err)
			failed++
		} else {
			log.Printf("  Done")
			refreshed++
		}

		// Rate limiting - don't hammer the APIs
		time.Sleep(2 * time.Second)
	}

	log.Printf("Refresh all movies completed: %d refreshed, %d failed, %d total", refreshed, failed, total)
}

// RefreshAllSeries refreshes all series in the database
func (s *SyncService) RefreshAllSeries() {
	log.Println("Starting refresh all TV series...")

	seriesList, err := s.db.AllSeries() // ListSeries caps a page at 50 rows
	if err != nil {
		log.Printf("Failed to list series: %v", err)
		return
	}

	total := len(seriesList)
	refreshed := 0
	failed := 0

	for i, series := range seriesList {
		if series.ImdbCode == "" {
			log.Printf("[%d/%d] Skipping %s - no IMDB code", i+1, total, series.Title)
			continue
		}

		log.Printf("[%d/%d] Refreshing %s (%s)...", i+1, total, series.Title, series.ImdbCode)
		_, err := s.RefreshSeries(&series)
		if err != nil {
			log.Printf("  Failed: %v", err)
			failed++
		} else {
			log.Printf("  Done")
			refreshed++
		}

		// Rate limiting - don't hammer the APIs
		time.Sleep(3 * time.Second)
	}

	log.Printf("Refresh all TV series completed: %d refreshed, %d failed, %d total", refreshed, failed, total)
}

// RefreshMovie re-fetches data for an existing movie
func (s *SyncService) RefreshMovie(movie *models.Movie) (*models.Movie, error) {
	defer s.lockItem(movie.ImdbCode)()

	if movie.ImdbCode == "" {
		return nil, fmt.Errorf("movie has no IMDB code")
	}

	// Fetch rich data from IMDB
	richData, err := s.imdb.FetchRichData(movie.ImdbCode)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch from IMDB: %w", err)
	}

	// Update movie with rich data. Never replace a value we already have with
	// an empty one: a partial upstream response must not blank out a title,
	// year, genres or plot (that is how items end up with "no details").
	if richData.Title != "" {
		movie.Title = richData.Title
	}
	if richData.OriginalTitle != "" {
		movie.TitleEnglish = richData.OriginalTitle
	}
	if richData.Year > 0 {
		movie.Year = uint(richData.Year)
	}
	if richData.Runtime > 0 {
		movie.Runtime = uint(richData.Runtime)
	}
	if len(richData.Genres) > 0 {
		movie.Genres = richData.Genres
	}
	if richData.Plot != "" {
		movie.Summary = richData.Plot
		movie.DescriptionFull = richData.Plot
	}
	if richData.ContentRating != "" {
		movie.MpaRating = richData.ContentRating
	}

	if richData.Rating > 0 {
		r := float32(richData.Rating)
		movie.Rating = r
		movie.ImdbRating = &r
	}
	if richData.VoteCount > 0 {
		movie.ImdbVotes = formatVotes(richData.VoteCount)
	}
	if richData.Metacritic > 0 {
		movie.Metacritic = &richData.Metacritic
	}
	if len(richData.Directors) > 0 {
		movie.Director = richData.Directors[0]
	}
	if len(richData.Writers) > 0 {
		movie.Writers = richData.Writers
	}
	if len(richData.Cast) > 0 {
		movie.Cast = richData.Cast
	}
	if richData.Budget != "" {
		movie.Budget = richData.Budget
	}
	if richData.BoxOfficeGross != "" {
		movie.BoxOfficeGross = richData.BoxOfficeGross
	}
	if len(richData.AllImages) > 0 {
		movie.AllImages = richData.AllImages
	}

	if richData.PosterURL != "" {
		movie.SmallCoverImage = richData.PosterURL
		movie.MediumCoverImage = richData.PosterURL
		movie.LargeCoverImage = richData.PosterURL
	}
	if richData.BackgroundURL != "" {
		movie.BackgroundImage = richData.BackgroundURL
	}
	if richData.YouTubeTrailerID != "" {
		movie.YtTrailerCode = richData.YouTubeTrailerID
	}
	if richData.Country != "" {
		movie.Country = richData.Country
	}
	if richData.Awards != "" {
		movie.Awards = richData.Awards
	}

	movie.Provider = "imdb"
	log.Printf("Refreshed movie %s from IMDB", movie.ImdbCode)

	// Save updated movie
	if err := s.db.UpdateMovie(movie); err != nil {
		return nil, fmt.Errorf("failed to save refreshed movie: %w", err)
	}

	// Also sync torrents
	s.syncMovieTorrents(movie)

	// Sync subtitles in background
	go s.syncSubtitles(movie.ImdbCode)

	return movie, nil
}

// SyncMovieTorrents searches every provider for torrents for the movie and
// stores the ones not yet known. Returns how many were added.
func (s *SyncService) SyncMovieTorrents(movie *models.Movie) int {
	defer s.lockItem(movie.ImdbCode)()
	return s.syncMovieTorrents(movie)
}

func (s *SyncService) syncMovieTorrents(movie *models.Movie) int {
	sources := s.movieSources(movie)
	if len(sources) == 0 {
		return 0
	}
	if _, err := s.db.MergeMovie(models.Movie{ImdbCode: movie.ImdbCode, Torrents: sources}); err != nil {
		log.Printf("movie sources: %v", err)
		return 0
	}
	return len(sources)
}

func (s *SyncService) movieSources(movie *models.Movie) []models.Torrent {
	if strings.TrimSpace(movie.Title) == "" {
		return nil
	}
	var candidates []providers.TorrentResult
	for _, r := range s.extSources(movie.ImdbCode, movie.Title) {
		if movie.Year > 0 && r.BelongsToMovie(movie.ImdbCode, movie.Title, int(movie.Year)) && !extraFile.MatchString(r.Title) {
			candidates = append(candidates, r)
		}
	}
	for _, provider := range s.providers {
		results, err := provider.SearchMovie(movie.Title, int(movie.Year))
		if err != nil {
			log.Printf("Failed to search %s for %s: %v", provider.Name(), movie.Title, err)
			continue
		}
		for _, result := range results {
			// Free-text search also returns other titles; keep only this movie's releases
			if result.Seeds == 0 || !hexInfoHash.MatchString(result.Hash) || result.Hash == strings.Repeat("0", 40) || (movie.Year == 0 && result.ImdbCode == "") {
				continue
			}
			if extraFile.MatchString(result.Title) && !extraFile.MatchString(movie.Title) {
				continue
			}
			if result.BelongsToMovie(movie.ImdbCode, movie.Title, int(movie.Year)) {
				candidates = append(candidates, result)
			}
		}
	}

	// One good torrent per quality is enough: a quality that already has a
	// live torrent gets nothing new, and otherwise only the best-seeded
	// candidate is stored — not every release a provider lists.
	existing, _ := s.db.GetTorrentsForMovie(movie.ID)
	covered := map[string]bool{}
	for _, t := range existing {
		if t.Seeds > 0 {
			covered[providers.QualityKey(t.Quality)] = true
		}
	}

	var out []models.Torrent
	for _, result := range providers.BestPerQuality(candidates) {
		if covered[providers.QualityKey(result.Quality)] {
			continue
		}
		out = append(out, *result.ToMovieTorrent(movie.ID))
	}
	return out
}

// SyncSeriesWithData creates a series with provided metadata
func (s *SyncService) SyncSeriesWithData(series *models.Series) (*models.Series, error) {
	defer s.lockItem(series.ImdbCode)()

	// Check if series already exists
	existing, err := s.db.GetSeriesByIMDB(series.ImdbCode)
	if err == nil && existing != nil {
		return existing, nil
	}

	if err := s.db.CreateSeries(series); err != nil {
		return nil, err
	}

	log.Printf("[SyncSeries] Created series: %s (ID: %d)", series.Title, series.ID)
	return series, nil
}

// SyncSeries fetches metadata and torrents for a series (legacy, just creates basic entry)
func (s *SyncService) SyncSeries(imdbCode string) (*models.Series, error) {
	series, created, err := s.ensureSeries(imdbCode)
	if err != nil {
		return nil, err
	}
	if !created && series.Title != "" && series.Year > 0 && series.TotalEpisodes > 0 {
		return series, nil
	}
	// Fill episode data after validating the basic identity.
	refreshed, err := s.RefreshSeries(series)
	if err != nil {
		log.Printf("[SyncSeries] %s created but not populated yet: %v", imdbCode, err)
		return nil, err
	}
	return refreshed, nil
}

// ensureSeries returns the series for an IMDb id, creating a validated row for it
// when missing. The caller is responsible for populating a created row.
func (s *SyncService) ensureSeries(imdbCode string) (*models.Series, bool, error) {
	if !database.ValidIMDbID(imdbCode) {
		return nil, false, errors.New("invalid series IMDb ID")
	}
	defer s.lockItem(imdbCode)()

	existing, err := s.db.GetSeriesByIMDB(imdbCode)
	if err == nil && existing != nil {
		return existing, false, nil
	}

	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, err
	}
	t, err := s.imdb.FetchTitle(imdbCode)
	if err != nil {
		return nil, false, err
	}
	if (t.ID != "" && t.ID != imdbCode) || (t.Type != "tvSeries" && t.Type != "tvMiniSeries") || strings.TrimSpace(t.PrimaryTitle) == "" || t.StartYear <= 0 {
		return nil, false, errors.New("missing or mismatched series metadata")
	}
	series := &models.Series{
		ImdbCode: imdbCode, Title: t.PrimaryTitle, Year: uint(t.StartYear),
		Status: "ongoing",
	}
	if err := s.db.CreateSeries(series); err != nil {
		return nil, false, err
	}
	return series, true, nil
}

// RefreshSeries re-fetches all data for an existing series including episodes
func (s *SyncService) RefreshSeries(series *models.Series) (*models.Series, error) {
	defer s.lockItem(series.ImdbCode)()

	if series.ImdbCode == "" {
		return nil, fmt.Errorf("series has no IMDB code")
	}

	// Fetch rich data from IMDB
	richData, err := s.imdb.FetchRichSeriesData(series.ImdbCode)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch from IMDB: %w", err)
	}

	// Update series with rich data. Never replace a value we already have with
	// an empty one (see RefreshMovie).
	if richData.Title != "" {
		series.Title = richData.Title
		series.TitleSlug = strings.ToLower(strings.ReplaceAll(richData.Title, " ", "-"))
	}
	if richData.Year > 0 {
		series.Year = uint(richData.Year)
	}
	if richData.EndYear != nil {
		endYear := uint(*richData.EndYear)
		series.EndYear = &endYear
	}
	if richData.Runtime > 0 {
		series.Runtime = uint(richData.Runtime)
	}
	if len(richData.Genres) > 0 {
		series.Genres = richData.Genres
	}
	if richData.Plot != "" {
		series.Summary = richData.Plot
	}
	if richData.Status != "" {
		series.Status = richData.Status
	}
	if richData.TotalSeasons > 0 {
		series.TotalSeasons = uint(richData.TotalSeasons)
	}

	if richData.Rating > 0 {
		series.Rating = float32(richData.Rating)
		r := float32(richData.Rating)
		series.ImdbRating = &r
	}

	if richData.PosterURL != "" {
		series.PosterImage = richData.PosterURL
	}
	if richData.BackgroundURL != "" {
		series.BackgroundImage = richData.BackgroundURL
	}

	log.Printf("Refreshed series %s from IMDB: %d seasons found", series.ImdbCode, len(richData.Seasons))

	// Save updated series
	if err := s.db.UpdateSeries(series); err != nil {
		return nil, fmt.Errorf("failed to save refreshed series: %w", err)
	}

	// Sync episodes from IMDB data
	totalEpisodes := 0
	for _, season := range richData.Seasons {
		for _, ep := range season.Episodes {
			// Parse season number from string
			seasonNum := season.Season

			// Format air date from ReleaseDate
			airDate := ""
			if ep.ReleaseDate != nil {
				airDate = fmt.Sprintf("%04d-%02d-%02d", ep.ReleaseDate.Year, ep.ReleaseDate.Month, ep.ReleaseDate.Day)
			}

			episode := &models.Episode{
				SeriesID:      series.ID,
				SeasonNumber:  uint(seasonNum),
				EpisodeNumber: uint(ep.EpisodeNumber),
				Title:         ep.Title,
				Summary:       ep.Plot,
				AirDate:       airDate,
			}
			if ep.RuntimeSeconds > 0 {
				runtime := uint(ep.RuntimeSeconds / 60)
				episode.Runtime = &runtime
			}
			if ep.PrimaryImage != nil {
				episode.StillImage = ep.PrimaryImage.URL
			}

			// CreateEpisode uses ON CONFLICT DO UPDATE, so it will update existing
			if err := s.db.CreateEpisode(episode); err != nil {
				log.Printf("Failed to save episode S%02dE%02d: %v", seasonNum, ep.EpisodeNumber, err)
			} else {
				totalEpisodes++
			}
		}
	}

	log.Printf("Synced %d episodes from IMDB for %s", totalEpisodes, series.Title)

	// Update total episodes count
	series.TotalEpisodes = uint(totalEpisodes)
	s.db.UpdateSeries(series)

	// Sync torrents from EZTV (this also creates episodes if IMDB had none)
	s.syncSeriesEpisodeTorrents(series)

	// Also sync torrents from yts.lu (covers shows EZTV misses; aggregates TPB etc.)
	s.syncSeriesEpisodeTorrentsYTSLU(series)
	s.repairEpisodes(series)

	// Re-count episodes from DB (EZTV/yts.lu may have created episodes that IMDB didn't have)
	if totalEpisodes == 0 {
		actualCount := 0
		for season := 1; season <= int(series.TotalSeasons)+1; season++ {
			eps, _ := s.db.GetEpisodes(series.ID, season)
			actualCount += len(eps)
		}
		if actualCount > 0 {
			series.TotalEpisodes = uint(actualCount)
			s.db.UpdateSeries(series)
			log.Printf("Updated episode count from EZTV data: %d episodes for %s", actualCount, series.Title)
		}
	}

	// Sync subtitles per-episode in background
	go s.syncSeriesSubtitles(series)

	return series, nil
}

// syncSeriesEpisodeTorrents fetches torrents from EZTV for all episodes
func (s *SyncService) syncSeriesEpisodeTorrents(series *models.Series) {
	// Strip "tt" prefix for EZTV API
	imdbID := strings.TrimPrefix(series.ImdbCode, "tt")

	// Get all torrents from EZTV for this series
	results, err := providers.FetchEZTVTorrents(imdbID)
	if err != nil {
		log.Printf("Failed to fetch EZTV torrents for %s: %v", series.Title, err)
		return
	}

	log.Printf("Found %d torrents from EZTV for %s", len(results), series.Title)

	seasonPackCount := 0
	episodeTorrentCount := 0

	// Group episode torrents by S##E##-quality, keep only best (most seeds) per quality
	type epKey struct {
		Season  int
		Episode int
		Quality string
	}
	bestPerQuality := make(map[epKey]providers.EZTVSeriesResult)

	for _, result := range results {
		if result.Season <= 0 || result.Episode < 0 || result.Seeds < 0 || !hexInfoHash.MatchString(result.Hash) || result.Hash == strings.Repeat("0", 40) {
			continue
		}

		// Season packs go straight through
		if result.Episode == 0 {
			pack := &models.SeasonPack{
				SeriesID:  series.ID,
				Season:    uint(result.Season),
				Hash:      result.Hash,
				Quality:   result.Quality,
				Seeds:     uint(result.Seeds),
				Peers:     uint(result.Peers),
				Size:      result.Size,
				SizeBytes: result.SizeBytes,
				Source:    "EZTV",
			}
			if err := s.db.CreateSeasonPack(pack); err == nil {
				seasonPackCount++
			}
			continue
		}

		// Normalize quality - only keep 720p, 1080p, 2160p tiers
		q := result.Quality
		switch q {
		case "720p", "1080p", "2160p":
			// valid
		case "480p", "":
			q = "480p"
		default:
			q = "480p"
		}
		result.Quality = q

		key := epKey{Season: result.Season, Episode: result.Episode, Quality: q}
		if existing, ok := bestPerQuality[key]; !ok || result.Seeds > existing.Seeds {
			bestPerQuality[key] = result
		}
	}

	// Now save only the best torrent per episode per quality
	for _, result := range bestPerQuality {
		// Get or create episode
		episodes, _ := s.db.GetEpisodes(series.ID, result.Season)
		var episode *models.Episode
		for i := range episodes {
			if episodes[i].EpisodeNumber == uint(result.Episode) {
				episode = &episodes[i]
				break
			}
		}

		if episode == nil {
			episode = &models.Episode{
				SeriesID:      series.ID,
				SeasonNumber:  uint(result.Season),
				EpisodeNumber: uint(result.Episode),
				Title:         fmt.Sprintf("Episode %d", result.Episode),
			}
			if err := s.db.CreateEpisode(episode); err != nil {
				continue
			}
		}

		torrent := &models.EpisodeTorrent{
			EpisodeID:     episode.ID,
			SeriesID:      series.ID,
			SeasonNumber:  uint(result.Season),
			EpisodeNumber: uint(result.Episode),
			Hash:          result.Hash,
			Quality:       result.Quality,
			Seeds:         uint(result.Seeds),
			Peers:         uint(result.Peers),
			Size:          result.Size,
			SizeBytes:     result.SizeBytes,
		}

		if err := s.db.CreateEpisodeTorrent(torrent); err == nil {
			episodeTorrentCount++
		}
	}

	log.Printf("Saved %d season packs and %d episode torrents for %s (deduped from %d)", seasonPackCount, episodeTorrentCount, series.Title, len(results))
}

// syncSeriesEpisodeTorrentsYTSLU fetches torrents from yts.lu (by title + year)
// and persists season packs + best-per-quality episode torrents. It complements
// EZTV: yts.lu aggregates additional sources (TPB proxy, etc.) and often has shows
// EZTV lacks. Re-runs are idempotent — season packs dedupe by hash in the DB layer,
// and episode torrents are skipped when the episode already has that hash.
func (s *SyncService) syncSeriesEpisodeTorrentsYTSLU(series *models.Series) {
	if series.Title == "" {
		return
	}

	results, err := s.ytslu.SearchTorrents("tv", series.Title, int(series.Year), "all")
	if err != nil {
		log.Printf("Failed to fetch yts.lu torrents for %s: %v", series.Title, err)
		return
	}
	if len(results) == 0 {
		return
	}
	log.Printf("Found %d torrents from yts.lu for %s", len(results), series.Title)

	seasonPackCount := 0
	episodeTorrentCount := 0

	type epKey struct {
		Season  int
		Episode int
		Quality string
	}
	bestPerQuality := make(map[epKey]providers.YTSLUTorrent)

	for _, result := range results {
		if result.Season <= 0 || result.Episode < 0 || result.Seeds < 0 || !hexInfoHash.MatchString(result.Hash) || result.Hash == strings.Repeat("0", 40) {
			continue
		}

		n, ok := classifyRelease(providers.TorrentResult{Title: result.Title, Hash: result.Hash, Seeds: uint(result.Seeds)}, series, uint(result.Season))
		if !ok {
			continue
		}
		result.Episode = int(n)
		// Season packs go straight through (deduped by hash in CreateSeasonPack).
		if result.Episode == 0 {
			pack := &models.SeasonPack{
				SeriesID:  series.ID,
				Season:    uint(result.Season),
				Hash:      result.Hash,
				Quality:   result.Quality,
				Seeds:     uint(result.Seeds),
				Peers:     uint(result.Peers),
				Size:      result.Size,
				SizeBytes: result.SizeBytes,
				Source:    "YTS.LU",
			}
			if err := s.db.CreateSeasonPack(pack); err == nil {
				seasonPackCount++
			}
			continue
		}

		// Normalize quality to the tiers the UI groups by.
		q := result.Quality
		switch q {
		case "720p", "1080p", "2160p":
		default:
			q = "480p"
		}
		result.Quality = q

		key := epKey{Season: result.Season, Episode: result.Episode, Quality: q}
		if existing, ok := bestPerQuality[key]; !ok || result.Seeds > existing.Seeds {
			bestPerQuality[key] = result
		}
	}

	for _, result := range bestPerQuality {
		// Get or create the episode.
		episodes, _ := s.db.GetEpisodes(series.ID, result.Season)
		var episode *models.Episode
		for i := range episodes {
			if episodes[i].EpisodeNumber == uint(result.Episode) {
				episode = &episodes[i]
				break
			}
		}
		if episode == nil {
			episode = &models.Episode{
				SeriesID:      series.ID,
				SeasonNumber:  uint(result.Season),
				EpisodeNumber: uint(result.Episode),
				Title:         fmt.Sprintf("Episode %d", result.Episode),
			}
			if err := s.db.CreateEpisode(episode); err != nil {
				continue
			}
		}

		// Skip if this episode already carries this hash (idempotent re-runs,
		// and avoids dupes when EZTV already added the same release).
		existingTorrents, _ := s.db.GetEpisodeTorrents(episode.ID)
		dup := false
		for _, t := range existingTorrents {
			if strings.EqualFold(t.Hash, result.Hash) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}

		torrent := &models.EpisodeTorrent{
			EpisodeID:     episode.ID,
			SeriesID:      series.ID,
			SeasonNumber:  uint(result.Season),
			EpisodeNumber: uint(result.Episode),
			Hash:          result.Hash,
			Quality:       result.Quality,
			Seeds:         uint(result.Seeds),
			Peers:         uint(result.Peers),
			Size:          result.Size,
			SizeBytes:     result.SizeBytes,
			ReleaseGroup:  "YTS.LU",
		}
		if err := s.db.CreateEpisodeTorrent(torrent); err == nil {
			episodeTorrentCount++
		}
	}

	log.Printf("Saved %d season packs and %d episode torrents from yts.lu for %s", seasonPackCount, episodeTorrentCount, series.Title)
}

// SyncEpisode fetches torrents for a specific episode
func (s *SyncService) SyncEpisode(series *models.Series, season, episode int) error {
	// Create episode if not exists
	episodes, _ := s.db.GetEpisodes(series.ID, season)
	var ep *models.Episode
	for i := range episodes {
		if episodes[i].EpisodeNumber == uint(episode) {
			ep = &episodes[i]
			break
		}
	}

	if ep == nil {
		ep = &models.Episode{
			SeriesID:      series.ID,
			SeasonNumber:  uint(season),
			EpisodeNumber: uint(episode),
		}
		if err := s.db.CreateEpisode(ep); err != nil {
			return err
		}
	}

	defer s.lockItem(series.ImdbCode)()
	s.repairEpisodes(series)
	fresh, err := s.db.GetEpisodeTorrents(ep.ID)
	if err != nil {
		return err
	}
	for _, t := range fresh {
		if t.Seeds > 0 && hexInfoHash.MatchString(t.Hash) {
			return nil
		}
	}
	return fmt.Errorf("no live source for S%02dE%02d", season, episode)

}

// StartBackgroundSync starts periodic sync of all content
func (s *SyncService) StartBackgroundSync(interval time.Duration) {
	if s.running {
		return
	}
	s.running = true

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for range ticker.C {
			s.syncAll()
		}
	}()
}

func (s *SyncService) syncSeriesSubtitles(series *models.Series) {
	if s.subtitleService == nil || series.ImdbCode == "" {
		return
	}
	languages := "en,sq,es,fr,de,it,pt,tr,ar"

	for seasonNum := 1; seasonNum <= int(series.TotalSeasons); seasonNum++ {
		episodes, err := s.db.GetEpisodes(series.ID, seasonNum)
		if err != nil {
			continue
		}
		for _, ep := range episodes {
			// Skip if already synced
			count, _ := s.db.CountSubtitlesByIMDBEpisode(series.ImdbCode, int(ep.SeasonNumber), int(ep.EpisodeNumber))
			if count > 0 {
				continue
			}
			n, err := s.subtitleService.SyncEpisodeSubtitles(series.ImdbCode, languages, int(ep.SeasonNumber), int(ep.EpisodeNumber))
			if err != nil {
				log.Printf("[SyncService] Failed to sync subtitles for %s S%02dE%02d: %v", series.ImdbCode, ep.SeasonNumber, ep.EpisodeNumber, err)
			} else if n > 0 {
				log.Printf("[SyncService] Synced %d subtitles for %s S%02dE%02d", n, series.ImdbCode, ep.SeasonNumber, ep.EpisodeNumber)
			}
			time.Sleep(1 * time.Second) // Rate limit
		}
	}
}

func (s *SyncService) syncSubtitles(imdbCode string) {
	if s.subtitleService == nil {
		return
	}
	// Skip if subtitles already synced for this movie
	count, _ := s.db.CountSubtitlesByIMDB(imdbCode)
	if count > 0 {
		return
	}
	languages := "en,sq,es,fr,de,it,pt,tr,ar"
	count, err := s.subtitleService.SyncSubtitles(imdbCode, languages)
	if err != nil {
		log.Printf("[SyncService] Failed to sync subtitles for %s: %v", imdbCode, err)
	} else if count > 0 {
		log.Printf("[SyncService] Auto-synced %d subtitles for %s", count, imdbCode)
	}
}

func (s *SyncService) syncAll() {
	log.Println("Starting background sync...")

	// Sync all movies
	movies, err := s.db.AllMovies() // ListMovies caps a page at 50 rows
	if err != nil {
		log.Printf("Failed to list movies for sync: %v", err)
		return
	}

	for _, movie := range movies {
		s.SyncMovieTorrents(&movie)
		// Auto-sync subtitles for movies that don't have any
		if movie.ImdbCode != "" {
			s.syncSubtitles(movie.ImdbCode)
		}
		time.Sleep(1 * time.Second) // Rate limiting
	}

	log.Println("Background sync completed")
}
