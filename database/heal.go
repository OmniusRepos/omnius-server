package database

import (
	"strings"

	"torrent-server/models"
)

// GetHealRecord returns the heal bookkeeping row for an item, or nil.
func (d *DB) GetHealRecord(contentType string, contentID uint) *models.HealRecord {
	// Find + Limit instead of First: "no record yet" is the normal case and
	// must not be logged as an error for every healthy item on every run.
	var recs []models.HealRecord
	if err := d.Where("content_type = ? AND content_id = ?", contentType, contentID).Limit(1).Find(&recs).Error; err != nil || len(recs) == 0 {
		return nil
	}
	return &recs[0]
}

// SaveHealRecord inserts or updates a heal record.
func (d *DB) SaveHealRecord(rec *models.HealRecord) error {
	return d.Save(rec).Error
}

// ListHealRecords returns the most recently attempted records, unhealed first.
func (d *DB) ListHealRecords(limit int) ([]models.HealRecord, error) {
	var recs []models.HealRecord
	err := d.Order("healed ASC, last_attempt_unix DESC, id DESC").Limit(limit).Find(&recs).Error
	return recs, err
}

// SetMovieState updates only the state column ("ok" | "unavailable").
func (d *DB) SetMovieState(movieID uint, state string) error {
	return d.Model(&models.Movie{}).Where("id = ?", movieID).Update("state", state).Error
}

// AllTorrentHashes returns every distinct info-hash known to the catalog
// (movie torrents, episode torrents and season packs), lower-cased.
func (d *DB) AllTorrentHashes() ([]string, error) {
	seen := map[string]struct{}{}
	var out []string
	for _, model := range []any{&models.Torrent{}, &models.EpisodeTorrent{}, &models.SeasonPack{}} {
		var hashes []string
		if err := d.Model(model).Distinct().Pluck("hash", &hashes).Error; err != nil {
			return nil, err
		}
		for _, h := range hashes {
			h = strings.ToLower(strings.TrimSpace(h))
			if len(h) != 40 {
				continue
			}
			if _, ok := seen[h]; !ok {
				seen[h] = struct{}{}
				out = append(out, h)
			}
		}
	}
	return out, nil
}

// UpdateSwarmStats writes fresh seed/peer counts for one info-hash wherever it
// appears. Hash matching is case-insensitive (providers disagree on case).
func (d *DB) UpdateSwarmStats(hash string, seeds, peers uint) error {
	values := map[string]any{"seeds": seeds, "peers": peers}
	for _, model := range []any{&models.Torrent{}, &models.EpisodeTorrent{}, &models.SeasonPack{}} {
		if err := d.Model(model).Where("LOWER(hash) = ?", strings.ToLower(hash)).Updates(values).Error; err != nil {
			return err
		}
	}
	return nil
}

// CountSeriesTorrents returns how many episode torrents and season packs a series has.
func (d *DB) CountSeriesTorrents(seriesID uint) (total int64, alive int64) {
	var n int64
	d.Model(&models.EpisodeTorrent{}).Where("series_id = ?", seriesID).Count(&n)
	total += n
	d.Model(&models.EpisodeTorrent{}).Where("series_id = ? AND seeds > 0", seriesID).Count(&n)
	alive += n
	d.Model(&models.SeasonPack{}).Where("series_id = ?", seriesID).Count(&n)
	total += n
	d.Model(&models.SeasonPack{}).Where("series_id = ? AND seeds > 0", seriesID).Count(&n)
	alive += n
	return total, alive
}

// AllMovies returns every movie with its torrents, newest first. Unlike
// ListMovies it is not paginated (ListMovies caps a page at 50 rows), so
// maintenance jobs that must visit the whole catalog use this.
func (d *DB) AllMovies() ([]models.Movie, error) {
	var movies []models.Movie
	err := d.Preload("Torrents").Order("id DESC").Find(&movies).Error
	return movies, err
}

// AllSeries returns every series, newest first, unpaginated.
func (d *DB) AllSeries() ([]models.Series, error) {
	var list []models.Series
	err := d.Order("id DESC").Find(&list).Error
	return list, err
}

// TorrentHashKnown reports whether an info-hash belongs to any catalog torrent.
func (d *DB) TorrentHashKnown(hash string) bool {
	h := strings.ToLower(hash)
	for _, model := range []any{&models.Torrent{}, &models.EpisodeTorrent{}, &models.SeasonPack{}} {
		var n int64
		d.Model(model).Where("LOWER(hash) = ?", h).Count(&n)
		if n > 0 {
			return true
		}
	}
	return false
}
