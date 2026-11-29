package handlers

import (
	"reflect"
	"testing"
	"time"

	"torrent-server/models"
)

func TestHomeRowSort(t *testing.T) {
	cases := []struct {
		sortBy, orderBy, latest string
		wantSort, wantOrder     string
	}{
		{"rating", "desc", "date_uploaded", "date_uploaded", "desc"}, // default rating sort -> latest added
		{"", "", "date_added", "date_added", "desc"},                 // unset -> latest added
		{"rating", "asc", "date_added", "date_added", "desc"},
		{"year", "desc", "date_uploaded", "year", "desc"}, // explicit choices are kept
		{"title", "asc", "date_uploaded", "title", "asc"},
		{"date_uploaded", "asc", "date_uploaded", "date_uploaded", "asc"},
	}
	for _, c := range cases {
		gotSort, gotOrder := homeRowSort(c.sortBy, c.orderBy, c.latest)
		if gotSort != c.wantSort || gotOrder != c.wantOrder {
			t.Errorf("homeRowSort(%q,%q,%q) = %q,%q; want %q,%q", c.sortBy, c.orderBy, c.latest, gotSort, gotOrder, c.wantSort, c.wantOrder)
		}
	}
}

func ids(ms []models.Movie) []uint {
	out := make([]uint, len(ms))
	for i, m := range ms {
		out[i] = m.ID
	}
	return out
}

func moviesWithIDs(from, to uint) []models.Movie {
	var out []models.Movie
	for i := from; i <= to; i++ {
		out = append(out, models.Movie{ID: i})
	}
	return out
}

func TestDailyTop(t *testing.T) {
	pool := moviesWithIDs(1, 50)
	day1 := time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	day1Later := time.Date(2026, 11, 29, 23, 30, 0, 0, time.UTC)
	day2 := time.Date(2026, 11, 30, 0, 5, 0, 0, time.UTC)

	a := ids(dailyTop(nil, pool, 10, day1))
	b := ids(dailyTop(nil, pool, 10, day1Later))
	c := ids(dailyTop(nil, pool, 10, day2))

	if len(a) != 10 {
		t.Fatalf("len = %d, want 10", len(a))
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("list changed within one day:\n%v\n%v", a, b)
	}
	if reflect.DeepEqual(a, c) {
		t.Errorf("list identical on the next day: %v", a)
	}
	if reflect.DeepEqual(a, ids(pool[:10])) {
		t.Errorf("list is just the top-rated order: %v", a)
	}

	// Watched titles lead, in order, without duplicates (5 repeats, 7 is also in the pool).
	watched := []models.Movie{{ID: 99}, {ID: 5}, {ID: 5}, {ID: 7}}
	got := ids(dailyTop(watched, pool, 10, day1))
	if !reflect.DeepEqual(got[:3], []uint{99, 5, 7}) {
		t.Errorf("watched titles not first: %v", got)
	}
	seen := map[uint]bool{}
	for _, id := range got {
		if seen[id] {
			t.Errorf("duplicate id %d in %v", id, got)
		}
		seen[id] = true
	}
	if len(got) != 10 {
		t.Errorf("len = %d, want 10", len(got))
	}

	// More watched titles than the limit: only the first `limit`.
	if got := ids(dailyTop(moviesWithIDs(100, 130), pool, 10, day1)); len(got) != 10 || got[0] != 100 || got[9] != 109 {
		t.Errorf("watched overflow: %v", got)
	}
	// Small pool: return what exists.
	if got := dailyTop(nil, moviesWithIDs(1, 4), 10, day1); len(got) != 4 {
		t.Errorf("small pool len = %d, want 4", len(got))
	}
}
