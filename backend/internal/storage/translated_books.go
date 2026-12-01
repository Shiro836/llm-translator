package storage

import (
	"context"
	"fmt"

	sq "github.com/Masterminds/squirrel"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var translatedBookCols = []string{
	"id", "original_id", "title", "author", "description", "target_lang", "cover_url",
	"flow", "agent_endpoint_id", "translation_endpoint_id", "prompt_override",
	"parent_book_id", "fork_from_chapter_id", "forked_at",
	"created_by", "created_at", "updated_at",
}

type TranslatedBookRepo struct {
	db *DB
}

func NewTranslatedBookRepo(db *DB) *TranslatedBookRepo {
	return &TranslatedBookRepo{db: db}
}

func scanTranslatedBook(row pgx.Row) (*domain.TranslatedBook, error) {
	var b domain.TranslatedBook
	err := row.Scan(
		&b.ID, &b.OriginalID, &b.Title, &b.Author, &b.Description, &b.TargetLang, &b.CoverURL,
		&b.Flow, &b.AgentEndpointID, &b.TranslationEndpointID, &b.PromptOverride,
		&b.ParentBookID, &b.ForkFromChapterID, &b.ForkedAt,
		&b.CreatedBy, &b.CreatedAt, &b.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func (r *TranslatedBookRepo) Create(ctx context.Context, p *domain.CreateTranslatedBookParams) (*domain.TranslatedBook, error) {
	targetLang := p.TargetLang
	if targetLang == "" {
		targetLang = "ru"
	}
	flow := p.Flow
	if flow == "" {
		flow = "hybrid"
	}

	q := QB.
		Insert("translated_books").
		Columns(
			"original_id", "title", "author", "description", "target_lang", "cover_url",
			"flow", "agent_endpoint_id", "translation_endpoint_id", "prompt_override",
			"parent_book_id", "fork_from_chapter_id", "created_by",
		).
		Values(
			p.OriginalID, p.Title, p.Author, p.Description, targetLang, p.CoverURL,
			flow, p.AgentEndpointID, p.TranslationEndpointID, p.PromptOverride,
			p.ParentBookID, p.ForkFromChapterID, p.CreatedBy,
		).
		Suffix("RETURNING " + joinCols(translatedBookCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build insert translated_book: %w", err)
	}

	b, err := scanTranslatedBook(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("insert translated_book: %w", err)
	}
	return b, nil
}

func (r *TranslatedBookRepo) GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedBook, error) {
	q := QB.
		Select(translatedBookCols...).
		From("translated_books").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get translated_book: %w", err)
	}

	b, err := scanTranslatedBook(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get translated_book: %w", err)
	}
	return b, nil
}

func (r *TranslatedBookRepo) ListByOriginal(ctx context.Context, originalID uuid.UUID) ([]*domain.TranslatedBook, error) {
	q := QB.
		Select(translatedBookCols...).
		From("translated_books").
		Where("original_id = ?", originalID).
		OrderBy("created_at DESC")

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list translated_books: %w", err)
	}

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list translated_books: %w", err)
	}
	defer rows.Close()

	var books []*domain.TranslatedBook
	for rows.Next() {
		b, err := scanTranslatedBook(rows)
		if err != nil {
			return nil, fmt.Errorf("scan translated_book: %w", err)
		}
		books = append(books, b)
	}
	return books, nil
}

func (r *TranslatedBookRepo) List(ctx context.Context) ([]*domain.TranslatedBook, error) {
	q := QB.
		Select(translatedBookCols...).
		From("translated_books").
		OrderBy("created_at DESC")

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list all translated_books: %w", err)
	}

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list all translated_books: %w", err)
	}
	defer rows.Close()

	var books []*domain.TranslatedBook
	for rows.Next() {
		b, err := scanTranslatedBook(rows)
		if err != nil {
			return nil, fmt.Errorf("scan translated_book: %w", err)
		}
		books = append(books, b)
	}
	return books, nil
}

func (r *TranslatedBookRepo) ListPaged(ctx context.Context, search string, limit, offset int) ([]*domain.TranslatedBook, error) {
	q := QB.
		Select(translatedBookCols...).
		From("translated_books").
		OrderBy("created_at DESC", "id").
		Limit(uint64(limit)).
		Offset(uint64(offset))

	if search != "" {
		q = q.Where("title ILIKE ?", "%"+search+"%")
	}

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list paged translated_books: %w", err)
	}

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list paged translated_books: %w", err)
	}
	defer rows.Close()

	var books []*domain.TranslatedBook
	for rows.Next() {
		b, err := scanTranslatedBook(rows)
		if err != nil {
			return nil, fmt.Errorf("scan translated_book: %w", err)
		}
		books = append(books, b)
	}
	return books, nil
}

func (r *TranslatedBookRepo) Count(ctx context.Context, search string) (int, error) {
	q := QB.
		Select("count(*)").
		From("translated_books")

	if search != "" {
		q = q.Where("title ILIKE ?", "%"+search+"%")
	}

	sql, args, err := q.ToSql()
	if err != nil {
		return 0, fmt.Errorf("build count translated_books: %w", err)
	}

	var count int
	err = r.db.QueryRow(ctx, sql, args...).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count translated_books: %w", err)
	}
	return count, nil
}

func (r *TranslatedBookRepo) Update(ctx context.Context, id uuid.UUID, p *domain.UpdateTranslatedBookParams) (*domain.TranslatedBook, error) {
	q := QB.
		Update("translated_books").
		Where("id = ?", id).
		Set("updated_at", sq.Expr("now()")).
		Suffix("RETURNING " + joinCols(translatedBookCols))

	if p.Title != nil {
		q = q.Set("title", *p.Title)
	}
	if p.Author != nil {
		q = q.Set("author", *p.Author)
	}
	if p.Description != nil {
		q = q.Set("description", *p.Description)
	}
	if p.CoverURL != nil {
		q = q.Set("cover_url", *p.CoverURL)
	}
	if p.PromptOverride != nil {
		q = q.Set("prompt_override", *p.PromptOverride)
	}

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build update translated_book: %w", err)
	}

	b, err := scanTranslatedBook(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("update translated_book: %w", err)
	}
	return b, nil
}

func (r *TranslatedBookRepo) Delete(ctx context.Context, id uuid.UUID) error {
	q := QB.
		Delete("translated_books").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build delete translated_book: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("delete translated_book: %w", err)
	}
	return nil
}
