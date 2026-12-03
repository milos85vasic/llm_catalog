package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llm-catalog/internal/config"
)

// ============================================================================
// OMDB Client Tests
// ============================================================================

func TestNewOMDBClient(t *testing.T) {
	cfg := config.OMDB{
		APIKeys:            []string{"key1", "key2"},
		APIKey:             "single_key",
		BaseURL:            "https://www.omdbapi.com/",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 1,
	}

	client := NewOMDBClient(cfg)
	if client == nil {
		t.Fatal("NewOMDBClient returned nil")
	}
	if len(client.apiKeys) != 2 {
		t.Errorf("expected 2 API keys, got %d", len(client.apiKeys))
	}
	if client.baseURL != "https://www.omdbapi.com/" {
		t.Errorf("expected baseURL 'https://www.omdbapi.com/', got %q", client.baseURL)
	}
}

func TestOMDBClient_NewOMDBClient_SingleKey(t *testing.T) {
	cfg := config.OMDB{
		APIKey:             "single_key",
		BaseURL:            "https://www.omdbapi.com/",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 1,
	}

	client := NewOMDBClient(cfg)
	if client == nil {
		t.Fatal("NewOMDBClient returned nil")
	}
	if len(client.apiKeys) != 1 {
		t.Errorf("expected 1 API key, got %d", len(client.apiKeys))
	}
	if client.apiKeys[0] != "single_key" {
		t.Errorf("expected API key 'single_key', got %q", client.apiKeys[0])
	}
}

func TestOMDBClient_SearchMovieByTitle_Success(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("apikey") != "test_key" {
			t.Errorf("unexpected apikey: %s", r.URL.Query().Get("apikey"))
		}
		if r.URL.Query().Get("t") != "The Gate" {
			t.Errorf("unexpected title: %s", r.URL.Query().Get("t"))
		}
		if r.URL.Query().Get("y") != "1987" {
			t.Errorf("unexpected year: %s", r.URL.Query().Get("y"))
		}

		resp := map[string]interface{}{
			"Title":    "The Gate",
			"Year":     "1987",
			"Rated":    "R",
			"Released": "08 May 1987",
			"Runtime":  "85 min",
			"Genre":    "Horror, Sci-Fi",
			"Director": "Tibor Takács",
			"Writer":   "Michael Nankin",
			"Actors":   "Stephen Dorff, Christa Denton",
			"Plot":     "A young boy accidentally unleashes a horde of demons from a hole in his backyard.",
			"Language": "English",
			"Country":  "USA",
			"Awards":   "N/A",
			"Poster":   "https://m.media-amazon.com/images/M/poster.jpg",
			"Ratings": []map[string]string{
				{"Source": "Internet Movie Database", "Value": "5.8/10"},
				{"Source": "Rotten Tomatoes", "Value": "47%"},
				{"Source": "Metacritic", "Value": "54/100"},
			},
			"Metascore":  "54",
			"imdbRating": "5.8",
			"imdbVotes":  "14231",
			"imdbID":     "tt0093103",
			"Type":       "movie",
			"DVD":        "21 Sep 1999",
			"BoxOffice":  "N/A",
			"Production": "Feature Films for Families",
			"Website":    "N/A",
			"Response":   "True",
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := config.OMDB{
		APIKeys:            []string{"test_key"},
		BaseURL:            server.URL,
		TimeoutSeconds:     15,
		RateLimitPerSecond: 1,
	}
	client := NewOMDBClient(cfg)

	ctx := context.Background()
	result, err := client.SearchByTitle(ctx, "The Gate", "1987")
	if err != nil {
		t.Fatalf("SearchByTitle returned error: %v", err)
	}
	if result == nil {
		t.Fatal("SearchByTitle returned nil result")
	}
	if result.Title != "The Gate" {
		t.Errorf("expected title 'The Gate', got %q", result.Title)
	}
	if result.Year != "1987" {
		t.Errorf("expected year '1987', got %q", result.Year)
	}
	if result.ImdbID != "tt0093103" {
		t.Errorf("expected IMDB ID 'tt0093103', got %q", result.ImdbID)
	}
	if result.Actors != "Stephen Dorff, Christa Denton" {
		t.Errorf("expected actors 'Stephen Dorff, Christa Denton', got %q", result.Actors)
	}
	if len(result.Ratings) != 3 {
		t.Errorf("expected 3 ratings, got %d", len(result.Ratings))
	}
	if result.Ratings[0].Source != "Internet Movie Database" {
		t.Errorf("expected source 'Internet Movie Database', got %q", result.Ratings[0].Source)
	}
	if result.Ratings[1].Source != "Rotten Tomatoes" {
		t.Errorf("expected source 'Rotten Tomatoes', got %q", result.Ratings[1].Source)
	}
	if result.Ratings[1].Value != "47%" {
		t.Errorf("expected value '47%%', got %q", result.Ratings[1].Value)
	}
	if result.Response != "True" {
		t.Errorf("expected response 'True', got %q", result.Response)
	}
}

func TestOMDBClient_SearchMovie_NotFound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]interface{}{
			"Response": "False",
			"Error":    "Movie not found!",
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := config.OMDB{
		APIKeys:            []string{"test_key"},
		BaseURL:            server.URL,
		TimeoutSeconds:     15,
		RateLimitPerSecond: 1,
	}
	client := NewOMDBClient(cfg)

	ctx := context.Background()
	_, err := client.SearchByTitle(ctx, "Nonexistent Movie", "1999")
	if err == nil {
		t.Fatal("expected error for non-existent movie")
	}
	// The message must still name the cause, and the error must be classified as
	// a not-found answer so caller-side health tracking does not treat an ordinary
	// miss as a provider outage.
	if !strings.Contains(err.Error(), "Movie not found!") {
		t.Errorf("expected the error to mention 'Movie not found!', got %q", err.Error())
	}
	if !isNotFound(err) {
		t.Errorf("a 'Movie not found!' answer must be classified as not-found, got: %v", err)
	}
}

