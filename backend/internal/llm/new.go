package llm

import (
	"errors"
	"fmt"

	"github.com/Se-Gu/campaignify/backend/internal/platform"
)

// New returns the Client that cfg.Provider selects (cmd/api, cmd/eval).
// platform.LoadFrom already chose the provider: anthropic when
// ANTHROPIC_API_KEY is set (LLM_PROVIDER overrides), else mock.
func New(cfg platform.LLMConfig, clock platform.Clock) (Client, error) {
	switch cfg.Provider {
	case platform.LLMProviderMock:
		return NewMock(clock, cfg.MockChunkDelay), nil
	case platform.LLMProviderAnthropic:
		if !cfg.APIKey.IsSet() && !cfg.AuthToken.IsSet() {
			return nil, errors.New("llm: the anthropic provider needs ANTHROPIC_API_KEY or ANTHROPIC_AUTH_TOKEN")
		}
		if cfg.Model == "" {
			return nil, errors.New("llm: the anthropic provider needs ANTHROPIC_MODEL")
		}
		return NewAnthropic(cfg), nil
	}
	return nil, fmt.Errorf("llm: unknown provider %q", cfg.Provider)
}
