package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"

	"github.com/forsen/llm_translator/internal/llmclient"
)

// mockClient is a test LLM client that returns pre-configured responses.
type mockClient struct {
	responses []*llmclient.Response
	calls     int
	requests  []*llmclient.Request
}

func (m *mockClient) Complete(_ context.Context, req *llmclient.Request) (*llmclient.Response, error) {
	// Copy the input: the loop appends to the same backing array between turns.
	m.requests = append(m.requests, &llmclient.Request{
		Instructions:    req.Instructions,
		Input:           append([]llmclient.Item(nil), req.Input...),
		Tools:           req.Tools,
		MaxOutputTokens: req.MaxOutputTokens,
	})
	if m.calls >= len(m.responses) {
		return nil, fmt.Errorf("unexpected call %d (only %d responses configured)", m.calls, len(m.responses))
	}
	resp := m.responses[m.calls]
	m.calls++
	return resp, nil
}

// textResp is an answer with no tool calls: one assistant message item.
func textResp(text string) *llmclient.Response {
	return &llmclient.Response{
		OutputItems: []llmclient.Item{llmclient.AssistantTextItem(text)},
		Text:        text,
	}
}

// callResp is a tool-calling answer: a function_call item per call, plus an
// assistant message item when there is content — the shape a real provider
// returns and the loop echoes back verbatim.
func callResp(text string, calls ...llmclient.ToolCall) *llmclient.Response {
	r := &llmclient.Response{Text: text, ToolCalls: calls}
	if text != "" {
		r.OutputItems = append(r.OutputItems, llmclient.AssistantTextItem(text))
	}
	for _, c := range calls {
		r.OutputItems = append(r.OutputItems, llmclient.Item(fmt.Sprintf(
			`{"type":"function_call","call_id":%q,"name":%q,"arguments":%s}`,
			c.CallID, c.Name, strconv.Quote(c.Arguments))))
	}
	return r
}

// itemType reports the "type" field of a history item.
func itemType(t *testing.T, it llmclient.Item) string {
	t.Helper()
	var head struct {
		Type string `json:"type"`
		Role string `json:"role"`
	}
	if err := json.Unmarshal(it, &head); err != nil {
		t.Fatalf("item is not JSON: %v", err)
	}
	if head.Type == "message" {
		return "message/" + head.Role
	}
	return head.Type
}

// itemText reports the joined text parts of a message item.
func itemText(t *testing.T, it llmclient.Item) string {
	t.Helper()
	var msg struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(it, &msg); err != nil {
		t.Fatalf("item is not JSON: %v", err)
	}
	out := ""
	for _, p := range msg.Content {
		out += p.Text
	}
	return out
}

func call(id, name, args string) llmclient.ToolCall {
	return llmclient.ToolCall{CallID: id, Name: name, Arguments: args}
}

func withUsage(r *llmclient.Response, u llmclient.Usage) *llmclient.Response {
	r.Usage = u
	return r
}

func truncatedResp(r *llmclient.Response) *llmclient.Response {
	r.Truncated = true
	return r
}

// mockTool is a test tool.
type mockTool struct {
	name    string
	results []mockResult
	calls   int
}

type mockResult struct {
	text string
	err  error
}

func (t *mockTool) Definition() llmclient.Tool {
	return llmclient.Tool{
		Type: "function",
		Function: llmclient.ToolFunction{
			Name:        t.name,
			Description: "test tool",
			Parameters:  json.RawMessage(`{"type":"object"}`),
		},
	}
}

func (t *mockTool) Execute(_ context.Context, _ string) (string, error) {
	if t.calls >= len(t.results) {
		return "unexpected call", fmt.Errorf("tool %s: unexpected call %d", t.name, t.calls)
	}
	r := t.results[t.calls]
	t.calls++
	return r.text, r.err
}

