package llmclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
)

// responsesServer answers with the given replies (one per call) and records
// every request body it saw.
func responsesServer(t *testing.T, replies ...string) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var bodies []map[string]any
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			t.Errorf("path = %q, want /responses", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		body := map[string]any{}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "application/json")
		if calls < len(replies) {
			io.WriteString(w, replies[calls])
		} else {
			t.Errorf("unexpected call %d", calls)
		}
		calls++
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

// A plain completed answer, OpenAI shape.
const respPlain = `{"status":"completed","incomplete_details":null,
	"output":[{"id":"msg_1","type":"message","status":"completed","role":"assistant",
		"content":[{"type":"output_text","text":"привет"}]}],
	"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":4},
		"output_tokens":3,"output_tokens_details":{"reasoning_tokens":1},"total_tokens":13}}`

func TestResponsesRequestShape(t *testing.T) {
	srv, bodies := responsesServer(t, respPlain)
	c := NewResponses(srv.URL, "sk-test", "gpt-5.6-luna", nil)

	resp, err := c.Complete(context.Background(), &Request{
		Instructions: "Ты переводчик.",
		Input:        []Item{UserItem("hi")},
		Tools: []Tool{{
			Type: "function",
			Function: ToolFunction{
				Name:        "search",
				Description: "search things",
				Parameters:  json.RawMessage(`{"type":"object"}`),
			},
		}},
		MaxOutputTokens: 32768,
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	body := (*bodies)[0]
	if body["model"] != "gpt-5.6-luna" {
		t.Errorf("model = %v", body["model"])
	}
	if body["instructions"] != "Ты переводчик." {
		t.Errorf("instructions = %v", body["instructions"])
	}
	if body["max_output_tokens"] != float64(32768) {
		t.Errorf("max_output_tokens = %v", body["max_output_tokens"])
	}
	if body["store"] != false {
		t.Errorf("store = %v, want false", body["store"])
	}
	// Tools are flat on the Responses API: no nested "function" object.
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v", body["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	if tool["type"] != "function" || tool["name"] != "search" || tool["description"] != "search things" {
		t.Errorf("tool = %v, want flat {type,name,description,parameters}", tool)
	}
	if _, nested := tool["function"]; nested {
		t.Errorf("tool must not nest a \"function\" object: %v", tool)
	}
	if tool["strict"] != false {
		t.Errorf("strict = %v, want false", tool["strict"])
	}
	// The input carries the user item verbatim.
	input, _ := body["input"].([]any)
	if len(input) != 1 {
		t.Fatalf("input = %v", body["input"])
	}
	first, _ := input[0].(map[string]any)
	if first["type"] != "message" || first["role"] != "user" {
		t.Errorf("input[0] = %v", first)
	}

	if resp.Text != "привет" {
		t.Errorf("text = %q", resp.Text)
	}
	if len(resp.OutputItems) != 1 {
		t.Errorf("output items = %d, want 1", len(resp.OutputItems))
	}
	if resp.Usage.PromptTokens != 10 || resp.Usage.CachedTokens != 4 ||
		resp.Usage.CompletionTokens != 3 || resp.Usage.ReasoningTokens != 1 || resp.Usage.TotalTokens != 13 {
		t.Errorf("usage = %+v", resp.Usage)
	}
}

// No fallback: max_output_tokens comes from the endpoint (§3.7).
func TestResponsesRequiresMaxOutputTokens(t *testing.T) {
	srv, _ := responsesServer(t, respPlain)
	c := NewResponses(srv.URL, "sk-test", "m", nil)

	_, err := c.Complete(context.Background(), &Request{Input: []Item{UserItem("hi")}})
	if err == nil {
		t.Fatal("expected an error when MaxOutputTokens is unset")
	}
	if !strings.Contains(err.Error(), "max_output_tokens") {
		t.Errorf("error = %v, want it to name max_output_tokens", err)
	}
}

// The endpoint's options JSONB is merged as top-level request fields; the
// Responses API takes reasoning effort as {"reasoning":{"effort":"low"}}
// (verified live against OpenAI and DeepSeek, 2026-08-18).
func TestResponsesPassesOptionsThrough(t *testing.T) {
	srv, bodies := responsesServer(t, respPlain)
	c := NewResponses(srv.URL, "sk", "m", json.RawMessage(`{"reasoning":{"effort":"low"}}`))

	if _, err := c.Complete(context.Background(), &Request{
		Input: []Item{UserItem("hi")}, MaxOutputTokens: 100,
	}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	reasoning, ok := (*bodies)[0]["reasoning"].(map[string]any)
	if !ok || reasoning["effort"] != "low" {
		t.Errorf("reasoning = %v, want {effort: low}", (*bodies)[0]["reasoning"])
	}
}

func TestResponsesRejectsReservedOption(t *testing.T) {
	srv, _ := responsesServer(t, respPlain)
	c := NewResponses(srv.URL, "sk", "m", json.RawMessage(`{"max_output_tokens":10}`))

	_, err := c.Complete(context.Background(), &Request{Input: []Item{UserItem("hi")}, MaxOutputTokens: 100})
	if err == nil {
		t.Fatal("expected an error for a reserved options key")
	}
	if !strings.Contains(err.Error(), "max_output_tokens") {
		t.Errorf("error = %v, want it to name the offending key", err)
	}
}

func TestResponsesWithoutOptionsSendsNoExtraFields(t *testing.T) {
	srv, bodies := responsesServer(t, respPlain)
	c := NewResponses(srv.URL, "sk", "m", json.RawMessage(`{}`))

	if _, err := c.Complete(context.Background(), &Request{
		Input: []Item{UserItem("hi")}, MaxOutputTokens: 100,
	}); err != nil {
		t.Fatalf("complete: %v", err)
	}
	for _, k := range []string{"reasoning", "temperature", "thinking"} {
		if _, ok := (*bodies)[0][k]; ok {
			t.Errorf("request carries %q although options are empty", k)
		}
	}
}

// Stateless multi-turn: the reasoning + function_call items of turn 1 must be
// echoed VERBATIM in turn 2, followed by the function_call_output.
func TestResponsesFunctionCallRoundTrip(t *testing.T) {
	const turn1 = `{"status":"completed","output":[
		{"type":"reasoning","id":"rs_1","content":[],"encrypted_content":"gAAAA-secret","summary":[]},
		{"type":"function_call","id":"fc_1","status":"completed","call_id":"call_abc","name":"search","arguments":"{\"q\":\"x\"}"}],
		"usage":{"input_tokens":5,"output_tokens":6,"total_tokens":11}}`
	srv, bodies := responsesServer(t, turn1, respPlain)
	c := NewResponses(srv.URL, "sk", "m", nil)

	resp, err := c.Complete(context.Background(), &Request{
		Instructions: "sys", Input: []Item{UserItem("find x")}, MaxOutputTokens: 100,
	})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(resp.ToolCalls))
	}
	tc := resp.ToolCalls[0]
	if tc.CallID != "call_abc" || tc.Name != "search" || tc.Arguments != `{"q":"x"}` {
		t.Errorf("tool call = %+v", tc)
	}
	if len(resp.OutputItems) != 2 {
		t.Fatalf("output items = %d, want 2 (reasoning + function_call)", len(resp.OutputItems))
	}

	input := append([]Item{UserItem("find x")}, resp.OutputItems...)
	input = append(input, FunctionOutputItem("call_abc", "found"))
	if _, err := c.Complete(context.Background(), &Request{
		Instructions: "sys", Input: input, MaxOutputTokens: 100,
	}); err != nil {
		t.Fatalf("complete turn 2: %v", err)
	}

	in, _ := (*bodies)[1]["input"].([]any)
	if len(in) != 4 {
		t.Fatalf("turn 2 input = %d items, want 4", len(in))
	}
	reasoning, _ := in[1].(map[string]any)
	if reasoning["type"] != "reasoning" || reasoning["encrypted_content"] != "gAAAA-secret" {
		t.Errorf("reasoning item not echoed verbatim: %v", reasoning)
	}
	call, _ := in[2].(map[string]any)
	if call["type"] != "function_call" || call["call_id"] != "call_abc" || call["arguments"] != `{"q":"x"}` {
		t.Errorf("function_call item not echoed verbatim: %v", call)
	}
	out, _ := in[3].(map[string]any)
	if out["type"] != "function_call_output" || out["call_id"] != "call_abc" || out["output"] != "found" {
		t.Errorf("function_call_output = %v", out)
	}
}

// Truncation shape verified live (both providers, 2026-08-18).
func TestResponsesReportsTruncation(t *testing.T) {
	const reply = `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},
		"output":[{"type":"reasoning","id":"rs_1","status":"incomplete","content":[],"summary":[]}],
		"usage":{"input_tokens":96,"output_tokens":24,"output_tokens_details":{"reasoning_tokens":24},"total_tokens":120}}`
	srv, _ := responsesServer(t, reply)
	c := NewResponses(srv.URL, "sk", "m", nil)

	resp, err := c.Complete(context.Background(), &Request{Input: []Item{UserItem("hi")}, MaxOutputTokens: 24})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if !resp.Truncated {
		t.Error("status=incomplete + reason=max_output_tokens must set Truncated")
	}
}

// An incomplete response for any OTHER reason is not a token-budget problem.
func TestResponsesOtherIncompleteReasonIsNotTruncation(t *testing.T) {
	const reply = `{"status":"incomplete","incomplete_details":{"reason":"content_filter"},
		"output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
	srv, _ := responsesServer(t, reply)
	c := NewResponses(srv.URL, "sk", "m", nil)

	resp, err := c.Complete(context.Background(), &Request{Input: []Item{UserItem("hi")}, MaxOutputTokens: 24})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if resp.Truncated {
		t.Error("content_filter must not be reported as truncation")
	}
}

// DeepSeek returns reasoning items with plain reasoning_text and no
// encrypted_content; the parse must be identical (verified live 2026-08-18).
func TestResponsesParsesDeepSeekShape(t *testing.T) {
	const reply = `{"status":"completed","incomplete_details":null,"output":[
		{"type":"reasoning","id":"9f66","status":"completed","content":[{"type":"reasoning_text","text":"думаю"}],"summary":[]},
		{"type":"function_call","id":"5eb9","status":"completed","arguments":"{\"city\": \"Paris\"}","call_id":"call_00_Mnm","name":"get_weather"}],
		"usage":{"input_tokens":285,"input_tokens_details":{"cached_tokens":0},
			"output_tokens":57,"output_tokens_details":{"reasoning_tokens":12},"total_tokens":342}}`
	srv, _ := responsesServer(t, reply)
	c := NewResponses(srv.URL, "sk", "deepseek-v4-flash", nil)

	resp, err := c.Complete(context.Background(), &Request{Input: []Item{UserItem("hi")}, MaxOutputTokens: 2000})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "get_weather" || resp.ToolCalls[0].CallID != "call_00_Mnm" {
		t.Errorf("tool calls = %+v", resp.ToolCalls)
	}
	if len(resp.OutputItems) != 2 {
		t.Errorf("output items = %d, want 2", len(resp.OutputItems))
	}
	if resp.Usage.ReasoningTokens != 12 || resp.Usage.CompletionTokens != 57 {
		t.Errorf("usage = %+v", resp.Usage)
	}
}

// A message item with several output_text parts is concatenated.
func TestResponsesConcatenatesTextParts(t *testing.T) {
	const reply = `{"status":"completed","output":[
		{"type":"message","role":"assistant","content":[
			{"type":"output_text","text":"раз "},{"type":"output_text","text":"два"}]}],
		"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`
	srv, _ := responsesServer(t, reply)
	c := NewResponses(srv.URL, "sk", "m", nil)

	resp, err := c.Complete(context.Background(), &Request{Input: []Item{UserItem("hi")}, MaxOutputTokens: 10})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if resp.Text != "раз два" {
		t.Errorf("text = %q", resp.Text)
	}
}

// ---- factory ----

func TestFromEndpointSelectsClient(t *testing.T) {
	cases := []struct {
		apiType string
		want    string
	}{
		{"openai", "*llmclient.Responses"},
		{"deepseek", "*llmclient.Responses"},
		{"openai-chat", "*llmclient.OpenAI"},
	}
	for _, tc := range cases {
		ep := &domain.LLMEndpoint{BaseURL: "https://x", APIKey: "sk", ModelName: "m", APIType: tc.apiType, MaxOutputTokens: 100}
		c, err := FromEndpoint(ep)
		if err != nil {
			t.Fatalf("%s: %v", tc.apiType, err)
		}
		if got := fmt.Sprintf("%T", c); got != tc.want {
			t.Errorf("FromEndpoint(%s) = %s, want %s", tc.apiType, got, tc.want)
		}
	}
}

// No fallback: an unknown api_type is a configuration error.
func TestFromEndpointRejectsUnknownAPIType(t *testing.T) {
	ep := &domain.LLMEndpoint{BaseURL: "https://x", APIKey: "sk", ModelName: "m", APIType: "anthropic", MaxOutputTokens: 100}
	if _, err := FromEndpoint(ep); err == nil {
		t.Fatal("expected an error for an unknown api_type")
	} else if !strings.Contains(err.Error(), "anthropic") {
		t.Errorf("error = %v, want it to name the api_type", err)
	}
}
