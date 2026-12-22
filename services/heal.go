package services

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"torrent-server/database"
	"torrent-server/models"
)

// Issues a catalog item can have. Self-heal tries to fix each of them.
const (
	IssueMissingDetails = "missing_details" // no title / year / cover / plot / genres
	IssueThinDetails    = "thin_details"    // basics are there, but no backdrop or no cast
	IssueNoTorrents     = "no_torrents"     // nothing to play
	IssueDeadTorrents   = "dead_torrents"   // torrents exist but none has a seeder

	StateOK          = "ok"
	StateUnavailable = "unavailable"

	// After this many failed attempts an unplayable movie is marked unavailable.
	healGiveUpAttempts = 3
	healBaseBackoff    = 6 * time.Hour
	healMaxBackoff     = 7 * 24 * time.Hour
)

// MovieIssues reports what is wrong with a movie. Pure: no I/O.
func MovieIssues(m *models.Movie) []string {
	var issues []string
	if strings.TrimSpace(m.Title) == "" || m.Year == 0 || m.MediumCoverImage == "" ||
		(m.Summary == "" && m.DescriptionFull == "") || len(m.Genres) == 0 {
		issues = append(issues, IssueMissingDetails)
	} else if m.BackgroundImage == "" || len(m.Cast) == 0 {
		issues = append(issues, IssueThinDetails)
	}
	// A "coming soon" title is expected to have no torrents yet.
	if m.Status != "coming_soon" {
		if len(m.Torrents) == 0 {
			issues = append(issues, IssueNoTorrents)
		} else {
			alive := false
			for _, t := range m.Torrents {
				if t.Seeds > 0 {
					alive = true
					break
				}
			}
			if !alive {
				issues = append(issues, IssueDeadTorrents)
			}
		}
	}
	return issues
}

// SeriesIssues reports what is wrong with a series, given its torrent counts.
func SeriesIssues(s *models.Series, totalTorrents, aliveTorrents int64) []string {
	var issues []string
	if strings.TrimSpace(s.Title) == "" || s.Year == 0 || s.PosterImage == "" ||
		s.Summary == "" || len(s.Genres) == 0 || s.TotalSeasons == 0 {
		issues = append(issues, IssueMissingDetails)
	}
	if totalTorrents == 0 {
		issues = append(issues, IssueNoTorrents)
	} else if aliveTorrents == 0 {
		issues = append(issues, IssueDeadTorrents)
	}
	return issues
}

// healBackoff is how long to wait before retrying after the given number of
// failed attempts: 6h, 12h, 24h, … capped at 7 days.
func healBackoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := healBaseBackoff
	for i := 1; i < attempts; i++ {
		d *= 2
		if d >= healMaxBackoff {
			return healMaxBackoff
		}
	}
	return d
}

// inBackoff reports whether an item should be left alone for now. The wait
// only applies to the problems that were already tried: if the item now has a
// different set of issues (a new kind of defect, or one we only recently
// learned to detect), it is attempted right away.
func inBackoff(rec *models.HealRecord, issues []string, nowUnix int64) bool {
	if rec == nil || rec.NextAttemptUnix <= nowUnix {
		return false
	}
	return rec.Issues == strings.Join(issues, ",")
}

func isPlayable(issues []string) bool {
	for _, i := range issues {
		if i == IssueNoTorrents || i == IssueDeadTorrents {
			return false
		}
	}
	return true
}

// HealStatus is the progress/result of the current or last heal run.
type HealStatus struct {
	Running        bool   `json:"running"`
	Phase          string `json:"phase"`
	StartedAt      string `json:"started_at,omitempty"`
	CompletedAt    string `json:"completed_at,omitempty"`
	HashesScraped  int    `json:"hashes_scraped"`
	HashesAnswered int    `json:"hashes_answered"`
	TorrentsPruned int    `json:"torrents_pruned"`
	MoviesBroken   int    `json:"movies_broken"`
	MoviesTried    int    `json:"movies_tried"`
	MoviesHealed   int    `json:"movies_healed"`
	SeriesBroken   int    `json:"series_broken"`
	SeriesTried    int    `json:"series_tried"`
	SeriesHealed   int    `json:"series_healed"`
	MarkedDown     int    `json:"marked_unavailable"`
	LastError      string `json:"last_error,omitempty"`
}

// HealService finds catalog items that are missing details, have no torrents
// or only dead torrents, and repairs them from upstream sources.
type HealService struct {
	db   *database.DB
	sync *SyncService

	// Seams for tests.
	scrape        func(hashes []string) map[string]SwarmStats
	refreshMovie  func(*models.Movie) error
	findTorrents  func(*models.Movie) int
	refreshSeries func(*models.Series) error
	now           func() time.Time
	pause         time.Duration

	mu       sync.Mutex
	status   HealStatus
	inFlight map[string]bool
}

