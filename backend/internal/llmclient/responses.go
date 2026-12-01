package llmclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Responses is a stateless client for the OpenAI Responses API (§3.12).
// OpenAI and DeepSeek both speak it; nothing is stored server-side
// (`store:false`, no `previous_response_id`), so the whole conversation is
// re-sent every turn as `input` items.
type Responses struct {
	baseURL string
	apiKey  string
	model   string
	// options is the endpoint's options JSONB, merged into every request body
	// as top-level fields (e.g. {"reasoning":{"effort":"low"}}). Nothing is
	// defaulted and nothing is dropped.
	options json.RawMessage
	client  *http.Client
}

func NewResponses(baseURL, apiKey, model string, options json.RawMessage) *Responses {
	return &Responses{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		apiKey:  apiKey,
		model:   model,
		options: options,
		client:  &http.Client{Timeout: 300 * time.Second},
	}
}

// responsesReservedFields are set by the client itself; an endpoint's options
// may not silently redefine them.
var responsesReservedFields = []string{"model", "instructions", "input", "tools", "max_output_tokens", "store"}

// responsesTool is the flat function-tool shape the Responses API expects
// (no nested "function" object, unlike chat completions).
type responsesTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Strict      bool            `json:"strict"`
}

func (c *Responses) Complete(ctx context.Context, req *Request) (*Response, error) {
	// No fallback: the output limit comes from the endpoint (§3.7).
	if req.MaxOutputTokens <= 0 {
		return nil, fmt.Errorf("responses: max_output_tokens is required (endpoint max_output_tokens)")
	}

	input := req.Input
	if input == nil {
		input = []Item{}
	}
	body := map[string]any{
		"model":             c.model,
		"input":             input,
		"max_output_tokens": req.MaxOutputTokens,
		"store":             false,
	}
	if req.Instructions != "" {
		body["instructions"] = req.Instructions
	}
	if len(req.Tools) > 0 {
		tools := make([]responsesTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, responsesTool{
				Type:        "function",
				Name:        t.Function.Name,
				Description: t.Function.Description,
				Parameters:  t.Function.Parameters,
				Strict:      false,
			})
		}
		body["tools"] = tools
	}
	if err := applyEndpointOptions(body, c.options, responsesReservedFields); err != nil {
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
			return nil, fmt.Errorf("responses: %w", ctx.Err())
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
		return nil, fmt.Errorf("responses after %d retries: %w", maxRetries, lastErr)
	}

	return parseResponsesBody(raw)
}

func (c *Responses) doRequest(ctx context.Context, body any) (json.RawMessage, error) {
	reqBody, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	url := c.baseURL + "/responses"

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

	data, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, fmt.Errorf("read response: %w", readErr)
	}

	if resp.StatusCode != http.StatusOK {
		msg := string(data)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}

	return data, nil
}

// parseResponsesBody turns one Responses API answer into a Response. Every
// output item is kept verbatim for the next turn's echo; message and
// function_call items are additionally decoded into Text / ToolCalls.
func parseResponsesBody(data json.RawMessage) (*Response, error) {
	var raw struct {
		Status            string            `json:"status"`
		Output            []json.RawMessage `json:"output"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Error *struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
		Usage struct {
			InputTokens        int `json:"input_tokens"`
			OutputTokens       int `json:"output_tokens"`
			TotalTokens        int `json:"total_tokens"`
			InputTokensDetails *struct {
				CachedTokens int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
			OutputTokensDetails *struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}
	if raw.Error != nil && raw.Error.Message != "" {
		slog.Error("responses API returned an error object", "code", raw.Error.Code, "message", raw.Error.Message)
		return nil, fmt.Errorf("responses: %s (%s)", raw.Error.Message, raw.Error.Code)
	}

	out := &Response{}
	var text strings.Builder
	for _, item := range raw.Output {
		out.OutputItems = append(out.OutputItems, Item(item))

		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(item, &head); err != nil {
			return nil, fmt.Errorf("parse output item: %w", err)
		}
		switch head.Type {
		case "message":
			var msg struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if err := json.Unmarshal(item, &msg); err != nil {
				return nil, fmt.Errorf("parse message item: %w", err)
			}
			for _, part := range msg.Content {
				if part.Type == "output_text" {
					text.WriteString(part.Text)
				}
			}
		case "function_call":
			var call struct {
				CallID    string `json:"call_id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			}
			if err := json.Unmarshal(item, &call); err != nil {
				return nil, fmt.Errorf("parse function_call item: %w", err)
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{
				CallID: call.CallID, Name: call.Name, Arguments: call.Arguments,
			})
		}
		// Any other item type (reasoning, …) is opaque: echoed, never decoded.
	}
	out.Text = text.String()

	// Verified live on both providers (2026-08-18): a response that hit the
	// output budget comes back as status "incomplete" with
	// incomplete_details.reason == "max_output_tokens".
	if raw.Status == "incomplete" && raw.IncompleteDetails != nil {
		if raw.IncompleteDetails.Reason == "max_output_tokens" {
			out.Truncated = true
		} else {
			slog.Error("responses incomplete for another reason",
				"reason", raw.IncompleteDetails.Reason,
				"output_items", len(raw.Output),
			)
		}
	}

	cached := 0
	if raw.Usage.InputTokensDetails != nil {
		cached = raw.Usage.InputTokensDetails.CachedTokens
	}
	reasoning := 0
	if raw.Usage.OutputTokensDetails != nil {
		reasoning = raw.Usage.OutputTokensDetails.ReasoningTokens
	}
	out.Usage = Usage{
		PromptTokens:     raw.Usage.InputTokens,
		CompletionTokens: raw.Usage.OutputTokens,
		TotalTokens:      raw.Usage.TotalTokens,
		CachedTokens:     cached,
		ReasoningTokens:  reasoning,
	}
	return out, nil
}

// applyEndpointOptions merges an endpoint's options JSONB into the request body.
func applyEndpointOptions(body map[string]any, options json.RawMessage, reserved []string) error {
	if len(options) == 0 {
		return nil
	}
	var extra map[string]json.RawMessage
	if err := json.Unmarshal(options, &extra); err != nil {
		return fmt.Errorf("endpoint options are not a JSON object: %w", err)
	}
	for k, v := range extra {
		if slices.Contains(reserved, k) {
			return fmt.Errorf("endpoint options may not set %q — it is controlled by the client", k)
		}
		body[k] = v
	}
	return nil
}
