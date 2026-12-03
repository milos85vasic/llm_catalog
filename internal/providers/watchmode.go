package providers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// watchmodeName is the human-readable provider name reported to API clients.
const watchmodeName = "Watchmode"

// watchmodeAPI is the part of *metadata.WatchmodeClient this adapter uses.
//
// Watchmode is the only wrapped client that returns actual streaming offers, which is
// why this adapter is the one that produces a non-empty Availability list.
type watchmodeAPI interface {
	SearchByTMDBID(ctx context.Context, tmdbID int) (*metadata.WatchmodeResponse, error)
}

// WatchmodeProvider exposes Watchmode as an availability source.
type WatchmodeProvider struct {
	api    watchmodeAPI
	health healthFunc
	dormant
}

var _ provider.AvailabilityReporter = (*WatchmodeProvider)(nil)

// NewWatchmodeProvider wraps a Watchmode client. A nil client is a wiring bug and fails
// here rather than on the first scan.
func NewWatchmodeProvider(api watchmodeAPI, health healthFunc) (*WatchmodeProvider, error) {
	if api == nil {
		return nil, errors.New("providers: the watchmode adapter needs a Watchmode client")
	}
	return &WatchmodeProvider{api: api, health: health}, nil
}

// Identity implements provider.Provider.
func (p *WatchmodeProvider) Identity() provider.Identity {
	return provider.Identity{ID: ProviderWatchmode, Name: watchmodeName, Version: "v1", Kind: provider.KindAvailability}
}

// Capabilities implements provider.Provider.
func (p *WatchmodeProvider) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapAvailability}
}

// Health implements provider.Provider.
func (p *WatchmodeProvider) Health(ctx context.Context) provider.Health {
	return healthFrom(ctx, p.health, p.reason)
}

// Availability implements provider.AvailabilityReporter.
//
// Watchmode resolves movies only by TMDB id, so a Ref without one yields no offers
// instead of a guess. A title Watchmode does not hold (nil response) is a healthy empty
// answer; a non-200 status, a decode failure or a network fault is an error, which is
// what keeps a rejected API key from looking like "nothing is streaming".
func (p *WatchmodeProvider) Availability(ctx context.Context, ref provider.Ref) ([]provider.Availability, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ref.TMDBID <= 0 {
		return nil, nil
	}

	resp, err := p.api.SearchByTMDBID(ctx, ref.TMDBID)
	if err != nil {
		if isNoMatch(err) || hasHTTPStatus(err, 404) {
			return nil, nil
		}
		return nil, fmt.Errorf("watchmode: availability for tmdb id %d: %w", ref.TMDBID, err)
	}
	if resp == nil {
		return nil, nil
	}
	if len(resp.Sources) == 0 {
		return []provider.Availability{}, nil
	}

	offers := make([]provider.Availability, 0, len(resp.Sources))
	for _, source := range resp.Sources {
		name := strings.TrimSpace(source.Name)
		if name == "" {
			name = strings.TrimSpace(source.SourceName)
		}
		if name == "" {
			// An offer with no service name cannot be shown to anyone; keeping it would
			// put a nameless row in front of the user.
			continue
		}
		offers = append(offers, provider.Availability{
			ProviderName: name,
			Region:       source.Region,
			OfferType:    source.Type,
			Price:        parsePrice(source.Price),
			// Watchmode's payload carries no currency for an offer, so it is reported
			// empty rather than assumed: a wrong currency is worse than a missing one.
			Currency: "",
			URL:      source.WebURL,
		})
	}
	return offers, nil
}

// parsePrice reads a price out of Watchmode's free-form price field, which mixes plain
// numbers with currency-prefixed strings. Anything it cannot read becomes 0, which
// callers read as "no price recorded", never as "free".
func parsePrice(price string) float64 {
	trimmed := strings.TrimSpace(price)
	trimmed = strings.TrimLeft(trimmed, "$£€ ")
	return parseFloat(trimmed)
}