func NewHealService(db *database.DB, syncService *SyncService) *HealService {
	h := &HealService{
		db:       db,
		sync:     syncService,
		now:      time.Now,
		pause:    2 * time.Second, // be polite to upstream APIs
		inFlight: map[string]bool{},
	}
	h.scrape = func(hashes []string) map[string]SwarmStats {
		return ScrapeTrackers(DefaultScrapeTrackers, hashes, 6*time.Second)
	}
	h.refreshMovie = func(m *models.Movie) error {
		defer syncService.lockItem(m.ImdbCode)()
		return syncService.repairMovieDetails(m)
	}
	h.findTorrents = func(m *models.Movie) int { return syncService.SyncMovieTorrents(m) }
	h.refreshSeries = func(s *models.Series) error {
		_, err := syncService.RefreshSeries(s)
		return err
	}
	return h
}

func (h *HealService) GetStatus() HealStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.status
}

func (h *HealService) setStatus(update func(*HealStatus)) {
	h.mu.Lock()
	update(&h.status)
	h.mu.Unlock()
}

// Start runs a heal pass shortly after boot and then every interval.
func (h *HealService) Start(interval time.Duration, maxMovies, maxSeries int) {
	go func() {
		time.Sleep(2 * time.Minute)
		for {
			if err := h.Run(maxMovies, maxSeries); err != nil {
				log.Printf("[Heal] %v", err)
			}
			time.Sleep(interval)
		}
	}()
}

// RunAsync starts a heal pass in the background. Errors if one is running.
func (h *HealService) RunAsync(maxMovies, maxSeries int) error {
	h.mu.Lock()
	running := h.status.Running
	h.mu.Unlock()
	if running {
		return fmt.Errorf("heal already in progress")
	}
	go func() {
		if err := h.Run(maxMovies, maxSeries); err != nil {
			log.Printf("[Heal] %v", err)
		}
	}()
	return nil
}

// Run does one heal pass: refresh swarm stats for every torrent, then repair
// up to maxMovies movies and maxSeries series that are due for an attempt.
func (h *HealService) Run(maxMovies, maxSeries int) error {
	h.mu.Lock()
	if h.status.Running {
		h.mu.Unlock()
		return fmt.Errorf("heal already in progress")
	}
	h.status = HealStatus{Running: true, Phase: "scraping", StartedAt: h.now().Format(time.RFC3339)}
	h.mu.Unlock()

	defer func() {
		if r := recover(); r != nil {
			log.Printf("[Heal] panic: %v", r)
			h.setStatus(func(s *HealStatus) { s.LastError = fmt.Sprint(r) })
		}
		h.setStatus(func(s *HealStatus) {
			s.Running = false
			s.Phase = "done"
			s.CompletedAt = h.now().Format(time.RFC3339)
		})
		st := h.GetStatus()
		log.Printf("[Heal] done: scraped %d/%d hashes; movies %d broken, %d tried, %d healed; series %d broken, %d tried, %d healed; %d marked unavailable",
			st.HashesAnswered, st.HashesScraped, st.MoviesBroken, st.MoviesTried, st.MoviesHealed,
			st.SeriesBroken, st.SeriesTried, st.SeriesHealed, st.MarkedDown)
	}()

	h.refreshSwarmStats()

	// With live seed counts in place, drop repeats and torrents made
	// redundant by a better-seeded one of the same quality.
	h.setStatus(func(s *HealStatus) { s.Phase = "pruning" })
	if movies, episodes, err := h.db.PruneRedundantTorrents(); err != nil {
		h.setStatus(func(s *HealStatus) { s.LastError = "prune torrents: " + err.Error() })
	} else {
		h.setStatus(func(s *HealStatus) { s.TorrentsPruned = movies + episodes })
		if movies+episodes > 0 {
			log.Printf("[Heal] pruned %d redundant movie torrents and %d redundant episode torrents", movies, episodes)
		}
	}

	h.setStatus(func(s *HealStatus) { s.Phase = "movies" })
	h.healMovies(maxMovies)

	h.setStatus(func(s *HealStatus) { s.Phase = "series" })
	h.healSeries(maxSeries)
	return nil
}

