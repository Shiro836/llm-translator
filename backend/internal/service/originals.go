package service

import (
	"context"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

type OriginalRepo interface {
	Create(ctx context.Context, p *domain.CreateOriginalParams) (*domain.Original, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.Original, error)
	FindBySourceURL(ctx context.Context, sourceURL string) (*domain.Original, error)
	Update(ctx context.Context, id uuid.UUID, p *domain.CreateOriginalParams) (*domain.Original, error)
	UpdateCoverURL(ctx context.Context, id uuid.UUID, coverURL string) error
	List(ctx context.Context) ([]*domain.Original, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

type OriginalService struct {
	originals OriginalRepo
}

func NewOriginalService(originals OriginalRepo) *OriginalService {
	return &OriginalService{originals: originals}
}

func (s *OriginalService) Create(ctx context.Context, p *domain.CreateOriginalParams) (*domain.Original, error) {
	if p.Title == "" {
		return nil, fmt.Errorf("title is required")
	}
	if p.SourceLang == "" {
		return nil, fmt.Errorf("source_lang is required")
	}

	return s.originals.Create(ctx, p)
}

func (s *OriginalService) GetByID(ctx context.Context, id uuid.UUID) (*domain.Original, error) {
	return s.originals.GetByID(ctx, id)
}

func (s *OriginalService) FindBySourceURL(ctx context.Context, sourceURL string) (*domain.Original, error) {
	return s.originals.FindBySourceURL(ctx, sourceURL)
}

func (s *OriginalService) Update(ctx context.Context, id uuid.UUID, p *domain.CreateOriginalParams) (*domain.Original, error) {
	return s.originals.Update(ctx, id, p)
}

func (s *OriginalService) UpdateCoverURL(ctx context.Context, id uuid.UUID, coverURL string) error {
	return s.originals.UpdateCoverURL(ctx, id, coverURL)
}

func (s *OriginalService) List(ctx context.Context) ([]*domain.Original, error) {
	return s.originals.List(ctx)
}

func (s *OriginalService) Delete(ctx context.Context, id uuid.UUID) error {
	return s.originals.Delete(ctx, id)
}
