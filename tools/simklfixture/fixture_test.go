package simklfixture

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The fixture stands in for a third-party API that our client calls. If it drifts from the
// real contract, tests that use it stop proving anything about production code, so its
// behaviour is pinned here rather than left to the caller's tests.

func do(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	NewHandler().ServeHTTP(rec, req)
	return rec
}

func TestHealthz(t *testing.T) {
	rec := do(t, "/healthz")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

// A known TMDB id must redirect to a simkl.com movie URL: the client parses the id out of
// that path and never follows the redirect, so the exact shape matters.
func TestRedirect_KnownIDReturnsMovieLocation(t *testing.T) {
	rec := do(t, "/redirect?client_id=fixture&to=simkl&tmdb=550&type=movie")
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("status = %d, want 301", rec.Code)
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "https://simkl.com/movies/") {
		t.Fatalf("Location = %q, want a simkl.com movie path", loc)
	}
	if !strings.Contains(loc, "/53992/") {
		t.Fatalf("Location = %q, want the fixture's simkl id 53992", loc)
	}
}

// An id the service does not hold must be a 404: that is the branch the client treats as a
// healthy no-match rather than a provider failure.
func TestRedirect_UnknownIDIs404(t *testing.T) {
	rec := do(t, "/redirect?client_id=fixture&to=simkl&tmdb=999999&type=movie")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

// The live failure mode is a rejected credential. The fixture must reproduce it, including
// the payload, or the client's actionable-error path would never be exercised.
func TestCredentialsAreRequired(t *testing.T) {
	for _, target := range []string{
		"/redirect?to=simkl&tmdb=550&type=movie",
		"/redirect?client_id=invalid&to=simkl&tmdb=550&type=movie",
		"/movies/53992",
	} {
		rec := do(t, target)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", target, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "client_id_failed") {
			t.Fatalf("%s: body = %s, want client_id_failed", target, rec.Body.String())
		}
	}
}

func TestMovie_ReturnsSelfIdentifyingRecord(t *testing.T) {
	rec := do(t, "/movies/53992?client_id=fixture&extended=full")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	var body struct {
		Title    string `json:"title"`
		Overview string `json:"overview"`
		IDs      struct {
			Simkl int `json:"simkl"`
			TMDB  int `json:"tmdb"`
		} `json:"ids"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Title != "The Matrix" {
		t.Fatalf("title = %q", body.Title)
	}
	// Fixture data must be unmistakable, so it can never be mistaken for real metadata
	// once it lands in a local database.
	if !strings.Contains(body.Overview, "devsimkl") {
		t.Fatalf("overview must identify the fixture, got %q", body.Overview)
	}
	if body.IDs.Simkl != 53992 || body.IDs.TMDB != 550 {
		t.Fatalf("ids = %+v", body.IDs)
	}
}

// An unknown simkl id answers with an empty array, which the client treats as "no record".
func TestMovie_UnknownIDIsEmptyArray(t *testing.T) {
	rec := do(t, "/movies/1?client_id=fixture")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("body = %q, want []", rec.Body.String())
	}
}

func TestMovie_BadIDIs400(t *testing.T) {
	rec := do(t, "/movies/notanumber?client_id=fixture")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
