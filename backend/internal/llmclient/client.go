package llmclient

import (
	"context"
	"encoding/json"
	"fmt"
)

// Item is one conversation item in the provider-neutral history the agent loop
// keeps (§3.12). It is an opaque provider payload: the Responses client hands
// back the model's `output` items verbatim so they can be echoed on the next
// turn (reasoning items included — echoing them is mandatory for a turn that
// contains function calls), and the chat-completions client converts to and
// from chat messages.
//
// The canonical shape is the Responses API item shape; the helpers below build
// the three items callers ever need to construct themselves.
type Item json.RawMessage

// MarshalJSON emits the item verbatim. (A defined type does not inherit
// json.RawMessage's methods, so it has to be spelled out.)
func (i Item) MarshalJSON() ([]byte, error) {
	if len(i) == 0 {
		return []byte("null"), nil
	}
	return i, nil
}

func (i *Item) UnmarshalJSON(b []byte) error {
	if i == nil {
		return fmt.Errorf("llmclient.Item: UnmarshalJSON on nil pointer")
	}
	*i = append((*i)[0:0], b...)
	return nil
}

func mustItem(v any) Item {
	b, err := json.Marshal(v)
	if err != nil {
		// The inputs are plain strings; marshalling them cannot fail.
		panic(fmt.Sprintf("llmclient: build item: %v", err))
	}
	return Item(b)
}

// UserItem is a user turn.
func UserItem(text string) Item {
	return mustItem(map[string]any{
		"type": "message",
		"role": "user",
		"content": []any{
			map[string]any{"type": "input_text", "text": text},
		},
	})
}

// AssistantTextItem is an assistant turn carrying plain text.
func AssistantTextItem(text string) Item {
	return mustItem(map[string]any{
		"type": "message",
		"role": "assistant",
		"content": []any{
			map[string]any{"type": "output_text", "text": text},
		},
	})
}

// FunctionOutputItem is the result of one executed tool call.
func FunctionOutputItem(callID, output string) Item {
	return mustItem(map[string]any{
		"type":    "function_call_output",
		"call_id": callID,
		"output":  output,
	})
}

// ToolCall is a function call the model asked for.
type ToolCall struct {
	CallID    string
	Name      string
	Arguments string
}

// Tool defines a tool the model can call. The nested shape is the one chat
// completions wants; the Responses client flattens it.
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction describes a callable function.
type ToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Request is one model call.
type Request struct {
	// Instructions is the system prompt (Responses `instructions`; a system
	// message for chat completions).
	Instructions string
	// Input is the conversation so far, oldest first.
	Input []Item
	Tools []Tool
	// MaxOutputTokens is the endpoint's max_output_tokens (§3.7). Required.
	MaxOutputTokens int
}

// Response is the result of one model call.
type Response struct {
	// OutputItems are the provider's own output items. The caller appends them
	// to the history verbatim — never re-serialised from Text/ToolCalls.
	OutputItems []Item
	// Text is the assistant's visible answer (all output_text parts joined).
	Text      string
	ToolCalls []ToolCall
	// Truncated means the model ran into max_output_tokens.
	Truncated bool
	Usage     Usage
}

// Usage tracks token consumption.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	CachedTokens     int `json:"cached_tokens"`
	// ReasoningTokens is reported separately when the API sends it; providers
	// already count those inside CompletionTokens, so it is informational only.
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
}

// Client is the interface for LLM API calls.
type Client interface {
	Complete(ctx context.Context, req *Request) (*Response, error)
}
