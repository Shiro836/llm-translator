package service

import (
	"context"
	"errors"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

// fakeEndpointRepo records what reached storage.
type fakeEndpointRepo struct {
	created []*domain.CreateEndpointParams
}

func (f *fakeEndpointRepo) Create(_ context.Context, p *domain.CreateEndpointParams) (*domain.LLMEndpoint, error) {
	f.created = append(f.created, p)
	return &domain.LLMEndpoint{ID: uuid.New(), Name: p.Name, MaxOutputTokens: p.MaxOutputTokens}, nil
}
func (f *fakeEndpointRepo) GetByID(context.Context, uuid.UUID) (*domain.LLMEndpoint, error) {
	return nil, nil
}
func (f *fakeEndpointRepo) List(context.Context) ([]*domain.LLMEndpoint, error) { return nil, nil }
func (f *fakeEndpointRepo) Update(context.Context, uuid.UUID, *domain.UpdateEndpointParams) (*domain.LLMEndpoint, error) {
	return nil, nil
}
func (f *fakeEndpointRepo) Delete(context.Context, uuid.UUID) error { return nil }

// §3.7: max_output_tokens is required — an endpoint without it would fail at
// job time, so it is rejected as bad input (400 via domain.ErrValidation).
func TestEndpointCreateRequiresMaxOutputTokens(t *testing.T) {
	repo := &fakeEndpointRepo{}
	svc := NewEndpointService(repo)

	_, err := svc.Create(context.Background(), &domain.CreateEndpointParams{
		Name: "agent", BaseURL: "https://api.deepseek.com", ModelName: "deepseek-v4-flash",
	})
	if err == nil {
		t.Fatal("expected an error for a missing max_output_tokens")
	}
	if !errors.Is(err, domain.ErrValidation) {
		t.Errorf("error = %v, want it to wrap domain.ErrValidation", err)
	}
	if len(repo.created) != 0 {
		t.Errorf("endpoint written to storage despite validation failure")
	}
}

func TestEndpointCreateValidationErrorsAreValidation(t *testing.T) {
	svc := NewEndpointService(&fakeEndpointRepo{})
	cases := map[string]*domain.CreateEndpointParams{
		"name":       {BaseURL: "u", ModelName: "m", MaxOutputTokens: 100},
		"base_url":   {Name: "n", ModelName: "m", MaxOutputTokens: 100},
		"model_name": {Name: "n", BaseURL: "u", MaxOutputTokens: 100},
	}
	for missing, p := range cases {
		_, err := svc.Create(context.Background(), p)
		if err == nil || !errors.Is(err, domain.ErrValidation) {
			t.Errorf("missing %s: error = %v, want domain.ErrValidation", missing, err)
		}
	}
}

func TestEndpointCreatePassesMaxOutputTokens(t *testing.T) {
	repo := &fakeEndpointRepo{}
	svc := NewEndpointService(repo)

	ep, err := svc.Create(context.Background(), &domain.CreateEndpointParams{
		Name: "agent", BaseURL: "u", ModelName: "m", MaxOutputTokens: 32768,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if ep.MaxOutputTokens != 32768 || repo.created[0].MaxOutputTokens != 32768 {
		t.Errorf("max_output_tokens = %d / %d, want 32768", ep.MaxOutputTokens, repo.created[0].MaxOutputTokens)
	}
}
