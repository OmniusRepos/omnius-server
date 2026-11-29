package services

import (
	"encoding/binary"
	"encoding/hex"
	"net"
	"testing"
	"time"
)

// fakeTracker is a minimal BEP 15 UDP tracker answering connect + scrape.
func fakeTracker(t *testing.T, swarms map[string][3]uint32) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { pc.Close() })

	const connID = 0x1122334455667788
	go func() {
		buf := make([]byte, 4096)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 16 {
				continue
			}
			action := binary.BigEndian.Uint32(buf[8:])
			txID := buf[12:16]
			switch action {
			case udpActionConnect:
				resp := make([]byte, 16)
				binary.BigEndian.PutUint32(resp[0:], udpActionConnect)
				copy(resp[4:], txID)
				binary.BigEndian.PutUint64(resp[8:], connID)
				pc.WriteTo(resp, addr)
			case udpActionScrape:
				if binary.BigEndian.Uint64(buf[0:]) != connID {
					continue
				}
				count := (n - 16) / 20
				resp := make([]byte, 8+12*count)
				binary.BigEndian.PutUint32(resp[0:], udpActionScrape)
				copy(resp[4:], txID)
				for i := 0; i < count; i++ {
					h := hex.EncodeToString(buf[16+20*i : 36+20*i])
					s := swarms[h] // zero value for unknown swarms
					binary.BigEndian.PutUint32(resp[8+12*i:], s[0])
					binary.BigEndian.PutUint32(resp[12+12*i:], s[1])
					binary.BigEndian.PutUint32(resp[16+12*i:], s[2])
				}
				pc.WriteTo(resp, addr)
			}
		}
	}()
	return "udp://" + pc.LocalAddr().String() + "/announce"
}

func TestScrapeUDP(t *testing.T) {
	a, b := hash40('a'), hash40('b')
	tracker := fakeTracker(t, map[string][3]uint32{a: {120, 900, 15}})

	// Upper-case input must still be reported under the lower-case key.
	stats, err := ScrapeUDP(tracker, []string{"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", b}, 2*time.Second)
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	if got := stats[a]; got.Seeds != 120 || got.Peers != 15 {
		t.Errorf("known swarm = %+v, want 120 seeds / 15 peers", got)
	}
	if got, ok := stats[b]; !ok || got.Seeds != 0 {
		t.Errorf("unknown swarm = %+v ok=%v, want an explicit zero answer", got, ok)
	}
}

func TestScrapeUDPRejectsBadInput(t *testing.T) {
	if _, err := ScrapeUDP("udp://127.0.0.1:1/announce", []string{"nothex"}, time.Second); err == nil {
		t.Error("bad hash accepted")
	}
	if _, err := ScrapeUDP("https://tracker.example/announce", []string{hash40('a')}, time.Second); err == nil {
		t.Error("non-udp tracker accepted")
	}
}

func TestScrapeTrackersMergesAndBatches(t *testing.T) {
	// More hashes than fit in one datagram, split across two trackers that
	// each know different swarms; one tracker is unreachable.
	var hashes []string
	for i := 0; i < scrapeBatchSize+5; i++ {
		b := make([]byte, 20)
		b[0], b[19] = byte(i), 0xAB
		hashes = append(hashes, hex.EncodeToString(b))
	}
	first, last := hashes[0], hashes[len(hashes)-1]

	t1 := fakeTracker(t, map[string][3]uint32{first: {5, 0, 1}, last: {2, 0, 0}})
	t2 := fakeTracker(t, map[string][3]uint32{first: {50, 0, 9}})
	deadTracker := "udp://127.0.0.1:1/announce"

	got := ScrapeTrackers([]string{t1, t2, deadTracker}, hashes, time.Second)

	if len(got) != len(hashes) {
		t.Fatalf("answers for %d hashes, want %d", len(got), len(hashes))
	}
	if got[first].Seeds != 50 || got[first].Peers != 9 {
		t.Errorf("first = %+v, want the higher count (50/9)", got[first])
	}
	if got[last].Seeds != 2 {
		t.Errorf("last (second batch) = %+v, want 2 seeds", got[last])
	}
}

func TestScrapeTrackersUnknownWhenNobodyAnswers(t *testing.T) {
	got := ScrapeTrackers([]string{"udp://127.0.0.1:1/announce"}, []string{hash40('c')}, 300*time.Millisecond)
	if len(got) != 0 {
		t.Fatalf("got %v, want no entries when no tracker answered", got)
	}
}

// An unreachable tracker must not cost one timeout per batch.
func TestScrapeTrackersDropsDeadTrackerAndStopsEarly(t *testing.T) {
	var hashes []string
	for i := 0; i < scrapeBatchSize*6; i++ {
		b := make([]byte, 20)
		b[0], b[1] = byte(i), byte(i>>8)
		hashes = append(hashes, hex.EncodeToString(b))
	}
	// A bound-but-silent socket: requests are swallowed, so each try times out.
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	silentTracker := "udp://" + silent.LocalAddr().String() + "/announce"

	timeout := 150 * time.Millisecond
	start := time.Now()
	got := ScrapeTrackers([]string{silentTracker}, hashes, timeout)
	elapsed := time.Since(start)

	if len(got) != 0 {
		t.Fatalf("got %d answers from a silent tracker", len(got))
	}
	// 6 batches would take 6 timeouts; dropping after 2 failures takes ~2.
	if elapsed > 4*timeout {
		t.Fatalf("took %v: dead tracker was retried for every batch", elapsed)
	}

	// With a working tracker alongside, every batch is still answered.
	good := fakeTracker(t, nil)
	got = ScrapeTrackers([]string{silentTracker, good}, hashes, timeout)
	if len(got) != len(hashes) {
		t.Fatalf("answers for %d of %d hashes with one live tracker", len(got), len(hashes))
	}
}
