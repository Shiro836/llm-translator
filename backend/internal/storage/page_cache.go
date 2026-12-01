package storage

import (
	"context"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/forsen/llm_translator/internal/pagecache"
	"github.com/jackc/pgx/v5"
)

// PageCacheRepo stores fetched pages (B-54). It satisfies pagecache.Repo.
//
// The cred_fingerprint column is a hash of the cookie the page was fetched
// with — this repo never sees or stores the cookie itself.
type PageCacheRepo struct{ db *DB }

func NewPageCacheRepo(db *DB) *PageCacheRepo { return &PageCacheRepo{db: db} }

// Get returns the cached page, or (nil, nil) when there is none. Freshness is
// the cache's decision (it owns the TTLs), so the row is returned whatever its
// age, with fetched_at.
func (r *PageCacheRepo) Get(ctx context.Context, site, kind, url, fingerprint string) (*pagecache.Entry, error) {
	q := QB.
		Select("status", "body", "fetched_at").
		From("page_cache").
		Where(sq.Eq{"site": site, "kind": kind, "url": url, "cred_fingerprint": fingerprint})

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get page_cache: %w", err)
	}

	var (
		status    int
		body      string
		fetchedAt time.Time
	)
	err = r.db.QueryRow(ctx, sql, args...).Scan(&status, &body, &fetchedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get page_cache: %w", err)
	}
	return &pagecache.Entry{Status: status, Body: []byte(body), FetchedAt: fetchedAt}, nil
}

// Put stores (or replaces) one page and stamps it with the current time.
func (r *PageCacheRepo) Put(ctx context.Context, site, kind, url, fingerprint string, status int, body []byte) error {
	q := QB.
		Insert("page_cache").
		Columns("site", "kind", "url", "cred_fingerprint", "status", "body").
		Values(site, kind, url, fingerprint, status, string(body)).
		Suffix("ON CONFLICT (site, kind, url, cred_fingerprint) DO UPDATE SET status = EXCLUDED.status, body = EXCLUDED.body, fetched_at = now()")

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build upsert page_cache: %w", err)
	}

	if _, err := r.db.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("upsert page_cache: %w", err)
	}
	return nil
}
