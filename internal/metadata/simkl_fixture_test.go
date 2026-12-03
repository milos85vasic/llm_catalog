package metadata

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-catalog/internal/config"
	"llm-catalog/tools/simklfixture"
)

// The Simkl integration cannot be exercised against the real service until an operator
// supplies a genuine application key (the configured one is Trakt's, which Simkl rejects
// with client_id_failed). That is exactly the situation in which an integration rots
// silently: nobody notices it is broken because nobody can run it.
//
// These tests drive the REAL SimklClient — the same resolve-then-fetch code path used in
// production — against the local fixture. They prove the client builds the right requests,
// parses the redirect id correctly, and classifies no-match separately from failure.
func newFixtureSimklClient(t *testing.T, clientID string) *SimklClient {
	t.Helper()
	srv := httptest.NewServer(simklfixture.NewHandler())
	t.Cleanup(srv.Close)
	return NewSimklClient(config.Simkl{
		ClientID:           clientID,
		ClientSecret:       "fixture-secret",
		BaseURL:            srv.URL,
		TimeoutSeconds:     5,
		RateLimitPerSecond: 1000,
	})
}

func TestSimklClient_FixtureResolvesMovie(t *testing.T) {
	c := newFixtureSimklClient(t, "fixture-client-id")

	movie, err := c.SearchMovie(context.Background(), 550)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if movie == nil {
		t.Fatal("expected a record for tmdb 550, got nil (the redirect id was not parsed)")
	}
	if movie.Title != "The Matrix" {
		t.Fatalf("title = %q, want %q", movie.Title, "The Matrix")
	}
	if movie.IDs.Simkl != 53992 {
		t.Fatalf("simkl id = %d, want 53992", movie.IDs.Simkl)
	}
	// Fixture data must be self-identifying so it can never be mistaken for real data.
	if !strings.Contains(movie.Overview, "devsimkl") {
		t.Fatalf("fixture record is not self-identifying: %q", movie.Overview)
	}
}

// An id Simkl does not hold is a healthy empty answer, not a provider failure. Getting
// this wrong is what makes providers look unhealthy when they are working fine.
func TestSimklClient_FixtureUnknownTitleIsHealthyNoMatch(t *testing.T) {
	c := newFixtureSimklClient(t, "fixture-client-id")

	movie, err := c.SearchMovie(context.Background(), 999999)
	if err != nil {
		t.Fatalf("a no-match must not be an error, got: %v", err)
	}
	if movie != nil {
		t.Fatalf("expected nil for an unknown id, got %+v", movie)
	}
}

// A rejected credential must surface as a real failure whose text tells an operator what
// to fix — this is the live production failure mode today.
func TestSimklClient_FixtureRejectsInvalidClientID(t *testing.T) {
	c := newFixtureSimklClient(t, "invalid")

	_, err := c.SearchMovie(context.Background(), 550)
	if err == nil {
		t.Fatal("expected an authentication failure, got nil")
	}
	if !strings.Contains(err.Error(), "client_id_failed") {
		t.Fatalf("error must name client_id_failed so it is actionable, got: %v", err)
	}
}
