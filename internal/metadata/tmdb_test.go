package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"llm-catalog/internal/config"
)

// ============================================================================
// TMDB Client Tests
// ============================================================================

func TestTMDBClient_NewTMDBClient(t *testing.T) {
	cfg := config.TMDB{
		APIKey:             "test_api_key",
		APIReadAccessToken: "test_read_access_token",
		BaseURL:            "https://api.themoviedb.org/3",
		ImageBaseURL:       "https://image.tmdb.org/t/p",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 4,
	}

	client := NewTMDBClient(cfg)
	if client == nil {
		t.Fatal("NewTMDBClient returned nil")
	}
	if client.cfg.APIKey != "test_api_key" {
		t.Errorf("expected APIKey 'test_api_key', got %q", client.cfg.APIKey)
	}
	if client.cfg.APIReadAccessToken != "test_read_access_token" {
		t.Errorf("expected APIReadAccessToken 'test_read_access_token', got %q", client.cfg.APIReadAccessToken)
	}
	if client.cfg.BaseURL != "https://api.themoviedb.org/3" {
		t.Errorf("expected BaseURL 'https://api.themoviedb.org/3', got %q", client.cfg.BaseURL)
	}
	if client.cfg.ImageBaseURL != "https://image.tmdb.org/t/p" {
		t.Errorf("expected ImageBaseURL 'https://image.tmdb.org/t/p', got %q", client.cfg.ImageBaseURL)
	}
	if client.cfg.TimeoutSeconds != 15 {
		t.Errorf("expected TimeoutSeconds 15, got %d", client.cfg.TimeoutSeconds)
	}
	if client.cfg.RateLimitPerSecond != 4 {
		t.Errorf("expected RateLimitPerSecond 4, got %d", client.cfg.RateLimitPerSecond)
	}
	if !client.useBearer {
		t.Error("expected useBearer to be true when APIReadAccessToken is set")
	}
}

func TestTMDBClient_SearchMovie_Success(t *testing.T) {
	var handler http.HandlerFunc = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search/movie" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("query") != "The Gate" {
			t.Errorf("unexpected query: %s", r.URL.Query().Get("query"))
		}
		if r.URL.Query().Get("year") != "1987" {
			t.Errorf("unexpected year: %s", r.URL.Query().Get("year"))
		}

		resp := map[string]interface{}{
			"page":         1,
			"total_pages":  1,
			"total_results": 1,
			"results": []map[string]interface{}{
				{
					"id":                6917,
					"title":             "The Gate",
					"original_title":    "The Gate",
					"release_date":      "1987-05-08",
					"overview":          "A young boy accidentally unleashes a horde of demons from a hole in his backyard.",
					"poster_path":       "/ik7AfGWpwKnjaQeth3LZqrqzvfB.jpg",
					"backdrop_path":     "/someBackdrop.jpg",
					"vote_average":      5.8,
					"vote_count":        452,
					"original_language": "en",
					"adult":             false,
					"popularity":        12.345,
					"video":             false,
				},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}
	server := httptest.NewServer(handler)
	defer server.Close()

	cfg := config.TMDB{
		APIKey:             "test_key",
		APIReadAccessToken: "test_token",
		BaseURL:            server.URL,
		ImageBaseURL:       "https://image.tmdb.org/t/p",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 4,
	}
	client := NewTMDBClient(cfg)

	ctx := context.Background()
	result, err := client.SearchMovie(ctx, "The Gate", "1987")
	if err != nil {
		t.Fatalf("SearchMovie returned error: %v", err)
	}
	if result == nil {
		t.Fatal("SearchMovie returned nil result")
	}
	if len(result.Results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(result.Results))
	}
	if result.Results[0].ID != 6917 {
		t.Errorf("expected ID 6917, got %d", result.Results[0].ID)
	}
	if result.Results[0].Title != "The Gate" {
		t.Errorf("expected title 'The Gate', got %q", result.Results[0].Title)
	}
	if result.Results[0].ReleaseDate != "1987-05-08" {
		t.Errorf("expected release_date '1987-05-08', got %q", result.Results[0].ReleaseDate)
	}
	if result.Results[0].VoteAverage != 5.8 {
		t.Errorf("expected vote_average 5.8, got %f", result.Results[0].VoteAverage)
	}
}

