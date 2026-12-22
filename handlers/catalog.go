package handlers

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"torrent-server/services"
)

// CatalogHandler exposes an LLM-friendly way to fill the catalog: send titles by
// NAME and the server resolves each to an IMDb id (via the metadata service) and
// syncs it (metadata + torrents). See /llms.txt.
type CatalogHandler struct {
	imdb *services.IMDBService
	sync *services.SyncService
}

func NewCatalogHandler(imdb *services.IMDBService, sync *services.SyncService) *CatalogHandler {
	return &CatalogHandler{imdb: imdb, sync: sync}
}

// adminSessionOK reports whether a request carries a valid admin session.
// Set once at startup via SetAdminSessionChecker.
var adminSessionOK func(*http.Request) bool

// SetAdminSessionChecker lets token-gated endpoints also accept a signed-in admin.
func SetAdminSessionChecker(fn func(*http.Request) bool) { adminSessionOK = fn }

// RequireToken gates a write handler. A request passes with
// "Authorization: Bearer <CATALOG_TOKEN>" or with a valid admin session.
// With no token configured only the admin session passes: the gate fails
// closed, since these endpoints create and overwrite catalog rows.
func RequireToken(token string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tokenOK := token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) == 1
		sessionOK := adminSessionOK != nil && adminSessionOK(r)
		if !tokenOK && !sessionOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized: send Authorization: Bearer <token>"})
			return
		}
		next(w, r)
	}
}

type catalogItem struct {
	Reason string `json:"reason,omitempty"`
	Query  string `json:"query"`
	Imdb   string `json:"imdb,omitempty"`
	Title  string `json:"title,omitempty"`
	Type   string `json:"type,omitempty"`
}