// refreshSwarmStats re-scrapes seed/peer counts for every known torrent so
// "dead" is judged on live numbers, not on whatever the provider said at import.
func (h *HealService) refreshSwarmStats() {
	hashes, err := h.db.AllTorrentHashes()
	if err != nil {
		h.setStatus(func(s *HealStatus) { s.LastError = "list hashes: " + err.Error() })
		return
	}
	h.setStatus(func(s *HealStatus) { s.HashesScraped = len(hashes) })
	if len(hashes) == 0 {
		return
	}
	log.Printf("[Heal] scraping swarm stats for %d torrents", len(hashes))
	stats := h.scrape(hashes)
	log.Printf("[Heal] trackers answered for %d of %d torrents", len(stats), len(hashes))
	// Hashes missing from stats got no answer from any tracker: leave them alone.
	for hash, st := range stats {
		if err := h.db.UpdateSwarmStats(hash, st.Seeds, st.Peers); err != nil {
			log.Printf("[Heal] update swarm stats %s: %v", hash, err)
		}
	}
	h.setStatus(func(s *HealStatus) { s.HashesAnswered = len(stats) })
}

func (h *HealService) healMovies(max int) {
	movies, err := h.db.AllMovies()
	if err != nil {
		h.setStatus(func(s *HealStatus) { s.LastError = "list movies: " + err.Error() })
		return
	}
	nowUnix := h.now().Unix()
	tried := 0
	for i := range movies {
		m := &movies[i]
		issues := MovieIssues(m)
		rec := h.db.GetHealRecord("movie", m.ID)

		if len(issues) == 0 {
			h.markMovieHealthy(m, rec)
			continue
		}
		h.setStatus(func(s *HealStatus) { s.MoviesBroken++ })

		if tried >= max || inBackoff(rec, issues, nowUnix) {
			continue
		}
		if tried > 0 && h.pause > 0 {
			time.Sleep(h.pause)
		}
		tried++
		h.setStatus(func(s *HealStatus) { s.MoviesTried++ })
		if h.healMovie(m.ID) {
			h.setStatus(func(s *HealStatus) { s.MoviesHealed++ })
		}
	}
}

// markMovieHealthy closes an open heal record and clears an "unavailable"
// state once a movie is fine again (e.g. its swarm came back to life).
func (h *HealService) markMovieHealthy(m *models.Movie, rec *models.HealRecord) {
	if m.State == StateUnavailable {
		_ = h.db.SetMovieState(m.ID, StateOK)
	}
	if rec != nil && !rec.Healed {
		rec.Healed = true
		rec.Issues = ""
		rec.LastResult = "healthy"
		_ = h.db.SaveHealRecord(rec)
	}
}

// healMovie attempts to repair one movie now and records the outcome.
// Returns true when the movie has no issues left afterwards.
func (h *HealService) healMovie(id uint) bool {
	m, err := h.db.GetMovie(id)
	if err != nil || m == nil {
		return false
	}
	before := MovieIssues(m)
	if len(before) == 0 {
		return true
	}

	var notes []string
	for _, issue := range before {
		switch issue {
		case IssueMissingDetails, IssueThinDetails:
			if m.ImdbCode == "" {
				notes = append(notes, "no imdb code, cannot refetch details")
			} else if err := h.refreshMovie(m); err != nil {
				notes = append(notes, "details: "+err.Error())
			} else {
				notes = append(notes, "details refetched")
			}
		case IssueNoTorrents, IssueDeadTorrents:
			// Search providers for releases we do not have yet.
			added := h.findTorrents(m)
			notes = append(notes, fmt.Sprintf("%d new torrent(s)", added))
		}
	}

	// Re-read to judge the result on what is actually stored.
	after := before
	if fresh, err := h.db.GetMovie(id); err == nil && fresh != nil {
		m = fresh
		after = MovieIssues(m)
	}

	rec := h.db.GetHealRecord("movie", id)
	if rec == nil {
		rec = &models.HealRecord{ContentType: "movie", ContentID: id}
	}
	now := h.now()
	rec.Title = m.Title
	rec.Attempts++
	rec.LastAttemptUnix = now.Unix()
	rec.Issues = strings.Join(after, ",")
	rec.Healed = len(after) == 0
	rec.LastResult = strings.Join(notes, "; ")
	rec.NextAttemptUnix = now.Add(healBackoff(rec.Attempts)).Unix()

	switch {
	case isPlayable(after):
		if m.State == StateUnavailable {
			_ = h.db.SetMovieState(id, StateOK)
		}
		// A coming-soon title that now has live torrents is available.
	case rec.Attempts >= healGiveUpAttempts && m.State != StateUnavailable:
		_ = h.db.SetMovieState(id, StateUnavailable)
		h.setStatus(func(s *HealStatus) { s.MarkedDown++ })
	}
	if err := h.db.SaveHealRecord(rec); err != nil {
		log.Printf("[Heal] save record for movie %d: %v", id, err)
	}

	log.Printf("[Heal] movie %d %q: %v -> %v (%s)", id, m.Title, before, after, rec.LastResult)
	return len(after) == 0
}

