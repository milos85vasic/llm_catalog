package providers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"llm-catalog/internal/llm"
	"llm-catalog/pkg/provider"
)

// llmName is the human-readable provider name reported to API clients.
const llmName = "LLM"

// ChatExecutor runs one prompt and returns the model's answer as text.
//
// It is an interface rather than a concrete client because the prompt execution this
// service actually has — internal/llm.Client — cannot be constructed without the SQLite
// provider-state manager and is hard-wired to movie identification. Stating the need as
// one method lets the adapter be wrapped around that engine today, tested without an LLM,
// and pointed at a general chat client later without touching the adapter.
type ChatExecutor interface {
	Chat(ctx context.Context, prompt string) (string, error)
}

// LLMProvider exposes the configured LLM chain as a provider.
//
// It declares CapChat only: the LLM is not a metadata source, and letting it answer
// search or details would let a hallucinated title become a catalogue record.
type LLMProvider struct {
	executor ChatExecutor
	health   healthFunc
	dormant
}

var _ provider.Chatter = (*LLMProvider)(nil)

// NewLLMProvider wraps a prompt executor.
//
// A nil executor is allowed because the provider is still registered — switched off, with
// a reason that names what to supply — so the gap stays visible in the provider list
// instead of vanishing. Chat reports that condition as an error instead of panicking.
func NewLLMProvider(executor ChatExecutor, health healthFunc) (*LLMProvider, error) {
	return &LLMProvider{executor: executor, health: health}, nil
}

// Identity implements provider.Provider.
func (p *LLMProvider) Identity() provider.Identity {
	return provider.Identity{ID: ProviderLLM, Name: llmName, Version: "v1", Kind: provider.KindLLM}
}

// Capabilities implements provider.Provider.
func (p *LLMProvider) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapChat}
}

// Health implements provider.Provider.
func (p *LLMProvider) Health(ctx context.Context) provider.Health {
	return healthFrom(ctx, p.health, p.reason)
}

// Chat implements provider.Chatter.
//
// An empty prompt is refused rather than sent, because a provider billed per token should
// not be asked to answer nothing. Cancellation before the call returns the context error
// without contacting the model.
func (p *LLMProvider) Chat(ctx context.Context, prompt string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(prompt) == "" {
		return "", errors.New("llm: refusing an empty prompt")
	}
	if p.executor == nil {
		reason := p.reason
		if reason == "" {
			reason = "no prompt executor was supplied when this provider was constructed"
		}
		return "", fmt.Errorf("llm: %s", reason)
	}

	answer, err := p.executor.Chat(ctx, prompt)
	if err != nil {
		return "", fmt.Errorf("llm: %w", err)
	}
	return answer, nil
}

// IdentificationClient is the single method this adapter needs from the existing
// identification engine. Stating it as an interface keeps internal/providers independent
// of internal/llm's construction requirements and makes the adapter testable with a fake.
type IdentificationClient interface {
	IdentifyMovie(prompt string) (*llm.IdentificationResult, error)
}

// identificationChat adapts the existing identification engine to ChatExecutor.
type identificationChat struct {
	client IdentificationClient
}

// IdentificationChat wraps an existing identification engine as a ChatExecutor.
//
// It exists because internal/llm.Client.IdentifyMovie is the only prompt execution this
// service has, and that method is both context-free and shaped for identification: it
// always sends the same identification system prompt and parses a JSON identification
// back. Two consequences are stated here rather than hidden:
//
//   - Cancellation is honoured by this adapter, not by the engine. The engine call runs in
//     its own goroutine and Chat returns as soon as ctx is done, so a scan can stop waiting
//     on a slow model. The goroutine is not leaked: the engine's own HTTP client timeout
//     bounds it, and its result is discarded.
//   - The answer text is the identification rendered as text, because that is all this
//     engine returns. A caller that needs unrestricted chat must supply a different
//     ChatExecutor; this adapter is for identifying a movie from a description.
func IdentificationChat(client IdentificationClient) ChatExecutor {
	return &identificationChat{client: client}
}

// Chat implements ChatExecutor over the context-free identification engine.
func (c *identificationChat) Chat(ctx context.Context, prompt string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if c.client == nil {
		return "", errors.New("llm: identification engine is nil")
	}

	type outcome struct {
		answer string
		err    error
	}
	// Buffered so the goroutine can always deliver and exit even if Chat has returned.
	done := make(chan outcome, 1)
	go func() {
		result, err := c.client.IdentifyMovie(prompt)
		if err != nil {
			done <- outcome{err: err}
			return
		}
		if result == nil {
			done <- outcome{err: errors.New("identification engine returned no result")}
			return
		}
		done <- outcome{answer: renderIdentification(result)}
	}()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case out := <-done:
		if out.err != nil {
			return "", out.err
		}
		return out.answer, nil
	}
}

// renderIdentification turns an identification result into the answer text a caller
// receives, keeping every field the engine produced visible so a low-confidence guess is
// never mistaken for a confirmed title.
func renderIdentification(result *llm.IdentificationResult) string {
	var b strings.Builder
	title := strings.TrimSpace(result.Title)
	if title == "" {
		b.WriteString("no title identified")
	} else {
		b.WriteString(title)
	}
	if result.Year > 0 {
		fmt.Fprintf(&b, " (%d)", result.Year)
	}
	if result.Confidence > 0 {
		fmt.Fprintf(&b, " [confidence %.2f]", result.Confidence)
	}
	if reasoning := strings.TrimSpace(result.Reasoning); reasoning != "" {
		b.WriteString(": ")
		b.WriteString(reasoning)
	}
	return b.String()
}