func TestTMDBClient_SearchMovie_NoResults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]interface{}{
			"page":         1,
			"total_pages":  0,
			"total_results": 0,
			"results":      []map[string]interface{}{},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := config.TMDB{
		APIKey:             "test_key",
		APIReadAccessToken: "test_token",
		BaseURL:            server.URL,
		ImageBaseURL:       "https://image.tmdb.org/t/p",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 4,
	}
	client := NewTMDBClient(cfg)

	ctx := context.Background()
	result, err := client.SearchMovie(ctx, "Nonexistent Movie", "1999")
	if err != nil {
		t.Fatalf("SearchMovie returned error: %v", err)
	}
	if result == nil {
		t.Fatal("SearchMovie returned nil result")
	}
	if len(result.Results) != 0 {
		t.Fatalf("expected 0 results, got %d", len(result.Results))
	}
}

func TestTMDBClient_GetMovieDetails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/movie/6917" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		resp := map[string]interface{}{
			"id":                6917,
			"title":             "The Gate",
			"original_title":    "The Gate",
			"release_date":      "1987-05-08",
			"overview":          "A young boy accidentally unleashes a horde of demons from a hole in his backyard.",
			"poster_path":       "/ik7AfGWpwKnjaQeth3LZqrqzvfB.jpg",
			"backdrop_path":     "/someBackdrop.jpg",
			"vote_average":      5.8,
			"vote_count":        452,
			"original_language": "en",
			"runtime":           85,
			"imdb_id":           "tt0093103",
			"genres": []map[string]interface{}{
				{"id": 27, "name": "Horror"},
				{"id": 878, "name": "Science Fiction"},
			},
			"production_countries": []map[string]interface{}{
				{"iso_3166_1": "US", "name": "United States of America"},
			},
			"spoken_languages": []map[string]interface{}{
				{"iso_639_1": "en", "name": "English", "english_name": "English"},
			},
			"status":               "Released",
			"tagline":              "He opened the gate to hell.",
			"budget":               3000000,
			"revenue":              12543234,
			"homepage":             "http://www.thegatemovie.com",
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := config.TMDB{
		APIKey:             "test_key",
		APIReadAccessToken: "test_token",
		BaseURL:            server.URL,
		ImageBaseURL:       "https://image.tmdb.org/t/p",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 4,
	}
	client := NewTMDBClient(cfg)

	ctx := context.Background()
	details, err := client.GetMovieDetails(ctx, 6917)
	if err != nil {
		t.Fatalf("GetMovieDetails returned error: %v", err)
	}
	if details == nil {
		t.Fatal("GetMovieDetails returned nil")
	}
	if details.ID != 6917 {
		t.Errorf("expected ID 6917, got %d", details.ID)
	}
	if details.Title != "The Gate" {
		t.Errorf("expected title 'The Gate', got %q", details.Title)
	}
	if details.OriginalTitle != "The Gate" {
		t.Errorf("expected original title 'The Gate', got %q", details.OriginalTitle)
	}
	if details.ReleaseDate != "1987-05-08" {
		t.Errorf("expected release_date '1987-05-08', got %q", details.ReleaseDate)
	}
	if details.Runtime != 85 {
		t.Errorf("expected runtime 85, got %d", details.Runtime)
	}
	if details.IMDBID != "tt0093103" {
		t.Errorf("expected IMDB ID 'tt0093103', got %q", details.IMDBID)
	}
	if len(details.Genres) != 2 {
		t.Errorf("expected 2 genres, got %d", len(details.Genres))
	}
	if details.Genres[0].Name != "Horror" {
		t.Errorf("expected genre 'Horror', got %q", details.Genres[0].Name)
	}
	if details.Genres[1].Name != "Science Fiction" {
		t.Errorf("expected genre 'Science Fiction', got %q", details.Genres[1].Name)
	}
	if len(details.ProductionCountries) != 1 || details.ProductionCountries[0].ISO3166_1 != "US" {
		t.Errorf("expected origin country ['US'], got %v", details.ProductionCountries)
	}
	if details.Tagline != "He opened the gate to hell." {
		t.Errorf("expected tagline 'He opened the gate to hell.', got %q", details.Tagline)
	}
}

