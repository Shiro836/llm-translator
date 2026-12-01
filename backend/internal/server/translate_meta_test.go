package server

import (
	"context"
	"errors"
	"testing"

	"github.com/forsen/llm_translator/internal/llmclient"
)

type fakeMetaMT struct {
	reqs []*llmclient.QwenMTRequest
	err  error
}

func (f *fakeMetaMT) Translate(_ context.Context, req *llmclient.QwenMTRequest) (*llmclient.QwenMTResult, error) {
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return nil, f.err
	}
	return &llmclient.QwenMTResult{Text: " ru:" + req.Text + " "}, nil
}

// Regression: after max_output_tokens became mandatory, the meta translation
// must pass the endpoint's limit to every Qwen-MT call.
func TestTranslateMetaQwen_PassesMaxTokensAndTrims(t *testing.T) {
	mt := &fakeMetaMT{}
	res, err := translateMetaQwen(context.Background(), mt, 4096, "ru", metaFields{Title: "修罗武神", Author: "善良的蜜蜂", Description: "desc"})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(mt.reqs) != 3 {
		t.Fatalf("calls = %d, want 3", len(mt.reqs))
	}
	for _, r := range mt.reqs {
		if r.MaxTokens != 4096 {
			t.Errorf("MaxTokens = %d, want 4096", r.MaxTokens)
		}
		if string(r.TargetLang) != "ru" {
			t.Errorf("target = %q", r.TargetLang)
		}
	}
	if res.Title != "ru:修罗武神" || res.Author != "ru:善良的蜜蜂" || res.Description != "ru:desc" {
		t.Errorf("result = %+v", res)
	}
}

func TestTranslateMetaQwen_SkipsEmptyFields(t *testing.T) {
	mt := &fakeMetaMT{}
	if _, err := translateMetaQwen(context.Background(), mt, 100, "ru", metaFields{Title: "x"}); err != nil {
		t.Fatal(err)
	}
	if len(mt.reqs) != 1 {
		t.Errorf("calls = %d, want 1", len(mt.reqs))
	}
}

// Errors must surface, not be swallowed into an empty 200 response.
func TestTranslateMetaQwen_ReturnsError(t *testing.T) {
	mt := &fakeMetaMT{err: errors.New("boom")}
	_, err := translateMetaQwen(context.Background(), mt, 100, "ru", metaFields{Title: "x"})
	if err == nil {
		t.Fatal("expected error")
	}
}