func (h *HealService) healSeries(max int) {
	list, err := h.db.AllSeries()
	if err != nil {
		h.setStatus(func(s *HealStatus) { s.LastError = "list series: " + err.Error() })
		return
	}
	nowUnix := h.now().Unix()
	tried := 0
	for i := range list {
		s := &list[i]
		total, alive := h.db.CountSeriesTorrents(s.ID)
		issues := h.seriesIssues(s, total, alive)
		rec := h.db.GetHealRecord("series", s.ID)

		if len(issues) == 0 {
			if rec != nil && !rec.Healed {
				rec.Healed = true
				rec.Issues = ""
				rec.LastResult = "healthy"
				_ = h.db.SaveHealRecord(rec)
			}
			continue
		}
		h.setStatus(func(st *HealStatus) { st.SeriesBroken++ })

		if tried >= max || inBackoff(rec, issues, nowUnix) {
			continue
		}
		if tried > 0 && h.pause > 0 {
			time.Sleep(h.pause)
		}
		tried++
		h.setStatus(func(st *HealStatus) { st.SeriesTried++ })
		if h.healOneSeries(s.ID) {
			h.setStatus(func(st *HealStatus) { st.SeriesHealed++ })
		}
	}
}

// healOneSeries re-syncs one series (details, episodes and episode torrents).
func (h *HealService) healOneSeries(id uint) bool {
	s, err := h.db.GetSeries(id)
	if err != nil || s == nil {
		return false
	}
	total, alive := h.db.CountSeriesTorrents(id)
	before := h.seriesIssues(s, total, alive)
	if len(before) == 0 {
		return true
	}

	note := "resynced"
	if s.ImdbCode == "" {
		note = "no imdb code, cannot resync"
	} else if err := h.refreshSeries(s); err != nil {
		note = "resync: " + err.Error()
	}

	after := before
	if fresh, err := h.db.GetSeries(id); err == nil && fresh != nil {
		s = fresh
		total, alive = h.db.CountSeriesTorrents(id)
		after = h.seriesIssues(s, total, alive)
	}

	rec := h.db.GetHealRecord("series", id)
	if rec == nil {
		rec = &models.HealRecord{ContentType: "series", ContentID: id}
	}
	now := h.now()
	rec.Title = s.Title
	rec.Attempts++
	rec.LastAttemptUnix = now.Unix()
	rec.Issues = strings.Join(after, ",")
	rec.Healed = len(after) == 0
	rec.LastResult = note
	rec.NextAttemptUnix = now.Add(healBackoff(rec.Attempts)).Unix()
	if err := h.db.SaveHealRecord(rec); err != nil {
		log.Printf("[Heal] save record for series %d: %v", id, err)
	}

	log.Printf("[Heal] series %d %q: %v -> %v (%s)", id, s.Title, before, after, note)
	return len(after) == 0
}

// HealMovieIfBroken repairs one movie in the background when it has issues and
// is due for an attempt. Called when a client opens the movie, so the titles
// people actually look at are fixed first. Never blocks the request.
func (h *HealService) HealMovieIfBroken(m *models.Movie) {
	if m == nil {
		return
	}
	issues := MovieIssues(m)
	if len(issues) == 0 {
		return
	}
	h.healInBackground("movie", m.ID, issues, func() { h.healMovie(m.ID) })
}

// HealSeriesIfBroken is the series counterpart of HealMovieIfBroken.
func (h *HealService) HealSeriesIfBroken(s *models.Series) {
	if s == nil {
		return
	}
	total, alive := h.db.CountSeriesTorrents(s.ID)
	issues := h.seriesIssues(s, total, alive)
	if len(issues) == 0 {
		return
	}
	h.healInBackground("series", s.ID, issues, func() { h.healOneSeries(s.ID) })
}

func (h *HealService) healInBackground(contentType string, id uint, issues []string, fn func()) {
	if inBackoff(h.db.GetHealRecord(contentType, id), issues, h.now().Unix()) {
		return // these issues were tried recently; wait for the backoff
	}
	key := fmt.Sprintf("%s:%d", contentType, id)
	h.mu.Lock()
	if h.inFlight[key] {
		h.mu.Unlock()
		return
	}
	h.inFlight[key] = true
	h.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[Heal] panic healing %s: %v", key, r)
			}
			h.mu.Lock()
			delete(h.inFlight, key)
			h.mu.Unlock()
		}()
		fn()
	}()
}
