package domain

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type LLMEndpoint struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	BaseURL string    `json:"base_url"`
	APIKey  string    `json:"api_key,omitempty"`
	// APIType selects the dialect (§3.12); there is no default:
	//   "openai", "deepseek" — Responses API, POST {base_url}/responses.
	//     Both providers take reasoning effort in Options as
	//     {"reasoning":{"effort":"low"}}. "deepseek" is a compat alias for
	//     rows created before §3.7 and behaves exactly like "openai".
	//   "openai-chat"        — legacy chat completions, for OpenAI-compatible
	//     providers without /responses.
	//   "qwen-mt"            — the dedicated machine-translation client.
	APIType          string `json:"api_type"`
	ModelName        string `json:"model_name"`
	MaxContextTokens *int   `json:"max_context_tokens,omitempty"`
	// MaxOutputTokens is the per-call output limit sent as max_tokens (§3.7).
	// Required — there is no default anywhere in the stack.
	MaxOutputTokens int             `json:"max_output_tokens"`
	MaxConcurrent   int             `json:"max_concurrent"`
	Options         json.RawMessage `json:"options"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type CreateEndpointParams struct {
	Name             string          `json:"name"`
	BaseURL          string          `json:"base_url"`
	APIKey           string          `json:"api_key"`
	APIType          string          `json:"api_type"`
	ModelName        string          `json:"model_name"`
	MaxContextTokens *int            `json:"max_context_tokens,omitempty"`
	MaxOutputTokens  int             `json:"max_output_tokens"`
	MaxConcurrent    int             `json:"max_concurrent"`
	Options          json.RawMessage `json:"options,omitempty"`
}

type UpdateEndpointParams struct {
	Name             *string         `json:"name,omitempty"`
	BaseURL          *string         `json:"base_url,omitempty"`
	APIKey           *string         `json:"api_key,omitempty"`
	ModelName        *string         `json:"model_name,omitempty"`
	MaxContextTokens *int            `json:"max_context_tokens,omitempty"`
	MaxOutputTokens  *int            `json:"max_output_tokens,omitempty"`
	MaxConcurrent    *int            `json:"max_concurrent,omitempty"`
	Options          json.RawMessage `json:"options,omitempty"`
}
