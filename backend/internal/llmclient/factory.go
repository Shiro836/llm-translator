package llmclient

import (
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
)

// FromEndpoint creates the client for an endpoint (§3.12).
//
//   - "openai", "deepseek": the Responses API (POST {base_url}/responses).
//     Both providers speak it, both take reasoning effort as
//     {"reasoning":{"effort":…}} in the endpoint options (verified live
//     2026-08-18). "deepseek" is a compat alias for endpoint rows created
//     before §3.7; it selects the same client as "openai".
//   - "openai-chat": legacy chat completions, for OpenAI-compatible providers
//     that do not offer /responses.
//
// No fallback: any other api_type is a configuration error.
func FromEndpoint(ep *domain.LLMEndpoint) (Client, error) {
	switch ep.APIType {
	case "openai", "deepseek":
		return NewResponses(ep.BaseURL, ep.APIKey, ep.ModelName, ep.Options), nil
	case "openai-chat":
		return NewOpenAI(ep.BaseURL, ep.APIKey, ep.ModelName, ep.Options), nil
	default:
		return nil, fmt.Errorf("llmclient: unsupported api_type %q for endpoint %q (want openai, deepseek or openai-chat)", ep.APIType, ep.Name)
	}
}
