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

var translatedChapterCols = []string{
	"id", "translated_book_id", "chapter_id", "ordinal",
	"translated_title", "translated_chunks", "translated_at", "source",
	"quality_flags", "quality_checked_at",
	// §3.21: provenance of the write that produced the stored text.
	"translated_by_endpoint_id", "translated_by_model", "translated_by_flow",
}

// translatedChapterWriteCols are the columns every writer supplies. Insert and
// upsert share them so a new column cannot be added to one and forgotten in
// the other.
var translatedChapterWriteCols = []string{
	"translated_book_id", "chapter_id", "ordinal",
	"translated_title", "translated_chunks", "source",
	"translated_by_endpoint_id", "translated_by_model", "translated_by_flow",
}

func translatedChapterWriteValues(p *domain.CreateTranslatedChapterParams) []any {
	return []any{
		p.TranslatedBookID, p.ChapterID, p.Ordinal,
		p.TranslatedTitle, p.TranslatedChunks, p.Source,
		p.TranslatedByEndpointID, p.TranslatedByModel, p.TranslatedByFlow,
	}
}

type TranslatedChapterRepo struct {
	db *DB
}

func NewTranslatedChapterRepo(db *DB) *TranslatedChapterRepo {
	return &TranslatedChapterRepo{db: db}
}

func scanTranslatedChapter(row pgx.Row) (*domain.TranslatedChapter, error) {
	var c domain.TranslatedChapter
	err := row.Scan(
		&c.ID, &c.TranslatedBookID, &c.ChapterID, &c.Ordinal,
		&c.TranslatedTitle, &c.TranslatedChunks, &c.TranslatedAt, &c.Source,
		&c.QualityFlags, &c.QualityCheckedAt,
		&c.TranslatedByEndpointID, &c.TranslatedByModel, &c.TranslatedByFlow,
	)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *TranslatedChapterRepo) Create(ctx context.Context, p *domain.CreateTranslatedChapterParams) (*domain.TranslatedChapter, error) {
	q := QB.
		Insert("translated_chapters").
		Columns(translatedChapterWriteCols...).
		Values(translatedChapterWriteValues(p)...).
		Suffix("RETURNING " + joinCols(translatedChapterCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build insert translated_chapter: %w", err)
	}

	c, err := scanTranslatedChapter(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("insert translated_chapter: %w", err)
	}
	return c, nil
}

func (r *TranslatedChapterRepo) GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedChapter, error) {
	q := QB.
		Select(translatedChapterCols...).
		From("translated_chapters").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get translated_chapter: %w", err)
	}

	c, err := scanTranslatedChapter(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get translated_chapter: %w", err)
	}
	return c, nil
}

func (r *TranslatedChapterRepo) GetByOrdinal(ctx context.Context, bookID uuid.UUID, ordinal int) (*domain.TranslatedChapter, error) {
	q := QB.
		Select(translatedChapterCols...).
		From("translated_chapters").
		Where("translated_book_id = ?", bookID).
		Where("ordinal = ?", ordinal)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get translated_chapter by ordinal: %w", err)
	}

	c, err := scanTranslatedChapter(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get translated_chapter by ordinal: %w", err)
	}
	return c, nil
}

// GetByBookAndChapter returns the translation of one original chapter inside
// one translated book (UNIQUE(translated_book_id, chapter_id)), or nil.
func (r *TranslatedChapterRepo) GetByBookAndChapter(ctx context.Context, bookID, chapterID uuid.UUID) (*domain.TranslatedChapter, error) {
	q := QB.
		Select(translatedChapterCols...).
		From("translated_chapters").
		Where("translated_book_id = ?", bookID).
		Where("chapter_id = ?", chapterID)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get translated_chapter by book and chapter: %w", err)
	}

	c, err := scanTranslatedChapter(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("get translated_chapter by book and chapter: %w", err)
	}
	return c, nil
}

func (r *TranslatedChapterRepo) ListByBook(ctx context.Context, bookID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error) {
	order := "ordinal"
	if sort == domain.SortDesc {
		order = "ordinal DESC"
	}

	q := QB.
		Select(translatedChapterCols...).
		From("translated_chapters").
		Where("translated_book_id = ?", bookID).
		OrderBy(order)

	if limit > 0 {
		q = q.Limit(uint64(limit))
	}
	if offset > 0 {
		q = q.Offset(uint64(offset))
	}

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list translated_chapters: %w", err)
	}

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list translated_chapters: %w", err)
	}
	defer rows.Close()

	var chapters []*domain.TranslatedChapter
	for rows.Next() {
		c, err := scanTranslatedChapter(rows)
		if err != nil {
			return nil, fmt.Errorf("scan translated_chapter: %w", err)
		}
		chapters = append(chapters, c)
	}
	return chapters, nil
}

func (r *TranslatedChapterRepo) CountByBook(ctx context.Context, bookID uuid.UUID) (int, error) {
	q := QB.
		Select("count(*)").
		From("translated_chapters").
		Where("translated_book_id = ?", bookID)

	sql, args, err := q.ToSql()
	if err != nil {
		return 0, fmt.Errorf("build count translated_chapters: %w", err)
	}

	var count int
	err = r.db.QueryRow(ctx, sql, args...).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count translated_chapters: %w", err)
	}
	return count, nil
}

