package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"torrent-server/database"
	"torrent-server/providers"
)

var mirrorLock sync.Mutex

func normalizeMirror(raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || !strings.HasSuffix(u.EscapedPath(), "/api/v2") {
		return "", errors.New("Enter an HTTP or HTTPS mirror URL ending in /api/v2")
	}
	return u.String(), nil
}

func readMirror(r *http.Request) (string, error) {
	var req struct {
		Mirror string `json:"mirror"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return "", errors.New("Invalid request body")
	}
	return normalizeMirror(req.Mirror)
}

func configureYTS(db *database.DB) {
	saved, err := db.SavedYTSMirror()
	if err != nil {
		log.Printf("Could not read saved YTS mirror: %v", err)
	}
	for _, candidate := range []string{saved, os.Getenv("YTS_API_URL")} {
		if candidate == "" {
			continue
		}
		if mirror, e := normalizeMirror(candidate); e == nil {
			providers.SetYTSBaseURL(mirror)
			return
		}
		log.Print("Ignoring invalid YTS mirror")
	}
	providers.SetYTSBaseURL(ytsMirrors[0])
	go func() {
		for _, mirror := range ytsMirrors {
			if probeYTS(mirror) != nil {
				continue
			}
			mirrorLock.Lock()
			// An explicit choice made while detection ran must win.
			if current, e := db.SavedYTSMirror(); e == nil && current == "" {
				providers.SetYTSBaseURL(mirror)
			}
			mirrorLock.Unlock()
			return
		}
	}()
}

func saveYTSMirror(db *database.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mirror, err := readMirror(r)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		mirrorLock.Lock()
		err = db.SaveYTSMirror(mirror)
		if err == nil {
			providers.SetYTSBaseURL(mirror)
		}
		mirrorLock.Unlock()
		if err != nil {
			http.Error(w, "Could not save the YTS mirror", 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok", "mirror": mirror})
	}
}

func probeYTS(mirror string) error {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(mirror + "/list_movies.json?limit=1")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var body struct {
		Status string
		Data   *struct {
			MovieCount *int `json:"movie_count"`
			Movies     []json.RawMessage
		}
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&body) != nil || body.Status != "ok" || body.Data == nil || (body.Data.MovieCount == nil && body.Data.Movies == nil) {
		return errors.New("Mirror did not return a YTS movie listing")
	}
	return nil
}

func testYTSMirror(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	mirror, err := readMirror(r)
	if err == nil {
		err = probeYTS(mirror)
	}
	if err != nil {
		json.NewEncoder(w).Encode(map[string]string{"status": "error", "message": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"status": "ok", "message": "Mirror is working", "mirror": mirror})
}
