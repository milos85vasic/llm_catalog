package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"llm-catalog/internal/config"
)

// FanartClient implements the Fanart.tv API client.
type FanartClient struct {
	cfg         config.FanartTV
	client      *http.Client
	rateLimiter *rateLimiter
}

// FanartResponse represents the Fanart.tv API response.
type FanartResponse struct {
	Name          string               `json:"name"`
	TheMovieDBID  int                  `json:"themoviedb_id"`
	ImdbID        string               `json:"imdb_id"`
	HDMovieLogo   []FanartImage        `json:"hdmovielogo"`
	MoviePoster   []FanartImage        `json:"movieposter"`
	MovieArt      []FanartImage        `json:"movieart"`
	MovieBackground []FanartImage      `json:"moviebackground"`
	MovieBanner   []FanartImage        `json:"moviebanner"`
	MovieDisc     []FanartImage        `json:"moviedisc"`
	MovieThumb    []FanartImage        `json:"moviethumb"`
}

type FanartImage struct {
	ID          string  `json:"id"`
	URL         string  `json:"url"`
	Lang        string  `json:"lang"`
	Likes       int     `json:"likes"`
	Season      string  `json:"season"`
	Thumbnail   string  `json:"thumbnail"`
	Height      int     `json:"height"`
	Width       int     `json:"width"`
	DiscType    string  `json:"disc_type"`
	Disc        string  `json:"disc"`
	Rating      float64 `json:"rating"`
}

// NewFanartClient creates a new Fanart.tv client.
func NewFanartClient(cfg config.FanartTV) *FanartClient {
	return &FanartClient{
		cfg:         cfg,
		client:      &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second},
		rateLimiter: newRateLimiter(float64(cfg.RateLimitPerSecond)),
	}
}

// GetMovieArt gets all artwork for a movie by TMDB ID.
func (f *FanartClient) GetMovieArt(ctx context.Context, tmdbID int) (*FanartResponse, error) {
	f.rateLimiter.wait()

	endpoint := fmt.Sprintf("%s/movies/%d", f.cfg.BaseURL, tmdbID)

	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("api-key", f.cfg.APIKey)

	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fanart request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, nil // Not found is not an error
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fanart status %d", resp.StatusCode)
	}

	var result FanartResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode fanart: %w", err)
	}

	return &result, nil
}

// GetBestLogo returns the best HD logo (English preferred, highest likes).
func (f *FanartClient) GetBestLogo(ctx context.Context, tmdbID int) (string, error) {
	art, err := f.GetMovieArt(ctx, tmdbID)
	if err != nil {
		return "", err
	}
	if art == nil {
		return "", nil
	}

	var best *FanartImage
	bestLikes := -1

	for _, img := range art.HDMovieLogo {
		if img.Lang == "en" || img.Lang == "" {
			if img.Likes > bestLikes {
				bestLikes = img.Likes
				best = &img
			}
		}
	}

	if best == nil && len(art.HDMovieLogo) > 0 {
		best = &art.HDMovieLogo[0]
	}

	if best != nil {
		return best.URL, nil
	}

	return "", nil
}

// GetBestClearart returns the best clearart (character art).
func (f *FanartClient) GetBestClearart(ctx context.Context, tmdbID int) (string, error) {
	art, err := f.GetMovieArt(ctx, tmdbID)
	if err != nil {
		return "", err
	}
	if art == nil {
		return "", nil
	}

	var best *FanartImage
	bestLikes := -1

	for _, img := range art.MovieArt {
		if img.Lang == "en" || img.Lang == "" {
			if img.Likes > bestLikes {
				bestLikes = img.Likes
				best = &img
			}
		}
	}

	if best == nil && len(art.MovieArt) > 0 {
		best = &art.MovieArt[0]
	}

	if best != nil {
		return best.URL, nil
	}

	return "", nil
}

// GetBestDiscart returns the best disc art.
func (f *FanartClient) GetBestDiscart(ctx context.Context, tmdbID int) (string, error) {
	art, err := f.GetMovieArt(ctx, tmdbID)
	if err != nil {
		return "", err
	}
	if art == nil {
		return "", nil
	}

	var best *FanartImage
	bestLikes := -1

	for _, img := range art.MovieDisc {
		if img.Likes > bestLikes {
			bestLikes = img.Likes
			best = &img
		}
	}

	if best == nil && len(art.MovieDisc) > 0 {
		best = &art.MovieDisc[0]
	}

	if best != nil {
		return best.URL, nil
	}

	return "", nil
}