func TestOMDBClient_SearchByIMDBID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("i") != "tt0093103" {
			t.Errorf("unexpected imdbID: %s", r.URL.Query().Get("i"))
		}

		resp := map[string]interface{}{
			"Title":    "The Gate",
			"Year":     "1987",
			"Rated":    "R",
			"Released": "08 May 1987",
			"Runtime":  "85 min",
			"Genre":    "Horror, Sci-Fi",
			"Director": "Tibor Takács",
			"Writer":   "Michael Nankin",
			"Actors":   "Stephen Dorff, Christa Denton",
			"Plot":     "A young boy accidentally unleashes a horde of demons from a hole in his backyard.",
			"Language": "English",
			"Country":  "USA",
			"Awards":   "N/A",
			"Poster":   "https://m.media-amazon.com/images/M/poster.jpg",
			"Ratings": []map[string]string{
				{"Source": "Internet Movie Database", "Value": "5.8/10"},
				{"Source": "Rotten Tomatoes", "Value": "47%"},
				{"Source": "Metacritic", "Value": "54/100"},
			},
			"Metascore":  "54",
			"imdbRating": "5.8",
			"imdbVotes":  "14231",
			"imdbID":     "tt0093103",
			"Type":       "movie",
			"DVD":        "21 Sep 1999",
			"BoxOffice":  "N/A",
			"Production": "Feature Films for Families",
			"Website":    "N/A",
			"Response":   "True",
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := config.OMDB{
		APIKeys:            []string{"test_key"},
		BaseURL:            server.URL,
		TimeoutSeconds:     15,
		RateLimitPerSecond: 1,
	}
	client := NewOMDBClient(cfg)

	ctx := context.Background()
	result, err := client.SearchByIMDBID(ctx, "tt0093103")
	if err != nil {
		t.Fatalf("SearchByIMDBID returned error: %v", err)
	}
	if result == nil {
		t.Fatal("SearchByIMDBID returned nil result")
	}
	if result.Title != "The Gate" {
		t.Errorf("expected title 'The Gate', got %q", result.Title)
	}
	if result.ImdbID != "tt0093103" {
		t.Errorf("expected IMDB ID 'tt0093103', got %q", result.ImdbID)
	}
}

