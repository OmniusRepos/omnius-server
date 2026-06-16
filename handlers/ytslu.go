package handlers

import (
	"encoding/json"
	"net/http"
	"strings"

	"torrent-server/providers"
	"torrent-server/services"
)

// YTSLUHandler exposes the yts.lu (en.yts.lu) TMDB+torrents API to the admin UI:
// read-only browse/proxy endpoints for discovery (popular / trending / etc.) and
// a write endpoint that imports a chosen title via the existing sync pipeline.
type YTSLUHandler struct {
	provider    *providers.YTSLUProvider
	syncService *services.SyncService
}

func NewYTSLUHandler() *YTSLUHandler {
	return &YTSLUHandler{provider: providers.NewYTSLUProvider()}
}

// SetSyncService wires the sync service used by Import.
func (h *YTSLUHandler) SetSyncService(s *services.SyncService) { h.syncService = s }

// List handles GET /admin/api/ytslu/list?list=<action>&mode=tv|movie&page=&sort=&...
// It dispatches across every yts.lu list endpoint from a single route so the
// admin page can switch rows just by changing the `list` param.
func (h *YTSLUHandler) List(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list := q.Get("list")
	if list == "" {
		list = "popular"
	}
	mode := modeOrTV(q.Get("mode"))
	page := parseInt(q.Get("page"), 1)
	sort := q.Get("sort")

	var (
		res *providers.YTSLUListResult
		err error
	)
	switch list {
	case "popular":
		res, err = h.provider.Popular(mode, page, sort)
	case "top_rated":
		res, err = h.provider.TopRated(mode, page, sort)
	case "trending", "trending_all":
		res, err = h.provider.TrendingAll(mode, page, sort, q.Get("time"))
	case "discover":
		res, err = h.provider.Discover(mode, page, sort, q.Get("genre"), parseInt(q.Get("year"), 0))
	case "search":
		query := strings.TrimSpace(q.Get("q"))
		if query == "" {
			writeError(w, "q is required for search")
			return
		}
		res, err = h.provider.Search(mode, query, page)
	case "upcoming":
		res, err = h.provider.Upcoming(page, sort)
	case "now_playing":
		res, err = h.provider.NowPlaying(page, sort)
	case "on_the_air":
		res, err = h.provider.OnTheAir(page, sort)
	case "airing_today":
		res, err = h.provider.AiringToday(page, sort)
	default:
		writeError(w, "unknown list: "+list)
		return
	}
	if err != nil {
		writeError(w, err.Error())
		return
	}
	writeSuccess(w, res)
}

// TVDetails handles GET /admin/api/ytslu/tv_details?id=
func (h *YTSLUHandler) TVDetails(w http.ResponseWriter, r *http.Request) {
	id := parseInt(r.URL.Query().Get("id"), 0)
	if id == 0 {
		writeError(w, "id is required")
		return
	}
	details, err := h.provider.GetTVDetails(id)
	if err != nil {
		writeError(w, err.Error())
		return
	}
	writeSuccess(w, details)
}

// SeasonDetails handles GET /admin/api/ytslu/season_details?id=&season=
func (h *YTSLUHandler) SeasonDetails(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := parseInt(q.Get("id"), 0)
	if id == 0 {
		writeError(w, "id is required")
		return
	}
	season := parseInt(q.Get("season"), 0)
	details, err := h.provider.GetSeasonDetails(id, season)
	if err != nil {
		writeError(w, err.Error())
		return
	}
	writeSuccess(w, details)
}

// Torrents handles GET /admin/api/ytslu/torrents?mode=tv|movie&name=&year=&quality=
func (h *YTSLUHandler) Torrents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	name := strings.TrimSpace(q.Get("name"))
	if name == "" {
		writeError(w, "name is required")
		return
	}
	torrents, err := h.provider.SearchTorrents(modeOrTV(q.Get("mode")), name, parseInt(q.Get("year"), 0), q.Get("quality"))
	if err != nil {
		writeError(w, err.Error())
		return
	}
	writeSuccess(w, map[string]any{
		"count":    len(torrents),
		"torrents": torrents,
	})
}

// ImportRequest is the body for POST /admin/api/ytslu/import.
type ImportRequest struct {
	Title string `json:"title"`
	Name  string `json:"name"`
	Year  int    `json:"year"`
	Kind  string `json:"kind"` // "movie" or "tv"
	Max   int    `json:"max"`
}

// Import handles POST /admin/api/ytslu/import — adds a yts.lu list item to the
// local catalog. It resolves the title through the existing sync pipeline
// (IMDB/EZTV for TV, YTS.mx for movies), which keeps the IMDB-keyed model and
// reuses subtitle/ratings/torrent machinery.
func (h *YTSLUHandler) Import(w http.ResponseWriter, r *http.Request) {
	if h.syncService == nil {
		writeError(w, "sync service unavailable")
		return
	}

	var req ImportRequest
	_ = json.NewDecoder(r.Body).Decode(&req) // body optional; fall back to query

	q := r.URL.Query()
	title := firstNonEmpty(req.Title, req.Name, q.Get("title"), q.Get("name"))
	if title == "" {
		writeError(w, "title is required")
		return
	}
	kind := strings.ToLower(firstNonEmpty(req.Kind, q.Get("kind"), "tv"))
	max := req.Max
	if max <= 0 {
		max = parseInt(q.Get("max"), 2)
	}

	if kind == "movie" {
		movies, err := h.syncService.SearchAndSyncFromYTS(title, max)
		if err != nil {
			writeError(w, "import failed: "+err.Error())
			return
		}
		writeSuccess(w, map[string]any{
			"kind":     "movie",
			"title":    title,
			"imported": len(movies),
			"movies":   movies,
		})
		return
	}

	series, err := h.syncService.SearchAndSyncSeries(title, max)
	if err != nil {
		writeError(w, "import failed: "+err.Error())
		return
	}
	writeSuccess(w, map[string]any{
		"kind":     "tv",
		"title":    title,
		"imported": len(series),
		"series":   series,
	})
}

// modeOrTV normalizes the mode param to "tv" or "movie" (default "tv").
func modeOrTV(mode string) string {
	if strings.EqualFold(mode, "movie") {
		return "movie"
	}
	return "tv"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
