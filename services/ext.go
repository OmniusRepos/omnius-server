package services

import (
	"log"
	"time"
	"torrent-server/providers"
)

// Search results have no trusted seed count. Only tracker observations make
// them eligible. Never send a full magnet, cookie or tracker list upstream.
func (s *SyncService) extSources(id, title string) []providers.TorrentResult {
	if s.ext == nil {
		return nil
	}
	rs, err := s.ext.SearchIMDb(id, title)
	if err != nil {
		log.Printf("EXT lookup %s: %v", id, err)
		return nil
	}
	hashes := make([]string, len(rs))
	for i, r := range rs {
		hashes[i] = r.Hash
	}
	stats := ScrapeTrackers(DefaultScrapeTrackers, hashes, 4*time.Second)
	var out []providers.TorrentResult
	for _, r := range rs {
		st := stats[r.Hash]
		if st.Seeds == 0 {
			continue
		}
		r.Seeds, r.Peers = st.Seeds, st.Peers
		out = append(out, r)
	}
	return out
}
