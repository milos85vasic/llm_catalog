package providers

import (
	"context"
	"errors"
	"fmt"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// traktName is the human-readable provider name reported to API clients.
const traktName = "Trakt"

// traktAPI is the part of *metadata.TraktClient this adapter uses.
type traktAPI interface {
	GetMovie(ctx context.Context, tmdbID int) (*metadata.TraktMovie, error)
}

// TraktProvider exposes Trakt as an availability source.
//
// The wrapped client resolves a TMDB id to Trakt's own movie record and carries no
// streaming-offer endpoint: Trakt's offers live behind a partner-scoped API this build
// does not call. The adapter therefore performs the lookup and reports zero offers —
// a truthful "this source contributes nothing for this title" — rather than fabricating
// offers, and rather than claiming the capability is unimplemented when it is. The
// lookup is kept because it is also the honest answer for a title Trakt does not know
// (Trakt answers 200 with an empty array, or 404), and because that distinction must not
// collapse into "no offers".
type TraktProvider struct {
	api    traktAPI
	health healthFunc
	dormant
}

var _ provider.AvailabilityReporter = (*TraktProvider)(nil)

// NewTraktProvider wraps a Trakt client. A nil client is a wiring bug and fails here.
func NewTraktProvider(api traktAPI, health healthFunc) (*TraktProvider, error) {
	if api == nil {
		return nil, errors.New("providers: the trakt adapter needs a Trakt client")
	}
	return &TraktProvider{api: api, health: health}, nil
}

// Identity implements provider.Provider.
func (p *TraktProvider) Identity() provider.Identity {
	return provider.Identity{ID: ProviderTrakt, Name: traktName, Version: "v2", Kind: provider.KindAvailability}
}

// Capabilities implements provider.Provider.
func (p *TraktProvider) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapAvailability}
}

// Health implements provider.Provider.
func (p *TraktProvider) Health(ctx context.Context) provider.Health {
	return healthFrom(ctx, p.health, p.reason)
}

// Availability implements provider.AvailabilityReporter.
//
// The client resolves movies only by TMDB id, so a Ref without one yields no offers
// rather than a guess. A title Trakt does not hold (empty result or 404) is likewise a
// healthy empty answer; only a genuine failure — rejected client id, network fault, 5xx
// — is returned as an error.
func (p *TraktProvider) Availability(ctx context.Context, ref provider.Ref) ([]provider.Availability, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ref.TMDBID <= 0 {
		return nil, nil
	}

	movie, err := p.api.GetMovie(ctx, ref.TMDBID)
	if err != nil {
		if isNoMatch(err) || hasHTTPStatus(err, 404) {
			return nil, nil
		}
		return nil, fmt.Errorf("trakt: availability for tmdb id %d: %w", ref.TMDBID, err)
	}
	// A nil movie is the client's documented "Trakt has no record for this id".
	if movie == nil {
		return nil, nil
	}
	// The record carries no offers, so the contribution is an empty list by design.
	return []provider.Availability{}, nil
}
