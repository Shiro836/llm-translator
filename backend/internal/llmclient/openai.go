package llmclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// OpenAI is a generic OpenAI-compatible **chat completions** client
// (api_type "openai-chat", §3.12). The agent loop speaks the Responses API
// now; this client stays for OpenAI-compatible providers that only offer
// /chat/completions, and converts the provider-neutral items to and from chat
// messages.
type OpenAI struct {
	baseURL string
	apiKey  string
	model   string
	// options is the endpoint's options JSONB. Its top-level keys are merged
	// into every request body as-is (§3.7: DeepSeek's "thinking" /
	// "reasoning_effort"). Nothing is defaulted and nothing is dropped.
	options json.RawMessage
	client  *http.Client
}

func NewOpenAI(baseURL, apiKey, model string, options json.RawMessage) *OpenAI {
	return &OpenAI{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		apiKey:  apiKey,
		model:   model,
		options: options,
		client:  &http.Client{Timeout: 300 * time.Second},
	}
}

const maxRetries = 3

// reservedFields are set by the client itself; an endpoint's options may not
// silently redefine them. The token-limit VALUE always comes from the
// endpoint's max_output_tokens (§3.7) — only its FIELD NAME is configurable,
// via tokenLimitFieldOption below.
var reservedFields = []string{"model", "messages", "max_tokens", "max_completion_tokens", "tools", "parallel_tool_calls"}

// tokenLimitFieldOption is the endpoint-options key naming the request field
// that carries the output-token limit (B-68). Providers disagree and there is
// no safe default to guess:
//
//   - OpenAI's current models REJECT the legacy "max_tokens";
//   - z.ai (GLM-5.3-Flash) silently IGNORES "max_completion_tokens" — asked for
//     30, answered with 671 (probed 2026-08-27) — i.e. it would run at the
//     provider's default cap, exactly the silent-limit failure §3.7 forbids.
//
// So it is explicit config: absent → "max_completion_tokens" (the documented
// behaviour of this dialect), present → must name one of the two fields.
const tokenLimitFieldOption = "token_limit_field"

const (
	fieldMaxCompletionTokens = "max_completion_tokens"
	fieldMaxTokens           = "max_tokens"
)

// retainReasoningOption is the endpoint-options key that makes this client
// replay the model's own reasoning_content on the assistant messages it
// rebuilds (B-71).
//
// z.ai's "Preserved Thinking" (docs.z.ai, thinking mode) is switched on with
// {"thinking":{"clear_thinking":false}}, and the docs make it a CLIENT
// obligation: "To enable Preserved Thinking, you must forward the full,
// unmodified, and correctly ordered historical reasoning_content in messages.
// Missing, truncated, rewritten, or reordered blocks may degrade performance
// or prevent the feature from taking effect." The same page says of
// interleaved thinking with tools: "thinking blocks should be explicitly
// preserved and returned together with the tool results."
//
// It is explicit config, not a guess from the provider name: absent → the
// reasoning is dropped (what every other provider on this dialect expects and
// what this client always did), present → must be a boolean.
const retainReasoningOption = "retain_reasoning"

// clientOptions are endpoint-options keys consumed by THIS client. They are
// stripped from the options before the rest is merged into the request body —
// a client knob must never reach the provider as a request field.
type clientOptions struct {
	limitField      string
	retainReasoning bool
}

