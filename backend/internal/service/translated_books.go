package service

import (
	"context"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/google/uuid"
)

type TranslatedBookRepo interface {
	Create(ctx context.Context, p *domain.CreateTranslatedBookParams) (*domain.TranslatedBook, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedBook, error)
	ListByOriginal(ctx context.Context, originalID uuid.UUID) ([]*domain.TranslatedBook, error)
	List(ctx context.Context) ([]*domain.TranslatedBook, error)
	ListPaged(ctx context.Context, search string, limit, offset int) ([]*domain.TranslatedBook, error)
	Count(ctx context.Context, search string) (int, error)
	Update(ctx context.Context, id uuid.UUID, p *domain.UpdateTranslatedBookParams) (*domain.TranslatedBook, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

// GlossaryRepo is what the book service needs to provision a book's auto glossary.
type GlossaryRepo interface {
	Create(ctx context.Context, p *domain.CreateGlossaryParams) (*domain.Glossary, error)
	AttachToBook(ctx context.Context, glossaryID, translatedBookID uuid.UUID, role string) error
}

// OriginalGetter resolves the original a book is created from (for source_lang).
type OriginalGetter interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.Original, error)
}

type TranslatedBookService struct {
	db         *storage.DB
	books      TranslatedBookRepo
	originals  OriginalGetter
	glossaries GlossaryRepo
	ac         *rbac.Checker
}

func NewTranslatedBookService(db *storage.DB, books TranslatedBookRepo, originals OriginalGetter, glossaries GlossaryRepo, ac *rbac.Checker) *TranslatedBookService {
	return &TranslatedBookService{db: db, books: books, originals: originals, glossaries: glossaries, ac: ac}
}

// Create inserts a translated book, provisions and attaches its auto glossary
// (the agents' write target — B-4: never lazily created by jobs), and grants
// the creator write+delete on it — all atomically.
func (s *TranslatedBookService) Create(ctx context.Context, p *domain.CreateTranslatedBookParams) (*domain.TranslatedBook, error) {
	if p.Title == "" {
		return nil, fmt.Errorf("%w: title is required", domain.ErrValidation)
	}
	if p.OriginalID == uuid.Nil {
		return nil, fmt.Errorf("%w: original_id is required", domain.ErrValidation)
	}
	if p.TargetLang == "" {
		return nil, fmt.Errorf("%w: target_lang is required", domain.ErrValidation)
	}
	// B-16: the flow and the endpoints it needs are validated here, not only in
	// the HTML form handler — otherwise a JSON client creates a book (plus its
	// auto glossary) that no job can ever translate.
	if !domain.ValidFlow(p.Flow) {
		return nil, fmt.Errorf("%w: flow must be one of %q/%q, got %q",
			domain.ErrValidation, domain.FlowAgent, domain.FlowHybrid, p.Flow)
	}
	if p.AgentEndpointID == nil {
		return nil, fmt.Errorf("%w: agent_endpoint_id is required for the %q flow", domain.ErrValidation, p.Flow)
	}
	if p.Flow == domain.FlowHybrid && p.TranslationEndpointID == nil {
		return nil, fmt.Errorf("%w: translation_endpoint_id is required for the %q flow", domain.ErrValidation, p.Flow)
	}
	original, err := s.originals.GetByID(ctx, p.OriginalID)
	if err != nil {
		return nil, fmt.Errorf("load original: %w", err)
	}
	if original == nil {
		return nil, fmt.Errorf("%w: original %s not found", domain.ErrValidation, p.OriginalID)
	}

	var book *domain.TranslatedBook
	err = storage.Tx(ctx, s.db, func(ctx context.Context) error {
		var txErr error
		book, txErr = s.books.Create(ctx, p)
		if txErr != nil {
			return txErr
		}
		auto, txErr := s.glossaries.Create(ctx, &domain.CreateGlossaryParams{
			Name:       "Auto: " + p.Title,
			SourceLang: original.SourceLang,
			TargetLang: p.TargetLang,
			OwnerID:    p.CreatedBy,
			IsAuto:     true,
		})
		if txErr != nil {
			return fmt.Errorf("create auto glossary: %w", txErr)
		}
		if txErr := s.glossaries.AttachToBook(ctx, auto.ID, book.ID, domain.GlossaryRoleAuto); txErr != nil {
			return fmt.Errorf("attach auto glossary: %w", txErr)
		}
		if p.CreatedBy != nil {
			return s.ac.GrantForUser(ctx, *p.CreatedBy, rbac.ResTranslatedBook, book.ID, rbac.ActionWrite, rbac.ActionDelete)
		}
		return nil
	})
	return book, err
}

func (s *TranslatedBookService) GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedBook, error) {
	return s.books.GetByID(ctx, id)
}

func (s *TranslatedBookService) ListByOriginal(ctx context.Context, originalID uuid.UUID) ([]*domain.TranslatedBook, error) {
	return s.books.ListByOriginal(ctx, originalID)
}

func (s *TranslatedBookService) List(ctx context.Context) ([]*domain.TranslatedBook, error) {
	return s.books.List(ctx)
}

func (s *TranslatedBookService) ListPaged(ctx context.Context, search string, limit, offset int) ([]*domain.TranslatedBook, error) {
	return s.books.ListPaged(ctx, search, limit, offset)
}

func (s *TranslatedBookService) Count(ctx context.Context, search string) (int, error) {
	return s.books.Count(ctx, search)
}

func (s *TranslatedBookService) Update(ctx context.Context, id uuid.UUID, p *domain.UpdateTranslatedBookParams) (*domain.TranslatedBook, error) {
	return s.books.Update(ctx, id, p)
}

func (s *TranslatedBookService) Delete(ctx context.Context, id uuid.UUID) error {
	return s.books.Delete(ctx, id)
}
