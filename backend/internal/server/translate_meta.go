package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/forsen/llm_translator/internal/lang"
	"github.com/forsen/llm_translator/internal/llmclient"
)

// metaFields are the book metadata fields translated by /api/translate-meta.
type metaFields struct {
	Title       string `json:"title"`
	Author      string `json:"author"`
	Description string `json:"description"`
}

// metaTranslator is the subset of the Qwen-MT client used here (fakeable).
type metaTranslator interface {
	Translate(ctx context.Context, req *llmclient.QwenMTRequest) (*llmclient.QwenMTResult, error)
}

// translateMetaQwen translates each non-empty field separately with the
// endpoint's max_output_tokens. Any failure is returned (never swallowed).
func translateMetaQwen(ctx context.Context, mt metaTranslator, maxTokens int, targetLang string, in metaFields) (metaFields, error) {
	tgt := lang.Code(targetLang)
	one := func(field, text string) (string, error) {
		if text == "" {
			return "", nil
		}
		r, err := mt.Translate(ctx, &llmclient.QwenMTRequest{
			Text: text, SourceLang: lang.Auto, TargetLang: tgt, MaxTokens: maxTokens,
		})
		if err != nil {
			return "", fmt.Errorf("translate %s: %w", field, err)
		}
		return strings.TrimSpace(r.Text), nil
	}
	var out metaFields
	var err error
	if out.Title, err = one("title", in.Title); err != nil {
		return out, err
	}
	if out.Author, err = one("author", in.Author); err != nil {
		return out, err
	}
	if out.Description, err = one("description", in.Description); err != nil {
		return out, err
	}
	return out, nil
}
