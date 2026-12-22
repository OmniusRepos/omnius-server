package database

import (
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm/clause"

	"torrent-server/models"
)

type SeriesFilter struct {
	Limit         int
	Page          int
	MinimumRating float32
	QueryTerm     string
	Genre         string
	SortBy        string
	OrderBy       string
	Year          int
	Status        string
	Network       string
}

func (d *DB) ListSeries(filter SeriesFilter) ([]models.Series, int, error) {
	if filter.Limit <= 0 || filter.Limit > 50 {
		filter.Limit = 20
	}
	if filter.Page <= 0 {
		filter.Page = 1
	}
	if filter.SortBy == "" {
		filter.SortBy = "date_added"
	}
	if filter.OrderBy == "" {
		filter.OrderBy = "desc"
	}

	query := d.Model(&models.Series{})

	if filter.MinimumRating > 0 {
		query = query.Where("rating >= ?", filter.MinimumRating)
	}
	if filter.QueryTerm != "" {
		query = query.Where("LOWER(title) LIKE ? OR imdb_code = ?", "%"+strings.ToLower(filter.QueryTerm)+"%", filter.QueryTerm)
	}
	if filter.Genre != "" {
		query = query.Where("genres LIKE ?", "%"+filter.Genre+"%")
	}
	if filter.Year > 0 {
		query = query.Where("year = ?", filter.Year)
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.Network != "" {
		query = query.Where("network = ?", filter.Network)
	}

	var totalCount int64
	if err := query.Count(&totalCount).Error; err != nil {
		return nil, 0, err
	}

	validSortColumns := map[string]string{
		"title": "title", "year": "year", "rating": "rating",
		"date_added": "date_added_unix",
	}
	sortCol, ok := validSortColumns[filter.SortBy]
	if !ok {
		sortCol = "date_added_unix"
	}

	orderDir := "DESC"
	if strings.ToLower(filter.OrderBy) == "asc" {
		orderDir = "ASC"
	}

	offset := (filter.Page - 1) * filter.Limit

	var seriesList []models.Series
	err := query.
		// id tiebreaker keeps ordering stable across paginated pages when the
		// sort column has ties (e.g. many series share a rating); without it,
		// tied rows can shuffle between pages and the client sees duplicates.
		Order(fmt.Sprintf("%s %s, id DESC", sortCol, orderDir)).
		Limit(filter.Limit).
		Offset(offset).
		Find(&seriesList).Error

	return seriesList, int(totalCount), err
}

func (d *DB) GetSeries(id uint) (*models.Series, error) {
	var s models.Series
	if err := d.First(&s, id).Error; err != nil {
		return nil, err
	}
	return &s, nil
}

func (d *DB) GetSeriesByIMDB(imdbCode string) (*models.Series, error) {
	var s models.Series
	if err := d.Where("imdb_code = ?", imdbCode).First(&s).Error; err != nil {
		return nil, err
	}
	return &s, nil
}

func (d *DB) CreateSeries(s *models.Series) error {
	now := time.Now()
	if s.DateAdded == "" {
		s.DateAdded = now.Format("2006-01-02 15:04:05")
	}
	if s.DateAddedUnix == 0 {
		s.DateAddedUnix = now.Unix()
	}
	return d.Create(s).Error
}

func (d *DB) UpdateSeries(s *models.Series) error {
	return d.Save(s).Error
}

func (d *DB) DeleteSeries(id uint) error {
	d.Where("episode_id IN (?)",
		d.DB.Model(&models.Episode{}).Select("id").Where("series_id = ?", id),
	).Delete(&models.EpisodeTorrent{})
	d.Where("series_id = ?", id).Delete(&models.Episode{})
	d.Where("series_id = ?", id).Delete(&models.SeasonPack{})
	return d.Delete(&models.Series{}, id).Error
}

func (d *DB) GetEpisodes(seriesID uint, season int) ([]models.Episode, error) {
	query := d.Where("series_id = ?", seriesID)
	if season > 0 {
		query = query.Where("season_number = ?", season)
	}

	var episodes []models.Episode
	err := query.Order("season_number, episode_number").Preload("Torrents").Find(&episodes).Error
	if err != nil {
		return nil, err
	}

	return episodes, nil
}

// ensureSeason creates the parent seasons row if missing. Episodes have a
// foreign key to seasons(series_id, season_number), so the season must exist
// before any episode is inserted. Idempotent via ON CONFLICT DO NOTHING.
func (d *DB) ensureSeason(seriesID, seasonNumber uint) error {
	season := &models.Season{SeriesID: seriesID, SeasonNumber: seasonNumber}
	return d.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "series_id"}, {Name: "season_number"}},
		DoNothing: true,
	}).Create(season).Error
}

