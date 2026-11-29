package services

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

// SwarmStats is what a tracker reports for one torrent.
type SwarmStats struct {
	Seeds uint
	Peers uint
}

// DefaultScrapeTrackers are public UDP trackers that most public torrents
// announce to. Scrape results are merged across them.
var DefaultScrapeTrackers = []string{
	"udp://tracker.opentrackr.org:1337/announce",
	"udp://open.stealth.si:80/announce",
	"udp://tracker.torrent.eu.org:451/announce",
	"udp://open.demonii.com:1337/announce",
	"udp://exodus.desync.com:6969/announce",
	"udp://tracker.dler.org:6969/announce",
}

const (
	udpTrackerMagic  = 0x41727101980
	udpActionConnect = 0
	udpActionScrape  = 2
	// BEP 15: a scrape request carries at most ~74 info-hashes in one datagram.
	scrapeBatchSize = 70
)

// ScrapeUDP asks one UDP tracker (BEP 15) for seed/peer counts of up to
// scrapeBatchSize info-hashes (40-char hex). The returned map has an entry for
// every hash the tracker answered for — including zeros for swarms it knows
// nothing about.
func ScrapeUDP(tracker string, hashes []string, timeout time.Duration) (map[string]SwarmStats, error) {
	if len(hashes) == 0 {
		return map[string]SwarmStats{}, nil
	}
	if len(hashes) > scrapeBatchSize {
		return nil, fmt.Errorf("too many hashes for one scrape: %d", len(hashes))
	}

	raw := make([][]byte, 0, len(hashes))
	for _, h := range hashes {
		b, err := hex.DecodeString(h)
		if err != nil || len(b) != 20 {
			return nil, fmt.Errorf("invalid info-hash %q", h)
		}
		raw = append(raw, b)
	}

	u, err := url.Parse(tracker)
	if err != nil || u.Scheme != "udp" || u.Host == "" {
		return nil, fmt.Errorf("not a udp tracker: %s", tracker)
	}

	conn, err := net.DialTimeout("udp", u.Host, timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	// 1. connect
	txID := rand.Uint32()
	req := make([]byte, 16)
	binary.BigEndian.PutUint64(req[0:], udpTrackerMagic)
	binary.BigEndian.PutUint32(req[8:], udpActionConnect)
	binary.BigEndian.PutUint32(req[12:], txID)
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}
	resp := make([]byte, 2048)
	n, err := conn.Read(resp)
	if err != nil {
		return nil, err
	}
	if n < 16 || binary.BigEndian.Uint32(resp[0:]) != udpActionConnect || binary.BigEndian.Uint32(resp[4:]) != txID {
		return nil, errors.New("bad connect response")
	}
	connID := binary.BigEndian.Uint64(resp[8:])

	// 2. scrape
	txID = rand.Uint32()
	req = make([]byte, 16+20*len(raw))
	binary.BigEndian.PutUint64(req[0:], connID)
	binary.BigEndian.PutUint32(req[8:], udpActionScrape)
	binary.BigEndian.PutUint32(req[12:], txID)
	for i, b := range raw {
		copy(req[16+20*i:], b)
	}
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}
	n, err = conn.Read(resp)
	if err != nil {
		return nil, err
	}
	if n < 8 || binary.BigEndian.Uint32(resp[0:]) != udpActionScrape || binary.BigEndian.Uint32(resp[4:]) != txID {
		return nil, errors.New("bad scrape response")
	}

	out := make(map[string]SwarmStats, len(hashes))
	for i, h := range hashes {
		off := 8 + 12*i
		if off+12 > n {
			break // tracker answered for fewer hashes than asked
		}
		out[strings.ToLower(h)] = SwarmStats{
			Seeds: uint(binary.BigEndian.Uint32(resp[off:])),
			// resp[off+4:] is "completed" — not needed
			Peers: uint(binary.BigEndian.Uint32(resp[off+8:])),
		}
	}
	return out, nil
}

// ScrapeTrackers scrapes all hashes against every tracker and merges the
// answers, keeping the highest seed count seen for each hash. A hash is absent
// from the result when no tracker answered for it at all — callers must treat
// that as "unknown", not as "dead".
func ScrapeTrackers(trackers []string, hashes []string, timeout time.Duration) map[string]SwarmStats {
	merged := make(map[string]SwarmStats, len(hashes))
	var mu sync.Mutex

	// A tracker that fails twice in a row is dropped for the rest of the run,
	// so an unreachable tracker (or blocked UDP) costs two timeouts, not one
	// per batch. With no tracker left the run stops early.
	failures := make(map[string]int, len(trackers))
	live := append([]string(nil), trackers...)

	for start := 0; start < len(hashes); start += scrapeBatchSize {
		if len(live) == 0 {
			break
		}
		trackers := live
		end := start + scrapeBatchSize
		if end > len(hashes) {
			end = len(hashes)
		}
		batch := hashes[start:end]

		var wg sync.WaitGroup
		for _, tracker := range trackers {
			wg.Add(1)
			go func(tracker string) {
				defer wg.Done()
				stats, err := ScrapeUDP(tracker, batch, timeout)
				mu.Lock()
				if err != nil {
					failures[tracker]++
					mu.Unlock()
					return
				}
				failures[tracker] = 0
				for h, st := range stats {
					if cur, ok := merged[h]; !ok || st.Seeds > cur.Seeds {
						merged[h] = st
					}
				}
				mu.Unlock()
			}(tracker)
		}
		wg.Wait()

		next := live[:0:0]
		for _, tracker := range live {
			if failures[tracker] < 2 {
				next = append(next, tracker)
			}
		}
		live = next
	}
	return merged
}