// Add handles POST /api/v2/catalog/add
//
//	{ "movies": ["Oppenheimer", "Dune Part Three"], "shows": ["Silo", "The Bear"] }
//
// Each name is resolved to its IMDb id and synced. Returns which were added and
// which couldn't be resolved.
func (h *CatalogHandler) Add(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Movies []string `json:"movies"`
		Shows  []string `json:"shows"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONCat(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if len(req.Movies) == 0 && len(req.Shows) == 0 {
		writeJSONCat(w, http.StatusBadRequest, map[string]string{"error": "provide movies[] and/or shows[]"})
		return
	}

	added := []catalogItem{}
	notFound := []catalogItem{}

	resolve := func(name, typeFilter string) *services.IMDBTitle {
		titles, err := h.imdb.SearchTitles(name, typeFilter)
		if err != nil || len(titles) == 0 {
			return nil
		}
		var match *services.IMDBTitle
		for i := range titles {
			t := &titles[i]
			if strings.EqualFold(t.PrimaryTitle, name) || strings.EqualFold(fmt.Sprintf("%s (%d)", t.PrimaryTitle, t.StartYear), name) {
				if match != nil && match.ID != t.ID {
					return nil
				}
				match = t
			}
		}
		return match
	}

	for _, name := range req.Movies {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		t := resolve(name, "movie")
		if t == nil {
			notFound = append(notFound, catalogItem{Query: name})
			continue
		}
		if _, err := h.sync.SyncMovie(t.ID); err != nil {
			notFound = append(notFound, catalogItem{Query: name, Imdb: t.ID, Title: t.PrimaryTitle, Type: "movie", Reason: err.Error()})
			continue
		}
		added = append(added, catalogItem{Query: name, Imdb: t.ID, Title: t.PrimaryTitle, Type: "movie"})
	}
	for _, name := range req.Shows {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		t := resolve(name, "tvSeries")
		if t == nil {
			notFound = append(notFound, catalogItem{Query: name})
			continue
		}
		if _, err := h.sync.SyncSeries(t.ID); err != nil {
			notFound = append(notFound, catalogItem{Query: name, Imdb: t.ID, Title: t.PrimaryTitle, Type: "series"})
			continue
		}
		added = append(added, catalogItem{Query: name, Imdb: t.ID, Title: t.PrimaryTitle, Type: "series"})
	}

	writeJSONCat(w, http.StatusOK, map[string]any{
		"added":     added,
		"not_found": notFound,
		"summary":   map[string]int{"added": len(added), "not_found": len(notFound)},
	})
}

func writeJSONCat(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

const llmsTxt = `# Omnius

Omnius is a movie & TV streaming backend (torrent-sourced). This file tells an
LLM/agent how to keep the catalog updated. Send a browser-like User-Agent on
every request.

## Add titles by name (preferred)

POST https://api.omnius.lol/api/v2/catalog/add
Authorization: Bearer <your token>        # required if the server is token-gated
Content-Type: application/json

{ "movies": ["Oppenheimer", "Dune Part Three"], "shows": ["Silo", "The Bear"] }

The server resolves each name to its real IMDb id, pulls metadata (title, year,
genres, plot, poster, rating) and attaches torrents, then returns:

{ "added": [ {"query","imdb","title","type"} ], "not_found": [ ... ],
  "summary": {"added": N, "not_found": M} }

Idempotent — re-adding an existing title is a no-op.

## Lower-level (by IMDb id)

- POST /api/v2/sync_movie   { "imdb_code": "tt..." }
- POST /api/v2/sync_series  { "imdb_code": "tt..." }
- Resolve an id yourself:   GET https://cinemeta.omnius.lol/search/titles?query=<name>&type=<movie|tvSeries>

## Check it actually streams

- Movie:  GET /api/v2/list_movies.json?query_term=<imdb>  -> data.movies[0].torrents[].seeds
- Series: GET /api/v2/series_details.json?series_id=<id>&with_episodes=true -> episode torrents with seeds

If every torrent has seeds:0 the title is unreleased/dead — say so; don't claim it's ready.

## Rules

- Never invent an IMDb id. For the by-name endpoint the server resolves it; for
  the lower-level endpoints resolve via cinemeta first.
- Confirm the year for movies (a franchise search returns old entries too).

OpenAPI: https://api.omnius.lol/openapi.json
`

// LLMsTxt serves GET /llms.txt
func (h *CatalogHandler) LLMsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(llmsTxt))
}

const openAPI = `{
  "openapi": "3.0.0",
  "info": {"title": "Omnius Catalog API", "version": "1.0.0",
    "description": "LLM-friendly catalog updates. See https://api.omnius.lol/llms.txt"},
  "servers": [{"url": "https://api.omnius.lol"}],
  "paths": {
    "/api/v2/catalog/add": {
      "post": {
        "summary": "Add movies/shows by name (server resolves IMDb ids)",
        "security": [{"bearerAuth": []}],
        "requestBody": {"required": true, "content": {"application/json": {"schema": {
          "type": "object",
          "properties": {
            "movies": {"type": "array", "items": {"type": "string"}},
            "shows": {"type": "array", "items": {"type": "string"}}
          }}}}},
        "responses": {"200": {"description": "added + not_found lists"},
          "401": {"description": "missing/invalid bearer token"}}
      }
    },
    "/api/v2/sync_movie": {"post": {"summary": "Add a movie by IMDb id",
      "security": [{"bearerAuth": []}],
      "requestBody": {"content": {"application/json": {"schema": {"type": "object",
        "properties": {"imdb_code": {"type": "string"}}}}}}}},
    "/api/v2/sync_series": {"post": {"summary": "Add a series by IMDb id",
      "security": [{"bearerAuth": []}],
      "requestBody": {"content": {"application/json": {"schema": {"type": "object",
        "properties": {"imdb_code": {"type": "string"}}}}}}}}
  },
  "components": {"securitySchemes": {"bearerAuth": {"type": "http", "scheme": "bearer"}}}
}
`

// OpenAPI serves GET /openapi.json
func (h *CatalogHandler) OpenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Write([]byte(openAPI))
}
