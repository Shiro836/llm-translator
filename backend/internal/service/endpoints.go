package service

import (
	"context"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

type EndpointRepo interface {
	Create(ctx context.Context, p *domain.CreateEndpointParams) (*domain.LLMEndpoint, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.LLMEndpoint, error)
	List(ctx context.Context) ([]*domain.LLMEndpoint, error)
	Update(ctx context.Context, id uuid.UUID, p *domain.UpdateEndpointParams) (*domain.LLMEndpoint, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

type EndpointService struct {
	endpoints EndpointRepo
}

func NewEndpointService(endpoints EndpointRepo) *EndpointService {
	return &EndpointService{endpoints: endpoints}
}

func (s *EndpointService) Create(ctx context.Context, p *domain.CreateEndpointParams) (*domain.LLMEndpoint, error) {
	if p.Name == "" {
		return nil, fmt.Errorf("%w: name is required", domain.ErrValidation)
	}
	if p.BaseURL == "" {
		return nil, fmt.Errorf("%w: base_url is required", domain.ErrValidation)
	}
	if p.ModelName == "" {
		return nil, fmt.Errorf("%w: model_name is required", domain.ErrValidation)
	}
	// No fallback: without an explicit output limit every job on this endpoint
	// would fail at run time (§3.7).
	if p.MaxOutputTokens <= 0 {
		return nil, fmt.Errorf("%w: max_output_tokens is required and must be > 0", domain.ErrValidation)
	}
	return s.endpoints.Create(ctx, p)
}

func (s *EndpointService) GetByID(ctx context.Context, id uuid.UUID) (*domain.LLMEndpoint, error) {
	return s.endpoints.GetByID(ctx, id)
}

func (s *EndpointService) List(ctx context.Context) ([]*domain.LLMEndpoint, error) {
	return s.endpoints.List(ctx)
}

func (s *EndpointService) Update(ctx context.Context, id uuid.UUID, p *domain.UpdateEndpointParams) (*domain.LLMEndpoint, error) {
	if p.MaxOutputTokens != nil && *p.MaxOutputTokens <= 0 {
		return nil, fmt.Errorf("%w: max_output_tokens must be > 0", domain.ErrValidation)
	}
	return s.endpoints.Update(ctx, id, p)
}

func (s *EndpointService) Delete(ctx context.Context, id uuid.UUID) error {
	return s.endpoints.Delete(ctx, id)
}
