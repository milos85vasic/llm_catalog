package v1

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"llm-catalog/pkg/provider"
)

// ProviderInfo is the inspectable description of one registered provider.
//
// It carries both halves of the truth an operator needs: Enabled is the switch
// this system holds, Health is what the provider itself reports. They are kept
// apart so a disabled provider with rejected credentials shows both facts
// instead of letting one conceal the other.
type ProviderInfo struct {
	ID           string                `json:"id"`
	Name         string                `json:"name"`
	Version      string                `json:"version"`
	Kind         provider.Kind         `json:"kind"`
	Capabilities []provider.Capability `json:"capabilities"`
	Enabled      bool                  `json:"enabled"`
	Priority     int                   `json:"priority"`
	Source       string                `json:"source"`
	Health       ProviderHealthInfo    `json:"health"`
}

// ProviderHealthInfo is a provider's condition plus the reason a human can act on.
//
// Reason is never left empty for an unusable provider: a bare state such as
// "cooling_down" without a reason forces the operator to read source code to find
// out what to fix, which is exactly the defect this field exists to prevent.
type ProviderHealthInfo struct {
	State      provider.HealthState `json:"state"`
	Reason     string               `json:"reason"`
	RetryAfter *string              `json:"retry_after"`
}

// ProviderAPI serves the provider inspection and configuration endpoints.
//
// Endpoints here are additive: the existing /api/v1/health shape is unchanged, so
// clients that only care about catalogue data are unaffected by provider management.
//
// The registry is a struct field rather than a package-level variable on purpose:
// each router (including each test router) owns its own registry, so registering
// providers in one place cannot leak into another, and a handler can never be
// handed a different registry mid-request.
type ProviderAPI struct {
	registry *provider.Registry

	// clearFailures, when set, is called after a provider is switched on. Enabling is an
	// operator asserting "this should work now", so a stale cooldown from the failure they
	// just fixed must not keep the provider uncalled for another day.
	clearFailures func(ctx context.Context, providerID string) error
}

// NewProviderAPI returns the provider endpoints bound to registry.
func NewProviderAPI(registry *provider.Registry) *ProviderAPI {
	return &ProviderAPI{registry: registry}
}

// WithFailureReset installs the hook called when a provider is switched on.
//
// It is optional so the handler stays usable without a database (tests, read-only
// deployments); when absent, enabling still works, it simply does not clear state.
func (a *ProviderAPI) WithFailureReset(fn func(ctx context.Context, providerID string) error) *ProviderAPI {
	a.clearFailures = fn
	return a
}

// List handles GET /api/v1/providers.
//
// Every registered provider appears exactly once, including disabled ones:
// hiding a disabled provider would leave an operator unable to discover that it
// exists at all, let alone re-enable it. Ordering is priority then id, matching
// the order enrichment will actually call them.
func (a *ProviderAPI) List(c *gin.Context) {
	registry, ok := a.usableRegistry(c)
	if !ok {
		return
	}
	views := registry.List(c.Request.Context())
	providers := make([]ProviderInfo, 0, len(views))
	for _, view := range views {
		providers = append(providers, providerInfo(view))
	}
	c.JSON(http.StatusOK, gin.H{"providers": providers})
}

// Get handles GET /api/v1/providers/:id.
//
// An unknown id is a 404, not an empty 200: a caller polling a provider it
// mistyped must be able to tell "no such provider" from "provider with no data".
func (a *ProviderAPI) Get(c *gin.Context) {
	registry, ok := a.usableRegistry(c)
	if !ok {
		return
	}
	id := c.Param("id")
	view, found := registry.Get(c.Request.Context(), id)
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "provider not found"})
		return
	}
	c.JSON(http.StatusOK, providerInfo(view))
}

// providerPatchRequest is the PATCH body. Both fields are optional pointers so an
// omitted field is distinguishable from an explicit false or 0.
type providerPatchRequest struct {
	Enabled  *bool `json:"enabled"`
	Priority *int  `json:"priority"`
}

