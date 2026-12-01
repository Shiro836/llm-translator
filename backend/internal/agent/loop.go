package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/llmclient"
)

// Config controls the agent loop.
type Config struct {
	MaxTurns int // default 50
	// MaxTokens is the per-call output limit. It has no default: it comes from
	// the endpoint's max_output_tokens (§3.7) and Run refuses to start without it.
	MaxTokens int
	// OnNaturalStop is consulted when the model stops without calling any tool
	// (B-35). It receives the assistant content and returns the user message to
	// push back plus true to continue the loop; false ends the run as before.
	// Requires MaxNudges > 0.
	OnNaturalStop func(content string) (nudge string, ok bool)
	// MaxNudges bounds how often OnNaturalStop may restart the loop.
	MaxNudges int
}

// ToolCallLog records a single tool invocation.
type ToolCallLog struct {
	Turn   int    `json:"turn"`
	Name   string `json:"name"`
	Args   string `json:"args"`
	Result string `json:"result"`
}

// Result is what the agent loop returns on completion.
type Result struct {
	// Output is the model's last text response (set on natural stop).
	Output     string
	ToolCalls  []ToolCallLog
	TotalUsage llmclient.Usage
	Turns      int
	// Nudges counts how often the model was reminded to call the terminal tool.
	Nudges int
	// LastPromptTokens is the prompt size of the final turn (context-size
	// signal); TotalUsage.PromptTokens is the billed sum over all turns.
	LastPromptTokens int
}

// Run executes the canonical agent loop: call LLM → execute tool calls → repeat.
//
// The loop terminates when:
//   - The model returns no tool calls (natural stop) — Result.Output is set.
//     With Config.OnNaturalStop the loop first nudges the model up to
//     MaxNudges times (B-35).
//   - A tool returns ErrTerminal — the tool stashes its result externally.
//   - MaxTurns is exceeded — returns an error.
//   - The model's output was truncated (chat: finish_reason == "length";
//     Responses: status incomplete / max_output_tokens) — returns a
//     TransientError naming the limit (§3.7).
//   - Context is cancelled — returns context error.
//
// The conversation is kept as provider-neutral items (§3.12): the model's own
// output items are echoed back verbatim every turn (mandatory for reasoning
// models on the Responses API), followed by one function_call_output item per
// executed tool call.
func Run(ctx context.Context, llm llmclient.Client, tools *ToolSet, instructions string, input []llmclient.Item, cfg Config) (*Result, error) {
	if cfg.MaxTurns <= 0 {
		cfg.MaxTurns = 50
	}
	// No fallback: an unset output limit is a configuration error (§3.7).
	if cfg.MaxTokens <= 0 {
		return nil, fmt.Errorf("agent: MaxTokens is required (endpoint max_output_tokens)")
	}
	if cfg.OnNaturalStop != nil && cfg.MaxNudges <= 0 {
		return nil, fmt.Errorf("agent: OnNaturalStop requires MaxNudges > 0")
	}

	var (
		allLogs          []ToolCallLog
		totalUsage       llmclient.Usage
		nudges           int
		lastPromptTokens int
	)

	for turn := range cfg.MaxTurns {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		resp, err := llm.Complete(ctx, &llmclient.Request{
			Instructions:    instructions,
			Input:           input,
			Tools:           tools.Definitions(),
			MaxOutputTokens: cfg.MaxTokens,
		})
		if err != nil {
			return nil, fmt.Errorf("turn %d: %w", turn, err)
		}

		// Accumulate BILLED usage: every turn re-sends (and re-bills) the whole
		// prompt, so prompt/cached/completion/reasoning tokens are all summed
		// over turns (B-40). The last prompt size is kept separately.
		lastPromptTokens = resp.Usage.PromptTokens
		totalUsage.PromptTokens += resp.Usage.PromptTokens
		totalUsage.CompletionTokens += resp.Usage.CompletionTokens
		totalUsage.TotalTokens = totalUsage.PromptTokens + totalUsage.CompletionTokens
		totalUsage.CachedTokens += resp.Usage.CachedTokens
		totalUsage.ReasoningTokens += resp.Usage.ReasoningTokens

		slog.Info("agent turn",
			"turn", turn,
			"tool_calls", len(resp.ToolCalls),
			"content_len", len(resp.Text),
			"output_items", len(resp.OutputItems),
			"total_tokens", totalUsage.TotalTokens,
		)

		// Truncated output is a configuration problem: the endpoint's
		// max_output_tokens is too small for this chapter. Repairing it by
		// prefix completion is gone (§3.7) — fail loudly and retryably.
		if resp.Truncated {
			slog.Error("LLM output truncated",
				"turn", turn,
				"max_tokens", cfg.MaxTokens,
				"content_len", len(resp.Text),
				"tool_calls", len(resp.ToolCalls),
			)
			return nil, &domain.TransientError{Err: fmt.Errorf(
				"turn %d: output truncated at %d max_output_tokens; raise the endpoint's max_output_tokens",
				turn, cfg.MaxTokens)}
		}

		// Echo the model's own output items verbatim (reasoning items included).
		input = append(input, resp.OutputItems...)

		// Natural stop: model returned no tool calls.
		if len(resp.ToolCalls) == 0 {
			if cfg.OnNaturalStop != nil && nudges < cfg.MaxNudges {
				if nudge, ok := cfg.OnNaturalStop(resp.Text); ok {
					nudges++
					slog.Warn("agent stopped without calling the terminal tool, nudging",
						"turn", turn,
						"nudge", nudges,
						"max_nudges", cfg.MaxNudges,
						"content_len", len(resp.Text),
					)
					input = append(input, llmclient.UserItem(nudge))
					continue
				}
			}
			return &Result{
				Output:     resp.Text,
				ToolCalls:  allLogs,
				TotalUsage: totalUsage, LastPromptTokens: lastPromptTokens,
				Turns:  turn + 1,
				Nudges: nudges,
			}, nil
		}

		// Execute tool calls.
		terminal, err := executeToolCalls(ctx, tools, resp.ToolCalls, turn, &input, &allLogs)
		if err != nil {
			return nil, err
		}
		if terminal {
			return &Result{
				ToolCalls:  allLogs,
				TotalUsage: totalUsage, LastPromptTokens: lastPromptTokens,
				Turns:  turn + 1,
				Nudges: nudges,
			}, nil
		}
	}

	return nil, fmt.Errorf("agent exceeded %d turns without completing", cfg.MaxTurns)
}

