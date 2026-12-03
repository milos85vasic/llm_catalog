package providers

import (
	"context"
	"errors"
	"fmt"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// simklName is the human-readable provider name reported to API clients.
const simklName = "Simkl"

// simklDormantReason is the reason Simkl is registered switched off.
//
// It names the concrete failure an operator will otherwise spend hours on: Simkl answers
// HTTP 412 with {"error":"client_id_failed"} when the configured client_id is not a Simkl
// app key, and the mistake that produces it is pasting the Trakt client id into
// simkl.client_id. A message that only said "disabled" would send whoever reads it
// looking for a bug in the request instead of at the configuration.
const simklDormantReason = `registered disabled: Simkl answers HTTP 412 with {"error":"client_id_failed"} when ` +
	`simkl.client_id is not a Simkl application key, and it is routinely set to the Trakt client id, ` +
	`which Simkl does not accept. To fix: create an application at https://simkl.com/oauth/, ` +
	`set simkl.client_id to that application's key (it is not interchangeable with the Trakt client id), ` +
	`then enable this provider`

// simklAPI is the part of *metadata.SimklClient this adapter uses.
type simklAPI interface {
	SearchMovie(ctx context.Context, tmdbID int) (*metadata.SimklMovie, error)
}

// SimklProvider exposes Simkl as an availability source.
//
// The wrapped client resolves a TMDB id to Simkl's movie record, which carries ratings,
// genres and trailers but no streaming offers; Simkl's offers are served from a different
// surface this build does not call. The adapter therefore reports zero offers after a
// successful lookup — a truthful "this source contributes nothing" — rather than
// inventing offers, and it keeps the lookup so a credential rejection still surfaces as
// a failure instead of being hidden behind an unconditional empty list.
type SimklProvider struct {
	api    simklAPI
	health healthFunc
	dormant
}

var _ provider.AvailabilityReporter = (*SimklProvider)(nil)

// NewSimklProvider wraps a Simkl client.
//
// The adapter starts dormant with the client-id reason already attached: constructing it
// is not a statement that it works, and this is the one provider where the known failure
// mode is a configuration mistake rather than an outage.
func NewSimklProvider(api simklAPI, health healthFunc) (*SimklProvider, error) {
	if api == nil {
		return nil, errors.New("providers: the simkl adapter needs a Simkl client")
	}
	return &SimklProvider{
		api:     api,
		health:  health,
		dormant: dormant{reason: simklDormantReason},
	}, nil
}

// Identity implements provider.Provider.
func (p *SimklProvider) Identity() provider.Identity {
	return provider.Identity{ID: ProviderSimkl, Name: simklName, Version: "v2", Kind: provider.KindAvailability}
}

// Capabilities implements provider.Provider.
func (p *SimklProvider) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapAvailability}
}

// Health implements provider.Provider.
func (p *SimklProvider) Health(ctx context.Context) provider.Health {
	return healthFrom(ctx, p.health, p.reason)
}

// Availability implements provider.AvailabilityReporter.
//
// The client resolves movies only by TMDB id, so a Ref without one yields no offers. A
// title Simkl cannot resolve (nil response) is a healthy empty answer. A rejected
// credential is returned as an error and its message is passed through unchanged,
// because the client already spells out what an operator has to fix and rewording it
// here is how that instruction gets lost.
func (p *SimklProvider) Availability(ctx context.Context, ref provider.Ref) ([]provider.Availability, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ref.TMDBID <= 0 {
		return nil, nil
	}

	movie, err := p.api.SearchMovie(ctx, ref.TMDBID)
	if err != nil {
		if isNoMatch(err) || hasHTTPStatus(err, 404) {
			return nil, nil
		}
		return nil, fmt.Errorf("simkl: availability for tmdb id %d: %w", ref.TMDBID, err)
	}
	if movie == nil {
		return nil, nil
	}
	return []provider.Availability{}, nil
}
