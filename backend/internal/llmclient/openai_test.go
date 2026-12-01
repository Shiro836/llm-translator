package llmclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// captureServer answers one chat completion and records the request body.
func captureServer(t *testing.T, reply string) (*httptest.Server, *map[string]any) {
	t.Helper()
	body := map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %q, want /chat/completions", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, &body
}

const plainReply = `{"choices":[{"message":{"content":"привет"},"finish_reason":"stop"}],
	"usage":{"prompt_tokens":10,"completion_tokens":3,"total_tokens":13}}`

func TestOpenAISendsMaxTokens(t *testing.T) {
	srv, body := captureServer(t, plainReply)
	c := NewOpenAI(srv.URL, "sk-test", "deepseek-v4-flash", nil)

	resp, err := c.Complete(context.Background(), &Request{
		Input:           []Item{UserItem("hi")},
		MaxOutputTokens: 32768,
	})
	if err != nil {
		t.Fatalf("chat completion: %v", err)
	}
	// OpenAI rejects the legacy max_tokens for current models; DeepSeek accepts
	// max_completion_tokens too (verified 2026-08-17), so it is sent universally.
	if got := (*body)["max_completion_tokens"]; got != float64(32768) {
		t.Errorf("max_completion_tokens = %v, want 32768", got)
	}
	if _, legacy := (*body)["max_tokens"]; legacy {
		t.Errorf("legacy max_tokens must not be sent")
	}
	if got := (*body)["model"]; got != "deepseek-v4-flash" {
		t.Errorf("model = %v", got)
	}
	if resp.Text != "привет" {
		t.Errorf("content = %q", resp.Text)
	}
}

// No fallback: the caller must say how many output tokens the endpoint allows.
func TestOpenAIRequiresMaxTokens(t *testing.T) {
	srv, _ := captureServer(t, plainReply)
	c := NewOpenAI(srv.URL, "sk-test", "m", nil)

	_, err := c.Complete(context.Background(), &Request{
		Input: []Item{UserItem("hi")},
	})
	if err == nil {
		t.Fatal("expected an error when MaxTokens is unset")
	}
	if !strings.Contains(err.Error(), "max_tokens") {
		t.Errorf("error = %v, want it to name max_tokens", err)
	}
}

// §3.7: the endpoint's options JSONB is passed through as top-level request
// fields (DeepSeek's thinking / reasoning_effort), with no defaults.
func TestOpenAIPassesEndpointOptionsThrough(t *testing.T) {
	srv, body := captureServer(t, plainReply)
	opts := json.RawMessage(`{"thinking":{"type":"disabled"},"reasoning_effort":"low"}`)
	c := NewOpenAI(srv.URL, "sk-test", "deepseek-v4-flash", opts)

	if _, err := c.Complete(context.Background(), &Request{
		Input:           []Item{UserItem("hi")},
		MaxOutputTokens: 100,
	}); err != nil {
		t.Fatalf("chat completion: %v", err)
	}
	if got := (*body)["reasoning_effort"]; got != "low" {
		t.Errorf("reasoning_effort = %v, want low", got)
	}
	thinking, ok := (*body)["thinking"].(map[string]any)
	if !ok || thinking["type"] != "disabled" {
		t.Errorf("thinking = %v, want {type: disabled}", (*body)["thinking"])
	}
}

func TestOpenAIWithoutOptionsSendsNoExtraFields(t *testing.T) {
	srv, body := captureServer(t, plainReply)
	c := NewOpenAI(srv.URL, "sk-test", "m", json.RawMessage(`{}`))

	if _, err := c.Complete(context.Background(), &Request{
		Input:           []Item{UserItem("hi")},
		MaxOutputTokens: 100,
	}); err != nil {
		t.Fatalf("chat completion: %v", err)
	}
	for _, k := range []string{"thinking", "reasoning_effort", "temperature"} {
		if _, ok := (*body)[k]; ok {
			t.Errorf("request carries %q although options are empty", k)
		}
	}
}

