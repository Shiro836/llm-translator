package service

import (
	"context"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

type OriginalChapterRepo interface {
	Upsert(ctx context.Context, p *domain.CreateOriginalChapterParams) (*domain.OriginalChapter, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.OriginalChapter, error)
	GetByOrdinal(ctx context.Context, originalID uuid.UUID, ordinal int) (*domain.OriginalChapter, error)
	ListByOriginal(ctx context.Context, originalID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.OriginalChapter, error)
	CountByOriginal(ctx context.Context, originalID uuid.UUID) (int, error)
}

type OriginalChapterService struct {
	chapters OriginalChapterRepo
}

func NewOriginalChapterService(chapters OriginalChapterRepo) *OriginalChapterService {
	return &OriginalChapterService{chapters: chapters}
}

func (s *OriginalChapterService) Upsert(ctx context.Context, p *domain.CreateOriginalChapterParams) (*domain.OriginalChapter, error) {
	if p.RawText == "" {
		return nil, fmt.Errorf("raw_text is required")
	}
	if p.Ordinal < 1 {
		return nil, fmt.Errorf("ordinal must be >= 1")
	}

	return s.chapters.Upsert(ctx, p)
}

func (s *OriginalChapterService) GetByID(ctx context.Context, id uuid.UUID) (*domain.OriginalChapter, error) {
	return s.chapters.GetByID(ctx, id)
}

func (s *OriginalChapterService) GetByOrdinal(ctx context.Context, originalID uuid.UUID, ordinal int) (*domain.OriginalChapter, error) {
	return s.chapters.GetByOrdinal(ctx, originalID, ordinal)
}

func (s *OriginalChapterService) ListByOriginal(ctx context.Context, originalID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.OriginalChapter, error) {
	return s.chapters.ListByOriginal(ctx, originalID, sort, limit, offset)
}

func (s *OriginalChapterService) CountByOriginal(ctx context.Context, originalID uuid.UUID) (int, error) {
	return s.chapters.CountByOriginal(ctx, originalID)
}
