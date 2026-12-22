package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"torrent-server/config"
	"torrent-server/database"
	"torrent-server/handlers"
	authMiddleware "torrent-server/middleware"
	"torrent-server/providers"
	"torrent-server/services"
)

//go:embed templates/*
var templatesFS embed.FS

//go:embed static/*
var staticFS embed.FS

// Version and Commit are set at build time via -ldflags "-X main.Version=... -X main.Commit=..."
var Version = "dev"
var Commit = ""

// githubReleasesRepo hosts public release metadata/binaries, kept separate from
// the private source repo so the in-app update check (unauthenticated GitHub
// API) keeps working.
const githubReleasesRepo = "OmniusRepos/omnius-releases"

const imdbAPIBaseURL = "https://cinemeta.omnius.lol"
// YTS API URL - auto-detected from working mirrors
var ytsAPIBaseURL string
var ytsMirrors = []string{
	"https://yts.bz/api/v2",
	"https://yts.gg/api/v2",
	"https://yts.lt/api/v2",
	"https://yts.am/api/v2",
	"https://yts.ag/api/v2",
	"https://yts.mx/api/v2",
	"https://yts.torrentbay.st/api/v2",
}

func init() {
	// Allow override via env var
	if url := os.Getenv("YTS_API_URL"); url != "" {
		ytsAPIBaseURL = url
		providers.YTSBaseURL = url
		log.Printf("Using YTS API from env: %s", ytsAPIBaseURL)
	} else {
		// Auto-detect working mirror
		go detectWorkingYTSMirror()
		// Set default while detecting
		ytsAPIBaseURL = ytsMirrors[0]
		providers.YTSBaseURL = ytsMirrors[0]
	}

	// EZTV mirror detection
	if url := os.Getenv("EZTV_API_URL"); url != "" {
		providers.EZTVBaseURL = url
		log.Printf("Using EZTV API from env: %s", providers.EZTVBaseURL)
	} else {
		go detectWorkingEZTVMirror()
	}
}

func detectWorkingEZTVMirror() {
	client := &http.Client{Timeout: 5 * time.Second}
	for _, mirror := range providers.EZTVMirrors {
		testURL := mirror + "/get-torrents?limit=1"
		resp, err := client.Get(testURL)
		if err == nil && resp.StatusCode == 200 {
			resp.Body.Close()
			providers.EZTVBaseURL = mirror
			log.Printf("EZTV mirror detected: %s", mirror)
			return
		}
		if resp != nil {
			resp.Body.Close()
		}
	}
	log.Printf("Warning: No working EZTV mirror found, using default: %s", providers.EZTVBaseURL)
}

func detectWorkingYTSMirror() {
	client := &http.Client{Timeout: 5 * time.Second}
	for _, mirror := range ytsMirrors {
		testURL := mirror + "/list_movies.json?limit=1"
		resp, err := client.Get(testURL)
		if err == nil && resp.StatusCode == 200 {
			resp.Body.Close()
			ytsAPIBaseURL = mirror
			providers.YTSBaseURL = mirror
			log.Printf("YTS mirror detected: %s", mirror)
			return
		}
		if resp != nil {
			resp.Body.Close()
		}
	}
	log.Printf("Warning: No working YTS mirror found, using default: %s", ytsAPIBaseURL)
}

