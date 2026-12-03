// Package provider defines the contracts every enrichment source implements.
//
// Callers depend on these interfaces and on the Registry in this package. They must
// never depend on a concrete provider package: the whole point of the abstraction is
// that TMDB can be replaced by something else without touching a caller.
//
// A provider declares what it can do (Capabilities) and is asked to do only those
// things. Capabilities are behavioural contracts: declaring one and not implementing
// the matching interface is a registration error, not a runtime surprise.
package provider

import (
	"context"
	"time"
)

// Kind classifies what a provider is fundamentally for. It is descriptive: selection
// happens by Capability, not by Kind.
type Kind string

const (
	// KindMetadata providers identify a movie and describe it.
	KindMetadata Kind = "metadata"
	// KindAvailability providers report where a movie can be streamed.
	KindAvailability Kind = "availability"
	// KindArtwork providers supply imagery.
	KindArtwork Kind = "artwork"
	// KindLLM providers answer free-form prompts.
	KindLLM Kind = "llm"
)

// Capability is one unit of work a provider can perform.
//
// The string values are part of the public API and must not change.
type Capability string

const (
	// CapSearch finds candidates for a partially identified title.
	CapSearch Capability = "search"
	// CapDetails resolves a specific movie to a full record.
	CapDetails Capability = "details"
	// CapAvailability reports streaming offers.
	CapAvailability Capability = "availability"
	// CapArtwork lists posters and backdrops.
	CapArtwork Capability = "artwork"
	// CapChat answers a free-form prompt.
	CapChat Capability = "chat"
)

// AllCapabilities lists every capability, in a stable order.
func AllCapabilities() []Capability {
	return []Capability{CapSearch, CapDetails, CapAvailability, CapArtwork, CapChat}
}

// Valid reports whether c is a capability this system knows about.
func (c Capability) Valid() bool {
	switch c {
	case CapSearch, CapDetails, CapAvailability, CapArtwork, CapChat:
		return true
	}
	return false
}

// Identity is how a provider names itself. ID is the stable key used in configuration,
// the API, and the database, and must never change once shipped.
type Identity struct {
	ID      string
	Name    string
	Version string
	Kind    Kind
}

// HealthState is the coarse health of a provider.
type HealthState string

const (
	// HealthUnknown means health has not been observed yet.
	HealthUnknown HealthState = "unknown"
	// HealthHealthy means the provider is answering.
	HealthHealthy HealthState = "healthy"
	// HealthDegraded means it is answering but failing often.
	HealthDegraded HealthState = "degraded"
	// HealthCoolingDown means it is deliberately not being called right now.
	HealthCoolingDown HealthState = "cooling_down"
	// HealthAuthFailed means its credentials are rejected.
	HealthAuthFailed HealthState = "auth_failed"
	// HealthDisabled means an operator turned it off.
	HealthDisabled HealthState = "disabled"
	// HealthUnavailable means the provider is registered but cannot be used: it never
	// answered, or answered with something invalid. It is deliberately distinct from
	// HealthDisabled, which records an operator's decision. Collapsing the two makes
	// "enabled: true, state: disabled" — an entry that reads as though someone switched it
	// off when in fact nothing has ever reached it.
	HealthUnavailable HealthState = "unavailable"
)

// AllHealthStates lists every health state, in a stable order.
func AllHealthStates() []HealthState {
	return []HealthState{
		HealthUnknown, HealthHealthy, HealthDegraded,
		HealthCoolingDown, HealthAuthFailed, HealthDisabled, HealthUnavailable,
	}
}

// Valid reports whether s is a state this service understands.
//
// It exists so the vocabulary has one definition. The plugin client, the conformance suite and
// the CLI each used to repeat the list inline; three copies of a moving list drift, and the
// symptom of drift is a provider being rejected for a state the service itself invented.
func (s HealthState) Valid() bool {
	switch s {
	case HealthUnknown, HealthHealthy, HealthDegraded,
		HealthCoolingDown, HealthAuthFailed, HealthDisabled, HealthUnavailable:
		return true
	}
	return false
}

// Health is a provider's current condition plus, when it is not usable, a reason a
// human can act on. A bare state with no reason is a defect: an operator must never
// have to read source code to find out why a provider is not working.
type Health struct {
	State      HealthState
	Reason     string
	RetryAfter time.Time
}

// Usable reports whether the provider should be called.
func (h Health) Usable() bool {
	return h.State == HealthHealthy || h.State == HealthDegraded || h.State == HealthUnknown
}

// Query asks a provider to find candidates for an incompletely identified title.
type Query struct {
	Title    string
	Year     int
	IMDbID   string
	TMDBID   int
	Language string
}

// Ref identifies a specific movie for detail, availability, or artwork lookups.
// Providers use whichever identifiers they understand and ignore the rest.
type Ref struct {
	TMDBID      int
	IMDbID      string
	SimklID     int
	TraktID     int
	WatchmodeID int
	Title       string
	Year        int
}

// Candidate is a search result: enough to choose between candidates, no more.
type Candidate struct {
	ProviderID   string
	ProviderName string
	Title        string
	Year         int
	TMDBID       int
	IMDbID       string
	Overview     string
	PosterURL    string
	Score        float64
}

// Record is a fully resolved movie.
type Record struct {
	Title         string
	OriginalTitle string
	Year          int
	Overview      string
	Runtime       int
	Genres        []string
	TMDBID        int
	IMDbID        string
	PosterURL     string
	BackdropURL   string
	Rating        float64
}

// Availability is one streaming offer.
type Availability struct {
	ProviderName string
	Region       string
	OfferType    string
	Price        float64
	Currency     string
	URL          string
}

// Artwork is one image.
type Artwork struct {
	Type     string
	URL      string
	Width    int
	Height   int
	Language string
}

// Provider is the minimum every provider satisfies: it can say who it is, what it can
// do, and how it is currently doing.
type Provider interface {
	Identity() Identity
	Capabilities() []Capability
	Health(ctx context.Context) Health
}

// Searcher implements CapSearch.
type Searcher interface {
	Provider
	Search(ctx context.Context, q Query) ([]Candidate, error)
}

// Detailer implements CapDetails.
type Detailer interface {
	Provider
	Details(ctx context.Context, ref Ref) (*Record, error)
}

// AvailabilityReporter implements CapAvailability.
type AvailabilityReporter interface {
	Provider
	Availability(ctx context.Context, ref Ref) ([]Availability, error)
}

// ArtworkLister implements CapArtwork.
type ArtworkLister interface {
	Provider
	Artwork(ctx context.Context, ref Ref) ([]Artwork, error)
}

// Chatter implements CapChat.
type Chatter interface {
	Provider
	Chat(ctx context.Context, prompt string) (string, error)
}

// Implements reports whether p actually implements the interface implied by c.
//
// Registration uses this so a provider cannot advertise a capability it cannot honour.
func Implements(p Provider, c Capability) bool {
	switch c {
	case CapSearch:
		_, ok := p.(Searcher)
		return ok
	case CapDetails:
		_, ok := p.(Detailer)
		return ok
	case CapAvailability:
		_, ok := p.(AvailabilityReporter)
		return ok
	case CapArtwork:
		_, ok := p.(ArtworkLister)
		return ok
	case CapChat:
		_, ok := p.(Chatter)
		return ok
	}
	return false
}
