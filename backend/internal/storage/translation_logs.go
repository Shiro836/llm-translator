package storage

import (
	"context"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var translationLogCols = []string{
	"id", "translated_chapter_id", "tool_calls_log", "token_usage", "cost_usd", "created_at",
}

type TranslationLogRepo struct{ db *DB }

func NewTranslationLogRepo(db *DB) *TranslationLogRepo { return &TranslationLogRepo{db: db} }

func scanTranslationLog(row pgx.Row) (*domain.TranslationLog, error) {
	var l domain.TranslationLog
	err := row.Scan(
		&l.ID, &l.TranslatedChapterID, &l.ToolCallsLog, &l.TokenUsage, &l.CostUSD, &l.CreatedAt,
	)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

func (r *TranslationLogRepo) Create(ctx context.Context, l *domain.TranslationLog) (*domain.TranslationLog, error) {
	q := QB.
		Insert("translation_logs").
		Columns("translated_chapter_id", "tool_calls_log", "token_usage", "cost_usd").
		Values(l.TranslatedChapterID, l.ToolCallsLog, l.TokenUsage, l.CostUSD).
		Suffix("RETURNING " + joinCols(translationLogCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build insert translation_log: %w", err)
	}
	created, err := scanTranslationLog(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("insert translation_log: %w", err)
	}
	return created, nil
}

func (r *TranslationLogRepo) GetByChapterID(ctx context.Context, chapterID uuid.UUID) (*domain.TranslationLog, error) {
	q := QB.
		Select(translationLogCols...).
		From("translation_logs").
		Where("translated_chapter_id = ?", chapterID).
		OrderBy("created_at DESC").
		Limit(1)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get translation_log: %w", err)
	}
	return scanTranslationLog(r.db.QueryRow(ctx, sql, args...))
}
