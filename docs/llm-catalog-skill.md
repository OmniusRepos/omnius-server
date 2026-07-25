---
name: omnius-catalog
description: Add or refresh movies and shows in the Omnius catalog by name. Use when someone asks to add titles (e.g. "add the top 2026 sci-fi movies", "put Dune Part Three in the catalog", "refresh Stranger Things").
---

# Updating the Omnius catalog (for an LLM)

Two services do the work — you only supply **titles**; the servers do the
metadata + torrents. Never invent an IMDb id; always resolve it first.

- **Metadata / resolve** — `https://cinemeta.omnius.lol` (self-hosted, imdb-native)
- **Catalog** — `https://api.omnius.lol` (the Omnius server)

Send a browser-like `User-Agent` header on every request (Cloudflare blocks the
default bot agents).

## Step 1 — resolve a title to a real IMDb id

```
GET https://cinemeta.omnius.lol/search/titles?query=<name>&type=<movie|tvSeries>
-> { "titles": [ { "id": "tt...", "primaryTitle": "...", "startYear": 2026, "type": "movie" }, ... ] }
```

Pick the right result: match the name, the `type`, and — for a specific year —
`startYear`. Note a **series' `startYear` is its debut year**, not the current
season; "2026 shows" usually means ongoing series with a 2026 season, so don't
filter series on `startYear == 2026`.

## Step 2 — add it to the catalog

Movie:
```
POST https://api.omnius.lol/api/v2/sync_movie
Content-Type: application/json
{ "imdb_code": "tt12042730" }
```

Series:
```
POST https://api.omnius.lol/api/v2/sync_series
{ "imdb_code": "tt4574334" }
```

Response `{"data":{"id":<n>,"synced":true}}` = added; `"synced":false,"exists":true`
= already in the catalog (safe to call repeatedly — it's idempotent). The server
pulls title/year/genres/plot/poster/rating from cinemeta and attaches torrents
from YTS/EZTV where they exist. **Unreleased titles have no torrents yet** — the
metadata still lands, so they show in browse but can't stream until a release
exists.

## Recipe: "add the best <year> <genre> <movies|shows>"

1. From your own knowledge, list the notable titles for that year/genre.
2. Resolve each via Step 1 (keep only real matches; confirm the year for movies).
3. `sync_movie` / `sync_series` each id from Step 2.
4. Report what was added vs already-present vs not-found.

## Check it's actually streamable

After adding, confirm there are **seeded** torrents — metadata alone isn't watchable:

- Movie: `GET /api/v2/list_movies.json?query_term=<imdb>` → `data.movies[0].torrents[].seeds`.
- Series: `GET /api/v2/series_details.json?series_id=<id>&with_episodes=true` →
  count episode torrents with `seeds > 0`.

If everything is `seeds: 0`, the title is unreleased or dead — it will show in
browse but won't play. Say so rather than claiming it's ready. (Series pull
torrents from EZTV + The Pirate Bay + 1337x; movies currently from YTS only, so
a movie with no YTS release may be metadata-only even when torrents exist elsewhere.)

## Guardrails

- Resolve every id — do not post an id you didn't get from cinemeta search.
- Confirm the **year** for movies before adding (a franchise search returns old
  entries too).
- These write endpoints are currently unauthenticated; production hardening will
  put them behind a bearer token (`Authorization: Bearer <token>`) — send it once
  it exists.