// executeToolCalls runs each tool call, appends one function_call_output item
// per call to the history, and logs them. Returns true if a terminal tool fired.
func executeToolCalls(
	ctx context.Context,
	tools *ToolSet,
	calls []llmclient.ToolCall,
	turn int,
	input *[]llmclient.Item,
	logs *[]ToolCallLog,
) (terminal bool, err error) {
	for _, tc := range calls {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}

		name := tc.Name
		args := tc.Arguments

		slog.Info("tool call", "turn", turn, "name", name)

		tool, ok := tools.Get(name)
		var result string
		if !ok {
			result = fmt.Sprintf("error: unknown tool %q", name)
			slog.Error("unknown tool", "name", name)
		} else {
			var execErr error
			result, execErr = tool.Execute(ctx, args)
			if errors.Is(execErr, ErrTerminal) {
				*logs = append(*logs, ToolCallLog{Turn: turn, Name: name, Args: args, Result: result})
				*input = append(*input, llmclient.FunctionOutputItem(tc.CallID, result))
				return true, nil
			}
			if execErr != nil {
				result = "Error: " + execErr.Error()
				slog.Error("tool error", "turn", turn, "name", name, "error", execErr)
			}
		}

		logToolErrorReply(turn, name, result)
		*logs = append(*logs, ToolCallLog{Turn: turn, Name: name, Args: args, Result: result})
		*input = append(*input, llmclient.FunctionOutputItem(tc.CallID, result))
	}
	return false, nil
}

// toolErrorPrefix is the convention for a tool reply that tells the model it
// got something wrong (CLAUDE.md: tools return errors to the model as strings).
const toolErrorPrefix = "error: "

// maxToolErrorLogRunes bounds what goes into the log: a rejection message can
// quote the offending text, and the tool reply itself is unbounded.
const maxToolErrorLogRunes = 500

// logToolErrorReply records the rejection a tool handed back to the model
// (B-70). Only the model saw these strings before, so a run that rejected the
// same publish eight times in a row left no trace of WHAT it rejected.
func logToolErrorReply(turn int, name, result string) {
	if !strings.HasPrefix(result, toolErrorPrefix) {
		return
	}
	slog.Info("tool error reply",
		"turn", turn,
		"name", name,
		"reply", truncateRunes(result, maxToolErrorLogRunes),
	)
}

// truncateRunes cuts s to at most n runes (never mid-rune) and marks the cut.
func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…(truncated)"
}