func TestTMDBClient_GetCredits(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/movie/6917/credits" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		resp := map[string]interface{}{
			"id": 6917,
			"cast": []map[string]interface{}{
				{"name": "Stephen Dorff", "character": "Terry Glen", "order": 0, "profile_path": "/somePath.jpg"},
				{"name": "Christa Denton", "character": "Alana Glen", "order": 1, "profile_path": "/anotherPath.jpg"},
			},
			"crew": []map[string]interface{}{
				{"name": "Tibor Takács", "department": "Directing", "job": "Director", "profile_path": "/director.jpg"},
				{"name": "Michael Nankin", "department": "Writing", "job": "Writer", "profile_path": "/writer.jpg"},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := config.TMDB{
		APIKey:             "test_key",
		APIReadAccessToken: "test_token",
		BaseURL:            server.URL,
		ImageBaseURL:       "https://image.tmdb.org/t/p",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 4,
	}
	client := NewTMDBClient(cfg)

	ctx := context.Background()
	credits, err := client.GetCredits(ctx, 6917)
	if err != nil {
		t.Fatalf("GetCredits returned error: %v", err)
	}
	if credits == nil {
		t.Fatal("GetCredits returned nil")
	}
	if len(credits.Cast) != 2 {
		t.Errorf("expected 2 cast members, got %d", len(credits.Cast))
	}
	if credits.Cast[0].Name != "Stephen Dorff" {
		t.Errorf("expected cast name 'Stephen Dorff', got %q", credits.Cast[0].Name)
	}
	if credits.Cast[0].Character != "Terry Glen" {
		t.Errorf("expected character 'Terry Glen', got %q", credits.Cast[0].Character)
	}
	if credits.Cast[0].Order != 0 {
		t.Errorf("expected order 0, got %d", credits.Cast[0].Order)
	}
	if len(credits.Crew) != 2 {
		t.Errorf("expected 2 crew members, got %d", len(credits.Crew))
	}
	if credits.Crew[0].Name != "Tibor Takács" {
		t.Errorf("expected crew name 'Tibor Takács', got %q", credits.Crew[0].Name)
	}
	if credits.Crew[0].Department != "Directing" {
		t.Errorf("expected department 'Directing', got %q", credits.Crew[0].Department)
	}
	if credits.Crew[0].Job != "Director" {
		t.Errorf("expected job 'Director', got %q", credits.Crew[0].Job)
	}
}

func TestTMDBClient_GetImages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/movie/6917/images" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		resp := map[string]interface{}{
			"id": 6917,
			"posters": []map[string]interface{}{
				{"file_path": "/poster1.jpg", "vote_average": 7.5, "vote_count": 100, "iso_639_1": "en"},
				{"file_path": "/poster2.jpg", "vote_average": 6.5, "vote_count": 50, "iso_639_1": "en"},
				{"file_path": "/poster3.jpg", "vote_average": 4.0, "vote_count": 20, "iso_639_1": "fr"},
			},
			"backdrops": []map[string]interface{}{
				{"file_path": "/backdrop1.jpg", "vote_average": 8.0, "vote_count": 200, "iso_639_1": "en"},
				{"file_path": "/backdrop2.jpg", "vote_average": 7.0, "vote_count": 100, "iso_639_1": "en"},
			},
			"logos": []map[string]interface{}{
				{"file_path": "/logo1.png", "vote_average": 9.0, "vote_count": 300, "iso_639_1": "en"},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := config.TMDB{
		APIKey:             "test_key",
		APIReadAccessToken: "test_token",
		BaseURL:            server.URL,
		ImageBaseURL:       "https://image.tmdb.org/t/p",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 4,
	}
	client := NewTMDBClient(cfg)

	ctx := context.Background()
	images, err := client.GetImages(ctx, 6917)
	if err != nil {
		t.Fatalf("GetImages returned error: %v", err)
	}
	if images == nil {
		t.Fatal("GetImages returned nil")
	}
	if len(images.Posters) != 3 {
		t.Errorf("expected 3 posters, got %d", len(images.Posters))
	}
	if images.Posters[0].FilePath != "/poster1.jpg" {
		t.Errorf("expected poster '/poster1.jpg', got %q", images.Posters[0].FilePath)
	}
	if images.Posters[0].VoteAverage != 7.5 {
		t.Errorf("expected vote_average 7.5, got %f", images.Posters[0].VoteAverage)
	}
	if len(images.Backdrops) != 2 {
		t.Errorf("expected 2 backdrops, got %d", len(images.Backdrops))
	}
	if len(images.Logos) != 1 {
		t.Errorf("expected 1 logo, got %d", len(images.Logos))
	}
}

func TestTMDBClient_GetBestPosterURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]interface{}{
			"id": 6917,
			"posters": []map[string]interface{}{
				{"file_path": "/poster_low.jpg", "vote_average": 5.0, "vote_count": 10, "iso_639_1": "en"},
				{"file_path": "/poster_high.jpg", "vote_average": 8.0, "vote_count": 200, "iso_639_1": "en"},
				{"file_path": "/poster_med.jpg", "vote_average": 6.0, "vote_count": 50, "iso_639_1": "en"},
			},
			"backdrops": []map[string]interface{}{},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := config.TMDB{
		APIKey:             "test_key",
		APIReadAccessToken: "test_token",
		BaseURL:            server.URL,
		ImageBaseURL:       "https://image.tmdb.org/t/p",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 4,
	}
	client := NewTMDBClient(cfg)

	ctx := context.Background()
	url, err := client.GetBestPosterURL(ctx, 6917)
	if err != nil {
		t.Fatalf("GetBestPosterURL returned error: %v", err)
	}
	if url == "" {
		t.Fatal("GetBestPosterURL returned empty URL")
	}
	expectedURL := "https://image.tmdb.org/t/p/original/poster_high.jpg"
	if url != expectedURL {
		t.Errorf("expected URL %q, got %q", expectedURL, url)
	}
}