// splitClientOptions reads the client-side knobs out of the endpoint options
// and returns them plus the options WITHOUT those keys.
func splitClientOptions(options json.RawMessage) (clientOptions, json.RawMessage, error) {
	// No fallback for the VALUE, only for the field name (§3.7 / B-68).
	opts := clientOptions{limitField: fieldMaxCompletionTokens}
	if len(options) == 0 {
		return opts, options, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(options, &m); err != nil {
		return clientOptions{}, nil, fmt.Errorf("endpoint options are not a JSON object: %w", err)
	}
	changed := false
	if raw, ok := m[tokenLimitFieldOption]; ok {
		var field string
		if err := json.Unmarshal(raw, &field); err != nil {
			return clientOptions{}, nil, fmt.Errorf("endpoint option %q must be a string naming %q or %q, got %s",
				tokenLimitFieldOption, fieldMaxCompletionTokens, fieldMaxTokens, raw)
		}
		if field != fieldMaxCompletionTokens && field != fieldMaxTokens {
			return clientOptions{}, nil, fmt.Errorf("endpoint option %q must be %q or %q, got %q",
				tokenLimitFieldOption, fieldMaxCompletionTokens, fieldMaxTokens, field)
		}
		opts.limitField = field
		delete(m, tokenLimitFieldOption)
		changed = true
	}
	if raw, ok := m[retainReasoningOption]; ok {
		if err := json.Unmarshal(raw, &opts.retainReasoning); err != nil {
			return clientOptions{}, nil, fmt.Errorf("endpoint option %q must be a boolean, got %s",
				retainReasoningOption, raw)
		}
		delete(m, retainReasoningOption)
		changed = true
	}
	if !changed {
		return opts, options, nil
	}
	rest, err := json.Marshal(m)
	if err != nil {
		return clientOptions{}, nil, fmt.Errorf("re-encode endpoint options: %w", err)
	}
	return opts, rest, nil
}

func (c *OpenAI) Complete(ctx context.Context, req *Request) (*Response, error) {
	// No fallback: the output limit comes from the endpoint (§3.7).
	if req.MaxOutputTokens <= 0 {
		return nil, fmt.Errorf("chat completion: max_tokens is required (endpoint max_output_tokens)")
	}

	// B-68/B-71: the client-side knobs are the endpoint's explicit choice.
	// Validated before anything is sent, so a misconfigured endpoint costs no
	// provider call.
	clientOpts, options, err := splitClientOptions(c.options)
	if err != nil {
		return nil, fmt.Errorf("chat completion: %w", err)
	}

	messages, err := itemsToMessages(req.Instructions, req.Input, clientOpts.retainReasoning)
	if err != nil {
		return nil, err
	}

	body := map[string]any{
		"model":    c.model,
		"messages": messages,
		// Default max_completion_tokens: OpenAI rejects legacy max_tokens for
		// current models; DeepSeek accepts both (verified 2026-08-17).
		clientOpts.limitField: req.MaxOutputTokens,
	}
	if len(req.Tools) > 0 {
		body["tools"] = req.Tools
		body["parallel_tool_calls"] = true
	}
	if err := applyEndpointOptions(body, options, reservedFields); err != nil {
		return nil, err
	}

	var raw json.RawMessage
	var lastErr error

	for attempt := range maxRetries {
		raw, lastErr = c.doRequest(ctx, body)
		if lastErr == nil {
			break
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("chat completion: %w", ctx.Err())
		}
		wait := time.Duration(attempt+1) * 15 * time.Second
		slog.Warn("LLM call failed, retrying",
			"attempt", attempt+1,
			"error", lastErr,
			"wait", wait,
		)
		time.Sleep(wait)
	}
	if lastErr != nil {
		return nil, fmt.Errorf("chat completion after %d retries: %w", maxRetries, lastErr)
	}

	return c.parseResponse(raw, clientOpts.retainReasoning)
}

func (c *OpenAI) doRequest(ctx context.Context, body any) (json.RawMessage, error) {
	reqBody, _ := json.Marshal(body)
	url := c.baseURL + "/chat/completions"

	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	data, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		msg := string(data)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}

	return data, nil
}

