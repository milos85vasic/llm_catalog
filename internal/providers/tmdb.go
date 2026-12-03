package providers

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// tmdbName is the human-readable provider name reported to API clients.
const tmdbName = "The Movie Database"

// tmdbAPI is the part of *metadata.TMDBClient this adapter uses.
//
// It is an interface rather than the concrete client for two reasons: the adapter can
// then be tested without a network call (the client has no injection seam of its own),
// and a replacement client can be dropped in without editing this file.
type tmdbAPI interface {
	SearchMovie(ctx context.Context, title, year string) (*metadata.TMDBSearchResponse, error)
	GetMovieDetails(ctx context.Context, tmdbID int) (*metadata.TMDBDetails, error)
	GetImages(ctx context.Context, tmdbID int) (*metadata.TMDBImagesResponse, error)
}

// TMDBProvider exposes The Movie Database as a provider: it searches, resolves details,
// and lists artwork. TMDB is first in the default priority order because it is the only
// source here that supplies all three.
type TMDBProvider struct {
	api tmdbAPI
	// imageBaseURL turns the "/abc.jpg" paths TMDB returns into URLs. It is empty when
	// config leaves tmdb.image_base_url unset, in which case the adapter reports no URL
	// rather than a bare path that looks like one.
	imageBaseURL string
	health       healthFunc
	dormant
}

// Compile-time proof that the adapter honours every capability it will advertise.
var (
	_ provider.Searcher      = (*TMDBProvider)(nil)
	_ provider.Detailer      = (*TMDBProvider)(nil)
	_ provider.ArtworkLister = (*TMDBProvider)(nil)
)

// NewTMDBProvider wraps a TMDB client.
//
// A nil client is rejected here rather than panicking on the first scan, because a
// provider that cannot be called at all is a wiring bug that must fail at start-up.
func NewTMDBProvider(api tmdbAPI, imageBaseURL string, health healthFunc) (*TMDBProvider, error) {
	if api == nil {
		return nil, errors.New("providers: the tmdb adapter needs a TMDB client")
	}
	return &TMDBProvider{
		api:          api,
		imageBaseURL: strings.TrimRight(strings.TrimSpace(imageBaseURL), "/"),
		health:       health,
	}, nil
}

// Identity implements provider.Provider.
func (p *TMDBProvider) Identity() provider.Identity {
	return provider.Identity{ID: ProviderTMDB, Name: tmdbName, Version: "v3", Kind: provider.KindMetadata}
}

// Capabilities implements provider.Provider. These are exactly the three interfaces the
// adapter implements, because provider.Registry refuses a capability it cannot honour.
func (p *TMDBProvider) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapSearch, provider.CapDetails, provider.CapArtwork}
}

// Health implements provider.Provider.
func (p *TMDBProvider) Health(ctx context.Context) provider.Health {
	return healthFrom(ctx, p.health, p.reason)
}

// Search implements provider.Searcher.
//
// An empty result set is TMDB's correct answer for an unknown title, so it is returned
// as an empty slice and a nil error. A blank query is not sent at all: there is nothing
// to ask, and TMDB would answer with an unrelated popular-title list.
func (p *TMDBProvider) Search(ctx context.Context, q provider.Query) ([]provider.Candidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(q.Title)
	if title == "" {
		return nil, nil
	}

	year := ""
	if q.Year > 0 {
		year = strconv.Itoa(q.Year)
	}

	resp, err := p.api.SearchMovie(ctx, title, year)
	if err != nil {
		// TMDB answers 200 with an empty result set for a miss; a 404 or an explicit
		// not-found is the same answer expressed differently.
		if isNoMatch(err) || hasHTTPStatus(err, 404) {
			return nil, nil
		}
		return nil, fmt.Errorf("tmdb: search %q: %w", title, err)
	}
	if resp == nil || len(resp.Results) == 0 {
		return nil, nil
	}

	candidates := make([]provider.Candidate, 0, len(resp.Results))
	for _, movie := range resp.Results {
		candidates = append(candidates, provider.Candidate{
			ProviderID:   ProviderTMDB,
			ProviderName: tmdbName,
			Title:        movie.Title,
			Year:         yearFromText(movie.ReleaseDate),
			TMDBID:       movie.ID,
			Overview:     movie.Overview,
			PosterURL:    p.imageURL(movie.PosterPath),
			Score:        movie.VoteAverage,
		})
	}
	return candidates, nil
}