func TestTMDBClient_GetBestPosterURL_NoPosters(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]interface{}{
			"id":      6917,
			"posters": []map[string]interface{}{},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := config.TMDB{
		APIKey:             "test_key",
		APIReadAccessToken: "test_token",
		BaseURL:            server.URL,
		ImageBaseURL:       "https://image.tmdb.org/t/p",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 4,
	}
	client := NewTMDBClient(cfg)

	ctx := context.Background()
	url, err := client.GetBestPosterURL(ctx, 6917)
	if err != nil {
		t.Fatalf("GetBestPosterURL returned error: %v", err)
	}
	if url != "" {
		t.Errorf("expected empty URL, got %q", url)
	}
}

func TestTMDBClient_SetAuth_Bearer(t *testing.T) {
	cfg := config.TMDB{
		APIKey:             "api_key",
		APIReadAccessToken: "bearer_token",
		BaseURL:            "https://api.themoviedb.org/3",
		ImageBaseURL:       "https://image.tmdb.org/t/p",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 4,
	}
	client := NewTMDBClient(cfg)

	req, _ := http.NewRequest("GET", "https://api.themoviedb.org/3/test", nil)
	client.setAuth(req)

	authHeader := req.Header.Get("Authorization")
	if authHeader != "Bearer bearer_token" {
		t.Errorf("expected Authorization 'Bearer bearer_token', got %q", authHeader)
	}
}

func TestTMDBClient_SetAuth_APIKey(t *testing.T) {
	cfg := config.TMDB{
		APIKey:             "api_key",
		APIReadAccessToken: "",
		BaseURL:            "https://api.themoviedb.org/3",
		ImageBaseURL:       "https://image.tmdb.org/t/p",
		TimeoutSeconds:     15,
		RateLimitPerSecond: 4,
	}
	client := NewTMDBClient(cfg)

	req, _ := http.NewRequest("GET", "https://api.themoviedb.org/3/test", nil)
	client.setAuth(req)

	query := req.URL.Query()
	if query.Get("api_key") != "api_key" {
		t.Errorf("expected api_key 'api_key', got %q", query.Get("api_key"))
	}
}

