package storage

import (
	"context"
	"fmt"

	sq "github.com/Masterminds/squirrel"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var originalCols = []string{
	"id", "title", "original_title", "author", "description", "cover_url",
	"source_lang", "source_url", "genres", "status", "total_chapters",
	"last_fetched_at", "created_by", "created_at", "updated_at",
}

type OriginalRepo struct {
	db *DB
}

func NewOriginalRepo(db *DB) *OriginalRepo {
	return &OriginalRepo{db: db}
}

func scanOriginal(row pgx.Row) (*domain.Original, error) {
	var o domain.Original
	err := row.Scan(
		&o.ID, &o.Title, &o.OriginalTitle, &o.Author, &o.Description, &o.CoverURL,
		&o.SourceLang, &o.SourceURL, &o.Genres, &o.Status, &o.TotalChapters,
		&o.LastFetchedAt, &o.CreatedBy, &o.CreatedAt, &o.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &o, nil
}

func (r *OriginalRepo) Create(ctx context.Context, p *domain.CreateOriginalParams) (*domain.Original, error) {
	status := p.Status
	if status == "" {
		status = "ongoing"
	}
	genres := p.Genres
	if genres == nil {
		genres = []string{}
	}

	q := QB.
		Insert("originals").
		Columns(
			"title", "original_title", "author", "description",
			"cover_url", "source_lang", "source_url", "genres", "status",
			"total_chapters",
		).
		Values(
			p.Title, p.OriginalTitle, p.Author, p.Description,
			p.CoverURL, p.SourceLang, p.SourceURL, genres, status,
			p.TotalChapters,
		).
		Suffix("RETURNING " + joinCols(originalCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build insert original: %w", err)
	}

	o, err := scanOriginal(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("insert original: %w", err)
	}
	return o, nil
}

func (r *OriginalRepo) GetByID(ctx context.Context, id uuid.UUID) (*domain.Original, error) {
	q := QB.
		Select(originalCols...).
		From("originals").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get original: %w", err)
	}

	o, err := scanOriginal(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get original: %w", err)
	}
	return o, nil
}

func (r *OriginalRepo) FindBySourceURL(ctx context.Context, sourceURL string) (*domain.Original, error) {
	q := QB.
		Select(originalCols...).
		From("originals").
		Where("source_url = ?", sourceURL)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build find by source_url: %w", err)
	}

	o, err := scanOriginal(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("find by source_url: %w", err)
	}
	return o, nil
}

func (r *OriginalRepo) Update(ctx context.Context, id uuid.UUID, p *domain.CreateOriginalParams) (*domain.Original, error) {
	q := QB.
		Update("originals").
		Set("title", p.Title).
		Set("original_title", p.OriginalTitle).
		Set("author", p.Author).
		Set("description", p.Description).
		Set("cover_url", p.CoverURL).
		Set("total_chapters", p.TotalChapters).
		Set("updated_at", sq.Expr("now()")).
		Where("id = ?", id).
		Suffix("RETURNING " + joinCols(originalCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build update original: %w", err)
	}

	o, err := scanOriginal(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("update original: %w", err)
	}
	return o, nil
}

func (r *OriginalRepo) UpdateCoverURL(ctx context.Context, id uuid.UUID, coverURL string) error {
	q := QB.
		Update("originals").
		Set("cover_url", coverURL).
		Set("updated_at", sq.Expr("now()")).
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build update cover: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	return err
}

func (r *OriginalRepo) List(ctx context.Context) ([]*domain.Original, error) {
	q := QB.
		Select(originalCols...).
		From("originals").
		OrderBy("created_at DESC")

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list originals: %w", err)
	}

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list originals: %w", err)
	}
	defer rows.Close()

	var originals []*domain.Original
	for rows.Next() {
		o, err := scanOriginal(rows)
		if err != nil {
			return nil, fmt.Errorf("scan original: %w", err)
		}
		originals = append(originals, o)
	}
	return originals, nil
}

func (r *OriginalRepo) Delete(ctx context.Context, id uuid.UUID) error {
	q := QB.
		Delete("originals").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build delete original: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("delete original: %w", err)
	}
	return nil
}
