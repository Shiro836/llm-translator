package llmclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/forsen/llm_translator/internal/lang"
)

// dataInspectionBody is the real shape DashScope's OpenAI-compatible endpoint
// answers a moderation refusal with (B-52, hybrid A/B 2026-08-18 ch.9/10).
const dataInspectionBody = `{"error":{"code":"data_inspection_failed","param":null,` +
	`"message":"Input data may contain inappropriate content.","type":"data_inspection_failed"}}`

func newTestQwenMT(t *testing.T, url string) *QwenMT {
	t.Helper()
	c := NewQwenMT(url, "test-key", "qwen-mt-flash")
	c.retryWait = time.Millisecond // keep the retry test fast
	return c
}

func qwenReq(text string) *QwenMTRequest {
	return &QwenMTRequest{
		Text:       text,
		SourceLang: lang.Code("zh"),
		TargetLang: lang.Code("ru"),
		MaxTokens:  1024,
	}
}

// B-52: the provider's content filter is a verdict, not a hiccup. Retrying it
// three times only wastes time and money — the same text always comes back
// refused.
func TestQwenMT_DataInspectionFailedIsNotRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(dataInspectionBody))
	}))
	defer srv.Close()

	_, err := newTestQwenMT(t, srv.URL).Translate(context.Background(), qwenReq("修罗武神"))
	if err == nil {
		t.Fatal("expected an error for a 400 data_inspection_failed")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("HTTP requests = %d, want 1 (a 4xx refusal must not be retried)", got)
	}
	var httpErr *QwenMTHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("error = %T %v, want a *QwenMTHTTPError", err, err)
	}
	if httpErr.Status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", httpErr.Status)
	}
	if httpErr.Code != "data_inspection_failed" {
		t.Errorf("code = %q, want data_inspection_failed", httpErr.Code)
	}
	if !strings.Contains(httpErr.Message, "inappropriate content") {
		t.Errorf("message = %q, want the provider's message", httpErr.Message)
	}
	if !httpErr.Permanent() {
		t.Error("a 400 must be Permanent()")
	}
	if !httpErr.Moderation() {
		t.Error("data_inspection_failed must be Moderation()")
	}
}

// The DashScope-native error shape (top-level code/message) must be understood
// as well — the same refusal, spelled differently.
func TestQwenMT_NativeErrorShapeIsParsed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":"DataInspectionFailed","message":"Input data may contain inappropriate content.","request_id":"abc"}`))
	}))
	defer srv.Close()

	_, err := newTestQwenMT(t, srv.URL).Translate(context.Background(), qwenReq("x"))
	var httpErr *QwenMTHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("error = %T %v, want a *QwenMTHTTPError", err, err)
	}
	if !httpErr.Moderation() {
		t.Errorf("code %q must be recognised as a moderation refusal", httpErr.Code)
	}
}

// The counterpart: rate limits and server errors stay retryable. Without this
// the "do not retry 4xx" rule would be too broad and every 429 would fail a
// chapter.
func TestQwenMT_RateLimitAndServerErrorsAreRetried(t *testing.T) {
	for name, status := range map[string]int{"429": http.StatusTooManyRequests, "500": http.StatusInternalServerError} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 {
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"error":{"code":"throttled","message":"slow down"}}`))
					return
				}
				_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Перевод."}}],"usage":{"total_tokens":7}}`))
			}))
			defer srv.Close()

			res, err := newTestQwenMT(t, srv.URL).Translate(context.Background(), qwenReq("x"))
			if err != nil {
				t.Fatalf("translate: %v", err)
			}
			if res.Text != "Перевод." {
				t.Errorf("text = %q", res.Text)
			}
			if got := calls.Load(); got != 2 {
				t.Errorf("HTTP requests = %d, want 2 (first attempt failed, second succeeded)", got)
			}
		})
	}
}

// The MT endpoint truncates silently at max_tokens: the only sign is
// finish_reason=length, so it has to reach the caller (§3.16 hybrid gates).
func TestQwenMT_ParsesFinishReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"length","message":{"content":"Пере"}}],"usage":{"total_tokens":3}}`))
	}))
	defer srv.Close()

	res, err := newTestQwenMT(t, srv.URL).Translate(context.Background(), qwenReq("x"))
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	if res.FinishReason != "length" {
		t.Errorf("finish reason = %q, want %q", res.FinishReason, "length")
	}
}
