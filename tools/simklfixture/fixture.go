// Package simklfixture is a local, offline stand-in for the Simkl HTTP API.
//
// Why this exists: the Simkl integration is complete in code but cannot be exercised
// against the real service until an operator supplies a genuine Simkl application key
// (the configured value is currently Trakt's, and Simkl rejects it with
// `client_id_failed`). Rather than leave that path unexercised and unverifiable, this
// tool serves the two endpoints the client actually calls, so the provider can be
// enabled, called, and tested locally at any time.
//
// It is a development fixture, not a Simkl emulator:
//   - the records it serves are synthetic and say so in their overview text, so
//     nothing it produces can be mistaken for real catalogue data;
//   - it implements exactly the endpoints our client uses and nothing else;
//   - it must never be pointed at by a production configuration.
//
// Endpoints served (matching internal/metadata/simkl.go):
//
//	GET /redirect?to=simkl&tmdb=<id>&type=movie&client_id=..&app-name=..&app-version=..
//	    -> 301 with a Location of https://simkl.com/movies/<simklID>/<slug>
//	       (the client never follows it; it only reads the id out of the path)
//	    -> 404 when the tmdb id is not in the fixture table
//	GET /movies/<simklID>?client_id=..&extended=full
//	    -> 200 with a Simkl movie record
//	GET /healthz
//	    -> 200 {"status":"ok"}
//
// Credential behaviour mirrors the real service closely enough to be useful: a request
// without a client_id, or with the literal value "invalid", is rejected with
// {"error":"client_id_failed"} and HTTP 401.
package simklfixture

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

// fixture is one synthetic movie record keyed by TMDB id.
type fixture struct {
	SimklID int
	Slug    string
	Title   string
	Year    int
	Runtime int
	Genres  []string
	Rating  float64
	IMDbID  string
	TraktID int
}

// fixtures are deliberately tiny, recognisable, public-domain-ish titles so a developer
// can tell at a glance that they are looking at local fixture data, never real records.
var fixtures = map[int]fixture{
	550: {
		SimklID: 53992, Slug: "the-matrix", Title: "The Matrix", Year: 1999,
		Runtime: 8160, Genres: []string{"action", "science-fiction"},
		Rating: 8.7, IMDbID: "tt0133093", TraktID: 481,
	},
	680: {
		SimklID: 53993, Slug: "pulp-fiction", Title: "Pulp Fiction", Year: 1994,
		Runtime: 9240, Genres: []string{"crime", "drama"},
		Rating: 8.9, IMDbID: "tt0110912", TraktID: 680,
	},
}

// fixtureMarker is embedded in every served record so fixture data can never be
// mistaken for a real Simkl record once it lands in a local database.
const fixtureMarker = " [devsimkl fixture — synthetic record, not real Simkl data]"

// NewHandler returns the fixture HTTP handler.
//
// It is exported so tests (including internal/metadata tests that exercise the real
// Simkl client) can mount it with httptest without spawning a process.
func NewHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "devsimkl"})
	})
	mux.HandleFunc("/redirect", handleRedirect)
	mux.HandleFunc("/movies/", handleMovie)
	return mux
}

// requireCredentials mirrors Simkl's own rejection so a misconfiguration is visible
// locally instead of only in production.
func requireCredentials(w http.ResponseWriter, r *http.Request) bool {
	clientID := strings.TrimSpace(r.URL.Query().Get("client_id"))
	if clientID == "" || clientID == "invalid" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{
			"error":   "client_id_failed",
			"message": "Your client_id is wrong",
		})
		return false
	}
	return true
}

func handleRedirect(w http.ResponseWriter, r *http.Request) {
	if !requireCredentials(w, r) {
		return
	}
	if got := r.URL.Query().Get("type"); got != "" && got != "movie" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_type", "message": got})
		return
	}

	tmdbID, err := strconv.Atoi(r.URL.Query().Get("tmdb"))
	if err != nil || tmdbID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_tmdb_id"})
		return
	}

	fx, ok := fixtures[tmdbID]
	if !ok {
		// The real service redirects unknown ids to bare simkl.com, which the client
		// treats as a healthy no-match. 404 exercises the same client branch.
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// The client only parses the id out of this path; it never follows the redirect.
	w.Header().Set("Location", fmt.Sprintf("https://simkl.com/movies/%d/%s", fx.SimklID, fx.Slug))
	w.WriteHeader(http.StatusMovedPermanently)
}

func handleMovie(w http.ResponseWriter, r *http.Request) {
	if !requireCredentials(w, r) {
		return
	}

	raw := strings.TrimPrefix(r.URL.Path, "/movies/")
	id, err := strconv.Atoi(strings.TrimSuffix(raw, "/"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_id"})
		return
	}

	for _, fx := range fixtures {
		if fx.SimklID != id {
			continue
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"title":             fx.Title,
			"year":              fx.Year,
			"type":              "movie",
			"overview":          "Synthetic fixture record served by devsimkl." + fixtureMarker,
			"runtime":           fx.Runtime,
			"released":          fmt.Sprintf("%d-01-01", fx.Year),
			"original_language": "en",
			"genres":            fx.Genres,
			"rating":            fx.Rating,
			"votes":             1000,
			"ids": map[string]any{
				"simkl": fx.SimklID,
				"imdb":  fx.IMDbID,
				"tmdb":  tmdbIDFor(fx.SimklID),
				"trakt": fx.TraktID,
				"slug":  fx.Slug,
			},
		})
		return
	}

	// The client treats an empty array as "no record".
	writeJSON(w, http.StatusOK, []any{})
}

func tmdbIDFor(simklID int) int {
	for tmdb, fx := range fixtures {
		if fx.SimklID == simklID {
			return tmdb
		}
	}
	return 0
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Warn("encode response", "error", err)
	}
}