func TestEnricher_tmdbDetailsToMovie(t *testing.T) {
	e := &Enricher{}
	details := &TMDBDetails{
		TMDBMovie: TMDBMovie{
			ID:               6917,
			Title:            "The Gate",
			OriginalTitle:    "The Gate",
			ReleaseDate:      "1987-05-08",
			Overview:         "A young boy accidentally unleashes a horde of demons.",
			PosterPath:       "/poster.jpg",
			BackdropPath:     "/backdrop.jpg",
			VoteAverage:      5.8,
			VoteCount:        452,
			OriginalLanguage: "en",
		},
		IMDBID:   "tt0093103",
		Runtime:  85,
		Tagline:  "He opened the gate to hell.",
		Genres: []TMDBGenre{
			{ID: 27, Name: "Horror"},
			{ID: 878, Name: "Science Fiction"},
		},
		ProductionCountries: []TMDBCountry{
			{ISO3166_1: "US", Name: "United States of America"},
		},
		ReleaseDates: TMDBReleaseDatesResponse{
			Results: []TMDBReleaseDateResult{
				{
					ISO3166_1: "US",
					ReleaseDates: []TMDBReleaseDate{
						{Certification: "R", ReleaseDate: "1987-05-08", Type: 1},
					},
				},
			},
		},
	}

	m := e.tmdbDetailsToMovie(details)
	if m == nil {
		t.Fatal("tmdbDetailsToMovie returned nil")
	}
	if m.TMDBID != 6917 {
		t.Errorf("expected TMDBID 6917, got %d", m.TMDBID)
	}
	if m.IMDBID != "tt0093103" {
		t.Errorf("expected IMDB ID 'tt0093103', got %q", m.IMDBID)
	}
	if m.CanonicalTitle != "The Gate" {
		t.Errorf("expected title 'The Gate', got %q", m.CanonicalTitle)
	}
	if m.OriginalTitle != "The Gate" {
		t.Errorf("expected original title 'The Gate', got %q", m.OriginalTitle)
	}
	if m.Plot != "A young boy accidentally unleashes a horde of demons." {
		t.Errorf("expected plot 'A young boy accidentally unleashes a horde of demons.', got %q", m.Plot)
	}
	if m.Tagline != "He opened the gate to hell." {
		t.Errorf("expected tagline 'He opened the gate to hell.', got %q", m.Tagline)
	}
	if m.Language != "en" {
		t.Errorf("expected language 'en', got %q", m.Language)
	}
	if m.ReleaseDate != "1987-05-08" {
		t.Errorf("expected release date '1987-05-08', got %q", m.ReleaseDate)
	}
	if m.Runtime != 85 {
		t.Errorf("expected runtime 85, got %d", m.Runtime)
	}
	if m.ScoreTMDb != 5.8 {
		t.Errorf("expected score 5.8, got %f", m.ScoreTMDb)
	}
	if m.PosterPath != "/poster.jpg" {
		t.Errorf("expected poster path '/poster.jpg', got %q", m.PosterPath)
	}
	if m.BackdropPath != "/backdrop.jpg" {
		t.Errorf("expected backdrop path '/backdrop.jpg', got %q", m.BackdropPath)
	}
	if len(m.Genres) != 2 {
		t.Errorf("expected 2 genres, got %d", len(m.Genres))
	}
	if m.Genres[0] != "Horror" {
		t.Errorf("expected genre 'Horror', got %q", m.Genres[0])
	}
	if len(m.OriginCountry) != 1 || m.OriginCountry[0] != "US" {
		t.Errorf("expected origin country ['US'], got %v", m.OriginCountry)
	}
	if m.Certifications["US"] != "R" {
		t.Errorf("expected certification 'R' for US, got %q", m.Certifications["US"])
	}
	if len(m.Cast) != 0 {
		t.Errorf("expected empty cast, got %d", len(m.Cast))
	}
	if len(m.Crew) != 0 {
		t.Errorf("expected empty crew, got %d", len(m.Crew))
	}
}