// Patch handles PATCH /api/v1/providers/:id.
//
// The change goes through the registry, which persists it before mutating memory:
// a write that fails returns 500 and leaves the running configuration untouched,
// so the service never claims a setting it did not save.
func (a *ProviderAPI) Patch(c *gin.Context) {
	registry, ok := a.usableRegistry(c)
	if !ok {
		return
	}
	id := c.Param("id")

	var request providerPatchRequest
	// An empty body is not "no change requested", it is a client that did not say
	// what it wants; accepting it would return 200 for a request that did nothing.
	if err := json.NewDecoder(c.Request.Body).Decode(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: expected a JSON object"})
		return
	}
	if request.Enabled == nil && request.Priority == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "request body must set enabled and/or priority"})
		return
	}

	// Resolve first so an unknown id is a 404 even when the store would also fail;
	// the client's mistake should not be reported as a server fault.
	if _, found := registry.Get(c.Request.Context(), id); !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "provider not found"})
		return
	}

	ctx := c.Request.Context()
	if request.Enabled != nil {
		if err := registry.SetEnabled(ctx, id, *request.Enabled); err != nil {
			if errors.Is(err, provider.ErrNotRegistered) {
				c.JSON(http.StatusNotFound, gin.H{"error": "provider not found"})
				return
			}
			respondInternalError(c, err)
			return
		}
		// Switching a provider on means "try it now", so any cooldown left over from the
		// failure the operator just fixed is cleared. Without this, a provider could sit
		// enabled and never called for 24 hours, which looks exactly like a bug.
		if *request.Enabled && a.clearFailures != nil {
			if err := a.clearFailures(ctx, id); err != nil {
				// Not fatal: the provider is enabled, and the next scan will report the real
				// state anyway. Log it rather than failing a configuration change.
				slog.Warn("could not clear provider failure state", "provider", id, "error", err)
			}
		}
	}
	if request.Priority != nil {
		if err := registry.SetPriority(ctx, id, *request.Priority); err != nil {
			if errors.Is(err, provider.ErrNotRegistered) {
				c.JSON(http.StatusNotFound, gin.H{"error": "provider not found"})
				return
			}
			respondInternalError(c, err)
			return
		}
	}

	// Re-read rather than echo the request: the response then describes stored
	// state, including the half of the setting the caller did not send.
	view, found := registry.Get(ctx, id)
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "provider not found"})
		return
	}
	c.JSON(http.StatusOK, providerInfo(view))
}

// usableRegistry returns the registry or reports a server fault.
//
// A router built without a registry would otherwise panic inside a handler and be
// answered by gin's recovery middleware, which hides the real cause from the log.
func (a *ProviderAPI) usableRegistry(c *gin.Context) (*provider.Registry, bool) {
	if a.registry == nil {
		respondInternalError(c, errors.New("provider registry is not configured"))
		return nil, false
	}
	return a.registry, true
}

// providerInfo converts a registry view into its API representation.
func providerInfo(view provider.View) ProviderInfo {
	capabilities := view.Capabilities
	if capabilities == nil {
		capabilities = []provider.Capability{}
	}

	health := ProviderHealthInfo{
		State:  view.Health.State,
		Reason: view.Health.Reason,
	}
	if health.State == "" {
		health.State = provider.HealthUnknown
	}
	if !view.Health.RetryAfter.IsZero() {
		retryAfter := view.Health.RetryAfter.UTC().Format(time.RFC3339)
		health.RetryAfter = &retryAfter
	}
	// An operator switch that is off makes a provider unusable regardless of what
	// the provider thinks of its own condition, so both cases need a reason.
	if health.Reason == "" && (!view.Enabled || !view.Health.Usable()) {
		health.Reason = unusableReason(view.Enabled, health.State)
	}

	return ProviderInfo{
		ID:           view.ID,
		Name:         view.Name,
		Version:      view.Version,
		Kind:         view.Kind,
		Capabilities: capabilities,
		Enabled:      view.Enabled,
		Priority:     view.Priority,
		Source:       view.Source,
		Health:       health,
	}
}

// unusableReason restates an unusable state in prose.
//
// It is used only when the provider itself reported no reason. It never invents a
// cause the provider did not report: each branch restates the state that was
// already observed and names the one action that can clear it.
func unusableReason(enabled bool, state provider.HealthState) string {
	if !enabled {
		return "provider is disabled; send PATCH /api/v1/providers/{id} with {\"enabled\":true} to re-enable it"
	}
	switch state {
	case provider.HealthDisabled:
		return "provider is disabled; send PATCH /api/v1/providers/{id} with {\"enabled\":true} to re-enable it"
	case provider.HealthCoolingDown:
		return "provider is cooling down after repeated failures; see /api/v1/provider-states for its last error"
	case provider.HealthAuthFailed:
		return "provider rejected its credentials; replace the configured API key for it and restart the service"
	}
	return "provider is not usable in state " + string(state)
}
