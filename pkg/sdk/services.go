package sdk

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Movies exposes the movie-related endpoints.
func (c *Client) Movies() *MoviesService { return &MoviesService{client: c} }

// MoviesService groups the movie endpoints.
type MoviesService struct{ client *Client }

// ListOptions filters a movie listing.
type ListOptions struct {
	Limit  int
	Offset int
}

// List returns one page of the catalogue, ordered by title.
func (m *MoviesService) List(ctx context.Context, opts ListOptions) (*MovieList, error) {
	q := url.Values{}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Offset > 0 {
		q.Set("offset", strconv.Itoa(opts.Offset))
	}
	var out MovieList
	if err := m.client.do(ctx, http.MethodGet, "/api/v1/movies", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Get returns one movie with its versions. A missing id surfaces as a 404 *APIError;
// use IsNotFound to test for it.
func (m *MoviesService) Get(ctx context.Context, id int64) (*MovieDetail, error) {
	var out MovieDetail
	path := fmt.Sprintf("/api/v1/movies/%d", id)
	if err := m.client.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Versions returns every physical copy of a movie.
func (m *MoviesService) Versions(ctx context.Context, id int64) (*VersionList, error) {
	var out VersionList
	path := fmt.Sprintf("/api/v1/movies/%d/versions", id)
	if err := m.client.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Reprocess asks the service to re-enrich one movie.
//
// It is a mutation: the service returns 404 for an unknown id and 202/200 on acceptance.
func (m *MoviesService) Reprocess(ctx context.Context, id int64) error {
	path := fmt.Sprintf("/api/v1/movies/%d/reprocess", id)
	return m.client.do(ctx, http.MethodPost, path, nil, nil, nil)
}

// Search finds movies by title substring.
//
// The service rejects an empty query with 400, so that is checked here rather than
// sending a request that is guaranteed to fail.
func (m *MoviesService) Search(ctx context.Context, query string, limit int) (*MovieList, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("sdk: search needs a non-empty query")
	}
	q := url.Values{}
	q.Set("q", query)
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out MovieList
	if err := m.client.do(ctx, http.MethodGet, "/api/v1/search", q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Stats returns catalogue-wide counters.
func (m *MoviesService) Stats(ctx context.Context) (*CatalogStats, error) {
	var out CatalogStats
	if err := m.client.do(ctx, http.MethodGet, "/api/v1/stats", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Versions exposes the version endpoints.
func (c *Client) Versions() *VersionsService { return &VersionsService{client: c} }

// VersionsService groups the version endpoints.
type VersionsService struct{ client *Client }

// Get returns one version.
func (v *VersionsService) Get(ctx context.Context, id int64) (*Version, error) {
	var out Version
	path := fmt.Sprintf("/api/v1/versions/%d", id)
	if err := v.client.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Streams returns the audio and video streams of a version.
func (v *VersionsService) Streams(ctx context.Context, id int64) (*StreamList, error) {
	var out StreamList
	path := fmt.Sprintf("/api/v1/versions/%d/streams", id)
	if err := v.client.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Providers exposes the provider inspection and configuration endpoints.
func (c *Client) Providers() *ProvidersService { return &ProvidersService{client: c} }

// ProvidersService groups the provider endpoints.
type ProvidersService struct{ client *Client }

// List returns every registered provider, including disabled ones.
func (p *ProvidersService) List(ctx context.Context) (*ProviderList, error) {
	var out ProviderList
	if err := p.client.do(ctx, http.MethodGet, "/api/v1/providers", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Get returns one provider.
func (p *ProvidersService) Get(ctx context.Context, id string) (*Provider, error) {
	var out Provider
	path := "/api/v1/providers/" + url.PathEscape(id)
	if err := p.client.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProviderUpdate is the patch body for a provider. Nil fields are left unchanged.
type ProviderUpdate struct {
	Enabled  *bool `json:"enabled,omitempty"`
	Priority *int  `json:"priority,omitempty"`
}

// Update changes a provider's enabled state and/or priority, and returns the result.
func (p *ProvidersService) Update(ctx context.Context, id string, update ProviderUpdate) (*Provider, error) {
	if update.Enabled == nil && update.Priority == nil {
		return nil, fmt.Errorf("sdk: provider update needs enabled or priority")
	}
	var out Provider
	path := "/api/v1/providers/" + url.PathEscape(id)
	if err := p.client.do(ctx, http.MethodPatch, path, nil, update, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Assets exposes the image endpoints.
func (c *Client) Assets() *AssetsService { return &AssetsService{client: c} }

// AssetsService builds and fetches artwork links.
type AssetsService struct{ client *Client }

// CoverURL returns the URL of a movie's cover image.
func (a *AssetsService) CoverURL(movieID int64) string {
	return fmt.Sprintf("%s/covers/%d", strings.TrimRight(a.client.BaseURL(), "/"), movieID)
}

// ArtworkURL returns the URL of a movie's artwork of the given type
// (poster, backdrop, logo, clearart, discart).
func (a *AssetsService) ArtworkURL(movieID int64, artType string) string {
	return fmt.Sprintf("%s/artwork/%d/%s", strings.TrimRight(a.client.BaseURL(), "/"),
		movieID, url.PathEscape(artType))
}

// Fetch downloads an asset. It returns the bytes and the response Content-Type, and
// refuses to buffer an unbounded body.
//
// maxAssetBytes bounds the download: covering art is hundreds of kilobytes, so a response
// claiming to be gigabytes is a fault, not a picture.
const maxAssetBytes = 64 << 20

// Fetch downloads the image at rawURL.
func (a *AssetsService) Fetch(ctx context.Context, rawURL string) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("sdk: build asset request: %w", err)
	}
	resp, err := a.client.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("sdk: fetch asset: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, "", decodeAPIError(http.MethodGet, rawURL, resp)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAssetBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("sdk: read asset: %w", err)
	}
	if len(body) > maxAssetBytes {
		return nil, "", fmt.Errorf("sdk: asset exceeds %d bytes", maxAssetBytes)
	}
	return body, resp.Header.Get("Content-Type"), nil
}