func main() {
	// Load configuration
	cfg := config.Load()

	// Initialize database
	db, err := database.New(cfg.DatabasePath, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer db.Close()

	// Initialize torrent service
	torrentService, err := services.NewTorrentService(cfg.DownloadDir)
	if err != nil {
		log.Fatalf("Failed to initialize torrent service: %v", err)
	}
	defer torrentService.Close()

	// Initialize OMDB service
	omdbService := services.NewOMDBService(cfg.OmdbAPIKey)

	// Create subtitles directory
	subtitlesDir := "data/subtitles"
	if err := os.MkdirAll(subtitlesDir, 0755); err != nil {
		log.Fatalf("Failed to create subtitles directory: %v", err)
	}

	// Migrate existing subtitle VTT content from DB to disk files
	migrateSubtitlesToDisk(db, subtitlesDir)

	// Parse templates
	templates, err := template.ParseFS(templatesFS, "templates/*.html")
	if err != nil {
		log.Printf("Warning: Failed to parse templates: %v", err)
		templates = nil
	}

	// Initialize services
	subtitleService := services.NewSubtitleServiceWithDB(db, subtitlesDir)
	imdbService := services.NewIMDBService()

	// Initialize handlers
	apiHandler := handlers.NewAPIHandler(db)
	// Only stream torrents that are in the catalog, and clean up idle ones.
	torrentService.SetHashAllowList(db.TorrentHashKnown)
	torrentService.StartIdleEviction(3*time.Hour, 15*time.Minute)

	streamHandler := handlers.NewStreamHandler(torrentService, subtitleService, db)
	adminHandler := handlers.NewAdminHandler(db, torrentService)
	adminHandler.SetTemplates(templates)
	subtitleHandler := handlers.NewSubtitleHandler(subtitleService, db)
	imdbHandler := handlers.NewIMDBHandler(imdbService)
	configHandler := handlers.NewConfigHandler(db)

	// Initialize auth middleware
	auth := authMiddleware.NewAuthMiddleware(cfg.AdminPassword)
	handlers.SetAdminSessionChecker(auth.IsAuthed)
	if cfg.AdminPassword == "admin" {
		log.Println("WARNING: ADMIN_PASSWORD is the default \"admin\" — set a real one")
	}

	// Start session cleanup goroutine
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		for range ticker.C {
			auth.CleanupExpiredSessions()
		}
	}()

	// Create router
	r := chi.NewRouter()

	// Global middleware
	r.Use(realIP) // rewrite RemoteAddr from trusted proxy headers before logging
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(corsMiddleware)

	// Health check
	r.Get("/health", streamHandler.Health)

	// Initialize sync service (for syncing movies from external sources)
	syncService := services.NewSyncService(db, subtitlesDir)
	syncService.SetPackReader(torrentService)
	adminHandler.Sync = syncService

	// Wire sync service for explicit online imports
	apiHandler.SetSyncService(syncService)

	// Initialize ratings handler
	ratingsHandler := handlers.NewRatingsHandler(db, syncService)
	catalogHandler := handlers.NewCatalogHandler(imdbService, syncService)
	// When set, catalog-write endpoints require Authorization: Bearer <token>.
	catalogToken := os.Getenv("CATALOG_TOKEN")

	// Initialize series handler
	seriesHandler := handlers.NewSeriesHandler(db)
	seriesHandler.SetSyncService(syncService)

	// Self-heal: repairs items with missing details, no torrents or only dead
	// torrents. Runs in small batches on a timer and on demand when a client
	// opens a broken item. Set SELF_HEAL=off to disable the timer.
	healService := services.NewHealService(db, syncService)
	apiHandler.SetHealService(healService)
	seriesHandler.SetHealService(healService)
	if os.Getenv("SELF_HEAL") != "off" {
		healService.Start(3*time.Hour, 100, 10)
	}

	// Initialize curated handler
	curatedHandler := handlers.NewCuratedHandler(db)

	// Initialize home handler
	homeHandler := handlers.NewHomeHandler(db)

	// Initialize channel handler
	channelHandler := handlers.NewChannelHandler(db)

	// Initialize analytics handler
	analyticsHandler := handlers.NewAnalyticsHandler(db, torrentService)

	// Initialize yts.lu (en.yts.lu) handler — TV/movie discovery + import
	ytsluHandler := handlers.NewYTSLUHandler()
	ytsluHandler.SetSyncService(syncService)

	// YTS-compatible API (public)
	// LLM discovery — how an agent learns to update the catalog.
	r.Get("/llms.txt", catalogHandler.LLMsTxt)
	r.Get("/openapi.json", catalogHandler.OpenAPI)

	r.Route("/api/v2", func(r chi.Router) {
		// Server config (client reads this to build sidebar)
		r.Get("/config.json", configHandler.GetConfig)

		// Home
		r.Get("/home.json", apiHandler.Home)

		// Search (unified)
		r.Get("/search.json", apiHandler.UnifiedSearch)

		// Movies
		r.Get("/list_movies.json", apiHandler.ListMovies)
		r.Get("/search_online.json", apiHandler.SearchOnline)
		r.Get("/movie_details.json", apiHandler.MovieDetails)
		r.Get("/movie_suggestions.json", apiHandler.MovieSuggestions)
		r.Get("/franchise_movies.json", apiHandler.FranchiseMovies)
		r.Get("/check_availability", apiHandler.CheckAvailability)

		// Series
		r.Get("/list_series.json", seriesHandler.ListSeries)
		r.Get("/search_series_online.json", seriesHandler.SearchSeriesOnline)
		r.Get("/series_details.json", seriesHandler.SeriesDetails)
		r.Get("/season_episodes.json", seriesHandler.SeasonEpisodes)

		// Channels (IPTV)
		r.Get("/list_channels.json", channelHandler.ListChannels)
		r.Get("/channel_details.json", channelHandler.GetChannel)
		r.Get("/channel_countries.json", channelHandler.ListCountries)
		r.Get("/channel_categories.json", channelHandler.ListCategories)
		r.Get("/channels_by_country.json", channelHandler.GetChannelsByCountry)
		r.Get("/channel_epg.json", channelHandler.GetEPG)

		// Ratings & Sync
		r.Post("/get_ratings", ratingsHandler.GetRatings)
		r.Post("/sync_movie", handlers.RequireToken(catalogToken, ratingsHandler.SyncMovie))
		r.Post("/sync_movies", handlers.RequireToken(catalogToken, ratingsHandler.SyncMovies))
		r.Post("/sync_series", handlers.RequireToken(catalogToken, ratingsHandler.SyncSeries))
		r.Post("/refresh_movie", handlers.RequireToken(catalogToken, ratingsHandler.RefreshMovie))
		r.Post("/refresh_series", handlers.RequireToken(catalogToken, ratingsHandler.RefreshSeries))
		// LLM-friendly: add by name, server resolves the IMDb id. Token-gated.
		r.Post("/catalog/add", handlers.RequireToken(catalogToken, catalogHandler.Add))

		// Curated Lists
		r.Get("/curated_lists.json", curatedHandler.ListCuratedLists)
		r.Get("/curated_list.json", curatedHandler.GetCuratedList)

		// Analytics (public - unified event endpoint + read endpoints)
		r.Post("/analytics", analyticsHandler.HandleEvent)
		r.Get("/analytics/top-movies", analyticsHandler.GetTopMoviesAPI)

		// Subtitles
		r.Get("/subtitles/search", subtitleHandler.Search)
		r.Get("/subtitles/search_by_filename", subtitleHandler.SearchByFilename)
		r.Get("/subtitles/download", subtitleHandler.Download)
		r.Get("/subtitles/stored/{id}", subtitleHandler.ServeStored)
		r.Get("/subtitle_languages", subtitleHandler.Languages)

		// Stream management
		r.Post("/stream/start", streamHandler.StartStream)
		r.Get("/stream/status", streamHandler.StreamStatus)
		r.Post("/stream/stop", streamHandler.StopStream)
		r.Get("/torrent_files", streamHandler.ListFiles)

		// IMDB proxy (public)
		r.Get("/imdb/images/{imdbCode}", imdbHandler.Images)
		r.Get("/imdb/search", imdbHandler.Search)
		r.Get("/imdb/title/{imdbCode}", imdbHandler.Title)
	})

	// Video streaming (public)
	r.Get("/stream/{infoHash}/{fileIndex}", streamHandler.Stream)
	r.Get("/stats", streamHandler.Stats)

	// Admin routes
	r.Route("/admin", func(r chi.Router) {
		// Public auth endpoints
		r.Get("/login", auth.Login)
		r.Post("/login", auth.Login)
		r.Get("/logout", auth.Logout)

		// Auth API endpoints for SPA
		r.Get("/api/auth/check", auth.CheckAuth)
		r.Post("/api/login", auth.LoginAPI)

		// YTS API proxy (to search for torrents)
		r.With(auth.RequireAuth).Get("/api/yts/search", func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query().Get("query")
			imdb := r.URL.Query().Get("imdb")

			var apiURL string
			if imdb != "" {
				apiURL = fmt.Sprintf("%s/list_movies.json?query_term=%s&limit=1", ytsAPIBaseURL, url.QueryEscape(imdb))
			} else if query != "" {
				apiURL = fmt.Sprintf("%s/list_movies.json?query_term=%s&limit=10", ytsAPIBaseURL, url.QueryEscape(query))
			} else {
				http.Error(w, "query or imdb required", http.StatusBadRequest)
				return
			}

			// Use client with timeout
			client := &http.Client{Timeout: 10 * time.Second}
			resp, err := client.Get(apiURL)
			if err != nil {
				// Return empty result instead of error
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":         "error",
					"status_message": "YTS API unavailable: " + err.Error(),
					"data":           map[string]interface{}{"movies": []interface{}{}},
				})
				return
			}
			defer resp.Body.Close()
			w.Header().Set("Content-Type", "application/json")
			io.Copy(w, resp.Body)
		})

		// EZTV API proxy (to search for series torrents)
		r.With(auth.RequireAuth).Get("/api/eztv/search", func(w http.ResponseWriter, r *http.Request) {
			imdb := r.URL.Query().Get("imdb")
			if imdb == "" {
				http.Error(w, "imdb required", http.StatusBadRequest)
				return
			}

			results, err := providers.FetchEZTVTorrents(imdb)
			if err != nil {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":   "error",
					"message":  "EZTV API unavailable: " + err.Error(),
					"torrents": []interface{}{},
				})
				return
			}

			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":   "ok",
				"torrents": results,
			})
		})

		// yts.lu (en.yts.lu) discovery proxies — TMDB metadata + torrents
		r.With(auth.RequireAuth).Get("/api/ytslu/list", ytsluHandler.List)
		r.With(auth.RequireAuth).Get("/api/ytslu/tv_details", ytsluHandler.TVDetails)
		r.With(auth.RequireAuth).Get("/api/ytslu/season_details", ytsluHandler.SeasonDetails)
		r.With(auth.RequireAuth).Get("/api/ytslu/torrents", ytsluHandler.Torrents)

		// Torrent aggregator - search all providers
		r.With(auth.RequireAuth).Get("/api/torrents/search", func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query().Get("query")
			contentType := r.URL.Query().Get("type") // "movie" or "series"
			imdb := r.URL.Query().Get("imdb")
			yearStr := r.URL.Query().Get("year")

			if query == "" && imdb == "" {
				http.Error(w, "query or imdb required", http.StatusBadRequest)
				return
			}

			agg := providers.NewAggregator()
			var results []providers.AggregatorResult

			switch contentType {
			case "series":
				if imdb != "" {
					results = agg.SearchSeriesByIMDB(imdb, query)
				} else {
					results = agg.SearchSeries(query, 0, 0)
				}
			default: // "movie" or empty
				year := 0
				if yearStr != "" {
					year, _ = strconv.Atoi(yearStr)
				}
				results = agg.SearchMovie(query, year)
			}

			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":  "ok",
				"query":   query,
				"type":    contentType,
				"count":   len(results),
				"results": results,
			})
		})

		// IMDB API proxy (to avoid CORS issues)
		r.With(auth.RequireAuth).Get("/api/imdb/search", func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query().Get("query")
			if query == "" {
				http.Error(w, "query required", http.StatusBadRequest)
				return
			}
			// URL-encode the query parameter
			apiURL := fmt.Sprintf("%s/search/titles?query=%s", imdbAPIBaseURL, url.QueryEscape(query))
			resp, err := http.Get(apiURL)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			defer resp.Body.Close()
			w.Header().Set("Content-Type", "application/json")
			io.Copy(w, resp.Body)
		})

		r.With(auth.RequireAuth).Get("/api/imdb/title/{id}", func(w http.ResponseWriter, r *http.Request) {
			id := chi.URLParam(r, "id")
			resp, err := http.Get(imdbAPIBaseURL + "/titles/" + id)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			defer resp.Body.Close()
			w.Header().Set("Content-Type", "application/json")
			io.Copy(w, resp.Body)
		})

		// Protected admin API routes
		r.Group(func(r chi.Router) {
			r.Use(auth.RequireAuth)

			// yts.lu import (writes to catalog) — protected
			r.Post("/api/ytslu/import", ytsluHandler.Import)

			// Legacy admin routes (form-based)
			r.Post("/movies", adminHandler.AddMovie)
			r.Post("/movies/{id}/torrent", adminHandler.AddTorrent)
			r.Delete("/movies/{id}", adminHandler.DeleteMovie)
			r.Post("/upload", adminHandler.UploadTorrent)

			// Curated lists admin API
			r.Get("/api/curated", curatedHandler.AdminListCuratedLists)
			r.Post("/api/curated", curatedHandler.AdminCreateCuratedList)
			r.Put("/api/curated/{id}", curatedHandler.AdminUpdateCuratedList)
			r.Delete("/api/curated/{id}", curatedHandler.AdminDeleteCuratedList)
			r.Post("/api/curated/{id}/movies", curatedHandler.AdminAddMovieToList)
			r.Delete("/api/curated/{id}/movies/{movieId}", curatedHandler.AdminRemoveMovieFromList)

			// Home sections admin API
			r.Get("/api/home/sections", homeHandler.AdminListHomeSections)
			r.Post("/api/home/sections", homeHandler.AdminCreateHomeSection)
			r.Put("/api/home/sections/{id}", homeHandler.AdminUpdateHomeSection)
			r.Delete("/api/home/sections/{id}", homeHandler.AdminDeleteHomeSection)
			r.Post("/api/home/sections/reorder", homeHandler.AdminReorderHomeSections)

			// Analytics admin API
			r.Get("/api/analytics", analyticsHandler.GetAnalytics)

			// Subtitles admin API
			r.Post("/api/subtitles/sync", subtitleHandler.SyncSubtitles)
			r.Get("/api/subtitles", subtitleHandler.ListStored)
			r.Delete("/api/subtitles/{id}", subtitleHandler.DeleteStored)
			r.Get("/api/subtitles/{id}/preview", subtitleHandler.PreviewStored)

			// Services config admin API
			r.Get("/api/services", configHandler.AdminListServices)
			r.Put("/api/services", configHandler.AdminUpdateServices)

			// Channels admin API (IPTV sync)
			r.Post("/api/channels/sync", channelHandler.SyncIPTV)
			r.Get("/api/channels/sync/status", channelHandler.SyncStatus)
			r.Get("/api/channels/stats", channelHandler.ChannelStats)
			r.Get("/api/channels/settings", channelHandler.GetChannelSettings)
			r.Put("/api/channels/settings", channelHandler.UpdateM3UURL)
			r.Post("/api/channels/health-check", channelHandler.StartHealthCheck)
			r.Get("/api/channels/health-check/status", channelHandler.GetHealthCheckStatus)
			r.Delete("/api/channels/blocklist", channelHandler.ClearBlocklist)
			r.Delete("/api/channels/{id}", channelHandler.DeleteChannel)

			// YTS Sync Featured
			r.Post("/api/yts/sync-featured", func(w http.ResponseWriter, rq *http.Request) {
				// Fetch featured movies from YTS
				client := &http.Client{Timeout: 15 * time.Second}
				apiURL := ytsAPIBaseURL + "/list_movies.json?sort_by=featured&limit=20"
				resp, err := client.Get(apiURL)
				if err != nil {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadGateway)
					json.NewEncoder(w).Encode(map[string]string{"error": "YTS API unavailable: " + err.Error()})
					return
				}
				defer resp.Body.Close()

				var ytsResp struct {
					Status string `json:"status"`
					Data   struct {
						Movies []struct {
							IMDBCode string `json:"imdb_code"`
							Title    string `json:"title"`
							Year     int    `json:"year"`
						} `json:"movies"`
					} `json:"data"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&ytsResp); err != nil {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					json.NewEncoder(w).Encode(map[string]string{"error": "Failed to parse YTS response"})
					return
				}

				imported := 0
				skipped := 0
				var errors []string
				for _, m := range ytsResp.Data.Movies {
					if m.IMDBCode == "" {
						skipped++
						continue
					}
					// Check if already in DB
					existing, _ := db.GetMovieByIMDB(m.IMDBCode)
					if existing != nil {
						skipped++
						continue
					}
					_, err := syncService.SyncMovie(m.IMDBCode)
					if err != nil {
						log.Printf("[SyncFeatured] Failed to sync %s (%s): %v", m.Title, m.IMDBCode, err)
						errors = append(errors, fmt.Sprintf("%s: %v", m.Title, err))
						continue
					}
					imported++
				}

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":   "ok",
					"imported": imported,
					"skipped":  skipped,
					"errors":   errors,
					"total":    len(ytsResp.Data.Movies),
				})
			})

			// IMDB Top 250 Sync
			r.Post("/api/imdb/sync-top250", func(w http.ResponseWriter, rq *http.Request) {
				// Use the imdbapi.dev /titles endpoint sorted by rating
				client := &http.Client{Timeout: 30 * time.Second}

				imported := 0
				skipped := 0
				var errors []string
				pageToken := ""
				targetCount := 250

				for imported+skipped < targetCount {
					apiURL := fmt.Sprintf("%s/titles?types=MOVIE&sortBy=SORT_BY_USER_RATING&sortOrder=DESC&minVoteCount=25000", imdbAPIBaseURL)
					if pageToken != "" {
						apiURL += "&pageToken=" + url.QueryEscape(pageToken)
					}

					resp, err := client.Get(apiURL)
					if err != nil {
						log.Printf("[SyncTop250] API error: %v", err)
						break
					}

					var imdbResp struct {
						Titles []struct {
							ID           string `json:"id"`
							PrimaryTitle string `json:"primaryTitle"`
							StartYear    int    `json:"startYear"`
						} `json:"titles"`
						NextPageToken string `json:"nextPageToken"`
					}
					if err := json.NewDecoder(resp.Body).Decode(&imdbResp); err != nil {
						resp.Body.Close()
						log.Printf("[SyncTop250] Decode error: %v", err)
						break
					}
					resp.Body.Close()

					if len(imdbResp.Titles) == 0 {
						break
					}

					for _, t := range imdbResp.Titles {
						if imported+skipped >= targetCount {
							break
						}
						if t.ID == "" {
							skipped++
							continue
						}
						// Check if already in DB
						existing, _ := db.GetMovieByIMDB(t.ID)
						if existing != nil {
							skipped++
							continue
						}
						_, err := syncService.SyncMovie(t.ID)
						if err != nil {
							log.Printf("[SyncTop250] Failed to sync %s (%s): %v", t.PrimaryTitle, t.ID, err)
							errors = append(errors, fmt.Sprintf("%s: %v", t.PrimaryTitle, err))
							skipped++
							continue
						}
						imported++
					}

					if imdbResp.NextPageToken == "" {
						break
					}
					pageToken = imdbResp.NextPageToken
				}

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":   "ok",
					"imported": imported,
					"skipped":  skipped,
					"errors":   errors,
				})
			})

			// Sync Latest Movies (from IMDB, mark as coming_soon if no torrents)
			r.Post("/api/imdb/sync-latest", func(w http.ResponseWriter, rq *http.Request) {
				client := &http.Client{Timeout: 30 * time.Second}
				currentYear := time.Now().Year()

				imported := 0
				comingSoon := 0
				skipped := 0
				var syncErrors []string
				pageToken := ""
				targetCount := 50

				for imported+comingSoon+skipped < targetCount {
					apiURL := fmt.Sprintf("%s/titles?types=MOVIE&sortBy=SORT_BY_RELEASE_DATE&sortOrder=DESC&startYear=%d&minVoteCount=1000", imdbAPIBaseURL, currentYear-1)
					if pageToken != "" {
						apiURL += "&pageToken=" + url.QueryEscape(pageToken)
					}

					resp, err := client.Get(apiURL)
					if err != nil {
						log.Printf("[SyncLatest] API error: %v", err)
						break
					}

					var imdbResp struct {
						Titles []struct {
							ID           string `json:"id"`
							PrimaryTitle string `json:"primaryTitle"`
							StartYear    int    `json:"startYear"`
						} `json:"titles"`
						NextPageToken string `json:"nextPageToken"`
					}
					if err := json.NewDecoder(resp.Body).Decode(&imdbResp); err != nil {
						resp.Body.Close()
						log.Printf("[SyncLatest] Decode error: %v", err)
						break
					}
					resp.Body.Close()

					if len(imdbResp.Titles) == 0 {
						break
					}

					for _, t := range imdbResp.Titles {
						if imported+comingSoon+skipped >= targetCount {
							break
						}
						if t.ID == "" {
							skipped++
							continue
						}
						existing, _ := db.GetMovieByIMDB(t.ID)
						if existing != nil {
							skipped++
							continue
						}
						movie, err := syncService.SyncMovie(t.ID)
						if err != nil {
							log.Printf("[SyncLatest] Failed to sync %s (%s): %v", t.PrimaryTitle, t.ID, err)
							syncErrors = append(syncErrors, fmt.Sprintf("%s: %v", t.PrimaryTitle, err))
							skipped++
							continue
						}
						// Check if movie got any torrents — if not, mark as coming_soon
						if len(movie.Torrents) == 0 {
							movie.Status = "coming_soon"
							db.UpdateMovie(movie)
							comingSoon++
						} else {
							imported++
						}
					}

					if imdbResp.NextPageToken == "" {
						break
					}
					pageToken = imdbResp.NextPageToken
				}

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":      "ok",
					"imported":    imported,
					"coming_soon": comingSoon,
					"skipped":     skipped,
					"errors":      syncErrors,
				})
			})

			// Scan all movies for new YTS torrents
			r.Post("/api/yts/scan-torrents", func(w http.ResponseWriter, rq *http.Request) {
				scanned, added, skipped := syncService.ScanAllMovieTorrents()
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":  "ok",
					"scanned": scanned,
					"added":   added,
					"skipped": skipped,
				})
			})

			// Self-heal admin API
			r.Get("/api/heal/status", func(w http.ResponseWriter, rq *http.Request) {
				records, _ := db.ListHealRecords(200)
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":  healService.GetStatus(),
					"records": records,
				})
			})
			r.Post("/api/heal/run", func(w http.ResponseWriter, rq *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if err := healService.RunAsync(50, 10); err != nil {
					w.WriteHeader(http.StatusConflict)
					json.NewEncoder(w).Encode(map[string]interface{}{"status": "error", "message": err.Error()})
					return
				}
				json.NewEncoder(w).Encode(map[string]interface{}{"status": "started"})
			})

			// Sync/Refresh admin API
			r.Post("/api/refresh_all_movies", ratingsHandler.RefreshAllMovies)
			r.Post("/api/refresh_all_series", ratingsHandler.RefreshAllSeries)

			// Move movie to series (when IMDB type is actually a series)
			r.Post("/api/move-to-series", func(w http.ResponseWriter, rq *http.Request) {
				var req struct {
					ImdbCode string `json:"imdb_code"`
					MovieID  uint   `json:"movie_id"`
				}
				if err := json.NewDecoder(rq.Body).Decode(&req); err != nil || req.ImdbCode == "" || req.MovieID == 0 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					json.NewEncoder(w).Encode(map[string]string{"error": "imdb_code and movie_id are required"})
					return
				}

				// Create series entry
				series, err := syncService.SyncSeries(req.ImdbCode)
				if err != nil {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					json.NewEncoder(w).Encode(map[string]string{"error": "Failed to create series: " + err.Error()})
					return
				}

				// SyncSeries already populated a newly created series from IMDB
				// (best-effort; self-heal retries a series left without details).

				// Delete the movie
				if err := db.DeleteMovie(req.MovieID); err != nil {
					log.Printf("[MoveToSeries] Warning: failed to delete movie %d: %v", req.MovieID, err)
				}

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":    "ok",
					"series_id": series.ID,
					"title":     series.Title,
				})
			})

			// Movies API
			r.Get("/api/movies", func(w http.ResponseWriter, r *http.Request) {
				movies, count, _ := db.ListMovies(database.MovieFilter{Limit: 50, Page: 1})
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"movies": movies,
					"count":  count,
				})
			})
			r.Get("/api/movies/by-imdb/{imdbCode}", func(w http.ResponseWriter, r *http.Request) {
				imdbCode := chi.URLParam(r, "imdbCode")
				movie, err := db.GetMovieByIMDB(imdbCode)
				w.Header().Set("Content-Type", "application/json")
				if err != nil || movie == nil {
					json.NewEncoder(w).Encode(map[string]interface{}{
						"exists": false,
					})
					return
				}
				json.NewEncoder(w).Encode(map[string]interface{}{
					"exists": true,
					"movie":  movie,
				})
			})
			r.Delete("/api/movies/{id}", adminHandler.DeleteMovie)
			r.Put("/api/movies/{id}", adminHandler.UpdateMovie)

			// Series API
			r.Post("/series", seriesHandler.AddSeries)
			r.Get("/api/series/by-imdb/{imdbCode}", func(w http.ResponseWriter, r *http.Request) {
				imdbCode := chi.URLParam(r, "imdbCode")
				series, err := db.GetSeriesByIMDB(imdbCode)
				w.Header().Set("Content-Type", "application/json")
				if err != nil || series == nil {
					json.NewEncoder(w).Encode(map[string]interface{}{
						"exists": false,
					})
					return
				}
				json.NewEncoder(w).Encode(map[string]interface{}{
					"exists": true,
					"series": series,
				})
			})
			r.Delete("/api/series/{id}", seriesHandler.DeleteSeries)
			r.Put("/api/series/{id}", seriesHandler.UpdateSeries)
			r.Post("/api/season-packs", seriesHandler.AddSeasonPack)
			r.Post("/api/season-packs/{id}/expand", seriesHandler.ExpandSeasonPack)
			r.Post("/episodes/{id}/torrent", seriesHandler.AddEpisodeTorrent)

			// Stats API
			r.Get("/api/stats", func(w http.ResponseWriter, r *http.Request) {
				_, movieCount, _ := db.ListMovies(database.MovieFilter{Limit: 1, Page: 1})
				_, seriesCount, _ := db.ListSeries(database.SeriesFilter{Limit: 1, Page: 1})
				torrentStats := torrentService.GetStats()
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"movies":        movieCount,
					"series":        seriesCount,
					"torrents":      torrentStats,
					"activeStreams": torrentStats["active_torrents"],
				})
			})

			// Version endpoint
			r.Get("/api/version", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"version": Version,
					"commit":  Commit,
				})
			})

			// YTS Mirror settings
			r.Get("/api/settings/yts", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"current_mirror": ytsAPIBaseURL,
					"mirrors":        ytsMirrors,
				})
			})
			r.Put("/api/settings/yts", func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Mirror string `json:"mirror"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, "Invalid request body", http.StatusBadRequest)
					return
				}

				// Validate the mirror URL is in our list or allow custom
				valid := false
				for _, m := range ytsMirrors {
					if m == req.Mirror {
						valid = true
						break
					}
				}

				// Also allow any URL that ends with /api/v2
				if !valid && strings.HasSuffix(req.Mirror, "/api/v2") {
					valid = true
				}

				if !valid {
					http.Error(w, "Invalid mirror URL", http.StatusBadRequest)
					return
				}

				ytsAPIBaseURL = req.Mirror
				providers.YTSBaseURL = req.Mirror
				log.Printf("YTS mirror changed to: %s", ytsAPIBaseURL)

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":  "ok",
					"mirror":  ytsAPIBaseURL,
				})
			})
			r.Post("/api/settings/yts/test", func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Mirror string `json:"mirror"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, "Invalid request body", http.StatusBadRequest)
					return
				}

				// Test the mirror
				client := &http.Client{Timeout: 10 * time.Second}
				testURL := req.Mirror + "/list_movies.json?limit=1"
				resp, err := client.Get(testURL)
				if err != nil {
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(map[string]interface{}{
						"status":  "error",
						"message": err.Error(),
					})
					return
				}
				defer resp.Body.Close()

				if resp.StatusCode != 200 {
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(map[string]interface{}{
						"status":  "error",
						"message": fmt.Sprintf("HTTP %d", resp.StatusCode),
					})
					return
				}

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":  "ok",
					"message": "Mirror is working",
				})
			})
		})

		// Check for updates via GitHub releases API
		r.Get("/api/check-update", func(w http.ResponseWriter, rq *http.Request) {
			if !auth.IsAuthed(rq) {
				w.WriteHeader(http.StatusUnauthorized)
				json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
				return
			}
			// Detect Docker: check for /.dockerenv or /run/.containerenv
			isDocker := false
			if _, err := os.Stat("/.dockerenv"); err == nil {
				isDocker = true
			} else if _, err := os.Stat("/run/.containerenv"); err == nil {
				isDocker = true
			}

			client := &http.Client{Timeout: 10 * time.Second}
			resp, err := client.Get("https://api.github.com/repos/" + githubReleasesRepo + "/releases/latest")
			if err != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				json.NewEncoder(w).Encode(map[string]string{"error": "Failed to check for updates"})
				return
			}
			defer resp.Body.Close()

			if resp.StatusCode != 200 {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"update_available": false,
					"current_version":  Version,
					"commit":           Commit,
					"is_docker":        isDocker,
					"message":          "Could not check for updates",
				})
				return
			}

			var release struct {
				TagName     string `json:"tag_name"`
				PublishedAt string `json:"published_at"`
				Body        string `json:"body"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"update_available": false,
					"current_version":  Version,
					"commit":           Commit,
					"is_docker":        isDocker,
				})
				return
			}

			latestVersion := strings.TrimPrefix(release.TagName, "v")
			hasUpdate := Version == "dev" || latestVersion != Version

			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"update_available": hasUpdate,
				"current_version":  Version,
				"commit":           Commit,
				"latest_version":   latestVersion,
				"published_at":     release.PublishedAt,
				"release_notes":    release.Body,
				"is_docker":        isDocker,
			})
		})

		// Auto-update: download latest binary from GitHub releases and restart
			r.Post("/api/update", func(w http.ResponseWriter, r *http.Request) {
				if !auth.IsAuthed(r) {
					w.WriteHeader(http.StatusUnauthorized)
					json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
					return
				}
				execPath, err := os.Executable()
				if err != nil {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					json.NewEncoder(w).Encode(map[string]string{"error": "Cannot determine executable path"})
					return
				}

				goos := runtime.GOOS
				goarch := runtime.GOARCH

				downloadURL := fmt.Sprintf("https://github.com/%s/releases/latest/download/omnius-%s-%s", githubReleasesRepo, goos, goarch)

				client := &http.Client{Timeout: 120 * time.Second}
				resp, err := client.Get(downloadURL)
				if err != nil {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					json.NewEncoder(w).Encode(map[string]string{"error": "Failed to download update: " + err.Error()})
					return
				}
				defer resp.Body.Close()

				if resp.StatusCode != http.StatusOK {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					json.NewEncoder(w).Encode(map[string]string{"error": fmt.Sprintf("Download failed with status: %d", resp.StatusCode)})
					return
				}

				tmpFile, err := os.CreateTemp("", "omnius-update-*")
				if err != nil {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					json.NewEncoder(w).Encode(map[string]string{"error": "Failed to create temp file"})
					return
				}
				tmpPath := tmpFile.Name()

				if _, err := io.Copy(tmpFile, resp.Body); err != nil {
					tmpFile.Close()
					os.Remove(tmpPath)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					json.NewEncoder(w).Encode(map[string]string{"error": "Failed to write update"})
					return
				}
				tmpFile.Close()

				if err := os.Chmod(tmpPath, 0755); err != nil {
					os.Remove(tmpPath)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusInternalServerError)
					json.NewEncoder(w).Encode(map[string]string{"error": "Failed to set permissions"})
					return
				}

				// Replace binary
				if err := os.Rename(tmpPath, execPath); err != nil {
					// Cross-device fallback: copy instead
					srcFile, openErr := os.Open(tmpPath)
					if openErr != nil {
						os.Remove(tmpPath)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusInternalServerError)
						json.NewEncoder(w).Encode(map[string]string{"error": "Failed to open temp file"})
						return
					}
					defer srcFile.Close()

					dstFile, createErr := os.Create(execPath)
					if createErr != nil {
						os.Remove(tmpPath)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusInternalServerError)
						json.NewEncoder(w).Encode(map[string]string{"error": "Failed to replace binary"})
						return
					}
					defer dstFile.Close()

					if _, copyErr := io.Copy(dstFile, srcFile); copyErr != nil {
						os.Remove(tmpPath)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusInternalServerError)
						json.NewEncoder(w).Encode(map[string]string{"error": "Failed to write binary"})
						return
					}
					os.Remove(tmpPath)
				}

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]interface{}{
					"status":  "updated",
					"message": "Update complete. Restarting...",
				})

				// Flush response before exiting
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}

				// Re-exec the new binary in place (keeps container alive in Docker)
				go func() {
					time.Sleep(2 * time.Second)
					execPath, _ := os.Executable()
					syscall.Exec(execPath, os.Args, os.Environ())
				}()
			})

		// Serve SPA - must be last to catch all other routes
		r.Get("/*", serveSPA)
		r.Get("/", serveSPA)
	})

	// Static files
	r.Handle("/static/*", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))

	// Curated IPTV playlists embedded in the binary, e.g. for the channels
	// sync (POST /admin/api/channels/sync with this URL as m3u_url).
	r.Get("/playlists/{name}", func(w http.ResponseWriter, req *http.Request) {
		name := chi.URLParam(req, "name")
		if strings.Contains(name, "/") || strings.Contains(name, "..") {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		data, err := staticFS.ReadFile("static/playlists/" + name)
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "audio/x-mpegurl")
		w.Write(data)
	})

	// Start server
	serverAddr := ":" + cfg.Port
	log.Printf("Starting Torrent Server on http://localhost%s", serverAddr)
	log.Printf("Admin UI: http://localhost%s/admin", serverAddr)
	log.Printf("API: http://localhost%s/api/v2/list_movies.json", serverAddr)

	// Handle graceful shutdown
	go func() {
		sigChan := make(chan os.Signal, 1)
		signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
		<-sigChan
		log.Println("Shutting down...")
		torrentService.Close()
		db.Close()
		os.Exit(0)
	}()

	if err := http.ListenAndServe(serverAddr, r); err != nil {
		log.Fatalf("Server failed: %v", err)
	}

	// Keep reference to avoid unused import error
	_ = omdbService
}

