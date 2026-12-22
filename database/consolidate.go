package database

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"torrent-server/models"
)

var movieHash = regexp.MustCompile(`^[0-9a-f]{40}$`)
var movieIMDb = regexp.MustCompile(`^tt[0-9]{7,12}$`)

// MergeMovie accepts partial imports. The IMDb ID is the only identity key.
// An explicit admin edit or refresh can still replace a populated field.
func (d *DB) MergeMovie(in models.Movie) (created bool, err error) {
	in.ImdbCode = strings.ToLower(strings.TrimSpace(in.ImdbCode))
	if !movieIMDb.MatchString(in.ImdbCode) {
		return false, errors.New("invalid movie IMDb ID")
	}
	sources := in.Torrents
	in.ID, in.Torrents = 0, nil
	err = d.Transaction(func(tx *gorm.DB) error {
		db := &DB{tx}
		var movie models.Movie
		e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("imdb_code = ?", in.ImdbCode).First(&movie).Error
		switch {
		case errors.Is(e, gorm.ErrRecordNotFound):
			if !CompleteMovie(&in) {
				return errors.New("incomplete movie metadata")
			}
			if len(sources) == 0 {
				return errors.New("no matching seeded movie source")
			}
			if e = db.CreateMovie(&in); e != nil {
				return e
			}
			movie = in
			created = true
		case e != nil:
			return e
		default:
			fields := missingMovieFields(&movie, &in)
			if len(fields) > 0 {
				if e = tx.Model(&movie).Select(fields).Updates(&in).Error; e != nil {
					return e
				}
			}
		}
		for _, s := range sources {
			s.ID, s.MovieID = 0, movie.ID
			s.Hash = strings.ToLower(strings.TrimSpace(s.Hash))
			if !movieHash.MatchString(s.Hash) || s.Hash == strings.Repeat("0", 40) || s.Seeds == 0 {
				return errors.New("invalid or unseeded movie source")
			}
			var prior models.Torrent
			e = tx.Where("LOWER(hash) = ?", s.Hash).First(&prior).Error
			switch {
			case errors.Is(e, gorm.ErrRecordNotFound):
				if e = db.CreateTorrent(&s); e != nil {
					return e
				}
			case e != nil:
				return e
			case prior.MovieID != movie.ID:
				return fmt.Errorf("source already belongs to movie %d", prior.MovieID)
			default:
				if e = db.FillSource(&prior, s); e != nil {
					return e
				}
			}
		}
		return nil
	})
	return created && err == nil, err
}

// Positive provider observations can revive a source. Only tracker checks
// should turn an existing live count into zero.
func (d *DB) FillSource(old *models.Torrent, s models.Torrent) error {
	if old.ID == 0 || old.MovieID != s.MovieID || !strings.EqualFold(old.Hash, s.Hash) {
		return errors.New("source identity mismatch")
	}
	patch := map[string]any{}
	if old.Seeds == 0 && s.Seeds > 0 {
		patch["seeds"] = s.Seeds
	}
	if old.Peers == 0 && s.Peers > 0 {
		patch["peers"] = s.Peers
	}
	if old.Quality == "" && s.Quality != "" {
		patch["quality"] = s.Quality
	}
	if old.SizeBytes == 0 && s.SizeBytes > 0 {
		patch["size_bytes"] = s.SizeBytes
	}
	if old.Size == "" && s.Size != "" {
		patch["size"] = s.Size
	}
	if old.VideoCodec == "" && s.VideoCodec != "" {
		patch["video_codec"] = s.VideoCodec
	}
	if old.URL == "" && s.URL != "" {
		patch["url"] = s.URL
	}
	if len(patch) == 0 {
		return nil
	}
	return d.Model(old).Updates(patch).Error
}

func missingMovieFields(m, in *models.Movie) []string {
	var fields []string
	fill := func(name string, ok bool) {
		if ok {
			fields = append(fields, name)
		}
	}
	str := func(name, old, value string) {
		fill(name, strings.TrimSpace(old) == "" && strings.TrimSpace(value) != "")
	}
	str("Title", m.Title, in.Title)
	str("TitleEnglish", m.TitleEnglish, in.TitleEnglish)
	str("TitleLong", m.TitleLong, in.TitleLong)
	str("Slug", m.Slug, in.Slug)
	str("Summary", m.Summary, in.Summary)
	str("DescriptionFull", m.DescriptionFull, in.DescriptionFull)
	str("Synopsis", m.Synopsis, in.Synopsis)
	str("YtTrailerCode", m.YtTrailerCode, in.YtTrailerCode)
	str("Language", m.Language, in.Language)
	str("MpaRating", m.MpaRating, in.MpaRating)
	str("BackgroundImage", m.BackgroundImage, in.BackgroundImage)
	str("BackgroundImageOriginal", m.BackgroundImageOriginal, in.BackgroundImageOriginal)
	str("SmallCoverImage", m.SmallCoverImage, in.SmallCoverImage)
	str("MediumCoverImage", m.MediumCoverImage, in.MediumCoverImage)
	str("LargeCoverImage", m.LargeCoverImage, in.LargeCoverImage)
	str("Director", m.Director, in.Director)
	str("Country", m.Country, in.Country)
	str("Awards", m.Awards, in.Awards)
	str("Budget", m.Budget, in.Budget)
	str("BoxOfficeGross", m.BoxOfficeGross, in.BoxOfficeGross)
	str("Franchise", m.Franchise, in.Franchise)
	str("ImdbVotes", m.ImdbVotes, in.ImdbVotes)
	str("ReleaseDate", m.ReleaseDate, in.ReleaseDate)
	str("Provider", m.Provider, in.Provider)
	str("URL", m.URL, in.URL)
	fill("Year", m.Year == 0 && in.Year > 0)
	fill("Runtime", m.Runtime == 0 && in.Runtime > 0)
	fill("Rating", m.Rating == 0 && in.Rating > 0)
	fill("Genres", len(m.Genres) == 0 && len(in.Genres) > 0)
	fill("Cast", len(m.Cast) == 0 && len(in.Cast) > 0)
	fill("Writers", len(m.Writers) == 0 && len(in.Writers) > 0)
	fill("AllImages", len(m.AllImages) == 0 && len(in.AllImages) > 0)
	fill("ImdbRating", m.ImdbRating == nil && in.ImdbRating != nil)
	fill("RottenTomatoes", m.RottenTomatoes == nil && in.RottenTomatoes != nil)
	fill("Metacritic", m.Metacritic == nil && in.Metacritic != nil)
	return fields
}

// CompleteMovie checks the fields needed for a full catalog listing.
func CompleteMovie(m *models.Movie) bool {
	return strings.TrimSpace(m.Title) != "" && m.Year >= 1888 && m.Year <= 9999 &&
		strings.TrimSpace(m.MediumCoverImage) != "" && strings.TrimSpace(m.Summary+m.DescriptionFull) != "" &&
		strings.TrimSpace(strings.Join(m.Genres, "")) != "" && strings.TrimSpace(m.BackgroundImage) != "" && len(m.Cast) > 0
}
func ValidIMDbID(id string) bool { return movieIMDb.MatchString(id) }