// Options may not silently override what the client itself controls.
func TestOpenAIRejectsReservedOption(t *testing.T) {
	srv, _ := captureServer(t, plainReply)
	c := NewOpenAI(srv.URL, "sk-test", "m", json.RawMessage(`{"max_completion_tokens":10}`))

	_, err := c.Complete(context.Background(), &Request{
		Input:           []Item{UserItem("hi")},
		MaxOutputTokens: 100,
	})
	if err == nil {
		t.Fatal("expected an error for a reserved options key")
	}
	if !strings.Contains(err.Error(), "max_completion_tokens") {
		t.Errorf("error = %v, want it to name the offending key", err)
	}
}

// B-68: some OpenAI-compatible providers only understand the legacy
// "max_tokens" and SILENTLY IGNORE "max_completion_tokens" (z.ai / GLM-5.3:
// asked for 30, got 671, 2026-08-27) — which would silently run at the
// provider's default cap and break §3.7. The field name is therefore explicit
// endpoint config, never guessed and never a fallback.
func TestChatClient_TokenLimitFieldOption(t *testing.T) {
	t.Run("option max_tokens sends the legacy field only", func(t *testing.T) {
		srv, body := captureServer(t, plainReply)
		opts := json.RawMessage(`{"token_limit_field":"max_tokens","reasoning_effort":"low"}`)
		c := NewOpenAI(srv.URL, "sk-test", "glm-5.3-flash", opts)

		if _, err := c.Complete(context.Background(), &Request{
			Input:           []Item{UserItem("hi")},
			MaxOutputTokens: 32768,
		}); err != nil {
			t.Fatalf("chat completion: %v", err)
		}
		if got := (*body)["max_tokens"]; got != float64(32768) {
			t.Errorf("max_tokens = %v, want 32768", got)
		}
		if _, ok := (*body)["max_completion_tokens"]; ok {
			t.Errorf("max_completion_tokens must not be sent when the option selects max_tokens")
		}
		// The knob is consumed by the client; it is not a provider request field.
		if _, ok := (*body)["token_limit_field"]; ok {
			t.Errorf("token_limit_field leaked into the request body")
		}
		// The other options still pass through untouched.
		if got := (*body)["reasoning_effort"]; got != "low" {
			t.Errorf("reasoning_effort = %v, want low", got)
		}
	})

	t.Run("explicit max_completion_tokens behaves like the default", func(t *testing.T) {
		srv, body := captureServer(t, plainReply)
		c := NewOpenAI(srv.URL, "sk-test", "m", json.RawMessage(`{"token_limit_field":"max_completion_tokens"}`))

		if _, err := c.Complete(context.Background(), &Request{
			Input:           []Item{UserItem("hi")},
			MaxOutputTokens: 4096,
		}); err != nil {
			t.Fatalf("chat completion: %v", err)
		}
		if got := (*body)["max_completion_tokens"]; got != float64(4096) {
			t.Errorf("max_completion_tokens = %v, want 4096", got)
		}
		if _, ok := (*body)["max_tokens"]; ok {
			t.Errorf("legacy max_tokens must not be sent")
		}
		if _, ok := (*body)["token_limit_field"]; ok {
			t.Errorf("token_limit_field leaked into the request body")
		}
	})

	t.Run("absent option keeps max_completion_tokens", func(t *testing.T) {
		srv, body := captureServer(t, plainReply)
		c := NewOpenAI(srv.URL, "sk-test", "m", json.RawMessage(`{"reasoning_effort":"low"}`))

		if _, err := c.Complete(context.Background(), &Request{
			Input:           []Item{UserItem("hi")},
			MaxOutputTokens: 100,
		}); err != nil {
			t.Fatalf("chat completion: %v", err)
		}
		if got := (*body)["max_completion_tokens"]; got != float64(100) {
			t.Errorf("max_completion_tokens = %v, want 100", got)
		}
		if _, ok := (*body)["max_tokens"]; ok {
			t.Errorf("legacy max_tokens must not be sent")
		}
	})

	// The limit VALUE stays the client's: reservedFields must still reject it,
	// whichever field name the option selects.
	t.Run("the option cannot smuggle in the limit value", func(t *testing.T) {
		srv, _ := captureServer(t, plainReply)
		c := NewOpenAI(srv.URL, "sk-test", "m", json.RawMessage(`{"token_limit_field":"max_tokens","max_tokens":10}`))

		_, err := c.Complete(context.Background(), &Request{
			Input:           []Item{UserItem("hi")},
			MaxOutputTokens: 100,
		})
		if err == nil {
			t.Fatal("expected an error: max_tokens is a reserved field")
		}
		if !strings.Contains(err.Error(), "max_tokens") {
			t.Errorf("error = %v, want it to name the offending key", err)
		}
	})
}

