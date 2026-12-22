package providers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

// EXT uses a single IMDb lookup for all seasons. A challenge or rate limit
// disables further attempts for a while, leaving the other providers available.
type EXT struct {
	client *http.Client
	mu     sync.Mutex
	retry  time.Time
}

func NewEXT() *EXT {
	return &EXT{client: &http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

var extID = regexp.MustCompile(`^tt[0-9]{7,12}$`)
var extDetail = regexp.MustCompile(`^/[a-zA-Z0-9-]+-[0-9]{5,}/?$`)

func (p *EXT) page(ctx context.Context, link string) ([]TorrentResult, []string, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if e != nil {
		return nil, nil, e
	}
	resp, e := p.client.Do(req)
	if e != nil {
		return nil, nil, e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		if resp.StatusCode == 403 || resp.StatusCode == 429 {
			p.mu.Lock()
			p.retry = time.Now().Add(time.Hour)
			p.mu.Unlock()
		}
		return nil, nil, fmt.Errorf("EXT HTTP %d", resp.StatusCode)
	}
	return parseEXT(io.LimitReader(resp.Body, 4<<20))
}

func parseEXT(r io.Reader) ([]TorrentResult, []string, error) {
	z := html.NewTokenizer(r)
	var releases []TorrentResult
	var details []string
	seen := map[string]bool{}
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			if z.Err() != io.EOF {
				return nil, nil, z.Err()
			}
			return releases, details, nil
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		tag := z.Token()
		if tag.Data != "a" {
			continue
		}
		for _, attr := range tag.Attr {
			if attr.Key != "href" {
				continue
			}
			u, err := url.Parse(strings.TrimSpace(attr.Val))
			if err != nil {
				continue
			}
			if u.Scheme == "magnet" {
				q := u.Query()
				hash := strings.TrimPrefix(strings.ToLower(q.Get("xt")), "urn:btih:")
				name := strings.TrimSpace(q.Get("dn"))
				if !feedHash.MatchString(hash) || hash == strings.Repeat("0", 40) || seen[hash] || name == "" || len(name) > 512 {
					continue
				}
				seen[hash] = true
				releases = append(releases, TorrentResult{Hash: hash, Title: name, Quality: detectQuality(name), Source: "EXT"})
				if len(releases) >= 60 {
					return releases, details, nil
				}
			} else if (u.Host == "" || u.Host == "ext.to") && (u.Scheme == "" || u.Scheme == "https") && extDetail.MatchString(u.Path) && !seen[u.Path] && len(details) < 100 {
				seen[u.Path] = true
				details = append(details, u.Path)
			}
		}
	}
}

func (p *EXT) SearchIMDb(id, title string) ([]TorrentResult, error) {
	if !extID.MatchString(id) || normalizeTitle(title) == "" {
		return nil, errors.New("missing IMDb identity")
	}
	p.mu.Lock()
	paused := time.Now().Before(p.retry)
	p.mu.Unlock()
	if paused {
		return nil, errors.New("EXT temporarily paused")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rs, links, e := p.page(ctx, "https://ext.to/browse/?imdb_id="+id)
	if e != nil {
		return nil, e
	}
	// Inspect only matching release paths on the fixed host. Never follow
	// arbitrary links or tracker URLs supplied by a result.
	if len(rs) == 0 {
		remaining := 5
		for _, link := range links {
			if !strings.HasPrefix(normalizeTitle(link), normalizeTitle(title)+" ") {
				continue
			}
			more, _, err := p.page(ctx, "https://ext.to"+link)
			if err != nil {
				if len(rs) == 0 {
					return nil, err
				}
				break
			}
			rs = append(rs, more...)
			remaining--
			if remaining == 0 || len(rs) >= 60 {
				break
			}
		}
	}
	if len(rs) == 0 {
		return nil, errors.New("no readable EXT magnets")
	}
	return dedupeResults(rs), nil
}
