//go:build integration

package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/forsen/llm_translator/internal/service"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/google/uuid"
)

// B-4: creating a translated book creates and attaches its auto glossary
// atomically — no lazy creation in the job handler.
func TestTranslatedBookService_Create_AttachesAutoGlossary(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	orig, err := storage.NewOriginalRepo(db).Create(ctx, &domain.CreateOriginalParams{Title: "o-" + uuid.NewString(), SourceLang: "zh"})
	if err != nil {
		t.Fatal(err)
	}
	glossaries := storage.NewGlossaryRepo(db)
	svc := service.NewTranslatedBookService(db, storage.NewTranslatedBookRepo(db), storage.NewOriginalRepo(db), glossaries, rbac.NewChecker(storage.NewPermissionRepo(db), time.Minute))

	// B-16: the agent flow needs an agent endpoint, checked by the service.
	ep, err := storage.NewEndpointRepo(db).Create(ctx, &domain.CreateEndpointParams{
		Name:      "ep-" + uuid.NewString(),
		BaseURL:   "https://example.invalid/v1",
		APIKey:    "k",
		APIType:   "openai",
		ModelName: "m",
		// The endpoint only has to exist here; the value satisfies the schema's
		// max_output_tokens > 0 check.
		MaxOutputTokens: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}

	book, err := svc.Create(ctx, &domain.CreateTranslatedBookParams{
		OriginalID:      orig.ID,
		Title:           "b",
		TargetLang:      "ru",
		Flow:            domain.FlowAgent,
		AgentEndpointID: &ep.ID,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	gs, err := glossaries.ListByBookAttachment(ctx, book.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(gs) != 1 || !gs[0].IsAuto || gs[0].SourceLang != "zh" || gs[0].TargetLang != "ru" {
		t.Fatalf("attached glossaries = %+v, want exactly one auto zh→ru", gs)
	}
}