// No fallback: an unrecognised field name is a configuration error, not a
// silent reversion to the default.
func TestChatClient_TokenLimitFieldInvalidValueErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts string
	}{
		{"unknown name", `{"token_limit_field":"max_output_tokens"}`},
		{"empty string", `{"token_limit_field":""}`},
		{"not a string", `{"token_limit_field":123}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, body := captureServer(t, plainReply)
			c := NewOpenAI(srv.URL, "sk-test", "m", json.RawMessage(tc.opts))

			_, err := c.Complete(context.Background(), &Request{
				Input:           []Item{UserItem("hi")},
				MaxOutputTokens: 100,
			})
			if err == nil {
				t.Fatal("expected an error for an invalid token_limit_field")
			}
			if !strings.Contains(err.Error(), "token_limit_field") {
				t.Errorf("error = %v, want it to name token_limit_field", err)
			}
			// It must fail BEFORE spending a request on the provider.
			if len(*body) != 0 {
				t.Errorf("a request was sent despite the invalid option: %v", *body)
			}
		})
	}
}

// Reasoning models answer with reasoning_content next to content: the thinking
// is not part of the translation and must never end up in it.
func TestOpenAIIgnoresReasoningContent(t *testing.T) {
	const reply = `{"choices":[{"message":{"content":"перевод","reasoning_content":"сначала подумаю"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":10,"completion_tokens":40,"total_tokens":50,
		"completion_tokens_details":{"reasoning_tokens":25}}}`
	srv, _ := captureServer(t, reply)
	c := NewOpenAI(srv.URL, "sk-test", "m", nil)

	resp, err := c.Complete(context.Background(), &Request{
		Input:           []Item{UserItem("hi")},
		MaxOutputTokens: 100,
	})
	if err != nil {
		t.Fatalf("chat completion: %v", err)
	}
	if resp.Text != "перевод" {
		t.Errorf("content = %q, want only the answer", resp.Text)
	}
	if resp.Usage.CompletionTokens != 40 {
		t.Errorf("completion tokens = %d, want 40 (as reported)", resp.Usage.CompletionTokens)
	}
	if resp.Usage.ReasoningTokens != 25 {
		t.Errorf("reasoning tokens = %d, want 25", resp.Usage.ReasoningTokens)
	}
}

func TestOpenAIReportsTruncation(t *testing.T) {
	const reply = `{"choices":[{"message":{"content":"полов"},"finish_reason":"length"}],
		"usage":{"prompt_tokens":10,"completion_tokens":100,"total_tokens":110}}`
	srv, _ := captureServer(t, reply)
	c := NewOpenAI(srv.URL, "sk-test", "m", nil)

	resp, err := c.Complete(context.Background(), &Request{
		Input:           []Item{UserItem("hi")},
		MaxOutputTokens: 100,
	})
	if err != nil {
		t.Fatalf("chat completion: %v", err)
	}
	if !resp.Truncated {
		t.Error("finish_reason=length must set Truncated")
	}
}

// Item round trip: an assistant turn with a function call, the tool's output
// and a following user nudge must come back as chat messages the API accepts.
func TestOpenAIConvertsItemsToMessages(t *testing.T) {
	srv, body := captureServer(t, plainReply)
	c := NewOpenAI(srv.URL, "sk-test", "m", nil)

	call := mustItem(map[string]any{
		"type": "function_call", "call_id": "call_1", "name": "search", "arguments": `{"q":"x"}`,
	})
	_, err := c.Complete(context.Background(), &Request{
		Instructions: "системный промпт",
		Input: []Item{
			UserItem("переведи"),
			AssistantTextItem("сейчас поищу"),
			call,
			FunctionOutputItem("call_1", "нашёл"),
			UserItem("продолжай"),
		},
		MaxOutputTokens: 100,
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	msgs, _ := (*body)["messages"].([]any)
	if len(msgs) != 5 {
		t.Fatalf("messages = %d, want 5 (system, user, assistant+call, tool, user): %v", len(msgs), msgs)
	}
	roles := []string{"system", "user", "assistant", "tool", "user"}
	for i, want := range roles {
		m, _ := msgs[i].(map[string]any)
		if m["role"] != want {
			t.Errorf("messages[%d].role = %v, want %s", i, m["role"], want)
		}
	}
	assistant, _ := msgs[2].(map[string]any)
	if assistant["content"] != "сейчас поищу" {
		t.Errorf("assistant content = %v", assistant["content"])
	}
	calls, _ := assistant["tool_calls"].([]any)
	if len(calls) != 1 {
		t.Fatalf("tool_calls = %v", assistant["tool_calls"])
	}
	tc, _ := calls[0].(map[string]any)
	fn, _ := tc["function"].(map[string]any)
	if tc["id"] != "call_1" || fn["name"] != "search" || fn["arguments"] != `{"q":"x"}` {
		t.Errorf("tool call = %v", tc)
	}
	tool, _ := msgs[3].(map[string]any)
	if tool["tool_call_id"] != "call_1" || tool["content"] != "нашёл" {
		t.Errorf("tool message = %v", tool)
	}
}

// The answer is handed back as items so the loop's history is provider-neutral.
func TestOpenAIReturnsOutputItems(t *testing.T) {
	const reply = `{"choices":[{"message":{"content":"ок","tool_calls":[
		{"id":"call_9","type":"function","function":{"name":"publish","arguments":"{}"}}]},
		"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	srv, _ := captureServer(t, reply)
	c := NewOpenAI(srv.URL, "sk-test", "m", nil)

	resp, err := c.Complete(context.Background(), &Request{
		Input: []Item{UserItem("hi")}, MaxOutputTokens: 100,
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if len(resp.OutputItems) != 2 {
		t.Fatalf("output items = %d, want 2 (message + function_call)", len(resp.OutputItems))
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].CallID != "call_9" || resp.ToolCalls[0].Name != "publish" {
		t.Errorf("tool calls = %+v", resp.ToolCalls)
	}
	// Echoing them back must reproduce the same assistant message.
	srv2, body2 := captureServer(t, plainReply)
	c2 := NewOpenAI(srv2.URL, "sk", "m", nil)
	input := append([]Item{UserItem("hi")}, resp.OutputItems...)
	input = append(input, FunctionOutputItem("call_9", "done"))
	if _, err := c2.Complete(context.Background(), &Request{Input: input, MaxOutputTokens: 100}); err != nil {
		t.Fatalf("complete turn 2: %v", err)
	}
	msgs, _ := (*body2)["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("messages = %d, want 3 (user, assistant+call, tool)", len(msgs))
	}
}

// A reasoning item cannot be expressed in chat completions: fail loudly.
func TestOpenAIRejectsUnrepresentableItem(t *testing.T) {
	srv, _ := captureServer(t, plainReply)
	c := NewOpenAI(srv.URL, "sk", "m", nil)

	reasoning := Item(`{"type":"reasoning","id":"rs_1","content":[]}`)
	_, err := c.Complete(context.Background(), &Request{
		Input: []Item{UserItem("hi"), reasoning}, MaxOutputTokens: 100,
	})
	if err == nil {
		t.Fatal("expected an error for a reasoning item")
	}
	if !strings.Contains(err.Error(), "reasoning") {
		t.Errorf("error = %v, want it to name the item type", err)
	}
}

// B-71: z.ai's Preserved Thinking (docs.z.ai, "thinking mode"): with
// {"thinking":{"clear_thinking":false}} the client "must forward the full,
// unmodified, and correctly ordered historical reasoning_content in messages"
// — dropping it "may degrade performance or prevent the feature from taking
// effect". Explicit endpoint option, default = drop (unchanged behaviour).
func TestChatClient_RetainReasoningRoundTripsReasoningContent(t *testing.T) {
	const reasoningToolReply = `{"choices":[{"message":{"content":"","reasoning_content":"надо перевести главу",
		"tool_calls":[{"id":"call_1","type":"function","function":{"name":"publish_chapter","arguments":"{}"}}]},
		"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,
		"completion_tokens_details":{"reasoning_tokens":4}}}`

	t.Run("on: the replayed assistant message carries reasoning_content", func(t *testing.T) {
		opts := json.RawMessage(`{"retain_reasoning":true,"thinking":{"type":"enabled","clear_thinking":false}}`)
		srv, body := captureServer(t, reasoningToolReply)
		c := NewOpenAI(srv.URL, "sk-test", "glm-5.3-flash", opts)

		resp, err := c.Complete(context.Background(), &Request{
			Input: []Item{UserItem("переведи")}, MaxOutputTokens: 100,
		})
		if err != nil {
			t.Fatalf("chat completion: %v", err)
		}
		// The knob is the client's, never a provider request field.
		if _, ok := (*body)["retain_reasoning"]; ok {
			t.Error("retain_reasoning leaked into the request body")
		}
		// The thinking must survive in the history items, or the next turn
		// cannot replay it.
		if len(resp.OutputItems) != 2 {
			t.Fatalf("output items = %d, want 2 (reasoning + function_call): %s", len(resp.OutputItems), resp.OutputItems)
		}

		srv2, body2 := captureServer(t, plainReply)
		c2 := NewOpenAI(srv2.URL, "sk-test", "glm-5.3-flash", opts)
		input := append([]Item{UserItem("переведи")}, resp.OutputItems...)
		input = append(input, FunctionOutputItem("call_1", "error: title: must not be empty"))
		if _, err := c2.Complete(context.Background(), &Request{Input: input, MaxOutputTokens: 100}); err != nil {
			t.Fatalf("turn 2: %v", err)
		}
		msgs, _ := (*body2)["messages"].([]any)
		if len(msgs) != 3 {
			t.Fatalf("messages = %d, want 3 (user, assistant, tool): %v", len(msgs), msgs)
		}
		assistant, _ := msgs[1].(map[string]any)
		if assistant["role"] != "assistant" {
			t.Fatalf("messages[1] = %v, want the assistant turn", assistant)
		}
		if assistant["reasoning_content"] != "надо перевести главу" {
			t.Errorf("assistant reasoning_content = %v, want the model's own thinking", assistant["reasoning_content"])
		}
		calls, _ := assistant["tool_calls"].([]any)
		if len(calls) != 1 {
			t.Errorf("the reasoning must ride on the SAME assistant message as the tool call, got %v", assistant)
		}
	})

	t.Run("off by default: reasoning is dropped as before", func(t *testing.T) {
		srv, _ := captureServer(t, reasoningToolReply)
		c := NewOpenAI(srv.URL, "sk-test", "m", nil)

		resp, err := c.Complete(context.Background(), &Request{
			Input: []Item{UserItem("переведи")}, MaxOutputTokens: 100,
		})
		if err != nil {
			t.Fatalf("chat completion: %v", err)
		}
		if len(resp.OutputItems) != 1 {
			t.Fatalf("output items = %d, want 1 (function_call only): %s", len(resp.OutputItems), resp.OutputItems)
		}

		srv2, body2 := captureServer(t, plainReply)
		c2 := NewOpenAI(srv2.URL, "sk-test", "m", nil)
		input := append([]Item{UserItem("переведи")}, resp.OutputItems...)
		input = append(input, FunctionOutputItem("call_1", "ok"))
		if _, err := c2.Complete(context.Background(), &Request{Input: input, MaxOutputTokens: 100}); err != nil {
			t.Fatalf("turn 2: %v", err)
		}
		msgs, _ := (*body2)["messages"].([]any)
		assistant, _ := msgs[1].(map[string]any)
		if _, ok := assistant["reasoning_content"]; ok {
			t.Errorf("reasoning_content must not be sent unless the endpoint asks for it: %v", assistant)
		}
	})

	// No fallback: a malformed knob is a configuration error, not a silent off.
	t.Run("a non-boolean value errors before any request", func(t *testing.T) {
		srv, body := captureServer(t, plainReply)
		c := NewOpenAI(srv.URL, "sk-test", "m", json.RawMessage(`{"retain_reasoning":"yes"}`))

		_, err := c.Complete(context.Background(), &Request{
			Input: []Item{UserItem("hi")}, MaxOutputTokens: 100,
		})
		if err == nil {
			t.Fatal("expected an error for a non-boolean retain_reasoning")
		}
		if !strings.Contains(err.Error(), "retain_reasoning") {
			t.Errorf("error = %v, want it to name retain_reasoning", err)
		}
		if len(*body) != 0 {
			t.Errorf("a request was sent despite the invalid option: %v", *body)
		}
	})
}
