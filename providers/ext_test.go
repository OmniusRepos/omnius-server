package providers

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type extTransport func(*http.Request) (*http.Response, error)

func (f extTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestEXTLookup(t *testing.T) {
	p := NewEXT()
	calls := 0
	p.client.Transport = extTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		body := ""
		status := 200
		switch r.URL.String() {
		case "https://ext.to/browse/?imdb_id=tt14759574":
			body = `<a href="https://example.invalid/mrs-davis-123456/">other</a><a href="/mrs-davis-2023-s01-123456/">season</a>`
		case "https://ext.to/mrs-davis-2023-s01-123456/":
			body = `<a href="magnet:?xt=urn:btih:` + strings.Repeat("A", 40) + `&amp;dn=Mrs. Davis (2023) Season 1 S01 1080p&amp;tr=private">link</a>`
		case "https://ext.to/browse/?imdb_id=tt1234567":
			status = 403
		default:
			t.Fatal("unexpected request", r.URL)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	rs, e := p.SearchIMDb("tt14759574", "Mrs. Davis")
	if e != nil || len(rs) != 1 || rs[0].Quality != "1080p" || rs[0].MagnetURL != "" || calls != 2 {
		t.Fatalf("%+v %v", rs, e)
	}
	for range 2 {
		if _, err := p.SearchIMDb("tt1234567", "Other"); err == nil {
			t.Fatal("expected unavailable")
		}
	}
	if calls != 3 {
		t.Fatal("did not pause after 403")
	}
}
