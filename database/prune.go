package database

import (
	"sort"
	"strings"

	"torrent-server/models"
)

// TorrentRow is the part of a torrent that pruning decides on. Owner is the
// movie id or the episode id.
type TorrentRow struct {
	ID      uint
	Owner   uint
	Hash    string
	Quality string
	Seeds   uint
}

func qualityKey(q string) string {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return "unknown"
	}
	return q
}

// RedundantTorrentIDs returns the ids that can go, following the same rule as
// insertion ("one good torrent per quality is enough"):
//
//   - the same hash stored twice for one owner: keep the lowest id;
//   - within one owner and quality, when at least one torrent is seeded: keep
//     only the best-seeded one (ties: lowest id).
//
// A quality with no seeded torrent keeps all its distinct torrents, so an
// owner never loses its last options. Pure: no database access.
func RedundantTorrentIDs(rows []TorrentRow) []uint { return redundantIDs(rows, false) }
func redundantIDs(rows []TorrentRow, episode bool) []uint {
	type groupKey struct {
		owner   uint
		quality string
	}
	groups := map[groupKey][]TorrentRow{}
	seenHash := map[string]bool{}
	var redundant []uint

	sorted := append([]TorrentRow(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	for _, r := range sorted {
		hashKey := strings.ToLower(strings.TrimSpace(r.Hash))
		dup := string(rune(0)) // owner separator that cannot appear in a hash
		id := strings.Join([]string{uitoa(r.Owner), hashKey}, dup)
		if hashKey != "" && seenHash[id] {
			redundant = append(redundant, r.ID)
			continue
		}
		seenHash[id] = true
		k := groupKey{r.Owner, qualityKey(r.Quality)}
		groups[k] = append(groups[k], r)
	}

	for _, g := range groups {
		best := -1
		for i, r := range g {
			if r.Seeds == 0 {
				continue
			}
			if best == -1 || r.Seeds > g[best].Seeds {
				best = i // g is in id order, so the first of equals wins
			}
		}
		if best == -1 {
			continue // nothing seeded: keep every distinct torrent
		}
		// Preserve one alternate when even the best episode release has only one seed.
		backup := episode && g[best].Seeds == 1
		for i, r := range g {
			if i != best && backup && r.Seeds > 0 {
				backup = false
				continue
			}
			if i != best {
				redundant = append(redundant, r.ID)
			}
		}
	}
	sort.Slice(redundant, func(i, j int) bool { return redundant[i] < redundant[j] })
	return redundant
}

func uitoa(v uint) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

// PruneRedundantTorrents deletes redundant movie and episode torrents (see
// RedundantTorrentIDs) and returns how many rows of each were removed. Run it
// after swarm stats were refreshed, so "best seeded" is judged on live numbers.
func (d *DB) PruneRedundantTorrents() (movieTorrents, episodeTorrents int, err error) {
	var movieRows []TorrentRow
	if err = d.Model(&models.Torrent{}).
		Select("id, movie_id AS owner, hash, quality, seeds").Scan(&movieRows).Error; err != nil {
		return 0, 0, err
	}
	if movieTorrents, err = d.deleteByIDs(&models.Torrent{}, RedundantTorrentIDs(movieRows)); err != nil {
		return movieTorrents, 0, err
	}

	var episodeRows []TorrentRow
	if err = d.Model(&models.EpisodeTorrent{}).
		Select("id, episode_id AS owner, hash, quality, seeds").Scan(&episodeRows).Error; err != nil {
		return movieTorrents, 0, err
	}
	episodeTorrents, err = d.deleteByIDs(&models.EpisodeTorrent{}, redundantIDs(episodeRows, true))
	return movieTorrents, episodeTorrents, err
}

func (d *DB) deleteByIDs(model any, ids []uint) (int, error) {
	deleted := 0
	for start := 0; start < len(ids); start += 500 {
		end := start + 500
		if end > len(ids) {
			end = len(ids)
		}
		res := d.Where("id IN ?", ids[start:end]).Delete(model)
		if res.Error != nil {
			return deleted, res.Error
		}
		deleted += int(res.RowsAffected)
	}
	return deleted, nil
}
