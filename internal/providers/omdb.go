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

// omdbName is the human-readable provider name reported to API clients.
const omdbName = "OMDb"

// omdbAPI is the part of *metadata.OMDBClient this adapter uses.
//
// OMDb indexes by title or by IMDb id and exposes no TMDB-id lookup, which is why this
// adapter declares the search and details capabilities but not artwork: OMDb returns one
// poster at most, and treating that as an artwork listing would misrepresent a single
// field as a collection.
type omdbAPI interface {
	SearchByTitle(ctx context.Context, title, year string) (*metadata.OMDBResponse, error)
	SearchByIMDBID(ctx context.Context, imdbID string) (*metadata.OMDBResponse, error)
}

// OMDBProvider exposes OMDb as a provider. It is second in the default priority order:
// its data is thinner than TMDB's but it is an independent authority on IMDb ratings.
type OMDBProvider struct {
	api    omdbAPI
	health healthFunc
	dormant
}

var (
	_ provider.Searcher = (*OMDBProvider)(nil)
	_ provider.Detailer = (*OMDBProvider)(nil)
)

// NewOMDBProvider wraps an OMDb client. A nil client is a wiring bug and fails here.
func NewOMDBProvider(api omdbAPI, health healthFunc) (*OMDBProvider, error) {
	if api == nil {
		return nil, errors.New("providers: the omdb adapter needs an OMDb client")
	}
	return &OMDBProvider{api: api, health: health}, nil
}

// Identity implements provider.Provider.
func (p *OMDBProvider) Identity() provider.Identity {
	return provider.Identity{ID: ProviderOMDB, Name: omdbName, Version: "v1", Kind: provider.KindMetadata}
}

// Capabilities implements provider.Provider.
func (p *OMDBProvider) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapSearch, provider.CapDetails}
}

// Health implements provider.Provider.
func (p *OMDBProvider) Health(ctx context.Context) provider.Health {
	return healthFrom(ctx, p.health, p.reason)
}

// Search implements provider.Searcher.
//
// OMDb's "Movie not found!" is a healthy miss: the client marks it as such and this
// adapter returns an empty slice. "Invalid API key!" is not a miss and stays an error,
// so a rejected credential cannot masquerade as a title that simply is not in the index.
func (p *OMDBProvider) Search(ctx context.Context, q provider.Query) ([]provider.Candidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if imdbID := strings.TrimSpace(q.IMDbID); imdbID != "" {
		resp, err := p.api.SearchByIMDBID(ctx, imdbID)
		if err != nil {
			if isNoMatch(err) {
				return nil, nil
			}
			return nil, fmt.Errorf("omdb: search by imdb id %q: %w", imdbID, err)
		}
		return candidateFromOMDB(resp), nil
	}

	title := strings.TrimSpace(q.Title)
	if title == "" {
		return nil, nil
	}
	year := ""
	if q.Year > 0 {
		year = strconv.Itoa(q.Year)
	}

	resp, err := p.api.SearchByTitle(ctx, title, year)
	if err != nil {
		if isNoMatch(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("omdb: search %q: %w", title, err)
	}
	return candidateFromOMDB(resp), nil
}

// candidateFromOMDB maps one OMDb answer onto the candidate list.
//
// A nil or untitled response carries no usable identification, so it produces no
// candidates rather than an empty candidate that a caller might match against.
func candidateFromOMDB(resp *metadata.OMDBResponse) []provider.Candidate {
	if resp == nil || strings.TrimSpace(resp.Title) == "" {
		return nil
	}
	return []provider.Candidate{{
		ProviderID:   ProviderOMDB,
		ProviderName: omdbName,
		Title:        resp.Title,
		Year:         yearFromText(resp.Year),
		IMDbID:       resp.ImdbID,
		Overview:     resp.Plot,
		PosterURL:    resp.Poster,
		Score:        parseFloat(resp.ImdbRating),
	}}
}

// Details implements provider.Detailer.
//
// OMDb identifies a movie by IMDb id or by title, so the Ref is used in that order. A
// Ref carrying only a TMDB id yields no record: this client cannot resolve one, and
// guessing from an unrelated field would attach the wrong movie to a scan result.
func (p *OMDBProvider) Details(ctx context.Context, ref provider.Ref) (*provider.Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var (
		resp *metadata.OMDBResponse
		err  error
	)
	switch {
	case strings.TrimSpace(ref.IMDbID) != "":
		resp, err = p.api.SearchByIMDBID(ctx, strings.TrimSpace(ref.IMDbID))
	case strings.TrimSpace(ref.Title) != "":
		year := ""
		if ref.Year > 0 {
			year = strconv.Itoa(ref.Year)
		}
		resp, err = p.api.SearchByTitle(ctx, strings.TrimSpace(ref.Title), year)
	default:
		return nil, nil
	}

	if err != nil {
		if isNoMatch(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("omdb: details: %w", err)
	}
	if resp == nil || strings.TrimSpace(resp.Title) == "" {
		return nil, nil
	}
	return recordFromMovie(resp.ToMovie()), nil
}
