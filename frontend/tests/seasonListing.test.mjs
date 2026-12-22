import test from 'node:test';
import assert from 'node:assert/strict';
import { seasonCandidates } from '../src/lib/seasonListing.ts';

test('reads only matching complete season magnets and drops trackers', () => {
  const magnet = (name, key) => '<a href="magnet:?xt=urn:btih:' + key.repeat(40) + '&amp;dn=' + encodeURIComponent(name) + '&amp;tr=private">link</a>';
  const page = [
    magnet('Mrs.Davis.S01.COMPLETE.1080p', 'a'),
    magnet('Mrs Davis Season 1', 'a'),
    magnet('Mrs Davis 2023 Season 1 UHD', 'b'),
    magnet('Mrs Davis S01E02', 'c'),
    magnet('Mrs Davis S02', 'd'),
    magnet('Mrs Davis Returns S01', 'e'),
    magnet('Mrs Davis 1984 S01', 'f'),
    '<a href="https://example.invalid/detail">Mrs Davis S01</a>'
  ].join('');
  const out = seasonCandidates(page, 'Mrs. Davis', 2023, 1);
  assert.deepEqual(out.map(x => x.quality), ['1080p','2160p']);
  assert.equal(JSON.stringify(out).includes('private'), false);
  assert.deepEqual(seasonCandidates('Just a moment...', 'Mrs. Davis', 2023, 1), []);
});

test('accepts pasted links with literal spaces, repeated season labels and a tracker list', () => {
  const text = 'https://example.invalid/show/ magnet:?xt=urn:btih:' + 'F'.repeat(40) +
    '&dn=Mrs. Davis (2023) Season 1 S01 (1080p PCOK WEB-DL x265 HEVC 10bit AC3 5.1 Silence) REPACK [QxR]&tr=udp://tracker.example.invalid';
  const out = seasonCandidates(text, 'Mrs. Davis', 2023, 1);
  assert.equal(out.length, 1);
  assert.equal(out[0].quality, '1080p');
  assert.deepEqual(seasonCandidates(text, 'Mrs. Davis', 2023, 2), []);
  assert.deepEqual(seasonCandidates(text.replace('S01 ', 'S01E02 '), 'Mrs. Davis', 2023, 1), []);
});
