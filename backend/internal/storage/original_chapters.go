package storage

import (
	"context"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var originalChapterCols = []string{
	"id", "original_id", "ordinal", "title", "raw_text", "source_url", "fetched_at",
}

type OriginalChapterRepo struct {
	db *DB
}

func NewOriginalChapterRepo(db *DB) *OriginalChapterRepo {
	return &OriginalChapterRepo{db: db}
}

func scanOriginalChapter(row pgx.Row) (*domain.OriginalChapter, error) {
	var c domain.OriginalChapter
	err := row.Scan(
		&c.ID, &c.OriginalID, &c.Ordinal, &c.Title,
		&c.RawText, &c.SourceURL, &c.FetchedAt,
	)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *OriginalChapterRepo) Upsert(ctx context.Context, p *domain.CreateOriginalChapterParams) (*domain.OriginalChapter, error) {
	q := QB.
		Insert("original_chapters").
		Columns("original_id", "ordinal", "title", "raw_text", "source_url").
		Values(p.OriginalID, p.Ordinal, p.Title, p.RawText, p.SourceURL).
		Suffix(`ON CONFLICT (original_id, ordinal) DO UPDATE SET
			title = EXCLUDED.title,
			raw_text = EXCLUDED.raw_text,
			source_url = EXCLUDED.source_url,
			fetched_at = now()
		RETURNING ` + joinCols(originalChapterCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build insert original_chapter: %w", err)
	}

	c, err := scanOriginalChapter(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("insert original_chapter: %w", err)
	}
	return c, nil
}

func (r *OriginalChapterRepo) GetByID(ctx context.Context, id uuid.UUID) (*domain.OriginalChapter, error) {
	q := QB.
		Select(originalChapterCols...).
		From("original_chapters").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get original_chapter: %w", err)
	}

	c, err := scanOriginalChapter(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get original_chapter: %w", err)
	}
	return c, nil
}

func (r *OriginalChapterRepo) GetByOrdinal(ctx context.Context, originalID uuid.UUID, ordinal int) (*domain.OriginalChapter, error) {
	q := QB.
		Select(originalChapterCols...).
		From("original_chapters").
		Where("original_id = ?", originalID).
		Where("ordinal = ?", ordinal)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get original_chapter by ordinal: %w", err)
	}

	c, err := scanOriginalChapter(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get original_chapter by ordinal: %w", err)
	}
	return c, nil
}

func (r *OriginalChapterRepo) ListByOriginal(ctx context.Context, originalID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.OriginalChapter, error) {
	order := "ordinal"
	if sort == domain.SortDesc {
		order = "ordinal DESC"
	}

	q := QB.
		Select(originalChapterCols...).
		From("original_chapters").
		Where("original_id = ?", originalID).
		OrderBy(order)

	if limit > 0 {
		q = q.Limit(uint64(limit))
	}
	if offset > 0 {
		q = q.Offset(uint64(offset))
	}

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list original_chapters: %w", err)
	}

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list original_chapters: %w", err)
	}
	defer rows.Close()

	var chapters []*domain.OriginalChapter
	for rows.Next() {
		c, err := scanOriginalChapter(rows)
		if err != nil {
			return nil, fmt.Errorf("scan original_chapter: %w", err)
		}
		chapters = append(chapters, c)
	}
	return chapters, nil
}

// SearchByText searches original chapter source text by ILIKE. Returns snippets with context.
func (r *OriginalChapterRepo) SearchByText(ctx context.Context, originalID uuid.UUID, query string, limit int, beforeOrdinal int) ([]domain.ChapterSnippet, error) {
	if limit <= 0 {
		limit = 5
	}
	like := "%" + query + "%"

	// Raw SQL: squirrel can't handle POSITION/SUBSTRING expressions cleanly.
	sql := `SELECT ordinal, COALESCE(title, ''),
		SUBSTRING(raw_text FROM GREATEST(1, POSITION(LOWER($1) IN LOWER(raw_text)) - 100) FOR 300)
		FROM original_chapters
		WHERE original_id = $2 AND raw_text ILIKE $3 AND ordinal < $5
		ORDER BY ordinal LIMIT $4`

	rows, err := r.db.Query(ctx, sql, query, originalID, like, limit, beforeOrdinal)
	if err != nil {
		return nil, fmt.Errorf("search chapters: %w", err)
	}
	defer rows.Close()

	var snippets []domain.ChapterSnippet
	for rows.Next() {
		var s domain.ChapterSnippet
		if err := rows.Scan(&s.Ordinal, &s.Title, &s.Snippet); err != nil {
			return nil, err
		}
		snippets = append(snippets, s)
	}
	return snippets, rows.Err()
}

func (r *OriginalChapterRepo) CountByOriginal(ctx context.Context, originalID uuid.UUID) (int, error) {
	q := QB.
		Select("count(*)").
		From("original_chapters").
		Where("original_id = ?", originalID)

	sql, args, err := q.ToSql()
	if err != nil {
		return 0, fmt.Errorf("build count original_chapters: %w", err)
	}

	var count int
	err = r.db.QueryRow(ctx, sql, args...).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count original_chapters: %w", err)
	}
	return count, nil
}
