package providers

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"llm-catalog/internal/llm"
	"llm-catalog/pkg/provider"
)

// fakeChatExecutor stands in for any prompt executor. A nil function is an unexpected
// call, so a test cannot accidentally pass by not reaching the fake.
type fakeChatExecutor struct {
	chat func(ctx context.Context, prompt string) (string, error)
}

func (f *fakeChatExecutor) Chat(ctx context.Context, prompt string) (string, error) {
	if f.chat == nil {
		return "", errors.New("fakeChatExecutor: unexpected Chat call")
	}
	return f.chat(ctx, prompt)
}

// fakeIdentification stands in for the existing, context-free identification engine.
type fakeIdentification struct {
	identify func(prompt string) (*llm.IdentificationResult, error)
}

func (f *fakeIdentification) IdentifyMovie(prompt string) (*llm.IdentificationResult, error) {
	if f.identify == nil {
		return nil, errors.New("fakeIdentification: unexpected IdentifyMovie call")
	}
	return f.identify(prompt)
}

func TestLLMIdentityAndCapabilities(t *testing.T) {
	p, err := NewLLMProvider(&fakeChatExecutor{}, nil)
	if err != nil {
		t.Fatalf("NewLLMProvider: %v", err)
	}
	if id := p.Identity(); id.ID != ProviderLLM || id.Kind != provider.KindLLM {
		t.Fatalf("unexpected identity: %+v", id)
	}
	for _, capability := range p.Capabilities() {
		if !provider.Implements(p, capability) {
			t.Errorf("declared capability %q is not implemented", capability)
		}
	}
	if err := provider.NewRegistry(nil).Register(p); err != nil {
		t.Fatalf("registering an honest provider must succeed: %v", err)
	}
}

func TestLLMChat(t *testing.T) {
	tests := []struct {
		name    string
		prompt  string
		fake    *fakeChatExecutor
		want    string
		wantErr string
	}{
		{
			name:    "an empty prompt is refused without spending tokens",
			prompt:  "   ",
			fake:    &fakeChatExecutor{},
			wantErr: "empty prompt",
		},
		{
			name:   "the answer is passed through",
			prompt: "Which film is matrix.1999.mkv?",
			fake: &fakeChatExecutor{chat: func(_ context.Context, prompt string) (string, error) {
				if prompt != "Which film is matrix.1999.mkv?" {
					return "", errors.New("prompt was not passed through")
				}
				return "The Matrix (1999)", nil
			}},
			want: "The Matrix (1999)",
		},
		{
			name:   "an executor failure is reported, not swallowed",
			prompt: "Which film is x.mkv?",
			fake: &fakeChatExecutor{chat: func(context.Context, string) (string, error) {
				return "", errors.New("all LLM providers failed: no provider produced a result")
			}},
			wantErr: "all LLM providers failed",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p, err := NewLLMProvider(test.fake, nil)
			if err != nil {
				t.Fatalf("NewLLMProvider: %v", err)
			}
			got, err := p.Chat(context.Background(), test.prompt)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("expected error containing %q, got %v", test.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != test.want {
				t.Fatalf("Chat = %q, want %q", got, test.want)
			}
		})
	}
}

// TestLLMChatWithoutExecutorNamesTheFix proves the disabled-with-a-reason design: a
// provider that was registered without an executor explains itself rather than panicking.
func TestLLMChatWithoutExecutorNamesTheFix(t *testing.T) {
	p, err := NewLLMProvider(nil, nil)
	if err != nil {
		t.Fatalf("NewLLMProvider: %v", err)
	}
	p.reason = "registered disabled: pass WithLLMChatExecutor"

	if _, err := p.Chat(context.Background(), "which film is this?"); err == nil || !strings.Contains(err.Error(), "WithLLMChatExecutor") {
		t.Fatalf("expected an error naming the fix, got %v", err)
	}
	if got := p.Health(context.Background()); got.State != provider.HealthDisabled || !strings.Contains(got.Reason, "WithLLMChatExecutor") {
		t.Fatalf("expected the disabled reason in health, got %+v", got)
	}
}

func TestLLMHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	p, err := NewLLMProvider(&fakeChatExecutor{chat: func(context.Context, string) (string, error) {
		return "", errors.New("the executor should not have been called")
	}}, nil)
	if err != nil {
		t.Fatalf("NewLLMProvider: %v", err)
	}
	if _, err := p.Chat(ctx, "which film is this?"); !errors.Is(err, context.Canceled) {
		t.Fatalf("chat did not honour the cancelled context: %v", err)
	}
}

func TestIdentificationChatRendersTheResult(t *testing.T) {
	executor := IdentificationChat(&fakeIdentification{identify: func(prompt string) (*llm.IdentificationResult, error) {
		if prompt != "matrix.1999.mkv" {
			return nil, errors.New("prompt was not passed through")
		}
		return &llm.IdentificationResult{
			Title:      "The Matrix",
			Year:       1999,
			Confidence: 0.95,
			Reasoning:  "the filename carries the release year",
		}, nil
	}})

	got, err := executor.Chat(context.Background(), "matrix.1999.mkv")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{"The Matrix", "(1999)", "0.95", "release year"} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered answer is missing %q: %q", want, got)
		}
	}
}

func TestIdentificationChatErrors(t *testing.T) {
	t.Run("nil engine", func(t *testing.T) {
		_, err := IdentificationChat(nil).Chat(context.Background(), "x")
		if err == nil || !strings.Contains(err.Error(), "nil") {
			t.Fatalf("expected a nil-engine error, got %v", err)
		}
	})

	t.Run("engine failure is propagated", func(t *testing.T) {
		executor := IdentificationChat(&fakeIdentification{identify: func(string) (*llm.IdentificationResult, error) {
			return nil, errors.New("all LLM providers failed")
		}})
		if _, err := executor.Chat(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "all LLM providers failed") {
			t.Fatalf("expected the engine error, got %v", err)
		}
	})

	t.Run("nil result is an error rather than an empty answer", func(t *testing.T) {
		executor := IdentificationChat(&fakeIdentification{identify: func(string) (*llm.IdentificationResult, error) {
			return nil, nil
		}})
		if _, err := executor.Chat(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "no result") {
			t.Fatalf("expected a no-result error, got %v", err)
		}
	})
}

// TestIdentificationChatHonoursCancellation proves the adapter, not the engine, owns
// cancellation: the identification engine has no context parameter, so the call must be
// abandoned rather than waited on.
func TestIdentificationChatHonoursCancellation(t *testing.T) {
	started := make(chan struct{})
	unblock := make(chan struct{})
	t.Cleanup(func() { close(unblock) })

	executor := IdentificationChat(&fakeIdentification{identify: func(string) (*llm.IdentificationResult, error) {
		close(started)
		<-unblock
		return &llm.IdentificationResult{Title: "Too Late"}, nil
	}})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-started
		cancel()
	}()

	_, err := executor.Chat(ctx, "slow prompt")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestRenderIdentification(t *testing.T) {
	tests := []struct {
		name   string
		result *llm.IdentificationResult
		want   string
	}{
		{
			name:   "everything present",
			result: &llm.IdentificationResult{Title: "The Matrix", Year: 1999, Confidence: 0.9, Reasoning: "obvious"},
			want:   "The Matrix (1999) [confidence 0.90]: obvious",
		},
		{
			name:   "no title is stated rather than left blank",
			result: &llm.IdentificationResult{},
			want:   "no title identified",
		},
		{
			name:   "missing year and reasoning are omitted",
			result: &llm.IdentificationResult{Title: "Heat", Confidence: 0.5},
			want:   "Heat [confidence 0.50]",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := renderIdentification(test.result); got != test.want {
				t.Fatalf("renderIdentification = %q, want %q", got, test.want)
			}
		})
	}
}

// TestLLMChatRespectsAParentDeadline covers the ordinary timeout path a scan relies on:
// a slow executor must not keep the caller past its deadline.
func TestLLMChatRespectsAParentDeadline(t *testing.T) {
	executor := &fakeChatExecutor{chat: func(ctx context.Context, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}}
	p, err := NewLLMProvider(executor, nil)
	if err != nil {
		t.Fatalf("NewLLMProvider: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := p.Chat(ctx, "which film is this?"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected the deadline to reach the executor, got %v", err)
	}
}
