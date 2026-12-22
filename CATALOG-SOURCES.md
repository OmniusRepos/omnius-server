# Catalog sources and repair

## Adding movies

The administrator form and sync requests use the IMDb ID. For a new record, the server resolves the title and fetches the year, plot, poster, backdrop, genres and cast. It searches for matching releases and requires a valid 40-digit hexadecimal info hash and at least one reported seed. Provider-supplied IDs take precedence over title and year matching. The movie and its sources commit together. A failed new import must be requested again. Existing entries remain available for scheduled repairs. Automatic repairs fill gaps and can revive a known hash without overwriting curated details.

Local list and unified search routes no longer import titles. The explicit online import endpoints still have side effects.

## TV seasons

A series refresh loads episode metadata and looks for releases from EZTV and YTS.LU. Repair checks each listed episode, skipping season zero, episode zero and future air dates. A single source reporting only one seed also triggers a backup search. A pack is inspected using torrent metadata. No video download is requested by the matching code. This metadata lookup can contact swarm peers.

The server maps labeled files such as S01E04, 1x04, S01E04E05 and S01E04-E06. It preserves the original zero-based file index and the actual file size. Combined episodes share the video file. No chapter splitting or archive extraction is performed. Unlabeled files, multiple candidates for the same episode, samples and extras are skipped. No match leaves the episode open for another provider. A seed report cannot guarantee playback.

The repair pass tries existing seeded packs, optional EXT results, and season and episode searches using configured Torznab, TPB and 1337x. Each pass allows four metadata reads and twelve alternate queries, with a 90-second cutoff for starting further reads and queries. The regular healer retries with backoff.

## Source configuration

- Set TORZNAB_URL to a trusted Torznab API endpoint over HTTPS or loopback HTTP. Set TORZNAB_API_KEY separately in the server environment. Use an aggregator for multiple indexers. The adapter reads RSS items with seeders and either an infohash or a magnet. It does not follow feed download URLs.
- Set EXT_ENABLED=1 to try public EXT lookups by IMDb ID. The adapter reads ordinary HTML links, checks at most five matching detail pages when no magnets appear on the listing, and uses the configured public scrape trackers for seed counts. HTTP 403 or 429 pauses EXT lookups in that process for one hour. No browser session is imported. Live extraction remains unverified because EXT presented a verification page in testing.
- The admin movie torrent and TV season dialogs include **Find on EXT by IMDb ID**. In the season dialog, paste a magnet or choose a saved HTML or text listing containing named magnets. The browser checks the series and season and previews the choices. Select a release and choose **Match episodes**. The browser sends the hash and quality with the series and season IDs. A page containing only detail links needs a magnet from the release page. Raw hashes have no title to check, so verify the selected show and season before using one.
- If metadata is unreachable, the registered pack remains for another attempt. Use **Expand** to retry it. Manually added packs initially have no verified seed count until tracker refresh.

## Offline checks

Run from the repository root.

```sh
go test -race -count=1 ./...
go vet ./...
(cd frontend && node --experimental-strip-types --test tests/seasonListing.test.mjs && npm run check && npm run build)
go build -o ../omnius-server .
```