// realIP sets r.RemoteAddr from the proxy-forwarded client IP so request logs
// show the real client. Use ONLY behind a trusted reverse proxy (this deploy
// runs behind basepod) — the headers are client-spoofable otherwise. Replaces
// chi's deprecated middleware.RealIP (GHSA-3fxj-6jh8-hvhx) without changing
// behavior for this trusted-proxy setup.
func realIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ip := forwardedClientIP(r); ip != "" {
			r.RemoteAddr = ip
		}
		next.ServeHTTP(w, r)
	})
}

func forwardedClientIP(r *http.Request) string {
	if xrip := strings.TrimSpace(r.Header.Get("X-Real-IP")); xrip != "" {
		return xrip
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		// The first entry is the original client.
		if i := strings.IndexByte(xff, ','); i >= 0 {
			return strings.TrimSpace(xff[:i])
		}
		return strings.TrimSpace(xff)
	}
	return ""
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// migrateSubtitlesToDisk moves existing VTT content from DB to disk files.
func migrateSubtitlesToDisk(db *database.DB, subtitlesDir string) {
	subs, err := db.GetSubtitlesWithContent()
	if err != nil {
		log.Printf("[Migration] Failed to get subtitles for migration: %v", err)
		return
	}
	if len(subs) == 0 {
		return
	}

	log.Printf("[Migration] Migrating %d subtitles from DB to disk...", len(subs))
	migrated := 0
	for _, sub := range subs {
		dir := filepath.Join(subtitlesDir, sub.ImdbCode)
		if err := os.MkdirAll(dir, 0755); err != nil {
			log.Printf("[Migration] Failed to create dir %s: %v", dir, err)
			continue
		}
		vttPath := filepath.Join(dir, fmt.Sprintf("%d.vtt", sub.ID))
		if err := os.WriteFile(vttPath, []byte(sub.VTTContent), 0644); err != nil {
			log.Printf("[Migration] Failed to write %s: %v", vttPath, err)
			continue
		}
		if err := db.UpdateSubtitlePath(sub.ID, vttPath); err != nil {
			log.Printf("[Migration] Failed to update path for ID %d: %v", sub.ID, err)
			continue
		}
		migrated++
	}
	log.Printf("[Migration] Migrated %d/%d subtitles to disk", migrated, len(subs))
}

// serveSPA serves the Svelte SPA from the embedded static/admin directory
func serveSPA(w http.ResponseWriter, r *http.Request) {
	// Get the path
	urlPath := r.URL.Path

	// Remove /admin prefix if present
	if strings.HasPrefix(urlPath, "/admin") {
		urlPath = strings.TrimPrefix(urlPath, "/admin")
	}
	if urlPath == "" || urlPath == "/" {
		urlPath = "/index.html"
	}

	// Try to get the file from embedded FS
	subFS, err := fs.Sub(staticFS, "static/admin")
	if err != nil {
		http.Error(w, "Admin UI not available", http.StatusInternalServerError)
		return
	}

	// Check if the requested file exists
	filePath := strings.TrimPrefix(urlPath, "/")
	file, err := subFS.Open(filePath)
	if err != nil {
		// File doesn't exist, serve index.html for SPA routing
		filePath = "index.html"
	} else {
		file.Close()
	}

	// Get the file info for content type
	content, err := fs.ReadFile(subFS, filePath)
	if err != nil {
		http.Error(w, "Admin UI not available", http.StatusNotFound)
		return
	}

	// Set content type based on extension
	ext := path.Ext(filePath)
	contentType := "text/html"
	switch ext {
	case ".js":
		contentType = "application/javascript"
	case ".css":
		contentType = "text/css"
	case ".svg":
		contentType = "image/svg+xml"
	case ".png":
		contentType = "image/png"
	case ".ico":
		contentType = "image/x-icon"
	case ".json":
		contentType = "application/json"
	}

	w.Header().Set("Content-Type", contentType)
	w.Write(content)
}
