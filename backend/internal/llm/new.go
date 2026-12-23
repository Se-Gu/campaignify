package llm

import (
	"errors"
	"fmt"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
)

// ErrAnthropicNotBuilt is returned in Wave 1, before the Anthropic client
// exists: with ANTHROPIC_API_KEY set the binaries refuse to start instead
// of silently falling back to the mock.
var ErrAnthropicNotBuilt = errors.New("llm: the anthropic client is not implemented yet (Wave 2); unset ANTHROPIC_API_KEY or set LLM_PROVIDER=mock")

// New returns the Client that cfg.Provider selects (cmd/api, cmd/eval).
func New(cfg platform.LLMConfig, clock platform.Clock) (Client, error) {
	switch cfg.Provider {
	case platform.LLMProviderMock:
		return NewMock(clock, cfg.MockChunkDelay), nil
	case platform.LLMProviderAnthropic:
		return nil, ErrAnthropicNotBuilt
	}
	return nil, fmt.Errorf("llm: unknown provider %q", cfg.Provider)
}