func (c *OpenAI) parseResponse(data json.RawMessage, retainReasoning bool) (*Response, error) {
	var raw struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
				// ReasoningContent is the model's thinking (DeepSeek /
				// reasoning models). It is never part of the answer — read
				// only so it can be logged instead of silently vanishing.
				ReasoningContent string         `json:"reasoning_content"`
				ToolCalls        []chatToolCall `json:"tool_calls,omitempty"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int `json:"prompt_tokens"`
			CompletionTokens    int `json:"completion_tokens"`
			TotalTokens         int `json:"total_tokens"`
			PromptTokensDetails *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			CompletionTokensDetails *struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
	}

	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}
	if len(raw.Choices) == 0 {
		return nil, fmt.Errorf("no choices in response")
	}

	cached := 0
	if raw.Usage.PromptTokensDetails != nil {
		cached = raw.Usage.PromptTokensDetails.CachedTokens
	}
	reasoning := 0
	if raw.Usage.CompletionTokensDetails != nil {
		reasoning = raw.Usage.CompletionTokensDetails.ReasoningTokens
	}

	choice := raw.Choices[0]

	// Rebuild the answer as provider-neutral items so the loop's history and
	// the Responses client's history have the same shape.
	var items []Item
	if choice.Message.ReasoningContent != "" {
		if retainReasoning {
			// B-71: the thinking becomes a history item so the next turn can
			// replay it on the SAME assistant message (it is emitted first,
			// before the text and the tool calls of this turn).
			slog.Info("reasoning content retained",
				"len", len(choice.Message.ReasoningContent),
				"reasoning_tokens", reasoning,
			)
			items = append(items, chatReasoningItem(choice.Message.ReasoningContent))
		} else {
			slog.Info("reasoning content ignored",
				"len", len(choice.Message.ReasoningContent),
				"reasoning_tokens", reasoning,
			)
		}
	}
	if choice.Message.Content != "" {
		items = append(items, AssistantTextItem(choice.Message.Content))
	}
	var calls []ToolCall
	for _, tc := range choice.Message.ToolCalls {
		items = append(items, mustItem(map[string]any{
			"type":      "function_call",
			"call_id":   tc.ID,
			"name":      tc.Function.Name,
			"arguments": tc.Function.Arguments,
		}))
		calls = append(calls, ToolCall{CallID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
	}

	return &Response{
		OutputItems: items,
		Text:        choice.Message.Content,
		ToolCalls:   calls,
		Truncated:   choice.FinishReason == "length",
		Usage: Usage{
			PromptTokens:     raw.Usage.PromptTokens,
			CompletionTokens: raw.Usage.CompletionTokens,
			TotalTokens:      raw.Usage.TotalTokens,
			CachedTokens:     cached,
			ReasoningTokens:  reasoning,
		},
	}, nil
}

// ---- chat-completions wire types and item conversion ----

// chatToolCall is the chat-completions tool-call shape.
type chatToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// chatMessage is a chat-completions message.
type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// ReasoningContent replays the model's own thinking on an assistant turn
	// (B-71). Only sent when the endpoint asks for it (retain_reasoning).
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	ToolCalls        []chatToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
}

// itemTypeChatReasoning is the history item carrying one assistant turn's
// reasoning_content (B-71). It is deliberately NOT the Responses API's
// "reasoning" item: that one has a different shape, this dialect genuinely
// cannot express it, and it must keep failing loudly (§3.12).
const itemTypeChatReasoning = "chat_reasoning"

// chatReasoningItem wraps the reasoning_content of one assistant turn.
func chatReasoningItem(text string) Item {
	return mustItem(map[string]any{
		"type":              itemTypeChatReasoning,
		"reasoning_content": text,
	})
}

const (
	roleSystem    = "system"
	roleUser      = "user"
	roleAssistant = "assistant"
	roleTool      = "tool"
)

// itemsToMessages converts the provider-neutral history into chat messages.
// Assistant text and the function calls that belong to the same turn are
// merged back into one assistant message. Item types chat completions cannot
// express (Responses-API reasoning items) are a hard error, not something to
// drop silently.
//
// retainReasoning mirrors the endpoint's retain_reasoning option (B-71): with
// it on, a chat_reasoning item is replayed as the assistant message's
// reasoning_content; with it off no such item can exist in the history, and
// one that does is a wiring bug — it is reported, never dropped.
func itemsToMessages(instructions string, items []Item, retainReasoning bool) ([]chatMessage, error) {
	var msgs []chatMessage
	if instructions != "" {
		msgs = append(msgs, chatMessage{Role: roleSystem, Content: instructions})
	}
	// assistantIdx points at the assistant message currently being built, or -1.
	assistantIdx := -1
	for _, it := range items {
		var head struct {
			Type string `json:"type"`
			Role string `json:"role"`
		}
		if err := json.Unmarshal(it, &head); err != nil {
			return nil, fmt.Errorf("chat completion: parse history item: %w", err)
		}
		switch head.Type {
		case "message":
			text, err := itemText(it)
			if err != nil {
				return nil, err
			}
			switch head.Role {
			case roleAssistant:
				if assistantIdx >= 0 {
					msgs[assistantIdx].Content += text
					continue
				}
				msgs = append(msgs, chatMessage{Role: roleAssistant, Content: text})
				assistantIdx = len(msgs) - 1
			case roleUser, roleSystem:
				msgs = append(msgs, chatMessage{Role: head.Role, Content: text})
				assistantIdx = -1
			default:
				return nil, fmt.Errorf("chat completion: unsupported message role %q", head.Role)
			}
		case itemTypeChatReasoning:
			if !retainReasoning {
				return nil, fmt.Errorf("chat completion: history carries a %q item but the endpoint does not set %q",
					itemTypeChatReasoning, retainReasoningOption)
			}
			var r struct {
				ReasoningContent string `json:"reasoning_content"`
			}
			if err := json.Unmarshal(it, &r); err != nil {
				return nil, fmt.Errorf("chat completion: parse %s item: %w", itemTypeChatReasoning, err)
			}
			// The thinking belongs to the assistant turn it was produced in, so
			// it opens (or joins) that turn's message — the text and the tool
			// calls that follow merge into the same one.
			if assistantIdx < 0 {
				msgs = append(msgs, chatMessage{Role: roleAssistant})
				assistantIdx = len(msgs) - 1
			}
			msgs[assistantIdx].ReasoningContent += r.ReasoningContent
		case "function_call":
			var call struct {
				CallID    string `json:"call_id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			}
			if err := json.Unmarshal(it, &call); err != nil {
				return nil, fmt.Errorf("chat completion: parse function_call item: %w", err)
			}
			if assistantIdx < 0 {
				msgs = append(msgs, chatMessage{Role: roleAssistant})
				assistantIdx = len(msgs) - 1
			}
			var tc chatToolCall
			tc.ID = call.CallID
			tc.Type = "function"
			tc.Function.Name = call.Name
			tc.Function.Arguments = call.Arguments
			msgs[assistantIdx].ToolCalls = append(msgs[assistantIdx].ToolCalls, tc)
		case "function_call_output":
			var out struct {
				CallID string `json:"call_id"`
				Output string `json:"output"`
			}
			if err := json.Unmarshal(it, &out); err != nil {
				return nil, fmt.Errorf("chat completion: parse function_call_output item: %w", err)
			}
			msgs = append(msgs, chatMessage{Role: roleTool, Content: out.Output, ToolCallID: out.CallID})
			assistantIdx = -1
		default:
			// No fallback: an item this dialect cannot carry must not be dropped.
			return nil, fmt.Errorf("chat completion: cannot represent history item of type %q — use api_type openai or deepseek (Responses API)", head.Type)
		}
	}
	return msgs, nil
}

// itemText joins the text parts of a message item (input_text / output_text).
func itemText(it Item) (string, error) {
	var msg struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(it, &msg); err != nil {
		return "", fmt.Errorf("chat completion: parse message item: %w", err)
	}
	var sb strings.Builder
	for _, part := range msg.Content {
		switch part.Type {
		case "input_text", "output_text":
			sb.WriteString(part.Text)
		}
	}
	return sb.String(), nil
}
