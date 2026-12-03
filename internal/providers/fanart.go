package providers

import (
	"context"
	"errors"
	"fmt"

	"llm-catalog/internal/metadata"
	"llm-catalog/pkg/provider"
)

// fanartName is the human-readable provider name reported to API clients.
const fanartName = "Fanart.tv"

// fanartAPI is the part of *metadata.FanartClient this adapter uses.
type fanartAPI interface {
	GetMovieArt(ctx context.Context, tmdbID int) (*metadata.FanartResponse, error)
}

// FanartProvider exposes Fanart.tv as an artwork source: it supplies the transparent
// logos, clearart and disc art that TMDB does not carry, which is why it is registered
// after every metadata source and only advertises the artwork capability.
type FanartProvider struct {
	api    fanartAPI
	health healthFunc
	dormant
}

var _ provider.ArtworkLister = (*FanartProvider)(nil)

// NewFanartProvider wraps a Fanart.tv client. A nil client is a wiring bug and fails here.
func NewFanartProvider(api fanartAPI, health healthFunc) (*FanartProvider, error) {
	if api == nil {
		return nil, errors.New("providers: the fanart adapter needs a Fanart.tv client")
	}
	return &FanartProvider{api: api, health: health}, nil
}

// Identity implements provider.Provider.
func (p *FanartProvider) Identity() provider.Identity {
	return provider.Identity{ID: ProviderFanart, Name: fanartName, Version: "v3", Kind: provider.KindArtwork}
}

// Capabilities implements provider.Provider.
func (p *FanartProvider) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapArtwork}
}

// Health implements provider.Provider.
func (p *FanartProvider) Health(ctx context.Context) provider.Health {
	return healthFrom(ctx, p.health, p.reason)
}

// Artwork implements provider.ArtworkLister.
//
// Fanart.tv resolves artwork only by TMDB id, so a Ref without one yields nothing. A
// title it does not hold arrives as a nil response (the client maps its 404 that way) and
// is a healthy empty answer; any other failure is an error so a rejected API key cannot
// be mistaken for a movie without logos.
//
// Entries are emitted in a fixed collection order so two runs over the same title produce
// the same list, which is what makes a stored artwork choice reproducible.
func (p *FanartProvider) Artwork(ctx context.Context, ref provider.Ref) ([]provider.Artwork, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ref.TMDBID <= 0 {
		return nil, nil
	}

	art, err := p.api.GetMovieArt(ctx, ref.TMDBID)
	if err != nil {
		if isNoMatch(err) || hasHTTPStatus(err, 404) {
			return nil, nil
		}
		return nil, fmt.Errorf("fanart: artwork for tmdb id %d: %w", ref.TMDBID, err)
	}
	if art == nil {
		return nil, nil
	}

	collections := []struct {
		kind   string
		images []metadata.FanartImage
	}{
		{"poster", art.MoviePoster},
		{"backdrop", art.MovieBackground},
		{"logo", art.HDMovieLogo},
		{"clearart", art.MovieArt},
		{"banner", art.MovieBanner},
		{"disc", art.MovieDisc},
		{"thumb", art.MovieThumb},
	}

	artwork := make([]provider.Artwork, 0, 16)
	for _, collection := range collections {
		for _, image := range collection.images {
			if image.URL == "" {
				continue
			}
			artwork = append(artwork, provider.Artwork{
				Type:     collection.kind,
				URL:      image.URL,
				Width:    image.Width,
				Height:   image.Height,
				Language: image.Lang,
			})
		}
	}
	return artwork, nil
}
