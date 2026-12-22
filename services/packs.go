package services

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"torrent-server/models"
)

type packFile struct {
	name string
	size int64
}

// Keep the original torrent order, including non-video entries.
func (s *SyncService) SetPackReader(ts *TorrentService) {
	s.packFiles = func(hash string) ([]packFile, error) {
		defer ts.Acquire(hash)()
		t, ok := ts.GetTorrent(hash)
		if !ok {
			return nil, errors.New("pack metadata unavailable, retry later")
		}
		files := t.Files()
		out := make([]packFile, len(files))
		for i, f := range files {
			out[i] = packFile{f.Path(), f.Length()}
		}
		return out, nil
	}
}

var (
	episodeTag = regexp.MustCompile("(?i)(?:^|[^a-z0-9])(?:s([0-9]{1,2})[ ._-]*e|([0-9]{1,2})x)([0-9]{1,3})([-]e?[0-9]{1,3}|(?:e[0-9]{1,3})*)($|[^a-z0-9])")
	extraFile  = regexp.MustCompile("(?i)(^|[^a-z0-9])(samples?|extras?|bonus|trailers?|featurettes?|specials?|behind.the.scenes|deleted.scenes)([^a-z0-9]|$)")
)

func episodeNumbers(name string, season uint) []uint {
	name = strings.ToLower(name)
	m := episodeTag.FindAllStringSubmatch(name, -1)
	if len(m) != 1 || extraFile.MatchString(name) {
		return nil
	}
	tag := m[0]
	sn, _ := strconv.Atoi(tag[1] + tag[2])
	first, _ := strconv.Atoi(tag[3])
	if uint(sn) != season || first == 0 {
		return nil
	}
	out := []uint{uint(first)}
	tail := tag[4]
	if strings.HasPrefix(tail, "-") {
		last, _ := strconv.Atoi(strings.TrimLeft(tail, "-e"))
		if last <= first || last-first > 20 {
			return nil
		}
		for i := first + 1; i <= last; i++ {
			out = append(out, uint(i))
		}
	} else if tail != "" {
		for _, part := range strings.Split(tail[1:], "e") {
			n, _ := strconv.Atoi(part)
			if uint(n) <= out[len(out)-1] {
				return nil
			}
			out = append(out, uint(n))
		}
	}
	return out
}

func mapPack(files []packFile, season uint) map[uint]int {
	matches := map[uint]int{}
	for i, f := range files {
		name := strings.ReplaceAll(f.name, "\\", "/")
		switch strings.ToLower(path.Ext(name)) {
		case ".mkv", ".mp4", ".avi", ".mov", ".m4v", ".webm", ".ts":
		default:
			continue
		}
		if f.size <= 0 || extraFile.MatchString(name) {
			continue
		}
		for _, n := range episodeNumbers(path.Base(name), season) {
			if _, found := matches[n]; found {
				matches[n] = -1
			} else {
				matches[n] = i
			}
		}
	}
	for n, i := range matches {
		if i < 0 {
			delete(matches, n)
		}
	}
	return matches
}

func (s *SyncService) ExpandSeasonPack(p *models.SeasonPack) (int, error) {
	if s.packFiles == nil || !hexInfoHash.MatchString(p.Hash) || p.Season == 0 {
		return 0, errors.New("invalid pack or metadata service unavailable")
	}
	defer s.lockItem("pack:" + strings.ToLower(p.Hash))()
	eps, err := s.db.GetEpisodes(p.SeriesID, int(p.Season))
	if err != nil {
		return 0, err
	}
	if len(eps) == 0 {
		return 0, errors.New("sync season episodes first")
	}
	files, err := s.packFiles(p.Hash)
	if err != nil {
		return 0, err
	}
	matches := mapPack(files, p.Season)
	mapped := 0
	err = s.db.Transaction(func(tx *gorm.DB) error {
		for _, ep := range eps {
			index, ok := matches[ep.EpisodeNumber]
			if !ok {
				continue
			}
			size := uint64(files[index].size)
			var row models.EpisodeTorrent
			q := tx.Where("episode_id = ? AND lower(hash) = ?", ep.ID, strings.ToLower(p.Hash)).Limit(1).Find(&row)
			if q.Error != nil {
				return q.Error
			}
			if row.ID == 0 {
				row = models.EpisodeTorrent{EpisodeID: ep.ID, SeriesID: p.SeriesID, SeasonNumber: p.Season, EpisodeNumber: ep.EpisodeNumber, Hash: p.Hash, Quality: p.Quality, Seeds: p.Seeds, Peers: p.Peers}
				if e := tx.Create(&row).Error; e != nil {
					return e
				}
			}
			// An explicit update preserves file zero despite the column's -1 default.
			patch := map[string]any{"file_index": index, "size_bytes": size, "size": fmt.Sprintf("%.1f MB", float64(size)/(1<<20))}
			if p.Seeds > row.Seeds {
				patch["seeds"] = p.Seeds
			}
			if e := tx.Model(&row).Updates(patch).Error; e != nil {
				return e
			}
			mapped++
		}
		if mapped == 0 {
			return errors.New("no unambiguous episode files matched this season")
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return mapped, nil
}
