<script lang="ts">
  import { onMount } from 'svelte';
  import {
    ytsluList,
    ytsluImport,
    type YtsluList,
    type YtsluMode,
    type YtsluItem,
    type YtsluListResult,
  } from '../lib/api/client';

  type ListOption = { value: YtsluList; label: string };

  const TV_LISTS: ListOption[] = [
    { value: 'popular', label: 'Popular' },
    { value: 'trending', label: 'Trending' },
    { value: 'top_rated', label: 'Top Rated' },
    { value: 'on_the_air', label: 'On The Air' },
    { value: 'airing_today', label: 'Airing Today' },
    { value: 'discover', label: 'Discover' },
  ];

  const MOVIE_LISTS: ListOption[] = [
    { value: 'popular', label: 'Popular' },
    { value: 'trending', label: 'Trending' },
    { value: 'top_rated', label: 'Top Rated' },
    { value: 'now_playing', label: 'Now Playing' },
    { value: 'upcoming', label: 'Upcoming' },
    { value: 'discover', label: 'Discover' },
  ];

  const TV_GENRES = [
    { id: '10759', name: 'Action & Adventure' },
    { id: '16', name: 'Animation' },
    { id: '35', name: 'Comedy' },
    { id: '80', name: 'Crime' },
    { id: '99', name: 'Documentary' },
    { id: '18', name: 'Drama' },
    { id: '10751', name: 'Family' },
    { id: '9648', name: 'Mystery' },
    { id: '10765', name: 'Sci-Fi & Fantasy' },
    { id: '10768', name: 'War & Politics' },
    { id: '37', name: 'Western' },
  ];

  const MOVIE_GENRES = [
    { id: '28', name: 'Action' },
    { id: '12', name: 'Adventure' },
    { id: '16', name: 'Animation' },
    { id: '35', name: 'Comedy' },
    { id: '80', name: 'Crime' },
    { id: '99', name: 'Documentary' },
    { id: '18', name: 'Drama' },
    { id: '14', name: 'Fantasy' },
    { id: '27', name: 'Horror' },
    { id: '9648', name: 'Mystery' },
    { id: '10749', name: 'Romance' },
    { id: '878', name: 'Science Fiction' },
    { id: '53', name: 'Thriller' },
    { id: '37', name: 'Western' },
  ];

  let mode = $state<YtsluMode>('tv');
  let list = $state<YtsluList>('popular');
  let page = $state(1);
  let q = $state('');
  let genre = $state('');
  let year = $state('');

  let result = $state<YtsluListResult | null>(null);
  let loading = $state(false);
  let error = $state('');

  // per-item import state keyed by item id
  let importStatus = $state<Record<number, 'loading' | 'done' | 'error'>>({});
  let importMsg = $state<Record<number, string>>({});

  const listOptions = $derived(mode === 'tv' ? TV_LISTS : MOVIE_LISTS);
  const genreOptions = $derived(mode === 'tv' ? TV_GENRES : MOVIE_GENRES);
  const totalPages = $derived(Math.min(result?.total_pages ?? 1, 500));

  async function load() {
    loading = true;
    error = '';
    try {
      result = await ytsluList({
        list,
        mode,
        page,
        q: list === 'search' ? q.trim() : undefined,
        genre: list === 'discover' && genre ? genre : undefined,
        year: list === 'discover' && year ? Number(year) : undefined,
      });
    } catch (e) {
      error = e instanceof Error ? e.message : 'Failed to load';
      result = null;
    } finally {
      loading = false;
    }
  }

  function setMode(m: YtsluMode) {
    if (m === mode) return;
    mode = m;
    // 'search' is valid for both; otherwise reset to popular
    if (list !== 'search') list = 'popular';
    page = 1;
    load();
  }

  function selectList(l: YtsluList) {
    list = l;
    page = 1;
    load();
  }

  function runSearch() {
    if (!q.trim()) return;
    list = 'search';
    page = 1;
    load();
  }

  function onSearchKey(e: KeyboardEvent) {
    if (e.key === 'Enter') runSearch();
  }

  function gotoPage(p: number) {
    if (p < 1 || p > totalPages || p === page) return;
    page = p;
    load();
    window.scrollTo({ top: 0, behavior: 'smooth' });
  }

  function titleOf(item: YtsluItem): string {
    return item.name || item.title || 'Untitled';
  }

  function kindOf(item: YtsluItem): YtsluMode {
    return item.media_type === 'movie' || item.media_type === 'tv' ? item.media_type : mode;
  }

  async function addItem(item: YtsluItem) {
    importStatus = { ...importStatus, [item.id]: 'loading' };
    try {
      const res = await ytsluImport({
        title: titleOf(item),
        year: item.year,
        kind: kindOf(item),
      });
      importStatus = { ...importStatus, [item.id]: res.ok ? 'done' : 'error' };
      importMsg = { ...importMsg, [item.id]: res.message };
    } catch (e) {
      importStatus = { ...importStatus, [item.id]: 'error' };
      importMsg = { ...importMsg, [item.id]: e instanceof Error ? e.message : 'Import failed' };
    }
  }

  onMount(load);