func TestNaturalStop(t *testing.T) {
	// Model responds with text, no tool calls → loop ends immediately.
	client := &mockClient{
		responses: []*llmclient.Response{
			textResp("Hello, world!"),
		},
	}

	tools := NewToolSet()
	input := []llmclient.Item{llmclient.UserItem("Say hello")}

	result, err := Run(context.Background(), client, tools, "", input, Config{MaxTurns: 10, MaxTokens: 4096})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Output != "Hello, world!" {
		t.Errorf("output = %q, want %q", result.Output, "Hello, world!")
	}
	if result.Turns != 1 {
		t.Errorf("turns = %d, want 1", result.Turns)
	}
	if len(result.ToolCalls) != 0 {
		t.Errorf("tool calls = %d, want 0", len(result.ToolCalls))
	}
}

func TestToolCallLoop(t *testing.T) {
	// Turn 0: model calls search tool → gets result
	// Turn 1: model responds with final text → loop ends
	searchTool := &mockTool{
		name: "search",
		results: []mockResult{
			{text: "found: item A"},
		},
	}

	client := &mockClient{
		responses: []*llmclient.Response{
			callResp("", call("call_1", "search", `{"q":"test"}`)),
			textResp("Based on search: item A"),
		},
	}

	tools := NewToolSet(searchTool)
	input := []llmclient.Item{llmclient.UserItem("Find something")}

	result, err := Run(context.Background(), client, tools, "", input, Config{MaxTurns: 10, MaxTokens: 4096})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Output != "Based on search: item A" {
		t.Errorf("output = %q", result.Output)
	}
	if result.Turns != 2 {
		t.Errorf("turns = %d, want 2", result.Turns)
	}
	if len(result.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(result.ToolCalls))
	}
	if result.ToolCalls[0].Name != "search" {
		t.Errorf("tool call name = %q, want %q", result.ToolCalls[0].Name, "search")
	}
	if searchTool.calls != 1 {
		t.Errorf("search tool called %d times, want 1", searchTool.calls)
	}
}

func TestTerminalTool(t *testing.T) {
	// Model calls publish tool → returns ErrTerminal → loop stops.
	publishTool := &mockTool{
		name: "publish",
		results: []mockResult{
			{text: "Published successfully", err: ErrTerminal},
		},
	}

	client := &mockClient{
		responses: []*llmclient.Response{
			callResp("", call("call_1", "publish", `{}`)),
		},
	}

	tools := NewToolSet(publishTool)
	input := []llmclient.Item{llmclient.UserItem("Do it")}

	result, err := Run(context.Background(), client, tools, "", input, Config{MaxTurns: 10, MaxTokens: 4096})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Output != "" {
		t.Errorf("output should be empty for terminal tool, got %q", result.Output)
	}
	if result.Turns != 1 {
		t.Errorf("turns = %d, want 1", result.Turns)
	}
	if len(result.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(result.ToolCalls))
	}
	if result.ToolCalls[0].Result != "Published successfully" {
		t.Errorf("tool result = %q", result.ToolCalls[0].Result)
	}
}

func TestTerminalSkipsRemainingParallelCalls(t *testing.T) {
	// Model calls publish + search in parallel.
	// publish fires ErrTerminal → search should NOT be executed.
	publishTool := &mockTool{
		name: "publish",
		results: []mockResult{
			{text: "Published", err: ErrTerminal},
		},
	}
	searchTool := &mockTool{
		name: "search",
		results: []mockResult{
			{text: "should not be called"},
		},
	}

	client := &mockClient{
		responses: []*llmclient.Response{
			callResp("", call("call_1", "publish", `{}`), call("call_2", "search", `{}`)),
		},
	}

	tools := NewToolSet(publishTool, searchTool)
	input := []llmclient.Item{llmclient.UserItem("Do it")}

	result, err := Run(context.Background(), client, tools, "", input, Config{MaxTurns: 10, MaxTokens: 4096})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if searchTool.calls != 0 {
		t.Errorf("search tool was called %d times, should be 0 (skipped after terminal)", searchTool.calls)
	}
	if len(result.ToolCalls) != 1 {
		t.Errorf("logged tool calls = %d, want 1 (only publish)", len(result.ToolCalls))
	}
}