// Upsert inserts or updates a translated chapter (for re-translation).
func (r *TranslatedChapterRepo) Upsert(ctx context.Context, p *domain.CreateTranslatedChapterParams) (*domain.TranslatedChapter, error) {
	q := QB.
		Insert("translated_chapters").
		Columns(translatedChapterWriteCols...).
		Values(translatedChapterWriteValues(p)...).
		Suffix(`ON CONFLICT (translated_book_id, chapter_id) DO UPDATE SET
			ordinal = EXCLUDED.ordinal,
			translated_title = EXCLUDED.translated_title,
			translated_chunks = EXCLUDED.translated_chunks,
			source = EXCLUDED.source,
			translated_at = now(),
			-- §3.21: provenance is the LAST writer, so it is replaced with
			-- the new one — never merged with what produced the old text.
			translated_by_endpoint_id = EXCLUDED.translated_by_endpoint_id,
			translated_by_model = EXCLUDED.translated_by_model,
			translated_by_flow = EXCLUDED.translated_by_flow,
			-- §3.14: the flags described the text we just replaced.
			quality_flags = '[]'::jsonb,
			quality_checked_at = NULL
		RETURNING ` + joinCols(translatedChapterCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build upsert translated_chapter: %w", err)
	}

	c, err := scanTranslatedChapter(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("upsert translated_chapter: %w", err)
	}
	return c, nil
}

// UpdateChunks replaces ONLY the rendered text of an existing translation
// (B-61): populate_glossary re-annotates the chapter it mined, which changes
// the glossary markup but not a single character of the translation itself.
// Upsert is the wrong tool for that — it overwrites the provenance, restamps
// translated_at and resets the quality verdict (§3.14), all of which still
// describe this very text.
func (r *TranslatedChapterRepo) UpdateChunks(ctx context.Context, id uuid.UUID, chunks json.RawMessage) error {
	q := QB.
		Update("translated_chapters").
		Set("translated_chunks", chunks).
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build update translated_chunks: %w", err)
	}

	tag, err := r.db.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("update translated_chunks: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("update translated_chunks: translated_chapter %s not found", id)
	}
	return nil
}

// SetQualityFlags replaces the chapter's quality verdict wholesale (§3.14):
// a check run is authoritative for what it measured, so it never merges with
// an older run. An empty slice means "checked, nothing found" — the timestamp
// is stamped either way, that is what tells "clean" apart from "never checked".
func (r *TranslatedChapterRepo) SetQualityFlags(ctx context.Context, id uuid.UUID, flags []domain.QualityFlag) error {
	if flags == nil {
		flags = []domain.QualityFlag{}
	}
	payload, err := json.Marshal(flags)
	if err != nil {
		return fmt.Errorf("marshal quality flags: %w", err)
	}

	q := QB.
		Update("translated_chapters").
		Set("quality_flags", payload).
		Set("quality_checked_at", sq.Expr("now()")).
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build set quality flags: %w", err)
	}

	tag, err := r.db.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("set quality flags: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set quality flags: translated_chapter %s not found", id)
	}
	return nil
}

// ClearQualityFlags resets a chapter to "never checked". The job paths reset
// through Upsert (a new publish replaces the text the flags described); this
// is the row-level equivalent.
func (r *TranslatedChapterRepo) ClearQualityFlags(ctx context.Context, id uuid.UUID) error {
	q := QB.
		Update("translated_chapters").
		Set("quality_flags", sq.Expr("'[]'::jsonb")).
		Set("quality_checked_at", nil).
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build clear quality flags: %w", err)
	}

	if _, err := r.db.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("clear quality flags: %w", err)
	}
	return nil
}

// ListFlaggedByBook returns the chapters of a book that carry at least one
// quality flag — the "flagged only" filter (§3.14), evaluated in SQL so the
// pagination stays honest. jsonb_array_length is a plain SQL expression, so
// squirrel expresses it as-is.
func (r *TranslatedChapterRepo) ListFlaggedByBook(ctx context.Context, bookID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error) {
	order := "ordinal"
	if sort == domain.SortDesc {
		order = "ordinal DESC"
	}

	q := QB.
		Select(translatedChapterCols...).
		From("translated_chapters").
		Where("translated_book_id = ?", bookID).
		Where("jsonb_array_length(quality_flags) > 0").
		OrderBy(order)

	if limit > 0 {
		q = q.Limit(uint64(limit))
	}
	if offset > 0 {
		q = q.Offset(uint64(offset))
	}

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list flagged translated_chapters: %w", err)
	}

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list flagged translated_chapters: %w", err)
	}
	defer rows.Close()

	var chapters []*domain.TranslatedChapter
	for rows.Next() {
		c, err := scanTranslatedChapter(rows)
		if err != nil {
			return nil, fmt.Errorf("scan flagged translated_chapter: %w", err)
		}
		chapters = append(chapters, c)
	}
	return chapters, rows.Err()
}

// CountFlaggedByBook counts the chapters the filter would list.
func (r *TranslatedChapterRepo) CountFlaggedByBook(ctx context.Context, bookID uuid.UUID) (int, error) {
	q := QB.
		Select("count(*)").
		From("translated_chapters").
		Where("translated_book_id = ?", bookID).
		Where("jsonb_array_length(quality_flags) > 0")

	sql, args, err := q.ToSql()
	if err != nil {
		return 0, fmt.Errorf("build count flagged translated_chapters: %w", err)
	}

	var count int
	if err := r.db.QueryRow(ctx, sql, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count flagged translated_chapters: %w", err)
	}
	return count, nil
}

func (r *TranslatedChapterRepo) Delete(ctx context.Context, id uuid.UUID) error {
	q := QB.
		Delete("translated_chapters").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build delete translated_chapter: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("delete translated_chapter: %w", err)
	}
	return nil
}