</script>

<div class="page">
  <header class="page-header">
    <h1>Discover</h1>
    <p class="page-subtitle">Browse popular &amp; trending titles from yts.lu and add them to your catalog</p>
  </header>

  <div class="controls-card">
    <div class="control-row">
      <div class="toggle">
        <button class="toggle-btn" class:active={mode === 'tv'} onclick={() => setMode('tv')}>TV Shows</button>
        <button class="toggle-btn" class:active={mode === 'movie'} onclick={() => setMode('movie')}>Movies</button>
      </div>

      <div class="search-box">
        <input
          type="text"
          placeholder="Search {mode === 'tv' ? 'TV shows' : 'movies'}…"
          bind:value={q}
          onkeydown={onSearchKey}
        />
        <button class="btn btn-primary" onclick={runSearch} disabled={!q.trim()}>Search</button>
      </div>
    </div>

    <div class="control-row chips">
      {#each listOptions as opt (opt.value)}
        <button class="chip" class:active={list === opt.value} onclick={() => selectList(opt.value)}>
          {opt.label}
        </button>
      {/each}
    </div>

    {#if list === 'discover'}
      <div class="control-row filters">
        <select bind:value={genre} onchange={() => { page = 1; load(); }}>
          <option value="">All genres</option>
          {#each genreOptions as g (g.id)}
            <option value={g.id}>{g.name}</option>
          {/each}
        </select>
        <input
          type="number"
          class="year-input"
          placeholder="Year"
          bind:value={year}
          onkeydown={(e) => { if (e.key === 'Enter') { page = 1; load(); } }}
        />
        <button class="btn btn-secondary" onclick={() => { page = 1; load(); }}>Apply</button>
      </div>
    {/if}
  </div>

  {#if loading}
    <div class="state">
      <div class="spinner"></div>
      <p>Loading…</p>
    </div>
  {:else if error}
    <div class="state error-state">
      <p>{error}</p>
      <button class="btn btn-secondary" onclick={load}>Retry</button>
    </div>
  {:else if result && result.results.length > 0}
    <div class="results-meta">
      {result.total_results.toLocaleString()} results · page {result.page} of {totalPages.toLocaleString()}
    </div>

    <div class="grid">
      {#each result.results as item (item.id)}
        {@const status = importStatus[item.id]}
        <div class="card">
          <div class="poster">
            {#if item.poster_url}
              <img src={item.poster_url} alt={titleOf(item)} loading="lazy" />
            {:else}
              <div class="poster-fallback">{titleOf(item).slice(0, 1)}</div>
            {/if}
            <span class="kind-badge">{kindOf(item) === 'tv' ? 'TV' : 'Movie'}</span>
            {#if item.vote_average > 0}
              <span class="rating-badge">★ {item.vote_average.toFixed(1)}</span>
            {/if}
          </div>
          <div class="card-body">
            <div class="card-title" title={titleOf(item)}>{titleOf(item)}</div>
            <div class="card-meta">{item.year || '—'}</div>
          </div>
          <button
            class="add-btn"
            class:done={status === 'done'}
            class:failed={status === 'error'}
            disabled={status === 'loading' || status === 'done'}
            title={importMsg[item.id] || ''}
            onclick={() => addItem(item)}
          >
            {#if status === 'loading'}Adding…
            {:else if status === 'done'}✓ Added
            {:else if status === 'error'}Retry
            {:else}+ Add{/if}
          </button>
          {#if status === 'error' && importMsg[item.id]}
            <div class="card-error" title={importMsg[item.id]}>{importMsg[item.id]}</div>
          {/if}
        </div>
      {/each}
    </div>

    <div class="pagination">
      <button class="btn btn-secondary" disabled={page <= 1} onclick={() => gotoPage(page - 1)}>← Prev</button>
      <span class="page-indicator">{page} / {totalPages.toLocaleString()}</span>
      <button class="btn btn-secondary" disabled={page >= totalPages} onclick={() => gotoPage(page + 1)}>Next →</button>
    </div>
  {:else if result}
    <div class="state">
      <p>No results.</p>
    </div>
  {/if}
</div>

<style>
  .page { padding: 0; }
  .page-header { margin-bottom: 24px; }
  .page-header h1 { font-size: 24px; font-weight: 700; margin: 0 0 4px 0; }
  .page-subtitle { font-size: 14px; color: var(--text-muted); margin: 0; }

  .controls-card {
    background: var(--bg-secondary);
    border-radius: 8px;
    padding: 16px 20px;
    margin-bottom: 24px;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }

  .control-row { display: flex; gap: 12px; align-items: center; flex-wrap: wrap; }

  .toggle { display: flex; background: var(--bg-tertiary); border-radius: 6px; overflow: hidden; flex-shrink: 0; }
  .toggle-btn {
    padding: 9px 18px; background: transparent; border: none;
    color: var(--text-muted); font-size: 14px; cursor: pointer; transition: all 0.15s;
  }
  .toggle-btn.active { background: var(--accent-red); color: #fff; }
  .toggle-btn:hover:not(.active) { color: var(--text-primary); }

  .search-box { display: flex; gap: 8px; flex: 1; min-width: 240px; }
  .search-box input {
    flex: 1; padding: 9px 14px; background: var(--bg-tertiary);
    border: 1px solid var(--border-color); border-radius: 6px; color: var(--text-primary); font-size: 14px;
  }
  .search-box input:focus { outline: none; border-color: var(--accent-blue); }

  .chips { gap: 8px; }
  .chip {
    padding: 6px 14px; background: var(--bg-tertiary); border: 1px solid var(--border-color);
    border-radius: 16px; color: var(--text-muted); font-size: 13px; cursor: pointer; transition: all 0.15s;
  }
  .chip:hover { color: var(--text-primary); border-color: var(--accent-blue); }
  .chip.active { background: var(--accent-blue); border-color: var(--accent-blue); color: #fff; }

  .filters select, .year-input {
    padding: 9px 12px; background: var(--bg-tertiary); border: 1px solid var(--border-color);
    border-radius: 6px; color: var(--text-primary); font-size: 14px;
  }
  .year-input { width: 110px; }

  .results-meta { font-size: 13px; color: var(--text-muted); margin-bottom: 14px; }

  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
    gap: 16px;
  }

  .card {
    background: var(--bg-secondary);
    border-radius: 8px;
    overflow: hidden;
    display: flex;
    flex-direction: column;
    border: 1px solid var(--border-color);
  }

  .poster { position: relative; aspect-ratio: 2 / 3; background: var(--bg-tertiary); }
  .poster img { width: 100%; height: 100%; object-fit: cover; display: block; }
  .poster-fallback {
    width: 100%; height: 100%; display: flex; align-items: center; justify-content: center;
    font-size: 40px; font-weight: 700; color: var(--text-muted);
  }
  .kind-badge {
    position: absolute; top: 8px; left: 8px; padding: 2px 7px; border-radius: 4px;
    font-size: 10px; font-weight: 700; text-transform: uppercase;
    background: rgba(0, 0, 0, 0.7); color: #fff;
  }
  .rating-badge {
    position: absolute; top: 8px; right: 8px; padding: 2px 7px; border-radius: 4px;
    font-size: 11px; font-weight: 700; background: rgba(0, 0, 0, 0.7); color: #fbbf24;
  }

  .card-body { padding: 10px 10px 6px; flex: 1; }
  .card-title {
    font-size: 13px; font-weight: 600; color: var(--text-primary);
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }
  .card-meta { font-size: 12px; color: var(--text-muted); margin-top: 2px; }

  .add-btn {
    margin: 0 10px 10px; padding: 7px 0; border-radius: 6px; border: 1px solid var(--accent-blue);
    background: transparent; color: var(--accent-blue); font-size: 13px; font-weight: 600;
    cursor: pointer; transition: all 0.15s;
  }
  .add-btn:hover:not(:disabled) { background: var(--accent-blue); color: #fff; }
  .add-btn:disabled { cursor: default; opacity: 0.9; }
  .add-btn.done { border-color: #22c55e; color: #22c55e; background: transparent; }
  .add-btn.failed { border-color: var(--accent-red); color: var(--accent-red); }

  .card-error {
    margin: -4px 10px 10px; font-size: 11px; color: var(--accent-red);
    overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  }

  .pagination { display: flex; align-items: center; justify-content: center; gap: 16px; margin: 28px 0 8px; }
  .page-indicator { font-size: 14px; color: var(--text-secondary); font-weight: 600; }

  .state {
    display: flex; flex-direction: column; align-items: center; gap: 16px;
    padding: 60px 0; color: var(--text-muted);
  }
  .error-state { color: var(--accent-red); }
  .spinner {
    width: 32px; height: 32px; border: 3px solid var(--border-color);
    border-top-color: var(--accent-red); border-radius: 50%; animation: spin 1s linear infinite;
  }
  @keyframes spin { to { transform: rotate(360deg); } }
</style>