func TestToolErrorPassedToModel(t *testing.T) {
	// Tool returns a non-terminal error → error message passed to model → model responds.
	failingTool := &mockTool{
		name: "flaky",
		results: []mockResult{
			{text: "", err: errors.New("connection timeout")},
		},
	}

	client := &mockClient{
		responses: []*llmclient.Response{
			callResp("", call("call_1", "flaky", `{}`)),
			textResp("Sorry, tool failed"),
		},
	}

	tools := NewToolSet(failingTool)
	input := []llmclient.Item{llmclient.UserItem("Try it")}

	result, err := Run(context.Background(), client, tools, "", input, Config{MaxTurns: 10, MaxTokens: 4096})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.ToolCalls[0].Result != "Error: connection timeout" {
		t.Errorf("tool result = %q, want error message", result.ToolCalls[0].Result)
	}
	if result.Output != "Sorry, tool failed" {
		t.Errorf("output = %q", result.Output)
	}
}

func TestUnknownToolHandled(t *testing.T) {
	// Model calls a tool that doesn't exist → error message passed to model.
	client := &mockClient{
		responses: []*llmclient.Response{
			callResp("", call("call_1", "nonexistent", `{}`)),
			textResp("I see, that tool doesn't exist"),
		},
	}

	tools := NewToolSet()
	input := []llmclient.Item{llmclient.UserItem("Do it")}

	result, err := Run(context.Background(), client, tools, "", input, Config{MaxTurns: 10, MaxTokens: 4096})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.ToolCalls[0].Result != `error: unknown tool "nonexistent"` {
		t.Errorf("tool result = %q", result.ToolCalls[0].Result)
	}
}

func TestMaxTurnsExceeded(t *testing.T) {
	// Model keeps calling tools forever → max turns error.
	loopTool := &mockTool{
		name:    "loop",
		results: make([]mockResult, 100),
	}
	for i := range loopTool.results {
		loopTool.results[i] = mockResult{text: "ok"}
	}

	responses := make([]*llmclient.Response, 100)
	for i := range responses {
		responses[i] = callResp("", call(fmt.Sprintf("call_%d", i), "loop", `{}`))
	}

	client := &mockClient{responses: responses}
	tools := NewToolSet(loopTool)
	input := []llmclient.Item{llmclient.UserItem("Loop forever")}

	_, err := Run(context.Background(), client, tools, "", input, Config{MaxTurns: 3, MaxTokens: 4096})
	if err == nil {
		t.Fatal("expected error for max turns exceeded")
	}
	if client.calls != 3 {
		t.Errorf("LLM called %d times, want 3", client.calls)
	}
}

func TestContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	client := &mockClient{
		responses: []*llmclient.Response{
			textResp("should not reach"),
		},
	}

	tools := NewToolSet()
	input := []llmclient.Item{llmclient.UserItem("Hello")}

	_, err := Run(ctx, client, tools, "", input, Config{MaxTurns: 10, MaxTokens: 4096})
	if err == nil {
		t.Fatal("expected context error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
}

func TestParallelToolCalls(t *testing.T) {
	// Model calls two tools in parallel → both executed, both results appended.
	tool1 := &mockTool{
		name:    "search_a",
		results: []mockResult{{text: "result A"}},
	}
	tool2 := &mockTool{
		name:    "search_b",
		results: []mockResult{{text: "result B"}},
	}

	client := &mockClient{
		responses: []*llmclient.Response{
			callResp("", call("call_1", "search_a", `{}`), call("call_2", "search_b", `{}`)),
			textResp("Combined results"),
		},
	}

	tools := NewToolSet(tool1, tool2)
	input := []llmclient.Item{llmclient.UserItem("Search both")}

	result, err := Run(context.Background(), client, tools, "", input, Config{MaxTurns: 10, MaxTokens: 4096})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tool1.calls != 1 {
		t.Errorf("tool1 called %d times, want 1", tool1.calls)
	}
	if tool2.calls != 1 {
		t.Errorf("tool2 called %d times, want 1", tool2.calls)
	}
	if len(result.ToolCalls) != 2 {
		t.Fatalf("tool calls logged = %d, want 2", len(result.ToolCalls))
	}
}

func TestUsageAccumulation(t *testing.T) {
	// Two turns. Every turn re-bills the whole prompt, so billed usage is the
	// SUM over turns for prompt, cached and completion tokens (B-40). The
	// last turn's prompt size is kept separately as a context-size signal.
	tool := &mockTool{
		name:    "work",
		results: []mockResult{{text: "done"}},
	}

	client := &mockClient{
		responses: []*llmclient.Response{
			withUsage(callResp("", call("call_1", "work", `{}`)), llmclient.Usage{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150, CachedTokens: 20, ReasoningTokens: 5}),
			withUsage(textResp("All done"), llmclient.Usage{PromptTokens: 200, CompletionTokens: 30, TotalTokens: 230, CachedTokens: 150, ReasoningTokens: 7}),
		},
	}

	tools := NewToolSet(tool)
	input := []llmclient.Item{llmclient.UserItem("Work")}

	result, err := Run(context.Background(), client, tools, "", input, Config{MaxTurns: 10, MaxTokens: 4096})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	u := result.TotalUsage
	if u.PromptTokens != 300 {
		t.Errorf("prompt tokens = %d, want 300 (sum over turns)", u.PromptTokens)
	}
	if u.CachedTokens != 170 {
		t.Errorf("cached tokens = %d, want 170 (sum over turns)", u.CachedTokens)
	}
	if u.CompletionTokens != 80 {
		t.Errorf("completion tokens = %d, want 80", u.CompletionTokens)
	}
	if u.ReasoningTokens != 12 {
		t.Errorf("reasoning tokens = %d, want 12", u.ReasoningTokens)
	}
	if u.TotalTokens != 380 {
		t.Errorf("total tokens = %d, want 380", u.TotalTokens)
	}
	if result.LastPromptTokens != 200 {
		t.Errorf("last prompt tokens = %d, want 200", result.LastPromptTokens)
	}
}

func TestWrappedErrTerminal(t *testing.T) {
	// Tool wraps ErrTerminal with fmt.Errorf → should still be detected.
	tool := &mockTool{
		name: "finish",
		results: []mockResult{
			{text: "done", err: fmt.Errorf("wrapping: %w", ErrTerminal)},
		},
	}

	client := &mockClient{
		responses: []*llmclient.Response{
			callResp("", call("call_1", "finish", `{}`)),
		},
	}

	tools := NewToolSet(tool)
	input := []llmclient.Item{llmclient.UserItem("Finish")}

	result, err := Run(context.Background(), client, tools, "", input, Config{MaxTurns: 10, MaxTokens: 4096})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Turns != 1 {
		t.Errorf("turns = %d, want 1 (terminal should stop loop)", result.Turns)
	}
}

// ---------------------------------------------------------------------------
// B-35: a mode with a terminal tool must be able to nudge the model when it
// answers with plain content instead of calling the tool.
// ---------------------------------------------------------------------------

func TestNaturalStopNudgeIsAppendedAsUserMessage(t *testing.T) {
	// Turn 0: model writes the answer as content → nudge.
	// Turn 1: model calls the terminal tool → loop stops.
	publishTool := &mockTool{
		name:    "publish",
		results: []mockResult{{text: "Published", err: ErrTerminal}},
	}
	client := &mockClient{responses: []*llmclient.Response{
		textResp("Глава 1\n\nвесь перевод тут"),
		callResp("", call("call_1", "publish", `{}`)),
	}}

	const nudge = "Ты не вызвал publish."
	var seen string
	result, err := Run(context.Background(), client, NewToolSet(publishTool), "", []llmclient.Item{llmclient.UserItem("Переведи")}, Config{MaxTurns: 10, MaxTokens: 4096, MaxNudges: 2, OnNaturalStop: func(content string) (string, bool) {
		seen = content
		return nudge, true
	}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if seen != "Глава 1\n\nвесь перевод тут" {
		t.Errorf("OnNaturalStop content = %q", seen)
	}
	if result.Nudges != 1 {
		t.Errorf("nudges = %d, want 1", result.Nudges)
	}
	if client.calls != 2 {
		t.Fatalf("LLM calls = %d, want 2", client.calls)
	}
	items := client.requests[1].Input
	last := items[len(items)-1]
	if itemType(t, last) != "message/user" || itemText(t, last) != nudge {
		t.Errorf("last item = %s %q, want a user item %q", itemType(t, last), itemText(t, last), nudge)
	}
	// The assistant's own output items must stay in the history verbatim so
	// the model can republish the text it already wrote.
	prev := items[len(items)-2]
	if itemType(t, prev) != "message/assistant" || itemText(t, prev) == "" {
		t.Errorf("assistant content dropped from history: %s %q", itemType(t, prev), itemText(t, prev))
	}
	if len(result.ToolCalls) != 1 {
		t.Errorf("tool calls = %d, want 1", len(result.ToolCalls))
	}
}

func TestNaturalStopGivesUpAfterMaxNudges(t *testing.T) {
	client := &mockClient{responses: []*llmclient.Response{
		textResp("первый"), textResp("второй"), textResp("третий"), textResp("четвёртый"),
	}}
	nudges := 0
	result, err := Run(context.Background(), client, NewToolSet(), "", []llmclient.Item{llmclient.UserItem("Переведи")}, Config{MaxTurns: 10, MaxTokens: 4096, MaxNudges: 2, OnNaturalStop: func(string) (string, bool) {
		nudges++
		return "вызови инструмент", true
	}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if nudges != 2 {
		t.Errorf("OnNaturalStop calls = %d, want 2 (MaxNudges)", nudges)
	}
	if client.calls != 3 {
		t.Errorf("LLM calls = %d, want 3 (initial + 2 nudges)", client.calls)
	}
	if result.Output != "третий" {
		t.Errorf("output = %q, want the last content", result.Output)
	}
	if result.Nudges != 2 {
		t.Errorf("result.Nudges = %d, want 2", result.Nudges)
	}
}

func TestNaturalStopHookCanDecline(t *testing.T) {
	// ok=false (e.g. the terminal tool already fired) → stop immediately.
	client := &mockClient{responses: []*llmclient.Response{textResp("готово")}}
	result, err := Run(context.Background(), client, NewToolSet(), "", []llmclient.Item{llmclient.UserItem("Переведи")}, Config{MaxTurns: 10, MaxTokens: 4096, MaxNudges: 2, OnNaturalStop: func(string) (string, bool) {
		return "", false
	}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if client.calls != 1 {
		t.Errorf("LLM calls = %d, want 1", client.calls)
	}
	if result.Nudges != 0 {
		t.Errorf("nudges = %d, want 0", result.Nudges)
	}
}

// ---------------------------------------------------------------------------
// §3.7: truncation is a configuration problem, not something to repair.
// ---------------------------------------------------------------------------

func TestTruncatedResponseIsTransientError(t *testing.T) {
	client := &mockClient{responses: []*llmclient.Response{
		truncatedResp(textResp("половина перев")),
	}}
	_, err := Run(context.Background(), client, NewToolSet(), "", []llmclient.Item{llmclient.UserItem("Переведи")}, Config{MaxTurns: 10, MaxTokens: 4096})
	if err == nil {
		t.Fatal("expected an error for a truncated response")
	}
	var transient *domain.TransientError
	if !errors.As(err, &transient) {
		t.Errorf("error = %T %v, want TransientError", err, err)
	}
	if !strings.Contains(err.Error(), "4096") || !strings.Contains(err.Error(), "max_output_tokens") {
		t.Errorf("error = %v, want it to name the limit and max_output_tokens", err)
	}
}

func TestMaxTokensIsRequired(t *testing.T) {
	client := &mockClient{responses: []*llmclient.Response{textResp("hi")}}
	_, err := Run(context.Background(), client, NewToolSet(), "", []llmclient.Item{llmclient.UserItem("Hi")}, Config{MaxTurns: 10})
	if err == nil {
		t.Fatal("expected an error when MaxTokens is not configured")
	}
	if client.calls != 0 {
		t.Errorf("LLM called %d times, want 0", client.calls)
	}
}

// §3.12: the model's own output items are echoed back verbatim and each
// executed tool call is followed by exactly one function_call_output item, in
// call order. Reasoning models on the Responses API refuse the next turn
// otherwise.
func TestHistoryEchoesOutputItemsThenToolOutputs(t *testing.T) {
	reasoning := llmclient.Item(`{"type":"reasoning","id":"rs_1","encrypted_content":"gAAAA-secret"}`)
	turn1 := callResp("", call("call_a", "search_a", `{}`), call("call_b", "search_b", `{}`))
	// A real provider puts the reasoning item first; keep it verbatim.
	turn1.OutputItems = append([]llmclient.Item{reasoning}, turn1.OutputItems...)

	client := &mockClient{responses: []*llmclient.Response{turn1, textResp("готово")}}
	tools := NewToolSet(
		&mockTool{name: "search_a", results: []mockResult{{text: "A"}}},
		&mockTool{name: "search_b", results: []mockResult{{text: "B"}}},
	)

	if _, err := Run(context.Background(), client, tools, "sys",
		[]llmclient.Item{llmclient.UserItem("ищи")}, Config{MaxTurns: 10, MaxTokens: 4096}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if client.requests[0].Instructions != "sys" {
		t.Errorf("instructions = %q, want the system prompt", client.requests[0].Instructions)
	}
	got := client.requests[1].Input
	want := []string{"message/user", "reasoning", "function_call", "function_call", "function_call_output", "function_call_output"}
	if len(got) != len(want) {
		t.Fatalf("history = %d items, want %d", len(got), len(want))
	}
	for i, w := range want {
		if itemType(t, got[i]) != w {
			t.Errorf("history[%d] = %s, want %s", i, itemType(t, got[i]), w)
		}
	}
	if string(got[1]) != string(reasoning) {
		t.Errorf("reasoning item not echoed verbatim: %s", got[1])
	}
	var out struct {
		CallID string `json:"call_id"`
		Output string `json:"output"`
	}
	if err := json.Unmarshal(got[4], &out); err != nil {
		t.Fatal(err)
	}
	if out.CallID != "call_a" || out.Output != "A" {
		t.Errorf("first tool output = %+v, want call_a/A", out)
	}
	if err := json.Unmarshal(got[5], &out); err != nil {
		t.Fatal(err)
	}
	if out.CallID != "call_b" || out.Output != "B" {
		t.Errorf("second tool output = %+v, want call_b/B", out)
	}
}

// B-70: whatever a tool answers the model with is what steers the next turn.
// An "error: …" reply used to be invisible in the run log — the GLM-5.3-Flash
// A/B run rejected eight full-chapter publishes in a row and the log did not
// say why. The loop must log every error reply, truncated so a rejected
// chapter body cannot flood the log.
func TestAgentLoopLogsToolErrors(t *testing.T) {
	const shortErr = "error: unknown glossary alias G7 — use only aliases returned by search_glossary"
	longErr := "error: " + strings.Repeat("ы", 900)

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	client := &mockClient{
		responses: []*llmclient.Response{
			callResp("", call("call_1", "publish_chapter", `{}`)),
			callResp("", call("call_2", "publish_chapter", `{}`)),
			textResp("сдаюсь"),
		},
	}
	tools := NewToolSet(&mockTool{
		name:    "publish_chapter",
		results: []mockResult{{text: shortErr}, {text: longErr}},
	})

	if _, err := Run(context.Background(), client, tools, "sys",
		[]llmclient.Item{llmclient.UserItem("переведи")}, Config{MaxTurns: 10, MaxTokens: 4096}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	logged := buf.String()
	if !strings.Contains(logged, "unknown glossary alias G7") {
		t.Errorf("the error reply fed to the model was not logged:\n%s", logged)
	}
	if !strings.Contains(logged, "publish_chapter") {
		t.Errorf("the log entry does not name the tool:\n%s", logged)
	}
	// The long reply must be cut: 900 Cyrillic runes may not reach the log.
	if strings.Contains(logged, strings.Repeat("ы", 600)) {
		t.Error("a long error reply was logged in full; it must be truncated")
	}
	if !strings.Contains(logged, strings.Repeat("ы", 100)) {
		t.Errorf("the long error reply was not logged at all:\n%s", logged)
	}
}
