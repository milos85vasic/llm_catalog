package metadata

import (
	"context"
	"sync"
	"testing"

	"llm-catalog/internal/config"
	"llm-catalog/internal/parser"
	"llm-catalog/pkg/provider"
)

// standInExternalProvider is an external provider expressed through the public contract
// rather than through this package's own clients.
//
// It exists because the enrichment pipeline names its providers with constants
// (ProviderIDTMDB, ProviderIDTrakt, ...). A provider supplied from outside is therefore only
// ever reachable if the pipeline discovers it, which is a different thing from being able to
// switch it off.
type standInExternalProvider struct {
	id     string
	calls  *countingCalls
	record *provider.Record
}

type countingCalls struct {
	mu    sync.Mutex
	order []string
}

func (c *countingCalls) record(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order = append(c.order, id)
}

func (c *countingCalls) count(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, seen := range c.order {
		if seen == id {
			n++
		}
	}
	return n
}

func (p *standInExternalProvider) Identity() provider.Identity {
	return provider.Identity{ID: p.id, Name: p.id, Version: "test", Kind: provider.KindMetadata}
}

func (p *standInExternalProvider) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapDetails}
}

func (p *standInExternalProvider) Health(context.Context) provider.Health {
	return provider.Health{State: provider.HealthHealthy}
}

func (p *standInExternalProvider) Details(context.Context, provider.Ref) (*provider.Record, error) {
	p.calls.record(p.id)
	return p.record, nil
}

// TestEnrichmentPipelineCallsExternalProviders is the evidence for feature 002's SC-002.
//
// SC-002 says an external provider "participates in enrichment exactly like a built-in". A
// probe proves the protocol works; it does not prove the pipeline ever routes work to it. That
// distinction is the whole difference between a provider being usable and being decoration, so
// it is asserted here at the pipeline rather than at the client.
func TestEnrichmentPipelineCallsExternalProviders(t *testing.T) {
	calls := &countingCalls{}
	external := &standInExternalProvider{
		id:     "community-source",
		calls:  calls,
		record: &provider.Record{Title: "Gate Film", Year: 1994, Overview: "from the community provider"},
	}

	// Built-ins are the ordinary stand-ins; the point of interest is the external one.
	hits := &providerHits{}
	e := gateEnricher(t, hits, func(string) bool { return true })
	e.SetExternalProviders([]provider.Provider{external})

	movie, err := e.Enrich(t.Context(),
		&parser.ParsedFilename{Title: "Gate Film", Year: 1994, Confidence: 0.95}, nil)
	if err != nil {
		t.Fatalf("enrichment failed: %v", err)
	}
	if movie == nil {
		t.Fatal("enrichment returned no movie")
	}

	if got := calls.count("community-source"); got == 0 {
		t.Fatalf("the enrichment pipeline never called the external provider (%d call(s)).\n"+
			"An external provider can be registered, listed, probed and enabled while the pipeline "+
			"still cannot reach it, because provider stages are named by constant. Built-in calls "+
			"this run: %v", got, hits.snapshot())
	}
}

// A disabled external provider must not be called even though it is discoverable.
func TestEnrichmentPipelineSkipsDisabledExternalProviders(t *testing.T) {
	calls := &countingCalls{}
	external := &standInExternalProvider{
		id:     "disabled-community-source",
		calls:  calls,
		record: &provider.Record{Title: "Gate Film", Year: 1994},
	}

	hits := &providerHits{}
	e := gateEnricher(t, hits, func(providerID string) bool {
		return providerID != "disabled-community-source"
	})
	e.SetExternalProviders([]provider.Provider{external})

	if _, err := e.Enrich(t.Context(),
		&parser.ParsedFilename{Title: "Gate Film", Year: 1994, Confidence: 0.95}, nil); err != nil {
		t.Fatalf("enrichment failed: %v", err)
	}

	if got := calls.count("disabled-community-source"); got != 0 {
		t.Fatalf("a disabled external provider was called %d time(s)", got)
	}
}

var _ = config.Scanner{}