func TestOMDBResponse_ToMovie(t *testing.T) {
	omdbResp := &OMDBResponse{
		Title:    "The Gate",
		Year:     "1987",
		Rated:    "R",
		Released: "08 May 1987",
		Runtime:  "85 min",
		Genre:    "Horror, Sci-Fi",
		Director: "Tibor Takács",
		Writer:   "Michael Nankin",
		Actors:   "Stephen Dorff, Christa Denton",
		Plot:     "A young boy accidentally unleashes a horde of demons from a hole in his backyard.",
		Language: "English",
		Country:  "USA",
		Awards:   "N/A",
		Poster:   "https://m.media-amazon.com/images/M/poster.jpg",
		Ratings: []OMDBRating{
			{Source: "Internet Movie Database", Value: "5.8/10"},
			{Source: "Rotten Tomatoes", Value: "47%"},
			{Source: "Metacritic", Value: "54/100"},
		},
		Metascore:  "54",
		ImdbRating: "5.8",
		ImdbVotes:  "14231",
		ImdbID:     "tt0093103",
		Type:       "movie",
		DVD:        "21 Sep 1999",
		BoxOffice:  "N/A",
		Production: "Feature Films for Families",
		Website:    "http://www.thegatemovie.com",
		Response:   "True",
		Error:      "",
	}

	m := omdbResp.ToMovie()
	if m == nil {
		t.Fatal("ToMovie returned nil")
	}
	if m.CanonicalTitle != "The Gate" {
		t.Errorf("expected canonical title 'The Gate', got %q", m.CanonicalTitle)
	}
	if m.IMDBID != "tt0093103" {
		t.Errorf("expected IMDB ID 'tt0093103', got %q", m.IMDBID)
	}
	if m.Plot != "A young boy accidentally unleashes a horde of demons from a hole in his backyard." {
		t.Errorf("expected plot 'A young boy accidentally unleashes a horde of demons from a hole in his backyard.', got %q", m.Plot)
	}
	if m.Actors != "Stephen Dorff, Christa Denton" {
		t.Errorf("expected actors 'Stephen Dorff, Christa Denton', got %q", m.Actors)
	}
	if m.Language != "English" {
		t.Errorf("expected language 'English', got %q", m.Language)
	}
	if m.Year != 1987 {
		t.Errorf("expected year 1987, got %d", m.Year)
	}
	if m.Runtime != 85 {
		t.Errorf("expected runtime 85, got %d", m.Runtime)
	}
	if m.ScoreIMDB != 5.8 {
		t.Errorf("expected IMDB score 5.8, got %f", m.ScoreIMDB)
	}
	if m.ScoreRottenTomatoes != 47 {
		t.Errorf("expected Rotten Tomatoes score 47, got %d", m.ScoreRottenTomatoes)
	}
	if m.ScoreMetacritic != 54 {
		t.Errorf("expected Metacritic score 54, got %d", m.ScoreMetacritic)
	}
	if len(m.Genres) != 2 {
		t.Errorf("expected 2 genres, got %d", len(m.Genres))
	}
	if m.Genres[0] != "Horror" {
		t.Errorf("expected genre 'Horror', got %q", m.Genres[0])
	}
	if m.Genres[1] != "Sci-Fi" {
		t.Errorf("expected genre 'Sci-Fi', got %q", m.Genres[1])
	}
	if m.Certifications["US"] != "R" {
		t.Errorf("expected certification 'R' for US, got %q", m.Certifications["US"])
	}
}

func TestOMDBResponse_ToMovie_NotFound(t *testing.T) {
	omdbResp := &OMDBResponse{
		Response: "False",
		Error:    "Movie not found!",
	}

	m := omdbResp.ToMovie()
	if m == nil {
		t.Fatal("ToMovie returned nil")
	}
	if m.CanonicalTitle != "" {
		t.Errorf("expected empty canonical title, got %q", m.CanonicalTitle)
	}
	if m.IMDBID != "" {
		t.Errorf("expected empty IMDB ID, got %q", m.IMDBID)
	}
	if m.Plot != "" {
		t.Errorf("expected empty plot, got %q", m.Plot)
	}
}