// Details implements provider.Detailer.
//
// A Ref without a TMDB id cannot be resolved by this client, so the adapter reports no
// record instead of guessing from a title. A 404 for a specific id means the id no
// longer exists upstream: an empty answer, not a provider failure.
func (p *TMDBProvider) Details(ctx context.Context, ref provider.Ref) (*provider.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ref.TMDBID <= 0 {
		return nil, nil
	}

	details, err := p.api.GetMovieDetails(ctx, ref.TMDBID)
	if err != nil {
		if isNoMatch(err) || hasHTTPStatus(err, 404) {
			return nil, nil
		}
		return nil, fmt.Errorf("tmdb: details for tmdb id %d: %w", ref.TMDBID, err)
	}
	if details == nil {
		return nil, nil
	}

	record := &provider.Record{
		Title:         details.Title,
		OriginalTitle: details.OriginalTitle,
		Year:          yearFromText(details.ReleaseDate),
		Overview:      details.Overview,
		Runtime:       details.Runtime,
		TMDBID:        details.ID,
		IMDbID:        details.IMDBID,
		PosterURL:     p.imageURL(details.PosterPath),
		BackdropURL:   p.imageURL(details.BackdropPath),
		Rating:        details.VoteAverage,
	}
	for _, genre := range details.Genres {
		if genre.Name != "" {
			record.Genres = append(record.Genres, genre.Name)
		}
	}
	return record, nil
}

// Artwork implements provider.ArtworkLister.
//
// Artwork is a separate capability from details on purpose: the images endpoint is an
// extra request that most scans do not need, so it is only paid for when a caller asks
// for images.
func (p *TMDBProvider) Artwork(ctx context.Context, ref provider.Ref) ([]provider.Artwork, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ref.TMDBID <= 0 {
		return nil, nil
	}

	images, err := p.api.GetImages(ctx, ref.TMDBID)
	if err != nil {
		if isNoMatch(err) || hasHTTPStatus(err, 404) {
			return nil, nil
		}
		return nil, fmt.Errorf("tmdb: images for tmdb id %d: %w", ref.TMDBID, err)
	}
	if images == nil {
		return nil, nil
	}

	artwork := make([]provider.Artwork, 0, len(images.Posters)+len(images.Backdrops)+len(images.Logos))
	artwork = appendTMDBImages(artwork, images.Posters, "poster", p)
	artwork = appendTMDBImages(artwork, images.Backdrops, "backdrop", p)
	artwork = appendTMDBImages(artwork, images.Logos, "logo", p)
	return artwork, nil
}

// appendTMDBImages maps one TMDB image collection onto artwork entries.
func appendTMDBImages(dst []provider.Artwork, images []metadata.TMDBImage, kind string, p *TMDBProvider) []provider.Artwork {
	for _, image := range images {
		url := p.imageURL(image.FilePath)
		if url == "" {
			continue
		}
		dst = append(dst, provider.Artwork{
			Type:     kind,
			URL:      url,
			Width:    image.Width,
			Height:   image.Height,
			Language: image.ISO639_1,
		})
	}
	return dst
}

// imageURL turns a TMDB path into an absolute URL at the original size.
//
// An unset image_base_url yields an empty string: emitting "/original/abc.jpg" would be
// a path masquerading as a URL, and callers would store a broken link.
func (p *TMDBProvider) imageURL(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") {
		return trimmed
	}
	if p.imageBaseURL == "" {
		return ""
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	return p.imageBaseURL + "/original" + trimmed
}
