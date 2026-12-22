package services

import (
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"torrent-server/models"
	"torrent-server/providers"
)

func episodesNeedingSources(eps []models.Episode, today string) map[uint]map[uint]models.Episode {
	gaps := map[uint]map[uint]models.Episode{}
	for _, ep := range eps {
		if ep.SeasonNumber == 0 || ep.EpisodeNumber == 0 || (len(ep.AirDate) >= 10 && ep.AirDate[:10] > today) {
			continue
		}
		// A sole one-seed source is fragile. Look for an independent fallback.
		live := map[string]bool{}
		strong := false
		for _, r := range ep.Torrents {
			if r.Seeds > 0 && hexInfoHash.MatchString(r.Hash) && r.Hash != strings.Repeat("0", 40) {
				live[strings.ToLower(r.Hash)] = true
				strong = strong || r.Seeds > 1
			}
		}
		if strong || len(live) >= 2 {
			continue
		}
		if gaps[ep.SeasonNumber] == nil {
			gaps[ep.SeasonNumber] = map[uint]models.Episode{}
		}
		gaps[ep.SeasonNumber][ep.EpisodeNumber] = ep
	}
	return gaps
}

func (h *HealService) seriesIssues(s *models.Series, total, alive int64) []string {
	issues := SeriesIssues(s, total, alive)
	if alive > 0 {
		eps, err := h.db.GetEpisodes(s.ID, 0)
		if err == nil && len(episodesNeedingSources(eps, h.now().UTC().Format("2006-01-02"))) > 0 {
			issues = append(issues, "missing_or_weak_episode_sources")
		}
	}
	return issues
}

var separators = regexp.MustCompile(`[^\p{L}\p{N}]+`)
var seasonRelease = regexp.MustCompile("^(?:complete )?(?:s|season )0*([0-9]{1,2})(?: |$)")
var singleRelease = regexp.MustCompile("^(?:s[0-9]{1,2} *e[0-9]{1,3}|[0-9]{1,2}x[0-9]{1,3})(?: |$)")

func releaseTitle(s string) string {
	return strings.TrimSpace(separators.ReplaceAllString(strings.ToLower(s), " "))
}

// Classify only exact title/season matches. Multi-episode releases need file inspection.
func classifyRelease(r providers.TorrentResult, s *models.Series, season uint) (uint, bool) {
	if r.Seeds == 0 || !hexInfoHash.MatchString(r.Hash) || r.Hash == strings.Repeat("0", 40) || extraFile.MatchString(r.Title) || (r.ImdbCode != "" && !strings.EqualFold(r.ImdbCode, s.ImdbCode)) {
		return 0, false
	}
	title := releaseTitle(s.Title)
	rest, ok := strings.CutPrefix(releaseTitle(r.Title), title+" ")
	if title == "" || !ok {
		return 0, false
	}
	rest = strings.TrimPrefix(rest, fmt.Sprintf("%d ", s.Year))
	if singleRelease.MatchString(rest) {
		ns := episodeNumbers(r.Title, season)
		if len(ns) == 1 {
			return ns[0], true
		}
		return 0, len(ns) > 1
	}
	m := seasonRelease.FindStringSubmatch(rest)
	if m == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(m[1])
	return 0, uint(n) == season
}

// Check catalog packs first. Fall back to a season query per provider, then
// targeted queries for remaining gaps. Bound work on large back catalogs.
func (s *SyncService) repairEpisodes(show *models.Series) {
	eps, err := s.db.GetEpisodes(show.ID, 0)
	if err != nil {
		return
	}
	today := time.Now().UTC().Format("2006-01-02")
	gaps := episodesNeedingSources(eps, today)
	var seasons []int
	for sn := range gaps {
		seasons = append(seasons, int(sn))
	}
	sort.Ints(seasons)
	packs, _ := s.db.GetSeasonPacks(show.ID)
	sort.SliceStable(packs, func(i, j int) bool { return packs[i].Seeds > packs[j].Seeds })
	var ext []providers.TorrentResult
	triedEXT := false
	queries, reads := 12, 4
	deadline := time.Now().Add(90 * time.Second)
	seen := map[string]bool{}
	for _, num := range seasons {
		sn := uint(num)
		missing := gaps[sn]
		inspect := func(p *models.SeasonPack) {
			key := strings.ToLower(p.Hash)
			if time.Now().After(deadline) || reads == 0 || seen[key] || len(missing) == 0 {
				return
			}
			reads--
			seen[key] = true
			if _, e := s.ExpandSeasonPack(p); e != nil {
				log.Printf("pack %d: %v", p.ID, e)
				return
			}
			if fresh, e := s.db.GetEpisodes(show.ID, num); e == nil {
				missing = episodesNeedingSources(fresh, today)[sn]
			}
		}
		for i := range packs {
			if packs[i].Season == sn && packs[i].Seeds > 0 {
				inspect(&packs[i])
			}
		}
		apply := func(results []providers.TorrentResult, episode int) {
			// Inspect complete packs before individual episodes from the same search.
			sort.SliceStable(results, func(i, j int) bool {
				ni, vi := classifyRelease(results[i], show, sn)
				nj, vj := classifyRelease(results[j], show, sn)
				if vi != vj {
					return vi
				}
				if (ni == 0) != (nj == 0) {
					return ni == 0
				}
				return results[i].Seeds > results[j].Seeds
			})
			for _, r := range results {
				if len(missing) == 0 {
					return
				}
				n, ok := classifyRelease(r, show, sn)
				if !ok {
					continue
				}
				if n == 0 {
					pack := r.ToSeasonPack(show.ID, sn)
					if e := s.db.CreateSeasonPack(pack); e == nil {
						inspect(pack)
					}
					continue
				}
				ep, ok := missing[n]
				if !ok || (episode != 0 && int(n) != episode) {
					continue
				}
				duplicate := false
				for _, old := range ep.Torrents {
					if old.Seeds > 0 && strings.EqualFold(old.Hash, r.Hash) {
						duplicate = true
						break
					}
				}
				if duplicate {
					continue
				}
				t := r.ToEpisodeTorrent(ep.ID)
				t.SeriesID, t.SeasonNumber, t.EpisodeNumber = show.ID, sn, n
				if e := s.db.CreateEpisodeTorrent(t); e == nil {
					ep.Torrents = append(ep.Torrents, *t)
					if len(episodesNeedingSources([]models.Episode{ep}, today)) == 0 {
						delete(missing, n)
					} else {
						missing[n] = ep
					}
				}
			}
		}
		if len(missing) > 0 && !triedEXT {
			triedEXT = true
			ext = s.extSources(show.ImdbCode, show.Title)
		}
		if len(ext) > 0 {
			apply(ext, 0)
		}
		lookup := func(provider providers.TorrentProvider, episode int) {
			if time.Now().After(deadline) || queries == 0 || len(missing) == 0 {
				return
			}
			queries--
			results, e := provider.SearchSeries(show.Title, num, episode)
			if e != nil {
				log.Printf("episode lookup %s: %v", provider.Name(), e)
				return
			}
			apply(results, episode)
		}
		for _, p := range s.alternates {
			lookup(p, 0)
		}
		for n := range missing {
			for _, p := range s.alternates {
				if _, ok := missing[n]; !ok {
					break
				}
				lookup(p, int(n))
			}
		}
	}
}
