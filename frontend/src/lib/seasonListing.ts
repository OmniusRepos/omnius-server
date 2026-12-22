// Treat a saved listing as plain text. Never render imported markup, follow
// links, or send the page, trackers or query parameters to the server.
export type SeasonCandidate = { name: string; hash: string; quality: string };

function normalized(value: string): string {
  return value.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, ' ').trim();
}

export function seasonCandidates(text: string, show: string, year: number, season: number): SeasonCandidate[] {
  const title = normalized(show);
  const seen = new Set<string>();
  const results: SeasonCandidate[] = [];
  if (!title || season < 1) return results;
  for (const match of text.matchAll(/magnet:\?[^"<>\r\n]{1,8192}/gi)) {
    const params = new URLSearchParams(match[0].slice(8).replace(/&(?:amp|#38|#x26);/gi, '&'));
    const hash = /^urn:btih:([a-f\d]{40}|[a-z2-7]{32})$/i.exec(params.get('xt') ?? '')?.[1].toUpperCase();
    const name = params.get('dn')?.trim();
    if (!hash || !name || seen.has(hash) || name.length > 500 || /^0+$/.test(hash)) continue;
    const full = normalized(name);
    if (!full.startsWith(title + ' ')) continue;
    let rest = full.slice(title.length + 1);
    if (year && rest.startsWith(year + ' ')) rest = rest.slice(String(year).length + 1);
    const tag = /^(?:complete )?(?:s|season )0*(\d{1,2})(?: |$)/.exec(rest);
    if (!tag || Number(tag[1]) !== season || /\bs\d+e\d+\b/.test(rest) || /\b(?:e\d+|episode|sample|trailer|extras)\b/.test(rest)) continue;
    const quality = /\b(480p|720p|1080p|2160p)\b/.exec(rest)?.[1] ?? (/\b(?:4k|uhd)\b/.test(rest) ? '2160p' : '');
    seen.add(hash);
    results.push({ name, hash, quality });
    if (results.length >= 100) break;
  }
  return results;
}
