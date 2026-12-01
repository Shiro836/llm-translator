package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/service"
	"github.com/google/uuid"
)

// missingOriginals resolves every original to (nil, nil) — the "original not
// found" case, without touching a database.
type missingOriginals struct{ calls int }

func (m *missingOriginals) GetByID(ctx context.Context, id uuid.UUID) (*domain.Original, error) {
	m.calls++
	return nil, nil
}

// B-15: validation failures must be distinguishable from infrastructure
// failures so handlers can answer 400 instead of 500.
func TestTranslatedBookService_Create_ValidationErrors(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name   string
		params *domain.CreateTranslatedBookParams
	}{
		{"empty", &domain.CreateTranslatedBookParams{}},
		{"missing title", &domain.CreateTranslatedBookParams{OriginalID: uuid.New(), TargetLang: "ru"}},
		{"missing original_id", &domain.CreateTranslatedBookParams{Title: "T", TargetLang: "ru"}},
		{"missing target_lang", &domain.CreateTranslatedBookParams{Title: "T", OriginalID: uuid.New()}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// nil repos: validation must happen before any repo call.
			svc := service.NewTranslatedBookService(nil, nil, nil, nil, nil)
			book, err := svc.Create(ctx, c.params)
			if book != nil {
				t.Fatalf("expected nil book, got %+v", book)
			}
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("expected ErrValidation, got %v", err)
			}
		})
	}
}

// B-15: a missing original is caller error, not a server fault.
func TestTranslatedBookService_Create_OriginalNotFound(t *testing.T) {
	originals := &missingOriginals{}
	svc := service.NewTranslatedBookService(nil, nil, originals, nil, nil)

	epID := uuid.New()
	book, err := svc.Create(context.Background(), &domain.CreateTranslatedBookParams{
		Title:           "T",
		OriginalID:      uuid.New(),
		TargetLang:      "ru",
		Flow:            domain.FlowAgent,
		AgentEndpointID: &epID,
	})
	if book != nil {
		t.Fatalf("expected nil book, got %+v", book)
	}
	if originals.calls != 1 {
		t.Fatalf("expected the original to be looked up once, got %d", originals.calls)
	}
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("expected ErrValidation, got %v", err)
	}
}

// foundOriginals resolves every original to a real one — validation of the
// book's own fields must happen without touching the database.
type foundOriginals struct{ calls int }

func (f *foundOriginals) GetByID(ctx context.Context, id uuid.UUID) (*domain.Original, error) {
	f.calls++
	return &domain.Original{ID: id, Title: "o", SourceLang: "zh"}, nil
}

// B-16: the flow is validated in the service, not only in the HTML form
// handler — a JSON client used to create a book that no job could translate.
func TestTranslatedBookService_Create_FlowValidation(t *testing.T) {
	epID := uuid.New()
	mtID := uuid.New()

	cases := []struct {
		name   string
		params *domain.CreateTranslatedBookParams
	}{
		{"missing flow", &domain.CreateTranslatedBookParams{
			Title: "T", OriginalID: uuid.New(), TargetLang: "ru", AgentEndpointID: &epID,
		}},
		{"unknown flow", &domain.CreateTranslatedBookParams{
			Title: "T", OriginalID: uuid.New(), TargetLang: "ru", Flow: "nonsense", AgentEndpointID: &epID,
		}},
		{"agent flow without agent endpoint", &domain.CreateTranslatedBookParams{
			Title: "T", OriginalID: uuid.New(), TargetLang: "ru", Flow: domain.FlowAgent,
		}},
		{"hybrid flow without agent endpoint", &domain.CreateTranslatedBookParams{
			Title: "T", OriginalID: uuid.New(), TargetLang: "ru", Flow: domain.FlowHybrid,
			TranslationEndpointID: &mtID,
		}},
		{"hybrid flow without translation endpoint", &domain.CreateTranslatedBookParams{
			Title: "T", OriginalID: uuid.New(), TargetLang: "ru", Flow: domain.FlowHybrid,
			AgentEndpointID: &epID,
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// nil repos: nothing may be written for an invalid book.
			svc := service.NewTranslatedBookService(nil, nil, &foundOriginals{}, nil, nil)
			book, err := svc.Create(context.Background(), c.params)
			if book != nil {
				t.Fatalf("expected nil book, got %+v", book)
			}
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("expected ErrValidation, got %v", err)
			}
		})
	}
}

// domain owns the flow ids so the service can validate them without importing
// the translator (B-16).
func TestDomainValidFlow(t *testing.T) {
	for _, c := range []struct {
		flow string
		want bool
	}{
		{domain.FlowAgent, true},
		{domain.FlowHybrid, true},
		{"", false},
		{"nonsense", false},
		{"Agent", false},
		{" hybrid", false},
	} {
		if got := domain.ValidFlow(c.flow); got != c.want {
			t.Errorf("ValidFlow(%q) = %v, want %v", c.flow, got, c.want)
		}
	}
}
