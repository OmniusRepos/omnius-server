package providers

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Use one administrator-configured indexer or aggregator. Never follow feed
// links or store them: download URLs often include the operator's API key.
type Torznab struct {
	base   url.URL
	key    string
	client *http.Client
}

func NewTorznab(endpoint, key string) (*Torznab, error) {
	u, e := url.Parse(endpoint)
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return nil, errors.New("invalid Torznab endpoint, use HTTPS or loopback HTTP without credentials or query")
	}
	return &Torznab{*u, key, &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (*Torznab) Name() string { return "Torznab" }
func (p *Torznab) SearchMovie(title string, year int) ([]TorrentResult, error) {
	q := url.Values{"t": {"movie"}, "q": {title}}
	if year > 0 {
		q.Set("year", strconv.Itoa(year))
	}
	return p.search(q)
}
func (p *Torznab) SearchSeries(title string, season, ep int) ([]TorrentResult, error) {
	q := url.Values{"t": {"tvsearch"}, "q": {title}, "season": {strconv.Itoa(season)}}
	if ep > 0 {
		q.Set("ep", strconv.Itoa(ep))
	}
	return p.search(q)
}

var feedHash = regexp.MustCompile("(?i)^[0-9a-f]{40}$")

func (p *Torznab) search(q url.Values) ([]TorrentResult, error) {
	u := p.base
	q.Set("limit", "100")
	if p.key != "" {
		q.Set("apikey", p.key)
	}
	u.RawQuery = q.Encode()
	resp, err := p.client.Get(u.String())
	if err != nil {
		return nil, errors.New("Torznab request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Torznab HTTP %d", resp.StatusCode)
	}
	var feed struct {
		XMLName xml.Name `xml:"rss"`
		Items   []struct {
			Title string `xml:"title"`
			Size  uint64 `xml:"size"`
			Link  string `xml:"link"`
			Attrs []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:"value,attr"`
			} `xml:"attr"`
		} `xml:"channel>item"`
	}
	if xml.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&feed) != nil {
		return nil, errors.New("invalid Torznab feed")
	}
	var out []TorrentResult
	seen := map[string]int{}
	for _, item := range feed.Items {
		attrs := map[string]string{}
		for _, a := range item.Attrs {
			attrs[strings.ToLower(a.Name)] = strings.TrimSpace(a.Value)
		}
		hash := strings.ToLower(attrs["infohash"])
		if hash == "" {
			link := attrs["magneturl"]
			if link == "" {
				link = item.Link
			}
			if m, e := url.Parse(link); e == nil && m.Scheme == "magnet" {
				hash = strings.TrimPrefix(strings.ToLower(m.Query().Get("xt")), "urn:btih:")
			}
		}
		seeds, e := strconv.ParseUint(attrs["seeders"], 10, 32)
		if e != nil || seeds == 0 || !feedHash.MatchString(hash) || hash == strings.Repeat("0", 40) || item.Title == "" {
			continue
		}
		id := attrs["imdbid"]
		if id == "0" {
			id = ""
		} else if id != "" && !strings.HasPrefix(id, "tt") {
			id = "tt" + id
		}
		r := TorrentResult{Title: item.Title, Hash: hash, ImdbCode: id, Seeds: uint(seeds), Quality: detectQuality(item.Title), Source: p.Name(), SizeBytes: item.Size, Size: formatSize(item.Size)}
		if i, ok := seen[hash]; ok {
			if r.Seeds > out[i].Seeds {
				out[i] = r
			}
			continue
		}
		seen[hash] = len(out)
		out = append(out, r)
	}
	return out, nil
}
