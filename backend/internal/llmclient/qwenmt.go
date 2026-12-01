package llmclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/forsen/llm_translator/internal/lang"
)

// QwenMTTerm is a glossary term for Qwen-MT translation_options.
type QwenMTTerm struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// QwenMTRequest configures a Qwen-MT translation call.
type QwenMTRequest struct {
	Text       string
	SourceLang lang.Code
	TargetLang lang.Code
	Terms      []QwenMTTerm
	Domains    string // domain hint in English
	MaxTokens  int
}

// QwenMTResult is the output of a Qwen-MT translation call.
type QwenMTResult struct {
	Text string
	// FinishReason is the provider's own stop reason. "length" means the
	// translation was cut off at max_tokens — the API reports no error for it,
	// so this is the only sign a chapter came back half-translated (§3.16).
	FinishReason string
	Usage        Usage
}

// QwenMTCodeDataInspectionFailed is the provider's content-filter refusal
// (B-52). DashScope spells it `data_inspection_failed` in the OpenAI-compatible
// dialect and `DataInspectionFailed` in its native one; normalizeErrCode maps
// both onto this constant.
const QwenMTCodeDataInspectionFailed = "data_inspection_failed"

// QwenMTHTTPError is a non-200 answer from the Qwen-MT endpoint carrying the
// provider's own error code, so a caller can tell a refusal that will repeat
// on every retry from a transient failure (B-52).
type QwenMTHTTPError struct {
	Status  int
	Code    string
	Message string
	Body    string
}

func (e *QwenMTHTTPError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("qwen-mt HTTP %d: %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("qwen-mt HTTP %d: %s", e.Status, e.Body)
}

// Permanent reports a client error the provider will answer identically for
// every retry: any 4xx except 429 (rate limit). 5xx and transport failures
// stay retryable.
func (e *QwenMTHTTPError) Permanent() bool {
	return e.Status >= 400 && e.Status < 500 && e.Status != http.StatusTooManyRequests
}

// Moderation reports the provider's content-filter refusal (B-52): the text
// itself was rejected, so no retry and no other chapter framing can help.
func (e *QwenMTHTTPError) Moderation() bool {
	return normalizeErrCode(e.Code) == normalizeErrCode(QwenMTCodeDataInspectionFailed)
}

// Explain renders the refusal for a job error a user reads.
func (e *QwenMTHTTPError) Explain() string {
	if e.Moderation() {
		return QwenMTCodeDataInspectionFailed + " — the provider's content filter rejected the text"
	}
	code := e.Code
	if code == "" {
		code = fmt.Sprintf("HTTP %d", e.Status)
	}
	msg := e.Message
	if msg == "" {
		msg = e.Body
	}
	return code + " — " + msg
}

// normalizeErrCode folds the two spellings the provider uses
// (`DataInspectionFailed` / `data_inspection_failed`) onto one.
func normalizeErrCode(code string) string {
	return strings.ToLower(strings.ReplaceAll(code, "_", ""))
}

// QwenMT is a client for the Qwen-MT translation API (OpenAI-compatible with translation_options).
type QwenMT struct {
	baseURL string
	apiKey  string
	model   string
	client  *http.Client
	// retryWait is the base backoff between attempts (multiplied by the
	// attempt number). A field only so tests do not have to sleep.
	retryWait time.Duration
}

func NewQwenMT(baseURL, apiKey, model string) *QwenMT {
	return &QwenMT{
		baseURL:   strings.TrimSuffix(baseURL, "/"),
		apiKey:    apiKey,
		model:     model,
		client:    &http.Client{Timeout: 600 * time.Second},
		retryWait: 15 * time.Second,
	}
}

// Translate sends text to Qwen-MT with translation_options and returns the translation.
func (c *QwenMT) Translate(ctx context.Context, req *QwenMTRequest) (*QwenMTResult, error) {
	// No fallback: the limit comes from the endpoint's max_output_tokens (§3.7).
	if req.MaxTokens <= 0 {
		return nil, fmt.Errorf("qwen-mt: max_tokens is required (endpoint max_output_tokens)")
	}

	translationOpts := map[string]any{
		"source_lang": string(req.SourceLang),
		"target_lang": string(req.TargetLang),
	}
	if len(req.Terms) > 0 {
		translationOpts["terms"] = req.Terms
	}
	if req.Domains != "" {
		translationOpts["domains"] = req.Domains
	}

	body := map[string]any{
		"model": c.model,
		"messages": []map[string]string{
			{"role": "user", "content": req.Text},
		},
		"translation_options": translationOpts,
		"max_tokens":          req.MaxTokens,
		"temperature":         0.3,
		"stream":              false,
	}

	var raw json.RawMessage
	var lastErr error

	for attempt := range maxRetries {
		raw, lastErr = c.doRequest(ctx, body)
		if lastErr == nil {
			break
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("qwen-mt translate: %w", ctx.Err())
		}
		// B-52: a 4xx (other than 429) is the provider's verdict on THIS
		// request — moderation refusals, a bad model name, an invalid key.
		// Repeating it changes nothing, so it fails immediately and the caller
		// can turn it into a PermanentError.
		var httpErr *QwenMTHTTPError
		if errors.As(lastErr, &httpErr) && httpErr.Permanent() {
			slog.Error("qwen-mt refused the request, not retrying",
				"status", httpErr.Status,
				"code", httpErr.Code,
				"message", httpErr.Message,
			)
			return nil, fmt.Errorf("qwen-mt translate: %w", lastErr)
		}
		wait := time.Duration(attempt+1) * c.retryWait
		slog.Warn("qwen-mt call failed, retrying",
			"attempt", attempt+1,
			"error", lastErr,
			"wait", wait,
		)
		time.Sleep(wait)
	}
	if lastErr != nil {
		return nil, fmt.Errorf("qwen-mt translate after %d retries: %w", maxRetries, lastErr)
	}

	return c.parseResponse(raw)
}

func (c *QwenMT) doRequest(ctx context.Context, body any) (json.RawMessage, error) {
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
		body := string(data)
		if len(body) > 500 {
			body = body[:500]
		}
		code, message := parseQwenMTError(data)
		return nil, &QwenMTHTTPError{Status: resp.StatusCode, Code: code, Message: message, Body: body}
	}

	return data, nil
}

// parseQwenMTError reads the provider's error code and message out of a non-200
// body. DashScope answers in two documented shapes: the OpenAI-compatible
// {"error":{"code":…,"message":…}} and its native top-level {"code":…,"message":…}.
// Neither parsing nor a missing code is an error here — the HTTP status alone
// already decides retryability.
func parseQwenMTError(data []byte) (code, message string) {
	var body struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Error   *struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return "", ""
	}
	if body.Error != nil {
		code, message = body.Error.Code, body.Error.Message
		if code == "" {
			code = body.Error.Type
		}
		return code, message
	}
	return body.Code, body.Message
}

func (c *QwenMT) parseResponse(data json.RawMessage) (*QwenMTResult, error) {
	var raw struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}

	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}
	if len(raw.Choices) == 0 {
		return nil, fmt.Errorf("no choices in response")
	}

	return &QwenMTResult{
		Text:         raw.Choices[0].Message.Content,
		FinishReason: raw.Choices[0].FinishReason,
		Usage: Usage{
			PromptTokens:     raw.Usage.PromptTokens,
			CompletionTokens: raw.Usage.CompletionTokens,
			TotalTokens:      raw.Usage.TotalTokens,
		},
	}, nil
}
