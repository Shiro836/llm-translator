package service

import (
	"context"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/google/uuid"
)

type TranslatedChapterRepo interface {
	Create(ctx context.Context, p *domain.CreateTranslatedChapterParams) (*domain.TranslatedChapter, error)
	Upsert(ctx context.Context, p *domain.CreateTranslatedChapterParams) (*domain.TranslatedChapter, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedChapter, error)
	GetByOrdinal(ctx context.Context, bookID uuid.UUID, ordinal int) (*domain.TranslatedChapter, error)
	ListByBook(ctx context.Context, bookID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error)
	CountByBook(ctx context.Context, bookID uuid.UUID) (int, error)
	// §3.14 quality flags: the "flagged only" filter is a SQL predicate, so
	// the pagination and the counts stay honest.
	ListFlaggedByBook(ctx context.Context, bookID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error)
	CountFlaggedByBook(ctx context.Context, bookID uuid.UUID) (int, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

type TranslatedChapterService struct {
	db       *storage.DB
	chapters TranslatedChapterRepo
}

func NewTranslatedChapterService(db *storage.DB, chapters TranslatedChapterRepo) *TranslatedChapterService {
	return &TranslatedChapterService{db: db, chapters: chapters}
}

func (s *TranslatedChapterService) Create(ctx context.Context, p *domain.CreateTranslatedChapterParams) (*domain.TranslatedChapter, error) {
	if p.TranslatedBookID == uuid.Nil {
		return nil, fmt.Errorf("translated_book_id is required")
	}
	if p.ChapterID == uuid.Nil {
		return nil, fmt.Errorf("chapter_id is required")
	}
	if p.Ordinal < 1 {
		return nil, fmt.Errorf("ordinal must be >= 1")
	}
	if !domain.ValidChapterSource(p.Source) {
		return nil, fmt.Errorf("%w: source must be %q or %q", domain.ErrValidation, domain.ChapterSourceAgent, domain.ChapterSourceImport)
	}
	return s.chapters.Create(ctx, p)
}

// ImportChapters upserts a batch of already-translated chapters (§3.6) in one
// transaction: either the whole import lands or none of it does. Every row must
// carry an explicit provenance.
func (s *TranslatedChapterService) ImportChapters(ctx context.Context, params []*domain.CreateTranslatedChapterParams) ([]*domain.TranslatedChapter, error) {
	for _, p := range params {
		if p.TranslatedBookID == uuid.Nil {
			return nil, fmt.Errorf("%w: translated_book_id is required", domain.ErrValidation)
		}
		if p.ChapterID == uuid.Nil {
			return nil, fmt.Errorf("%w: chapter_id is required", domain.ErrValidation)
		}
		if p.Ordinal < 1 {
			return nil, fmt.Errorf("%w: ordinal must be >= 1", domain.ErrValidation)
		}
		if !domain.ValidChapterSource(p.Source) {
			return nil, fmt.Errorf("%w: source must be %q or %q", domain.ErrValidation, domain.ChapterSourceAgent, domain.ChapterSourceImport)
		}
	}

	saved := make([]*domain.TranslatedChapter, 0, len(params))
	err := storage.Tx(ctx, s.db, func(ctx context.Context) error {
		saved = saved[:0]
		for _, p := range params {
			c, err := s.chapters.Upsert(ctx, p)
			if err != nil {
				return fmt.Errorf("upsert chapter %d: %w", p.Ordinal, err)
			}
			saved = append(saved, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

func (s *TranslatedChapterService) GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedChapter, error) {
	return s.chapters.GetByID(ctx, id)
}

func (s *TranslatedChapterService) GetByOrdinal(ctx context.Context, bookID uuid.UUID, ordinal int) (*domain.TranslatedChapter, error) {
	return s.chapters.GetByOrdinal(ctx, bookID, ordinal)
}

func (s *TranslatedChapterService) ListByBook(ctx context.Context, bookID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error) {
	return s.chapters.ListByBook(ctx, bookID, sort, limit, offset)
}

func (s *TranslatedChapterService) CountByBook(ctx context.Context, bookID uuid.UUID) (int, error) {
	return s.chapters.CountByBook(ctx, bookID)
}

func (s *TranslatedChapterService) ListFlaggedByBook(ctx context.Context, bookID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error) {
	return s.chapters.ListFlaggedByBook(ctx, bookID, sort, limit, offset)
}

func (s *TranslatedChapterService) CountFlaggedByBook(ctx context.Context, bookID uuid.UUID) (int, error) {
	return s.chapters.CountFlaggedByBook(ctx, bookID)
}

func (s *TranslatedChapterService) Delete(ctx context.Context, id uuid.UUID) error {
	return s.chapters.Delete(ctx, id)
}
