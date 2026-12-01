package storage

import (
	"context"
	"encoding/json"
	"fmt"

	sq "github.com/Masterminds/squirrel"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var endpointCols = []string{
	"id", "name", "base_url", "api_key_encrypted", "api_type", "model_name",
	"max_context_tokens", "max_output_tokens", "max_concurrent", "options", "created_at", "updated_at",
}

type EndpointRepo struct{ db *DB }

func NewEndpointRepo(db *DB) *EndpointRepo { return &EndpointRepo{db: db} }

func scanEndpoint(row pgx.Row) (*domain.LLMEndpoint, error) {
	var e domain.LLMEndpoint
	err := row.Scan(
		&e.ID, &e.Name, &e.BaseURL, &e.APIKey, &e.APIType, &e.ModelName,
		&e.MaxContextTokens, &e.MaxOutputTokens, &e.MaxConcurrent, &e.Options, &e.CreatedAt, &e.UpdatedAt,
	)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func (r *EndpointRepo) Create(ctx context.Context, p *domain.CreateEndpointParams) (*domain.LLMEndpoint, error) {
	apiType := p.APIType
	if apiType == "" {
		apiType = "openai"
	}
	maxConc := p.MaxConcurrent
	if maxConc == 0 {
		maxConc = 2
	}
	opts := p.Options
	if opts == nil {
		opts = json.RawMessage(`{}`)
	}

	q := QB.
		Insert("llm_endpoints").
		Columns(
			"name", "base_url", "api_key_encrypted", "api_type",
			"model_name", "max_context_tokens", "max_output_tokens", "max_concurrent", "options",
		).
		Values(
			p.Name, p.BaseURL, p.APIKey, apiType,
			p.ModelName, p.MaxContextTokens, p.MaxOutputTokens, maxConc, opts,
		).
		Suffix("RETURNING " + joinCols(endpointCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build insert endpoint: %w", err)
	}

	e, err := scanEndpoint(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("insert endpoint: %w", err)
	}
	return e, nil
}

func (r *EndpointRepo) GetByID(ctx context.Context, id uuid.UUID) (*domain.LLMEndpoint, error) {
	q := QB.
		Select(endpointCols...).
		From("llm_endpoints").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get endpoint: %w", err)
	}

	e, err := scanEndpoint(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("get endpoint: %w", err)
	}
	return e, nil
}

func (r *EndpointRepo) List(ctx context.Context) ([]*domain.LLMEndpoint, error) {
	q := QB.
		Select(endpointCols...).
		From("llm_endpoints").
		OrderBy("created_at DESC")

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list endpoints: %w", err)
	}

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list endpoints: %w", err)
	}
	defer rows.Close()

	var endpoints []*domain.LLMEndpoint
	for rows.Next() {
		var e domain.LLMEndpoint
		if err := rows.Scan(
			&e.ID, &e.Name, &e.BaseURL, &e.APIKey, &e.APIType, &e.ModelName,
			&e.MaxContextTokens, &e.MaxOutputTokens, &e.MaxConcurrent, &e.Options, &e.CreatedAt, &e.UpdatedAt,
		); err != nil {
			return nil, err
		}
		endpoints = append(endpoints, &e)
	}
	return endpoints, rows.Err()
}

func (r *EndpointRepo) Update(ctx context.Context, id uuid.UUID, p *domain.UpdateEndpointParams) (*domain.LLMEndpoint, error) {
	q := QB.
		Update("llm_endpoints").
		Set("updated_at", sq.Expr("now()")).
		Where("id = ?", id)

	if p.Name != nil {
		q = q.Set("name", *p.Name)
	}
	if p.BaseURL != nil {
		q = q.Set("base_url", *p.BaseURL)
	}
	if p.APIKey != nil {
		q = q.Set("api_key_encrypted", *p.APIKey)
	}
	if p.ModelName != nil {
		q = q.Set("model_name", *p.ModelName)
	}
	if p.MaxContextTokens != nil {
		q = q.Set("max_context_tokens", *p.MaxContextTokens)
	}
	if p.MaxOutputTokens != nil {
		q = q.Set("max_output_tokens", *p.MaxOutputTokens)
	}
	if p.MaxConcurrent != nil {
		q = q.Set("max_concurrent", *p.MaxConcurrent)
	}
	if p.Options != nil {
		q = q.Set("options", p.Options)
	}

	q = q.Suffix("RETURNING " + joinCols(endpointCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build update endpoint: %w", err)
	}

	e, err := scanEndpoint(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("update endpoint: %w", err)
	}
	return e, nil
}

func (r *EndpointRepo) Delete(ctx context.Context, id uuid.UUID) error {
	q := QB.
		Delete("llm_endpoints").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build delete endpoint: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	return err
}
