package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"llm-catalog/internal/config"
)

// SimklClient implements the Simkl API client for movie metadata.
type SimklClient struct {
	clientID   string
	clientSecret string
	client    *http.Client
	baseURL   string
	rateLimiter *rateLimiter
}

// SimklMovie represents a movie from Simkl API.
type SimklMovie struct {
	Title         string   `json:"title"`
	Year          int      `json:"year"`
	Overview      string   `json:"overview"`
	Tagline       string   `json:"tagline"`
	Runtime       int      `json:"runtime"`
	Released      string   `json:"released"`
	Language      string   `json:"language"`
	Genres        []string `json:"genres"`
	Trailer       string   `json:"trailer"`
	Homepage      string   `json:"homepage"`
	Rating        float64  `json:"rating"`
	Votes         int      `json:"votes"`
	IDs           SimklIDs `json:"ids"`
}

type SimklIDs struct {
	Simkl  int    `json:"simkl"`
	IMDB   string `json:"imdb"`
	TMDB   int    `json:"tmdb"`
	TVDB   int    `json:"tvdb"`
	Trakt  int    `json:"trakt"`
	Slug   string `json:"slug"`
}

// NewSimklClient creates a new Simkl client.
func NewSimklClient(cfg config.Simkl) *SimklClient {
	return &SimklClient{
		clientID:    cfg.ClientID,
		clientSecret: cfg.ClientSecret,
		client:      &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		baseURL:     cfg.BaseURL,
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
	}
}

// SearchMovie searches for a movie by TMDB ID on Simkl.
func (s *SimklClient) SearchMovie(ctx context.Context, tmdbID int) (*SimklMovie, error) {
	s.rateLimiter.wait()

	params := url.Values{}
	params.Set("client-id", s.clientID)
	params.Set("extended", "full")

	endpoint := fmt.Sprintf("%s/search/movies/%d?%s", s.baseURL, tmdbID, params.Encode())

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create simkl request: %w", err)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("simkl request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("simkl status %d", resp.StatusCode)
	}

	var results []SimklMovie
	if err := json.NewDecoder(resp.Body).Decode(&results); err != nil {
		return nil, fmt.Errorf("decode simkl: %w", err)
	}

	if len(results) == 0 {
		return nil, nil
	}

	return &results[0], nil
}

// ToMovie converts Simkl response to our Movie struct.
func (m *SimklMovie) ToMovie() *Movie {
	movie := &Movie{
		CanonicalTitle: m.Title,
		OriginalTitle:  m.Title,
		Plot:           m.Overview,
		Tagline:        m.Tagline,
		Year:           m.Year,
		Runtime:        m.Runtime,
		Rating:         fmt.Sprintf("%.1f", m.Rating),
		Genres:         m.Genres,
	}

	if m.IDs.TMDB > 0 {
		movie.TMDBID = m.IDs.TMDB
	}
	if m.IDs.IMDB != "" {
		movie.IMDBID = m.IDs.IMDB
	}
	if m.Rating > 0 {
		movie.ScoreIMDB = m.Rating
	}

	return movie
}
