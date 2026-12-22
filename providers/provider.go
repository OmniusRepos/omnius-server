package providers

import (
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"torrent-server/models"
)

// TorrentProvider is the interface for torrent search providers
type TorrentProvider interface {
	Name() string
	SearchMovie(title string, year int) ([]TorrentResult, error)
	SearchSeries(title string, season, episode int) ([]TorrentResult, error)
}

// TorrentResult represents a torrent search result
type TorrentResult struct {
	Title     string
	Hash      string
	MagnetURL string
	Quality   string
	Type      string // web, bluray, etc.
	Seeds     uint
	Peers     uint
	Size      string
	SizeBytes uint64
	Source    string // Provider name
	ImdbCode  string // IMDb id of the title this torrent belongs to, when the provider reports it
}

// providerHTTP is shared by providers that used http.Get: the default client
// has no timeout, and a hung provider would stall every sync behind it.
var providerHTTP = &http.Client{Timeout: 20 * time.Second}

var nonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func normalizeTitle(s string) string {
	return strings.TrimSpace(nonAlnum.ReplaceAllString(strings.ToLower(s), " "))
}

// BelongsToMovie reports whether a search result is really a release of the
// given movie. Providers search by free text, so a query for "Alien" also
// returns "Aliens" and "Alien: Covenant"; storing those would attach the wrong
// torrents to a movie.
//
// When the provider reports an IMDb id it decides the match outright.
// Otherwise the release name must start with the movie title, followed by the
// year (when known) or the end of the name / a non-title token.
func (r TorrentResult) BelongsToMovie(imdbCode, title string, year int) bool {
	if r.ImdbCode != "" && imdbCode != "" {
		return strings.EqualFold(r.ImdbCode, imdbCode)
	}
	want := normalizeTitle(title)
	got := normalizeTitle(r.Title)
	if want == "" || !strings.HasPrefix(got, want) {
		return false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(got, want))
	if rest == got[len(want):] && rest != "" {
		// No word boundary after the title: "aliens" for "alien".
		return false
	}
	if year > 0 {
		// The year must be the very next token: "Alien 1979 1080p", not
		// "Alien Covenant 2017".
		return rest == strconv.Itoa(year) || strings.HasPrefix(rest, strconv.Itoa(year)+" ")
	}
	return true
}

// ToMovieTorrent converts TorrentResult to models.Torrent
func (r TorrentResult) ToMovieTorrent(movieID uint) *models.Torrent {
	return &models.Torrent{
		MovieID:   movieID,
		URL:       r.MagnetURL,
		Hash:      r.Hash,
		Quality:   r.Quality,
		Type:      r.Type,
		Seeds:     r.Seeds,
		Peers:     r.Peers,
		Size:      r.Size,
		SizeBytes: r.SizeBytes,
	}
}

// ToEpisodeTorrent converts TorrentResult to models.EpisodeTorrent
func (r TorrentResult) ToEpisodeTorrent(episodeID uint) *models.EpisodeTorrent {
	return &models.EpisodeTorrent{
		EpisodeID:    episodeID,
		Hash:         r.Hash,
		Quality:      r.Quality,
		Seeds:        r.Seeds,
		Peers:        r.Peers,
		Size:         r.Size,
		SizeBytes:    r.SizeBytes,
		ReleaseGroup: r.Source, // Use Source as release group
	}
}

// ToSeasonPack converts TorrentResult to models.SeasonPack
func (r TorrentResult) ToSeasonPack(seriesID uint, season uint) *models.SeasonPack {
	return &models.SeasonPack{
		SeriesID:  seriesID,
		Season:    season,
		Hash:      r.Hash,
		Quality:   r.Quality,
		Seeds:     r.Seeds,
		Peers:     r.Peers,
		Size:      r.Size,
		SizeBytes: r.SizeBytes,
		Source:    r.Source,
	}
}

// QualityKey normalizes a quality label ("1080P ", "") for grouping.
func QualityKey(quality string) string {
	q := strings.ToLower(strings.TrimSpace(quality))
	if q == "" {
		return "unknown"
	}
	return q
}

// BestPerQuality keeps, for each quality, only the result with the most
// seeders (ties: the first seen). Results without a hash are dropped. The
// output is ordered by seeders, best first.
func BestPerQuality(results []TorrentResult) []TorrentResult {
	best := map[string]TorrentResult{}
	var order []string
	for _, r := range results {
		if strings.TrimSpace(r.Hash) == "" {
			continue
		}
		key := QualityKey(r.Quality)
		cur, ok := best[key]
		if !ok {
			order = append(order, key)
			best[key] = r
			continue
		}
		if r.Seeds > cur.Seeds {
			best[key] = r
		}
	}
	out := make([]TorrentResult, 0, len(order))
	for _, key := range order {
		out = append(out, best[key])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seeds > out[j].Seeds })
	return out
}