func (d *DB) CreateEpisode(e *models.Episode) error {
	// Episodes FK-reference seasons(series_id, season_number); make sure the
	// parent season exists first or the insert fails with a FK violation.
	if err := d.ensureSeason(e.SeriesID, e.SeasonNumber); err != nil {
		return err
	}
	return d.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "series_id"}, {Name: "season_number"}, {Name: "episode_number"},
		},
		DoUpdates: clause.AssignmentColumns([]string{
			"title", "summary", "air_date", "runtime", "still_image",
		}),
	}).Create(e).Error
}

func (d *DB) GetEpisodeTorrents(episodeID uint) ([]models.EpisodeTorrent, error) {
	var torrents []models.EpisodeTorrent
	err := d.Where("episode_id = ?", episodeID).Find(&torrents).Error
	return torrents, err
}

// CreateEpisodeTorrent stores a torrent for an episode unless that episode
// already has the same info-hash (series are re-synced repeatedly and each
// pass would otherwise insert duplicates) or is already well served in that
// quality. A skipped torrent is not an error.
func (d *DB) CreateEpisodeTorrent(t *models.EpisodeTorrent) error {
	var prior models.EpisodeTorrent
	if err := d.Where("episode_id = ? AND LOWER(hash) = ?", t.EpisodeID, strings.ToLower(t.Hash)).Limit(1).Find(&prior).Error; err != nil {
		return err
	}
	if prior.ID != 0 {
		if prior.Seeds == 0 && t.Seeds > 0 {
			return d.Model(&prior).Updates(map[string]any{"seeds": t.Seeds, "peers": t.Peers}).Error
		}
		return nil
	}
	var count int64
	// One good torrent per quality is enough. Skip a release when the episode
	// already has a live torrent of the same quality that is seeded at least
	// as well; a better-seeded one is still accepted.
	d.Model(&models.EpisodeTorrent{}).
		Where("episode_id = ? AND LOWER(TRIM(quality)) = ? AND seeds > 0 AND seeds >= ?",
			t.EpisodeID, strings.ToLower(strings.TrimSpace(t.Quality)), t.Seeds).
		Count(&count)
	if count > 0 && (t.Seeds != 1 || count >= 2) {
		return nil
	}
	return d.Create(t).Error
}

func (d *DB) GetSeasonPacks(seriesID uint) ([]models.SeasonPack, error) {
	var packs []models.SeasonPack
	err := d.Where("series_id = ?", seriesID).Order("season_number").Find(&packs).Error
	return packs, err
}

func (d *DB) GetSeasonPack(id uint) (*models.SeasonPack, error) {
	var p models.SeasonPack
	if err := d.First(&p, id).Error; err != nil {
		return nil, err
	}
	return &p, nil
}

func (d *DB) CreateSeasonPack(p *models.SeasonPack) error {
	var prior models.SeasonPack
	if err := d.Where("lower(hash) = ?", strings.ToLower(p.Hash)).Limit(1).Find(&prior).Error; err != nil {
		return err
	}
	if prior.ID != 0 {
		if prior.SeriesID != p.SeriesID || prior.Season != p.Season {
			return fmt.Errorf("pack belongs to a different season")
		}
		if prior.Seeds == 0 && p.Seeds > 0 {
			prior.Seeds = p.Seeds
			if err := d.Model(&prior).Update("seeds", p.Seeds).Error; err != nil {
				return err
			}
		}
		*p = prior
		return nil
	}
	return d.Create(p).Error
}
